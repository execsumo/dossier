package sync

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"dossier/internal/core"
	"dossier/internal/store"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// isDossierConflictPath reports dossier markdown files, the only shared files
// eligible for section-aware merging. Other concurrently changed shared paths
// are preserved as whole-file conflicts.
func isDossierConflictPath(path string) bool {
	return path == "team.yaml" || path == "dossier.md" || strings.HasSuffix(path, "/dossier.md")
}

// remoteWinsMerge performs the 3-way merge. For every file both sides changed
// since the merge base, disjoint dossier edits are combined; otherwise the
// remote version wins the working tree and the local version is captured in a
// ConflictRecord. Remote-only changes
// fast-forward into the tree. Local-only changes (already committed) are kept.
// A single merge commit (parents: local, remote) lands the result. No git
// merge markers are ever written to the working tree.
func (g *GitSync) remoteWinsMerge(repo *git.Repository, wt *git.Worktree, local, remote *object.Commit) ([]ConflictRecord, error) {
	var baseTree *object.Tree
	if bases, err := local.MergeBase(remote); err == nil && len(bases) > 0 {
		baseTree, _ = repo.TreeObject(bases[0].TreeHash)
	}
	if baseTree == nil {
		baseTree = &object.Tree{} // no common ancestor: treat base as empty
	}

	localTree, err := repo.TreeObject(local.TreeHash)
	if err != nil {
		return nil, fmt.Errorf("local tree: %w", err)
	}
	remoteTree, err := repo.TreeObject(remote.TreeHash)
	if err != nil {
		return nil, fmt.Errorf("remote tree: %w", err)
	}

	ignored := managedLocalMatcher()

	plans := dossierRenamePlans(baseTree, localTree, remoteTree)
	if err := prepareWorkingTreeRenames(g.cfg.StoreDir, plans); err != nil {
		return nil, err
	}

	localPaths := changeNames(diffTree(baseTree, localTree))
	remotePaths := changeNames(diffTree(baseTree, remoteTree))
	localSources := logicalChangeSources(localPaths, localTree, plans)
	remoteSources := logicalChangeSources(remotePaths, remoteTree, plans)
	localLogical := make(map[string]struct{}, len(localSources))
	remoteLogical := make(map[string]struct{}, len(remoteSources))
	for path := range localSources {
		localLogical[path] = struct{}{}
	}
	for path := range remoteSources {
		remoteLogical[path] = struct{}{}
	}

	// both-changed = changed on the local AND remote sides since the base,
	// after paths for the same immutable dossier ID are mapped to the selected
	// canonical slug.
	both := intersect(localLogical, remoteLogical)
	conflicts := make([]ConflictRecord, 0, len(both))
	mergedDossiers := map[string][]byte{}
	for path := range both {
		// .gitignore is managed locally and merged with defaults on each run;
		// independent team-store initialization legitimately has no common base.
		if path == ".gitignore" || ignored(path) {
			continue
		}
		localContent, localErr := blobContent(repo, localTree, localSources[path])
		remoteContent, remoteErr := blobContent(repo, remoteTree, remoteSources[path])
		localExists, remoteExists := localErr == nil, remoteErr == nil
		if localExists && remoteExists && bytes.Equal(localContent, remoteContent) {
			continue
		}
		if path == "team.yaml" { // roster policy is merged/resolved by core, never as a dossier file
			conflicts = append(conflicts, ConflictRecord{Path: path, LocalContent: localContent, RemoteContent: remoteContent,
				LocalDeleted: !localExists, RemoteDeleted: !remoteExists, LocalRevision: local.Hash.String(), RemoteRevision: remote.Hash.String()})
			continue
		}
		if isDossierConflictPath(path) && localExists && remoteExists {
			basePath := path
			plan, hasPlan := renamePlanForPath(path, plans)
			if hasPlan {
				localContent, _ = rewriteRenamedDossier(localContent, plan)
				remoteContent, _ = rewriteRenamedDossier(remoteContent, plan)
				_, rest := splitDossierPath(path)
				basePath = plan.basePath + rest
			}
			baseContent, _ := blobContent(repo, baseTree, basePath)
			if hasPlan {
				baseContent, _ = rewriteRenamedDossier(baseContent, plan)
			}
			if merged, ok := mergeDossierFiles(baseContent, localContent, remoteContent); ok {
				mergedDossiers[path] = merged
				continue
			}
		}
		conflicts = append(conflicts, ConflictRecord{
			Path: path, LocalContent: localContent, RemoteContent: remoteContent,
			LocalDeleted: !localExists, RemoteDeleted: !remoteExists,
			LocalRevision: local.Hash.String(), RemoteRevision: remote.Hash.String(),
		})
	}

	// Land all remote changes at their logical destination. A deletion from an
	// obsolete slug prefix is skipped: the directory move above already removed
	// that path, and deleting its mapped target would erase the renamed dossier.
	for sourcePath := range remotePaths {
		destinationPath := logicalRenamePath(sourcePath, plans)
		if ignored(sourcePath) || ignored(destinationPath) {
			// Machine-local: a remote copy (or removal) from an older build
			// never replaces this machine's file, and is not staged below.
			continue
		}
		plan, hasPlan := renamePlanForPath(sourcePath, plans)
		if merged, ok := mergedDossiers[destinationPath]; ok {
			if err := writeWorkingFile(g.cfg.StoreDir, destinationPath, merged); err != nil {
				return nil, fmt.Errorf("land merged %s: %w", destinationPath, err)
			}
		} else if entry, err := remoteTree.FindEntry(sourcePath); err == nil && entry != nil && !entry.Hash.IsZero() {
			var planPtr *dossierRenamePlan
			if hasPlan {
				planPtr = &plan
			}
			if err := checkoutBlobTo(repo, remoteTree, g.cfg.StoreDir, sourcePath, destinationPath, planPtr); err != nil {
				return nil, fmt.Errorf("land remote %s: %w", sourcePath, err)
			}
		} else {
			if hasPlan && sourcePath != destinationPath {
				continue
			}
			removeWorkingFile(g.cfg.StoreDir, destinationPath)
		}
	}

	// Stage the remote landings. AddOptions{All: true} would also stage edits
	// to machine-local files an older build tracked, republishing them, so
	// stage path by path and skip the managed machine-local set.
	if err := stageExceptIgnored(wt, ignored); err != nil {
		return nil, fmt.Errorf("stage merged: %w", err)
	}

	name, email := g.author()
	if _, err := wt.Commit(mergeCommitMessage(conflicts), &git.CommitOptions{
		Author:            plumbingSignature(name, email),
		Committer:         plumbingSignature(name, email),
		Parents:           []plumbing.Hash{local.Hash, remote.Hash},
		AllowEmptyCommits: true,
	}); err != nil {
		return nil, fmt.Errorf("merge commit: %w", err)
	}
	return conflicts, nil
}

// stageExceptIgnored stages every working-tree change outside the managed
// machine-local set. Untracked files the .gitignore excludes never appear in
// Status, as before.
func stageExceptIgnored(wt *git.Worktree, ignored func(string) bool) error {
	status, err := wt.Status()
	if err != nil {
		return err
	}
	for path, fs := range status {
		if ignored(path) || (fs.Worktree == git.Unmodified && fs.Staging == git.Unmodified) {
			continue
		}
		if _, err := wt.Add(path); err != nil {
			return fmt.Errorf("stage %s: %w", path, err)
		}
	}
	return nil
}

// diffTree returns the file changes from a -> b, tolerating nil inputs.
func diffTree(a, b *object.Tree) object.Changes {
	changes, err := object.DiffTree(a, b)
	if err != nil {
		return nil
	}
	return changes
}

func changeNames(changes object.Changes) map[string]struct{} {
	out := map[string]struct{}{}
	for _, c := range changes {
		if c.From.Name != "" {
			out[c.From.Name] = struct{}{}
		}
		if c.To.Name != "" {
			out[c.To.Name] = struct{}{}
		}
	}
	return out
}

func intersect(a, b map[string]struct{}) map[string]struct{} {
	out := map[string]struct{}{}
	for k := range a {
		if _, ok := b[k]; ok {
			out[k] = struct{}{}
		}
	}
	return out
}

// blobContent reads the full content of a file at path in tree via its blob.
func blobContent(repo *git.Repository, tree *object.Tree, path string) ([]byte, error) {
	entry, err := tree.FindEntry(path)
	if err != nil {
		return nil, err
	}
	blob, err := repo.BlobObject(entry.Hash)
	if err != nil {
		return nil, err
	}
	r, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// checkoutBlob writes the remote file at path into the working tree.
func checkoutBlob(repo *git.Repository, tree *object.Tree, storeDir, path string) error {
	entry, err := tree.FindEntry(path)
	if err != nil {
		return err
	}
	blob, err := repo.BlobObject(entry.Hash)
	if err != nil {
		return err
	}
	r, err := blob.Reader()
	if err != nil {
		return err
	}
	defer r.Close()
	full := filepath.Join(storeDir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}
	os.Remove(full)
	f, err := os.Create(full)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer f.Close()
	if _, err := io.Copy(f, r); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func removeWorkingFile(storeDir, path string) {
	_ = os.Remove(filepath.Join(storeDir, filepath.FromSlash(path)))
}

func writeWorkingFile(storeDir, path string, content []byte) error {
	full := filepath.Join(storeDir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	if err := os.Chmod(full, 0o644); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(full, content, 0o644)
}

// mergeDossierFiles merges independent frontmatter fields and level-two body
// sections. Any overlapping field or section remains a normal sync conflict.
func mergeDossierFiles(base, local, remote []byte) ([]byte, bool) {
	baseFM, baseBody, err := store.ParseDossierFile(string(base))
	if err != nil {
		return nil, false
	}
	localFM, localBody, err := store.ParseDossierFile(string(local))
	if err != nil {
		return nil, false
	}
	remoteFM, remoteBody, err := store.ParseDossierFile(string(remote))
	if err != nil {
		return nil, false
	}

	mergedFM, ok := mergeFrontmatter(*baseFM, *localFM, *remoteFM)
	if !ok {
		return nil, false
	}
	mergedBody, ok := core.MergeMarkdownSections(baseBody, localBody, remoteBody)
	if !ok {
		return nil, false
	}
	formatted, err := store.FormatDossierFile(mergedFM, mergedBody)
	if err != nil {
		return nil, false
	}
	return []byte(formatted), true
}

func mergeFrontmatter(base, local, remote core.Frontmatter) (core.Frontmatter, bool) {
	b, l, r := reflect.ValueOf(base), reflect.ValueOf(local), reflect.ValueOf(remote)
	merged := reflect.New(b.Type()).Elem()
	for i := 0; i < b.NumField(); i++ {
		field := b.Type().Field(i).Name
		bv, lv, rv := b.Field(i), l.Field(i), r.Field(i)
		if field == "UpdatedAt" {
			latest := lv.Interface().(time.Time)
			if remoteTime := rv.Interface().(time.Time); remoteTime.After(latest) {
				latest = remoteTime
			}
			merged.Field(i).Set(reflect.ValueOf(latest))
			continue
		}
		if field == "Slug" || field == "ID" {
			if !reflect.DeepEqual(lv.Interface(), rv.Interface()) {
				return core.Frontmatter{}, false
			}
			merged.Field(i).Set(lv)
			continue
		}
		localChanged, remoteChanged := !reflect.DeepEqual(bv.Interface(), lv.Interface()), !reflect.DeepEqual(bv.Interface(), rv.Interface())
		switch {
		case !localChanged:
			merged.Field(i).Set(rv)
		case !remoteChanged || reflect.DeepEqual(lv.Interface(), rv.Interface()):
			merged.Field(i).Set(lv)
		default:
			return core.Frontmatter{}, false
		}
	}
	return merged.Interface().(core.Frontmatter), true
}

func mergeCommitMessage(conflicts []ConflictRecord) string {
	if len(conflicts) == 0 {
		return "dossier sync: merge remote"
	}
	names := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		names = append(names, c.Path)
	}
	return fmt.Sprintf("dossier sync: merge remote (%d conflict(s): %s)", len(conflicts), strings.Join(names, ", "))
}
