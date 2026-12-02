package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"dossier/assets"
	"dossier/internal/core"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// FSStore implements core.Store port interface using the local filesystem.
type FSStore struct {
	dossierHome string
}

// NewFSStore instantiates a filesystem-backed store.
func NewFSStore(dossierHome string) *FSStore {
	return &FSStore{
		dossierHome: dossierHome,
	}
}

// archiveDirName is the store subdirectory holding done dossiers' slug folders.
// Reserved: it can never be a dossier slug.
const archiveDirName = "archive"

type dossierEntry struct {
	name string
	path string
}

// dossierDirs lists every dossier directory: live ones directly under the store
// root and done ones under archive/.
func (s *FSStore) dossierDirs() ([]dossierEntry, error) {
	entries, err := os.ReadDir(s.dossierHome)
	if err != nil {
		return nil, err
	}
	var out []dossierEntry
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "context" || name == "sessions" || name == "conflicts" || strings.HasPrefix(name, ".") {
			continue
		}
		if name == archiveDirName {
			archived, err := os.ReadDir(filepath.Join(s.dossierHome, archiveDirName))
			if err != nil {
				continue
			}
			for _, a := range archived {
				if a.IsDir() && !strings.HasPrefix(a.Name(), ".") {
					out = append(out, dossierEntry{a.Name(), filepath.Join(s.dossierHome, archiveDirName, a.Name())})
				}
			}
			continue
		}
		out = append(out, dossierEntry{name, filepath.Join(s.dossierHome, name)})
	}
	return out, nil
}

// DossierDirs returns every dossier directory (live and archived) under home.
func DossierDirs(home string) ([]string, error) {
	entries, err := NewFSStore(home).dossierDirs()
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(entries))
	for i, e := range entries {
		paths[i] = e.path
	}
	return paths, nil
}

// dirForStatus is where a dossier with this slug and status belongs.
func (s *FSStore) dirForStatus(slug string, status core.Status) string {
	if core.NormalizeStatus(status) == core.StatusDone {
		return filepath.Join(s.dossierHome, archiveDirName, slug)
	}
	return filepath.Join(s.dossierHome, slug)
}

// slugPathTaken reports whether either placement of slug exists on disk.
func (s *FSStore) slugPathTaken(slug string) (bool, error) {
	for _, p := range []string{filepath.Join(s.dossierHome, slug), filepath.Join(s.dossierHome, archiveDirName, slug)} {
		if _, err := os.Lstat(p); err == nil {
			return true, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

// lockDossier uses the immutable dossier ID, not its movable directory, so a
// writer can never recreate the old slug directory after a concurrent rename.
func (s *FSStore) lockDossier(id string) (*FileLock, error) {
	sum := sha256.Sum256([]byte(id))
	locksDir := filepath.Join(s.dossierHome, ".locks")
	if err := os.MkdirAll(locksDir, 0755); err != nil {
		return nil, err
	}
	return Lock(filepath.Join(locksDir, hex.EncodeToString(sum[:16])+".lock"))
}

func (s *FSStore) lockNamespace() (*FileLock, error) {
	if err := os.MkdirAll(s.dossierHome, 0755); err != nil {
		return nil, err
	}
	return Lock(filepath.Join(s.dossierHome, ".lock"))
}

// AppendTeamAudit writes synced root-level team administration provenance into
// an author-sharded append-only log, separate from any individual Dossier.
func (s *FSStore) AppendTeamAudit(event core.AuditEvent) error {
	author := event.Author
	if author == "" {
		author = "unknown"
	}
	dir := filepath.Join(s.dossierHome, "team-audit")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return AppendAuditLine(filepath.Join(dir, SanitizeAuthorString(author)+".log"), event)
}

// TeamJoinAuthors returns the author of every team_created or team_joined
// record across the synced team-audit shards.
func (s *FSStore) TeamJoinAuthors() ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(s.dossierHome, "team-audit", "*.log"))
	if err != nil {
		return nil, err
	}
	var authors []string
	for _, path := range paths {
		entries, err := ReadAuditEntries(path)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Event == "team_created" || entry.Event == "team_joined" {
				authors = append(authors, entry.Author)
			}
		}
	}
	return authors, nil
}

// ReadRoster reads the synced team roster. An absent file is an empty roster.
func (s *FSStore) ReadRoster() (*core.Roster, error) {
	path := filepath.Join(s.dossierHome, "team.yaml")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &core.Roster{Members: map[string]string{}, Former: map[string]string{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var roster core.Roster
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&roster); err != nil {
		return nil, fmt.Errorf("parse team.yaml: %w", err)
	}
	if roster.Members == nil {
		roster.Members = map[string]string{}
	}
	if roster.Former == nil {
		roster.Former = map[string]string{}
	}
	return &roster, nil
}

// ReadRosterYAML returns the complete synced team.yaml for conflict comparison.
func (s *FSStore) ReadRosterYAML() (string, error) {
	path := filepath.Join(s.dossierHome, "team.yaml")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		empty, marshalErr := yaml.Marshal(&core.Roster{Members: map[string]string{}, Former: map[string]string{}})
		return string(empty), marshalErr
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// DecodeRosterYAML parses a preserved complete team.yaml conflict proposal.
func (s *FSStore) DecodeRosterYAML(content string) (*core.Roster, error) {
	var roster core.Roster
	decoder := yaml.NewDecoder(bytes.NewReader([]byte(content)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&roster); err != nil {
		return nil, err
	}
	if roster.Members == nil {
		roster.Members = map[string]string{}
	}
	if roster.Former == nil {
		roster.Former = map[string]string{}
	}
	return &roster, nil
}

// SnapshotRoster returns the complete stored team roster, if one exists.
func (s *FSStore) SnapshotRoster() (core.RosterSnapshot, error) {
	data, err := os.ReadFile(filepath.Join(s.dossierHome, "team.yaml"))
	if os.IsNotExist(err) {
		return core.RosterSnapshot{}, nil
	}
	if err != nil {
		return core.RosterSnapshot{}, err
	}
	return core.RosterSnapshot{Content: data, Found: true}, nil
}

// RestoreRoster restores a previous roster without deleting a generated one.
func (s *FSStore) RestoreRoster(snap core.RosterSnapshot) error {
	lock, err := s.lockNamespace()
	if err != nil {
		return err
	}
	defer lock.Unlock()

	if snap.Found {
		if err := os.MkdirAll(s.dossierHome, 0755); err != nil {
			return err
		}
		return s.writeRosterBytes(snap.Content)
	}

	path := filepath.Join(s.dossierHome, "team.yaml")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	failedDir := s.dossierHome + ".failed-create-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	if err := os.Mkdir(failedDir, 0700); err != nil {
		return err
	}
	if err := os.Rename(path, filepath.Join(failedDir, "team.yaml")); err != nil {
		_ = os.Remove(failedDir)
		return fmt.Errorf("move team.yaml aside: %w", err)
	}
	return nil
}

// WriteRoster atomically persists the manager-owned synced team roster.
func (s *FSStore) WriteRoster(roster *core.Roster) error {
	if roster == nil {
		return fmt.Errorf("roster is nil")
	}
	lock, err := s.lockNamespace()
	if err != nil {
		return err
	}
	defer lock.Unlock()
	if err := os.MkdirAll(s.dossierHome, 0755); err != nil {
		return err
	}
	data, err := yaml.Marshal(roster)
	if err != nil {
		return fmt.Errorf("marshal team.yaml: %w", err)
	}
	return s.writeRosterBytes(data)
}

func (s *FSStore) writeRosterBytes(data []byte) error {
	tmp, err := os.CreateTemp(s.dossierHome, ".team.yaml-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if chmodErr := tmp.Chmod(0644); chmodErr != nil {
		_ = tmp.Close()
		return chmodErr
	}
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write team.yaml: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(s.dossierHome, "team.yaml")); err != nil {
		return fmt.Errorf("replace team.yaml: %w", err)
	}
	return nil
}

// Init creates storage directories, writes the guide, and generates the library context.
func (s *FSStore) Init() error {
	dirs := []string{
		s.dossierHome,
		filepath.Join(s.dossierHome, "context"),
		filepath.Join(s.dossierHome, "sessions"),
		filepath.Join(s.dossierHome, ".locks"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	if _, err := s.EnsureContextAssets(); err != nil {
		return err
	}

	data := core.LibraryData{
		Harness: "CLI",
		Capabilities: map[string]bool{
			"MCP":               false,
			"SessionStartHook":  false,
			"SessionEndHook":    false,
			"PreCompactionHook": false,
			"TranscriptCapture": false,
		},
		Warnings:     []string{"No harness session active. Run from within a supported client harness for full integration."},
		OpenDossiers: []core.LibraryDossier{},
	}
	if err := s.WriteLibraryContext(data); err != nil {
		return fmt.Errorf("failed to write initial library: %w", err)
	}

	return nil
}

// List scans the store for Dossier frontmatters.
func (s *FSStore) List(statusFilter string) ([]core.ListedFrontmatter, error) {
	var list []core.ListedFrontmatter
	err := s.walkDossiers(statusFilter, false, func(_ string, dirPath string, fm *core.Frontmatter, body string) error {
		artifacts, _ := s.listArtifactsInternal(fm.ID, dirPath)
		list = append(list, core.ListedFrontmatter{
			Frontmatter:               *fm,
			Path:                      dirPath,
			Revision:                  core.CalculateRevision(*fm, body, artifacts),
			HasOpenDelegationContract: core.HasOpenDelegationContract(body),
			ContractRefs:              core.ContractRefs(body),
		})
		return nil
	})
	return list, err
}

// DossierPath returns the actual directory for a Dossier by slug or immutable
// ID. Unlike deriving the path from status, this also handles legacy done
// Dossiers that have not yet moved under archive/.
func (s *FSStore) DossierPath(slugOrID string) (string, error) {
	return s.findDossierDir(slugOrID)
}

// walkDossiers owns the root traversal, parsing, and status policy shared by
// metadata listing and streaming full-state scans. Strict scans surface a bad
// dossier because silently skipping it would weaken Promote's ambiguity check;
// List retains its compatibility behavior of omitting malformed entries.
func (s *FSStore) walkDossiers(statusFilter string, strict bool, visit func(name, dirPath string, fm *core.Frontmatter, body string) error) error {
	entries, err := s.dossierDirs()
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.name
		dirPath := entry.path
		dossierPath := filepath.Join(dirPath, "dossier.md")
		data, err := os.ReadFile(dossierPath)
		if err != nil {
			if strict {
				return fmt.Errorf("scan dossier %s: %w", name, err)
			}
			continue
		}

		fm, body, err := ParseDossierFile(string(data))
		if err != nil {
			if strict {
				return fmt.Errorf("scan dossier %s: %w", name, err)
			}
			continue
		}
		if statusFilter != "all" && string(fm.Status) != statusFilter && fm.Status != core.NormalizeStatus(core.Status(statusFilter)) {
			continue
		}
		if err := visit(name, dirPath, fm, body); err != nil {
			return err
		}
	}
	return nil
}

// ScanDossiers implements core.DossierScanner for use-cases that need every
// body. Each dossier file is read and parsed once, avoiding List followed by a
// second Read of every candidate.
func (s *FSStore) ScanDossiers(statusFilter string, visit func(*core.Dossier) error) error {
	return s.walkDossiers(statusFilter, true, func(_ string, _ string, fm *core.Frontmatter, body string) error {
		return visit(&core.Dossier{
			Frontmatter:    *fm,
			DistilledState: core.DistilledState{Body: body},
		})
	})
}

// Read reads a Dossier and its current Revision.
func (s *FSStore) Read(slugOrID string) (*core.Dossier, core.Revision, error) {
	dossierDir, err := s.findDossierDir(slugOrID)
	if err != nil {
		return nil, "", err
	}

	dossierPath := filepath.Join(dossierDir, "dossier.md")
	data, err := os.ReadFile(dossierPath)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read dossier.md: %w", err)
	}

	fm, body, err := ParseDossierFile(string(data))
	if err != nil {
		return nil, "", fmt.Errorf("failed to parse dossier file: %w", err)
	}

	artifacts, _ := s.listArtifactsInternal(fm.ID, dossierDir)
	rev := core.CalculateRevision(*fm, body, artifacts)

	return &core.Dossier{
		Frontmatter:    *fm,
		DistilledState: core.DistilledState{Body: body},
	}, rev, nil
}

// ReadRevision retrieves a specific historical version of a Dossier by revision hash.
func (s *FSStore) ReadRevision(slugOrID string, rev core.Revision) (*core.Dossier, error) {
	dossierDir, err := s.findDossierDir(slugOrID)
	if err != nil {
		return nil, err
	}

	// First check if current dossier matches this revision
	dossierPath := filepath.Join(dossierDir, "dossier.md")
	if _, err := os.Stat(dossierPath); err == nil {
		data, err := os.ReadFile(dossierPath)
		if err == nil {
			currFM, currBody, err := ParseDossierFile(string(data))
			if err == nil {
				currentArtifacts, _ := s.listArtifactsInternal(currFM.ID, dossierDir)
				currRev := core.CalculateRevision(*currFM, currBody, currentArtifacts)
				if currRev == rev {
					return &core.Dossier{
						Frontmatter:    *currFM,
						DistilledState: core.DistilledState{Body: currBody},
					}, nil
				}
			}
		}
	}

	// Check history folder
	historyPath := filepath.Join(dossierDir, "history", fmt.Sprintf("%s.md", rev))
	if _, err := os.Stat(historyPath); err == nil {
		data, err := os.ReadFile(historyPath)
		if err != nil {
			return nil, err
		}
		currFM, currBody, err := ParseDossierFile(string(data))
		if err != nil {
			return nil, err
		}
		return &core.Dossier{
			Frontmatter:    *currFM,
			DistilledState: core.DistilledState{Body: currBody},
		}, nil
	}

	return nil, core.NewError(core.ErrNotFound, fmt.Sprintf("revision %s not found", rev))
}

// Write writes a Dossier atomically checking concurrency.
func (s *FSStore) Write(d *core.Dossier, base core.Revision) (core.Revision, error) {
	slug := d.Frontmatter.Slug
	if slug == "" {
		slug = GenerateSlug(d.Frontmatter.Name)
		d.Frontmatter.Slug = slug
	}
	id := d.Frontmatter.ID
	if id == "" {
		var err error
		id, err = GenerateID("dos_")
		if err != nil {
			return "", err
		}
		d.Frontmatter.ID = id
	}

	// A status change that relocates the directory (live <-> archive/) must not
	// race Team Sync's working-tree checkout, same as Rename. Ordinary saves never
	// take this lock, so they stay independent of the network. Lock order matches
	// Rename: sync, namespace, dossier.
	if base != "" {
		if cur, err := s.findDossierDir(id); err == nil && cur != s.dirForStatus(slug, d.Frontmatter.Status) {
			syncLock, err := Lock(filepath.Clean(s.dossierHome) + ".sync.lock")
			if err != nil {
				return "", fmt.Errorf("failed to acquire sync lock: %w", err)
			}
			defer syncLock.Unlock()
		}
	}

	// New dossiers claim a top-level namespace entry. Existing writes use a
	// stable ID lock; slug movement is reserved for RenameSlug below.
	if base == "" {
		namespaceLock, err := s.lockNamespace()
		if err != nil {
			return "", fmt.Errorf("failed to acquire store namespace lock: %w", err)
		}
		defer namespaceLock.Unlock()
	}
	dossierLock, err := s.lockDossier(id)
	if err != nil {
		return "", fmt.Errorf("failed to acquire dossier lock: %w", err)
	}
	defer dossierLock.Unlock()

	dossierDir := s.dirForStatus(slug, d.Frontmatter.Status)

	var existingDir string
	if base != "" {
		existingDir, _ = s.findDossierDir(id)
	}

	if existingDir != "" {
		dossierDir = existingDir
	} else {
		// New dossiers must not claim an existing canonical slug.
		baseSlug := slug
		for attempt := 0; ; attempt++ {
			owner, ownerErr := s.slugOwner(slug)
			if ownerErr != nil {
				return "", ownerErr
			}
			_, pathErr := os.Lstat(dossierDir)
			if owner == "" && os.IsNotExist(pathErr) {
				break
			}
			if pathErr != nil && !os.IsNotExist(pathErr) {
				return "", pathErr
			}
			suffixed := SlugWithSuffix(baseSlug, id)
			if attempt > 0 {
				suffixed = fmt.Sprintf("%s-%d", suffixed, attempt+1)
			}
			slug = suffixed
			d.Frontmatter.Slug = slug
			dossierDir = filepath.Join(s.dossierHome, slug)
		}
	}

	if err := os.MkdirAll(dossierDir, 0755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dossierDir, "artifacts"), 0755); err != nil {
		return "", err
	}
	// files/ is the loose-file namespace: deliverables, scratch, and user
	// attachments that are not (yet) registered evidence. It exists so that
	// artifacts/ can stay frontmatter-only — a hand-written file there parses as
	// nothing and is skipped by the evidence index, which is why writing working
	// files into artifacts/ silently loses them.
	if err := os.MkdirAll(filepath.Join(dossierDir, "files"), 0755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dossierDir, "conflicts"), 0755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dossierDir, "history"), 0755); err != nil {
		return "", err
	}

	dossierPath := filepath.Join(dossierDir, "dossier.md")
	var currentRevision core.Revision
	var currentArtifacts []core.Artifact

	if _, err := os.Stat(dossierPath); err == nil {
		data, err := os.ReadFile(dossierPath)
		if err != nil {
			return "", fmt.Errorf("failed to read existing dossier: %w", err)
		}
		currFM, currBody, err := ParseDossierFile(string(data))
		if err != nil {
			return "", fmt.Errorf("failed to parse existing dossier: %w", err)
		}
		if d.Frontmatter.Slug != currFM.Slug {
			return "", core.NewError(core.ErrInvalidFrontmatter, "slug cannot be changed through Write; use Rename")
		}

		currentArtifacts, _ = s.listArtifactsInternal(id, dossierDir)
		currentRevision = core.CalculateRevision(*currFM, currBody, currentArtifacts)

		if base != "" && currentRevision != base {
			return "", core.NewError(core.ErrConcurrentEdit, fmt.Sprintf("concurrency mismatch: base is %q but current is %q", base, currentRevision))
		}

		// Save current state to history/<revision>.md before overwriting
		historyDir := filepath.Join(dossierDir, "history")
		historyPath := filepath.Join(historyDir, fmt.Sprintf("%s.md", currentRevision))
		if err := os.WriteFile(historyPath, data, 0644); err != nil {
			return "", fmt.Errorf("failed to save history archive: %w", err)
		}
	}

	// Update dates
	d.Frontmatter.UpdatedAt = time.Now().Truncate(time.Second)
	if d.Frontmatter.CreatedAt.IsZero() {
		d.Frontmatter.CreatedAt = d.Frontmatter.UpdatedAt
	}
	if err := d.Frontmatter.Validate(); err != nil {
		return "", core.WrapError(core.ErrInvalidFrontmatter, "invalid frontmatter details", err)
	}

	// Write temp file
	tempFile, err := os.CreateTemp(dossierDir, "dossier.md.tmp.*")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}
	tempName := tempFile.Name()
	defer os.Remove(tempName)

	serialized, err := FormatDossierFile(d.Frontmatter, d.DistilledState.Body)
	if err != nil {
		tempFile.Close()
		return "", err
	}

	if _, err := tempFile.WriteString(serialized); err != nil {
		tempFile.Close()
		return "", err
	}
	if err := tempFile.Sync(); err != nil {
		tempFile.Close()
		return "", err
	}
	tempFile.Close()

	if err := prepareReadOnlyReplacement(tempName, dossierPath); err != nil {
		return "", fmt.Errorf("failed to prepare read-only replacement: %w", err)
	}

	if err := os.Rename(tempName, dossierPath); err != nil {
		return "", fmt.Errorf("failed to atomically rename temp file: %w", err)
	}

	// Done dossiers live under archive/; reopening moves them back.
	if want := s.dirForStatus(slug, d.Frontmatter.Status); want != dossierDir {
		if err := os.MkdirAll(filepath.Dir(want), 0755); err != nil {
			return "", err
		}
		if err := os.Rename(dossierDir, want); err != nil {
			return "", fmt.Errorf("move dossier directory to %s: %w", want, err)
		}
	}

	newRevision := core.CalculateRevision(d.Frontmatter, d.DistilledState.Body, currentArtifacts)
	return newRevision, nil
}

// Rename commits a title and/or slug change. When the slug changes, the
// complete dossier directory is moved in the same store operation. If the move
// fails, the old dossier.md is restored before the error is returned.
func (s *FSStore) Rename(dossierID string, newSlug string, newName string, base core.Revision) (*core.Dossier, core.Revision, error) {
	if newSlug != "" {
		if err := core.ValidateCanonicalSlug(newSlug); err != nil {
			return nil, "", core.WrapError(core.ErrInvalidFrontmatter, "invalid slug", err)
		}
	}

	// A directory rename must not race Team Sync's working-tree checkout.
	syncLock, err := Lock(filepath.Clean(s.dossierHome) + ".sync.lock")
	if err != nil {
		return nil, "", fmt.Errorf("failed to acquire sync lock: %w", err)
	}
	defer syncLock.Unlock()
	namespaceLock, err := s.lockNamespace()
	if err != nil {
		return nil, "", fmt.Errorf("failed to acquire store namespace lock: %w", err)
	}
	defer namespaceLock.Unlock()
	dossierLock, err := s.lockDossier(dossierID)
	if err != nil {
		return nil, "", fmt.Errorf("failed to acquire dossier lock: %w", err)
	}
	defer dossierLock.Unlock()

	oldDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return nil, "", err
	}
	oldPath := filepath.Join(oldDir, "dossier.md")
	oldData, err := os.ReadFile(oldPath)
	if err != nil {
		return nil, "", fmt.Errorf("read dossier before slug rename: %w", err)
	}
	fm, body, err := ParseDossierFile(string(oldData))
	if err != nil {
		return nil, "", fmt.Errorf("parse dossier before slug rename: %w", err)
	}
	if fm.ID != dossierID {
		return nil, "", core.NewError(core.ErrNotFound, fmt.Sprintf("dossier %q not found", dossierID))
	}
	artifacts, err := s.listArtifactsInternal(dossierID, oldDir)
	if err != nil {
		return nil, "", err
	}
	currentRev := core.CalculateRevision(*fm, body, artifacts)
	if base != "" && currentRev != base {
		return nil, "", core.NewError(core.ErrConcurrentEdit, fmt.Sprintf("concurrency mismatch: base is %q but current is %q", base, currentRev))
	}
	if newSlug == "" {
		newSlug = fm.Slug
	}
	if newName == "" {
		newName = fm.Name
	}
	slugChanged := fm.Slug != newSlug
	nameChanged := fm.Name != newName
	if !slugChanged && !nameChanged {
		return &core.Dossier{Frontmatter: *fm, DistilledState: core.DistilledState{Body: body}}, currentRev, nil
	}

	if slugChanged {
		if owner, err := s.slugOwner(newSlug); err != nil {
			return nil, "", err
		} else if owner != "" && owner != dossierID {
			return nil, "", core.NewError(core.ErrInvalidFrontmatter, fmt.Sprintf("slug %q is already used by another dossier", newSlug))
		}
		if taken, err := s.slugPathTaken(newSlug); err != nil {
			return nil, "", fmt.Errorf("inspect rename destination: %w", err)
		} else if taken {
			return nil, "", core.NewError(core.ErrInvalidFrontmatter, fmt.Sprintf("slug %q is already occupied in the store", newSlug))
		}

	}

	fm.Slug = newSlug
	fm.Name = newName
	fm.UpdatedAt = time.Now().Truncate(time.Second)
	if err := fm.Validate(); err != nil {
		return nil, "", core.WrapError(core.ErrInvalidFrontmatter, "invalid frontmatter details", err)
	}

	historyDir := filepath.Join(oldDir, "history")
	if err := os.MkdirAll(historyDir, 0755); err != nil {
		return nil, "", err
	}
	historyPath := filepath.Join(historyDir, fmt.Sprintf("%s.md", currentRev))
	if _, err := os.Stat(historyPath); os.IsNotExist(err) {
		if err := os.WriteFile(historyPath, oldData, 0644); err != nil {
			return nil, "", fmt.Errorf("archive pre-rename revision: %w", err)
		}
	}

	serialized, err := FormatDossierFile(*fm, body)
	if err != nil {
		return nil, "", err
	}
	if err := replaceReadOnlyFile(oldPath, []byte(serialized)); err != nil {
		return nil, "", fmt.Errorf("write renamed dossier frontmatter: %w", err)
	}
	if slugChanged {
		if err := os.Rename(oldDir, filepath.Join(filepath.Dir(oldDir), newSlug)); err != nil {
			if restoreErr := replaceReadOnlyFile(oldPath, oldData); restoreErr != nil {
				return nil, "", fmt.Errorf("move dossier directory: %v (also failed to restore old frontmatter: %v)", err, restoreErr)
			}
			return nil, "", fmt.Errorf("move dossier directory: %w", err)
		}
	}

	updated := &core.Dossier{Frontmatter: *fm, DistilledState: core.DistilledState{Body: body}}
	newRev := core.CalculateRevision(*fm, body, artifacts)
	return updated, newRev, nil
}

// RenameSlug preserves the original store API for slug-only callers.
func (s *FSStore) RenameSlug(dossierID string, newSlug string, base core.Revision) (*core.Dossier, core.Revision, error) {
	return s.Rename(dossierID, newSlug, "", base)
}

func replaceReadOnlyFile(path string, content []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, "dossier.md.tmp.*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if _, err := temp.Write(content); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := prepareReadOnlyReplacement(tempName, path); err != nil {
		return err
	}
	return os.Rename(tempName, path)
}

func prepareReadOnlyReplacement(tempName, targetPath string) error {
	if runtime.GOOS == "windows" {
		// Windows refuses to replace an existing read-only file. Clear only the
		// target's read-only attribute; Unix keeps the 0444 invariant below.
		if err := os.Chmod(targetPath, 0644); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.Chmod(tempName, 0444)
}

// WriteArtifact stores a source artifact file atomically.
func (s *FSStore) WriteArtifact(dossierID string, a *core.Artifact) error {
	lock, err := s.lockDossier(dossierID)
	if err != nil {
		return fmt.Errorf("failed to acquire dossier lock: %w", err)
	}
	defer lock.Unlock()

	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return err
	}

	dossierPath := filepath.Join(dossierDir, "dossier.md")
	if data, err := os.ReadFile(dossierPath); err == nil {
		if currFM, currBody, parseErr := ParseDossierFile(string(data)); parseErr == nil {
			currentArtifacts, _ := s.listArtifactsInternal(currFM.ID, dossierDir)
			currentRevision := core.CalculateRevision(*currFM, currBody, currentArtifacts)
			historyDir := filepath.Join(dossierDir, "history")
			if err := os.MkdirAll(historyDir, 0755); err != nil {
				return err
			}
			historyPath := filepath.Join(historyDir, fmt.Sprintf("%s.md", currentRevision))
			if _, statErr := os.Stat(historyPath); os.IsNotExist(statErr) {
				if err := os.WriteFile(historyPath, data, 0644); err != nil {
					return fmt.Errorf("failed to save history archive before artifact write: %w", err)
				}
			}
		}
	}

	if a.ID == "" {
		a.ID, err = GenerateID("art_")
		if err != nil {
			return err
		}
	}
	a.DossierID = dossierID
	if a.CapturedAt.IsZero() {
		a.CapturedAt = time.Now()
	}
	if a.RefreshedAt.IsZero() {
		a.RefreshedAt = a.CapturedAt
	}
	a.SourceSizeBytes = int64(len(a.Content))
	a.Lines = core.ArtifactLineCount(a.Content)

	if err := a.Validate(); err != nil {
		return core.WrapError(core.ErrInvalidFrontmatter, "invalid artifact details", err)
	}

	artifactsDir := filepath.Join(dossierDir, "artifacts")
	if err := os.MkdirAll(artifactsDir, 0755); err != nil {
		return err
	}

	ext := "txt"
	if a.ContentFormat == core.ContentFormatMarkdown {
		ext = "md"
	} else if a.ContentFormat == core.ContentFormatJSON {
		ext = "json"
	}
	fileName := fmt.Sprintf("%s.%s", a.ID, ext)
	filePath := filepath.Join(artifactsDir, fileName)

	tempFile, err := os.CreateTemp(artifactsDir, fileName+".tmp.*")
	if err != nil {
		return fmt.Errorf("failed to create temp artifact: %w", err)
	}
	tempName := tempFile.Name()
	defer os.Remove(tempName)

	serialized, err := formatArtifactFile(a)
	if err != nil {
		tempFile.Close()
		return err
	}

	if _, err := tempFile.WriteString(serialized); err != nil {
		tempFile.Close()
		return err
	}
	if err := tempFile.Sync(); err != nil {
		tempFile.Close()
		return err
	}
	tempFile.Close()

	if err := prepareReadOnlyReplacement(tempName, filePath); err != nil {
		return fmt.Errorf("failed to prepare read-only replacement: %w", err)
	}

	if err := os.Rename(tempName, filePath); err != nil {
		return fmt.Errorf("failed to rename temp artifact file: %w", err)
	}

	return nil
}

// ReadArtifact retrieves an artifact from store.
func (s *FSStore) ReadArtifact(dossierID string, artifactID string) (*core.Artifact, error) {
	// Artifact IDs come from frontmatter; never let one address a file outside
	// artifacts/ (e.g. a machine-local session stash).
	if artifactID == "" || artifactID == "." || strings.ContainsAny(artifactID, `/\:`) || strings.Contains(artifactID, "..") {
		return nil, core.NewError(core.ErrNotFound, fmt.Sprintf("artifact %q not found", artifactID))
	}
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return nil, err
	}

	artifactsDir := filepath.Join(dossierDir, "artifacts")
	exts := []string{"md", "json", "txt"}
	for _, ext := range exts {
		path := filepath.Join(artifactsDir, fmt.Sprintf("%s.%s", artifactID, ext))
		if _, err := os.Stat(path); err == nil {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			return parseArtifactFile(string(data))
		}
	}

	return nil, core.NewError(core.ErrNotFound, fmt.Sprintf("artifact %q not found", artifactID))
}

// ListArtifacts lists all artifacts associated with a Dossier.
func (s *FSStore) ListArtifacts(dossierID string) ([]core.Artifact, error) {
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return nil, err
	}
	return s.listArtifactsInternal(dossierID, dossierDir)
}

func (s *FSStore) listArtifactsInternal(dossierID string, dossierDir string) ([]core.Artifact, error) {
	artifactsDir := filepath.Join(dossierDir, "artifacts")
	entries, err := os.ReadDir(artifactsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var list []core.Artifact
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		artifactPath := filepath.Join(artifactsDir, entry.Name())
		art, hasLineMetadata, err := parseArtifactFrontmatterOnly(artifactPath)
		if err != nil {
			continue
		}
		if !hasLineMetadata {
			// Artifacts written before the lines field was introduced still need
			// correct citation bounds. Count their body with a fixed-size buffer;
			// do not rewrite the immutable artifact or materialize a potentially
			// huge body. Modern artifacts never take this fallback path.
			art.Lines, err = countArtifactBodyLines(artifactPath)
			if err != nil {
				return nil, fmt.Errorf("count legacy artifact %s lines: %w", art.ID, err)
			}
		}
		list = append(list, *art)
	}
	return list, nil
}

// SanitizeAuthorString converts an author name to a path-safe string.
func SanitizeAuthorString(author string) string {
	return core.SanitizeAuthorString(author)
}

// AppendAudit logs a JSONL event.
func (s *FSStore) AppendAudit(dossierID string, e core.AuditEvent) error {
	lock, err := s.lockDossier(dossierID)
	if err != nil {
		return fmt.Errorf("failed to acquire dossier lock: %w", err)
	}
	defer lock.Unlock()

	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return err
	}

	author := e.Author
	if author == "" {
		author = "unknown"
	}
	safeAuthor := SanitizeAuthorString(author)

	auditDir := filepath.Join(dossierDir, "audit")
	if err := os.MkdirAll(auditDir, 0755); err != nil {
		return err
	}

	return AppendAuditLine(filepath.Join(auditDir, safeAuthor+".log"), e)
}

// ReadAuditLog reads the audit events log.
func (s *FSStore) ReadAuditLog(dossierID string) ([]core.AuditEvent, error) {
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return nil, err
	}

	var allEntries []core.AuditEvent

	legacyEntries, err := ReadAuditEntries(filepath.Join(dossierDir, "audit.log"))
	if err == nil && len(legacyEntries) > 0 {
		allEntries = append(allEntries, legacyEntries...)
	}

	auditDir := filepath.Join(dossierDir, "audit")
	files, err := os.ReadDir(auditDir)
	if err == nil {
		for _, f := range files {
			if !f.IsDir() && strings.HasSuffix(f.Name(), ".log") {
				shardEntries, err := ReadAuditEntries(filepath.Join(auditDir, f.Name()))
				if err == nil {
					allEntries = append(allEntries, shardEntries...)
				}
			}
		}
	}

	sort.Slice(allEntries, func(i, j int) bool {
		return allEntries[i].TS.Before(allEntries[j].TS)
	})

	return allEntries, nil
}

// ValidateArtifactFiles reports files sitting in a dossier's artifacts/ that are
// not artifacts. artifacts/ is a frontmatter-only namespace: listArtifactsInternal
// skips anything parseArtifactFrontmatterOnly rejects, so a hand-written file
// there is absent from the evidence index, carries no art_ id to cite, and never
// enters the revision hash — while still being findable by search, which makes it
// read as captured evidence when it is not. Doctor surfaces these rather than
// letting the store report "healthy" over them.
func (s *FSStore) ValidateArtifactFiles(dossierID string) []string {
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return []string{fmt.Sprintf("could not find dossier %s", dossierID)}
	}
	artifactsDir := filepath.Join(dossierDir, "artifacts")
	entries, err := os.ReadDir(artifactsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []string{fmt.Sprintf("could not read artifacts dir for %s", dossierID)}
	}

	var issues []string
	for _, entry := range entries {
		// Directories and dotfiles are ignored by the artifact listing too, so
		// they are not evidence pretending to be evidence.
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if _, _, err := parseArtifactFrontmatterOnly(filepath.Join(artifactsDir, entry.Name())); err != nil {
			issues = append(issues, fmt.Sprintf(
				"Dossier %s: %s sits in artifacts/ but is not an artifact (no valid frontmatter) — it is uncitable and absent from the evidence index. Register it with `dossier link --from-file`, or move it to files/.",
				dossierID, entry.Name()))
		}
	}
	return issues
}

// ValidateAuditShards checks shard filenames and readability.
func (s *FSStore) ValidateAuditShards(dossierID string) []string {
	var issues []string
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return []string{fmt.Sprintf("could not find dossier %s", dossierID)}
	}
	auditDir := filepath.Join(dossierDir, "audit")
	files, err := os.ReadDir(auditDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []string{fmt.Sprintf("could not read audit dir for %s", dossierID)}
	}

	for _, f := range files {
		if !f.IsDir() && strings.HasSuffix(f.Name(), ".log") {
			name := strings.TrimSuffix(f.Name(), ".log")
			if SanitizeAuthorString(name) != name {
				issues = append(issues, fmt.Sprintf("Audit shard %s in dossier %s has malformed name", f.Name(), dossierID))
			}
			_, err := ReadAuditEntries(filepath.Join(auditDir, f.Name()))
			if err != nil {
				issues = append(issues, fmt.Sprintf("Audit shard %s in dossier %s is unparseable: %v", f.Name(), dossierID, err))
			}
		}
	}
	return issues
}

// EnsureAuditDir creates the audit directory for a dossier.
func (s *FSStore) EnsureAuditDir(dossierID string) error {
	lock, err := s.lockDossier(dossierID)
	if err != nil {
		return fmt.Errorf("failed to acquire dossier lock: %w", err)
	}
	defer lock.Unlock()

	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return err
	}
	auditDir := filepath.Join(dossierDir, "audit")
	return os.MkdirAll(auditDir, 0755)
}

// WriteSessionStash writes a session transcript snapshot to the per-dossier stash.
func (s *FSStore) WriteSessionStash(dossierID string, author string, sessionID string, content string) error {
	lock, err := s.lockDossier(dossierID)
	if err != nil {
		return fmt.Errorf("failed to acquire dossier lock: %w", err)
	}
	defer lock.Unlock()

	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return err
	}
	safeAuthor := SanitizeAuthorString(author)
	stashDir := filepath.Join(dossierDir, "sessions", safeAuthor)
	if err := os.MkdirAll(stashDir, 0755); err != nil {
		return err
	}
	filePath := filepath.Join(stashDir, fmt.Sprintf("%s.md", sessionID))

	// overwrite-or-append per session id is fine. We will overwrite.
	return os.WriteFile(filePath, []byte(content), 0644)
}

// SaveSessionBinding saves session bindings.
func (s *FSStore) SaveSessionBinding(binding *core.SessionBinding) error {
	sessionsDir := filepath.Join(s.dossierHome, "sessions")
	if err := os.MkdirAll(sessionsDir, 0755); err != nil {
		return err
	}
	filePath := filepath.Join(sessionsDir, fmt.Sprintf("%s.json", binding.SessionBindingID))
	data, err := json.MarshalIndent(binding, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filePath, data, 0644)
}

// GetSessionBinding retrieves session bindings.
func (s *FSStore) GetSessionBinding(sessionID string) (*core.SessionBinding, error) {
	filePath := filepath.Join(s.dossierHome, "sessions", fmt.Sprintf("%s.json", sessionID))
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, core.NewError(core.ErrNotFound, fmt.Sprintf("session %q not found", sessionID))
		}
		return nil, err
	}

	var binding core.SessionBinding
	if err := json.Unmarshal(data, &binding); err != nil {
		return nil, err
	}
	return &binding, nil
}

// ClearSessionBinding deletes session bindings.
func (s *FSStore) ClearSessionBinding(sessionID string) error {
	filePath := filepath.Join(s.dossierHome, "sessions", fmt.Sprintf("%s.json", sessionID))
	if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// WriteConflict logs conflict states.
func (s *FSStore) WriteConflict(conflict *core.Conflict) error {
	var lock *FileLock
	var err error
	if conflict.DossierID == core.RosterConflictDossierID || conflict.DossierID == core.SyncFileConflictID {
		lock, err = s.lockNamespace()
	} else {
		lock, err = s.lockDossier(conflict.DossierID)
	}
	if err != nil {
		return fmt.Errorf("failed to acquire conflict lock: %w", err)
	}
	defer lock.Unlock()

	if _, err := s.conflictsDir(conflict.DossierID); err != nil {
		return err
	}

	if conflict.ID == "" {
		conflict.ID, err = GenerateID("conf_")
		if err != nil {
			return err
		}
	}

	conflictsDir, err := s.conflictsDir(conflict.DossierID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(conflictsDir, 0755); err != nil {
		return err
	}

	filePath := filepath.Join(conflictsDir, fmt.Sprintf("%s.md", conflict.ID))
	serialized, err := formatConflictFile(conflict)
	if err != nil {
		return err
	}

	return os.WriteFile(filePath, []byte(serialized), 0644)
}

// ReadConflict retrieves conflict states.
func (s *FSStore) ReadConflict(conflictID string) (*core.Conflict, error) {
	rootPath := filepath.Join(s.dossierHome, "conflicts", fmt.Sprintf("%s.md", conflictID))
	if data, err := os.ReadFile(rootPath); err == nil {
		return parseConflictFile(string(data))
	}
	entries, err := s.dossierDirs()
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		conflictPath := filepath.Join(entry.path, "conflicts", fmt.Sprintf("%s.md", conflictID))
		if _, err := os.Stat(conflictPath); err == nil {
			data, err := os.ReadFile(conflictPath)
			if err != nil {
				return nil, err
			}
			return parseConflictFile(string(data))
		}
	}

	return nil, core.NewError(core.ErrNotFound, fmt.Sprintf("conflict %q not found", conflictID))
}

// ListConflicts lists active unresolved conflicts.
func (s *FSStore) ListConflicts() ([]core.Conflict, error) {
	entries, err := s.dossierDirs()
	if err != nil {
		return nil, err
	}

	var list []core.Conflict
	rootConflicts := filepath.Join(s.dossierHome, "conflicts")
	if confEntries, readErr := os.ReadDir(rootConflicts); readErr == nil {
		for _, confEntry := range confEntries {
			if confEntry.IsDir() || strings.HasPrefix(confEntry.Name(), ".") {
				continue
			}
			data, readErr := os.ReadFile(filepath.Join(rootConflicts, confEntry.Name()))
			if readErr != nil {
				continue
			}
			if conflict, parseErr := parseConflictFile(string(data)); parseErr == nil {
				list = append(list, *conflict)
			}
		}
	}
	for _, entry := range entries {
		conflictsDir := filepath.Join(entry.path, "conflicts")
		confEntries, err := os.ReadDir(conflictsDir)
		if err != nil {
			continue
		}

		for _, confEntry := range confEntries {
			if confEntry.IsDir() || strings.HasPrefix(confEntry.Name(), ".") {
				continue
			}

			filePath := filepath.Join(conflictsDir, confEntry.Name())
			data, err := os.ReadFile(filePath)
			if err != nil {
				continue
			}

			c, err := parseConflictFile(string(data))
			if err != nil {
				continue
			}
			list = append(list, *c)
		}
	}

	return list, nil
}

// ResolveConflict moves an active conflict into the resolved archive and then
// rewrites its frontmatter with the resolution metadata. The rename happens
// first so the original active conflict is never deleted or overwritten.
func (s *FSStore) ResolveConflict(conflictID string, updated *core.Conflict) error {
	if conflictID == "" || filepath.Base(conflictID) != conflictID {
		return core.NewError(core.ErrNotFound, fmt.Sprintf("conflict %q not found", conflictID))
	}
	var lock *FileLock
	var err error
	if updated.DossierID == core.RosterConflictDossierID || updated.DossierID == core.SyncFileConflictID {
		lock, err = s.lockNamespace()
	} else {
		lock, err = s.lockDossier(updated.DossierID)
	}
	if err != nil {
		return fmt.Errorf("failed to acquire conflict lock: %w", err)
	}
	defer lock.Unlock()

	conflictsDir, err := s.conflictsDir(updated.DossierID)
	if err != nil {
		return err
	}
	activePath := filepath.Join(conflictsDir, conflictID+".md")
	if _, err := os.Stat(activePath); err != nil {
		if os.IsNotExist(err) {
			return core.NewError(core.ErrNotFound, fmt.Sprintf("conflict %q not found", conflictID))
		}
		return err
	}

	resolvedDir := filepath.Join(conflictsDir, "resolved")
	if err := os.MkdirAll(resolvedDir, 0755); err != nil {
		return err
	}
	resolvedPath := filepath.Join(resolvedDir, conflictID+".md")
	if err := os.Rename(activePath, resolvedPath); err != nil {
		return fmt.Errorf("archive conflict %q: %w", conflictID, err)
	}
	serialized, err := formatConflictFile(updated)
	if err != nil {
		return fmt.Errorf("format resolved conflict %q: %w", conflictID, err)
	}
	if err := os.WriteFile(resolvedPath, []byte(serialized), 0644); err != nil {
		return fmt.Errorf("write resolved conflict %q: %w", conflictID, err)
	}
	return nil
}

// conflictsDir returns the active conflict directory for a dossier or the
// store-root directory used by team.yaml roster conflicts.
func (s *FSStore) conflictsDir(dossierID string) (string, error) {
	if dossierID == core.RosterConflictDossierID || dossierID == core.SyncFileConflictID {
		return filepath.Join(s.dossierHome, "conflicts"), nil
	}
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dossierDir, "conflicts"), nil
}

func (s *FSStore) ReadSyncConflictFile(path string) ([]byte, error) {
	full, err := s.syncConflictPath(path)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(full)
}

func (s *FSStore) WriteSyncConflictFile(path string, content []byte) error {
	full, err := s.syncConflictPath(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		return err
	}
	return replaceReadOnlyFile(full, content)
}

func (s *FSStore) RemoveSyncConflictFile(path string) error {
	full, err := s.syncConflictPath(path)
	if err != nil {
		return err
	}
	if err := os.Chmod(full, 0644); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *FSStore) syncConflictPath(path string) (string, error) {
	if path == "" || path == "." || filepath.IsAbs(path) || strings.Contains(path, "\\") || filepath.Clean(filepath.FromSlash(path)) != filepath.FromSlash(path) {
		return "", fmt.Errorf("invalid sync conflict path %q", path)
	}
	full := filepath.Join(s.dossierHome, filepath.FromSlash(path))
	if rel, err := filepath.Rel(s.dossierHome, full); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("sync conflict path escapes store: %q", path)
	}
	current := s.dossierHome
	for _, part := range strings.Split(filepath.FromSlash(path), string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("sync conflict path traverses symlink: %q", path)
		}
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	return full, nil
}

// Private helper methods

func slugMatches(fm *core.Frontmatter, value string) bool {
	return fm.ID == value || fm.Slug == value
}

// slugOwner returns the immutable ID that owns a canonical slug.
func (s *FSStore) slugOwner(slug string) (string, error) {
	entries, err := s.dossierDirs()
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(entry.path, "dossier.md"))
		if err != nil {
			continue
		}
		fm, _, err := ParseDossierFile(string(data))
		if err != nil {
			continue
		}
		if fm.Slug == slug {
			return fm.ID, nil
		}
	}
	return "", nil
}

func (s *FSStore) findDossierDir(slugOrID string) (string, error) {
	// Only a single path component may take the direct-path fast path. IDs still
	// resolve through the scan below, while traversal strings can never cause a
	// read outside dossierHome.
	if slugOrID == filepath.Base(slugOrID) && slugOrID != "." && slugOrID != ".." {
		for _, directPath := range []string{
			filepath.Join(s.dossierHome, slugOrID),
			filepath.Join(s.dossierHome, archiveDirName, slugOrID),
		} {
			if slugOrID == "context" || slugOrID == "sessions" || slugOrID == archiveDirName {
				break
			}
			if data, err := os.ReadFile(filepath.Join(directPath, "dossier.md")); err == nil {
				if fm, _, err := ParseDossierFile(string(data)); err == nil && slugMatches(fm, slugOrID) {
					return directPath, nil
				}
			}
		}
	}

	entries, err := s.dossierDirs()
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(entry.path, "dossier.md"))
		if err != nil {
			continue
		}
		if !bytes.Contains(data, []byte(slugOrID)) {
			continue
		}
		fm, _, err := ParseDossierFile(string(data))
		if err != nil {
			continue
		}
		if slugMatches(fm, slugOrID) {
			return entry.path, nil
		}
	}

	return "", core.NewError(core.ErrNotFound, fmt.Sprintf("dossier %q not found", slugOrID))
}

// Public Parsing helpers exported for store integration tests

// dossierFrontmatterFile is the strict read schema. The compatibility-only
// fields mirror the last pre-simplification release and are intentionally not
// part of core.Frontmatter, so FormatDossierFile can only emit canonical YAML.
type dossierFrontmatterFile struct {
	ID            string          `yaml:"id"`
	Name          string          `yaml:"name"`
	Description   string          `yaml:"description,omitempty"`
	Slug          string          `yaml:"slug"`
	CreatedAt     time.Time       `yaml:"created_at"`
	UpdatedAt     time.Time       `yaml:"updated_at"`
	Status        core.Status     `yaml:"status"`
	Lead          string          `yaml:"lead,omitempty"`
	Interfaces    []string        `yaml:"interfaces,omitempty"`
	NextAction    string          `yaml:"next_action"`
	Priority      *core.Priority  `yaml:"priority"`
	DueDate       string          `yaml:"due_date,omitempty"`
	Attention     *core.Attention `yaml:"attention,omitempty"`
	Repos         []string        `yaml:"repos,omitempty"`
	LastTouchedAt time.Time       `yaml:"last_touched_at,omitempty"`
	OpenQuestions []string        `yaml:"open_questions,omitempty"`
	Importance    string          `yaml:"importance,omitempty"`
	Urgency       string          `yaml:"urgency,omitempty"`
	TokenTarget   int             `yaml:"token_target,omitempty"`
}

func ParseDossierFile(content string) (*core.Frontmatter, string, error) {
	startIdx := strings.Index(content, "---")
	if startIdx == -1 {
		return nil, "", fmt.Errorf("missing starting frontmatter delimiter")
	}

	endIdx := strings.Index(content[startIdx+3:], "---")
	if endIdx == -1 {
		return nil, "", fmt.Errorf("missing ending frontmatter delimiter")
	}
	endIdx += startIdx + 3

	yamlContent := content[startIdx+3 : endIdx]
	body := content[endIdx+3:]

	var wire dossierFrontmatterFile
	decoder := yaml.NewDecoder(strings.NewReader(yamlContent))
	decoder.KnownFields(true)
	if err := decoder.Decode(&wire); err != nil {
		return nil, "", err
	}

	priority := core.Priority("")
	if wire.Priority != nil {
		priority = *wire.Priority
	} else {
		priority = core.PriorityFromLegacyMatrix(wire.Importance, wire.Urgency)
	}
	fm := core.Frontmatter{
		ID:          wire.ID,
		Name:        wire.Name,
		Description: wire.Description,
		Slug:        wire.Slug,
		CreatedAt:   wire.CreatedAt,
		UpdatedAt:   wire.UpdatedAt,
		Status:      core.NormalizeStatus(wire.Status),
		Lead:        wire.Lead,
		Interfaces:  wire.Interfaces,
		NextAction:  wire.NextAction,
		Priority:    priority,
		DueDate:     wire.DueDate,
		Attention:   wire.Attention,
		Repos:       wire.Repos,
	}
	body = strings.TrimPrefix(body, "\n")
	body = core.MergeLegacyOpenQuestions(body, wire.OpenQuestions)
	return &fm, body, nil
}

func FormatDossierFile(fm core.Frontmatter, body string) (string, error) {
	yamlBytes, err := yaml.Marshal(fm)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("---\n%s---\n%s", string(yamlBytes), body), nil
}

func parseArtifactFile(content string) (*core.Artifact, error) {
	startIdx := strings.Index(content, "---")
	if startIdx == -1 {
		return nil, fmt.Errorf("missing starting artifact frontmatter delimiter")
	}

	endIdx := strings.Index(content[startIdx+3:], "---")
	if endIdx == -1 {
		return nil, fmt.Errorf("missing ending artifact frontmatter delimiter")
	}
	endIdx += startIdx + 3

	yamlContent := content[startIdx+3 : endIdx]
	body := content[endIdx+3:]

	var art core.Artifact
	if err := yaml.Unmarshal([]byte(yamlContent), &art); err != nil {
		return nil, err
	}
	art.Content = strings.TrimPrefix(body, "\n")
	return &art, nil
}

func parseArtifactFrontmatterOnly(filePath string) (*core.Artifact, bool, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	var fmLines []string
	dashCount := 0
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "---") {
			dashCount++
			if dashCount == 2 {
				break
			}
			continue
		}
		if dashCount == 1 {
			fmLines = append(fmLines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	if dashCount < 2 {
		return nil, false, fmt.Errorf("missing artifact frontmatter delimiters")
	}

	yamlContent := []byte(strings.Join(fmLines, "\n"))
	var art core.Artifact
	if err := yaml.Unmarshal(yamlContent, &art); err != nil {
		return nil, false, err
	}
	// A pointer distinguishes an omitted legacy field from a modern, valid
	// lines: 0 value for an empty artifact.
	var presence struct {
		Lines *int `yaml:"lines"`
	}
	if err := yaml.Unmarshal(yamlContent, &presence); err != nil {
		return nil, false, err
	}
	return &art, presence.Lines != nil, nil
}

// countArtifactBodyLines stream-counts a legacy artifact body using the same
// semantics as core.ArtifactLineCount: empty content is zero lines, one final
// newline terminates (rather than creates) a line, and preceding blank lines
// remain addressable. It never changes the artifact and retains only a fixed
// buffer regardless of body size.
func countArtifactBodyLines(filePath string) (int, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	r := bufio.NewReader(f)
	delimiters := 0
	for delimiters < 2 {
		line, readErr := r.ReadString('\n')
		if strings.HasPrefix(strings.TrimSuffix(line, "\n"), "---") {
			delimiters++
		}
		if readErr != nil {
			if readErr == io.EOF && delimiters == 2 {
				break
			}
			if readErr == io.EOF {
				return 0, fmt.Errorf("missing artifact frontmatter delimiters")
			}
			return 0, readErr
		}
	}

	buf := make([]byte, 64*1024)
	var bytesRead, newlines int64
	var last byte
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			bytesRead += int64(n)
			last = buf[n-1]
			newlines += int64(bytes.Count(buf[:n], []byte{'\n'}))
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return 0, readErr
		}
	}
	if bytesRead == 0 {
		return 0, nil
	}
	if last == '\n' {
		return int(newlines), nil
	}
	return int(newlines + 1), nil
}

func formatArtifactFile(a *core.Artifact) (string, error) {
	yamlBytes, err := yaml.Marshal(a)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("---\n%s---\n%s", string(yamlBytes), a.Content), nil
}

func formatConflictFile(c *core.Conflict) (string, error) {
	yamlBytes, err := yaml.Marshal(c)
	if err != nil {
		return "", err
	}

	var sb strings.Builder
	sb.WriteString("---\n")
	sb.Write(yamlBytes)
	sb.WriteString("---\n")
	sb.WriteString("## Rejected proposal\n")
	sb.WriteString(c.RejectedBody)
	sb.WriteString("\n\n## Diff against current\n")
	sb.WriteString(c.DiffAgainstCurrent)
	return sb.String(), nil
}

func parseConflictFile(content string) (*core.Conflict, error) {
	startIdx := strings.Index(content, "---")
	if startIdx == -1 {
		return nil, fmt.Errorf("missing starting conflict delimiter")
	}

	endIdx := strings.Index(content[startIdx+3:], "---")
	if endIdx == -1 {
		return nil, fmt.Errorf("missing ending conflict delimiter")
	}
	endIdx += startIdx + 3

	yamlContent := content[startIdx+3 : endIdx]
	body := content[endIdx+3:]

	var c core.Conflict
	if err := yaml.Unmarshal([]byte(yamlContent), &c); err != nil {
		return nil, err
	}

	body = strings.TrimPrefix(body, "\n")
	const proposalHeading = "## Rejected proposal\n"
	body = strings.TrimPrefix(body, proposalHeading)
	const diffHeading = "\n\n## Diff against current"
	if diffIdx := strings.Index(body, diffHeading); diffIdx >= 0 {
		c.RejectedBody = body[:diffIdx]
		c.DiffAgainstCurrent = strings.TrimPrefix(body[diffIdx+len(diffHeading):], "\n")
	} else {
		c.RejectedBody = body
	}

	return &c, nil
}

// contextAssetNames are the embedded assets projected into <home>/context/. They
// are the agent's operating contract, so the embedded copy is authoritative and
// the on-disk file is a refreshed projection of it — not the other way round.
// The projection exists to be read: the session-start nudge and the suppressed
// dossier_session response both point an agent at these paths, and a user
// checking what rules the agent follows should be able to open a file rather
// than unpack a binary.
var contextAssetNames = []string{"guide.md", "instructions.md"}

// EnsureContextAssets makes <home>/context/ match the embedded assets, returning
// the names it had to rewrite. It is idempotent, so it is safe on every command:
// two small byte comparisons when nothing has changed.
//
// This is what makes an upgrade propagate. Init is reachable only from `dossier
// init`, so before this existed a new binary ran against the previous release's
// Guide — and since the reader preferred disk, the stale copy won.
func (s *FSStore) EnsureContextAssets() ([]string, error) {
	ctxDir := filepath.Join(s.dossierHome, "context")

	// Refresh what exists; never bring a store into being. Wiring calls this on
	// every command, including inside a directory that is about to receive a
	// `team join` clone — and that clone refuses any target holding more than
	// config.yaml. Creating the directory here would make joining a team
	// impossible. Init does the creating, then calls this to populate.
	if info, err := os.Stat(ctxDir); err != nil || !info.IsDir() {
		return nil, nil
	}

	var refreshed []string
	for _, name := range contextAssetNames {
		embedded, err := assets.FS.ReadFile(name)
		if err != nil {
			return refreshed, fmt.Errorf("failed to read embedded %s: %w", name, err)
		}
		path := filepath.Join(ctxDir, name)
		if onDisk, err := os.ReadFile(path); err == nil && bytes.Equal(onDisk, embedded) {
			continue
		}
		if err := os.WriteFile(path, embedded, 0644); err != nil {
			return refreshed, fmt.Errorf("failed to write %s: %w", name, err)
		}
		refreshed = append(refreshed, name)
	}
	return refreshed, nil
}

// ReadContextAsset returns a context asset, preferring the on-disk projection so
// a deliberate local edit is still honoured, and falling back to the embedded
// original when that file is missing or unreadable.
//
// The fallback is the point: these assets carry the rules the agent distills by,
// and returning "" for a deleted file degrades to an agent working with no rules
// and nothing said about it. The embedded copy cannot go absent, so that outcome
// is now unreachable.
func (s *FSStore) ReadContextAsset(name string) (string, error) {
	if content, err := os.ReadFile(filepath.Join(s.dossierHome, "context", name)); err == nil {
		return string(content), nil
	}
	embedded, err := assets.FS.ReadFile(name)
	if err != nil {
		return "", fmt.Errorf("context asset %q is unavailable on disk and not embedded: %w", name, err)
	}
	return string(embedded), nil
}

// StaleContextAssets names the assets whose on-disk copy is missing or differs
// from the embedded original. Reporting only; EnsureContextAssets does the fixing.
func (s *FSStore) StaleContextAssets() []string {
	var stale []string
	for _, name := range contextAssetNames {
		embedded, err := assets.FS.ReadFile(name)
		if err != nil {
			continue
		}
		onDisk, err := os.ReadFile(filepath.Join(s.dossierHome, "context", name))
		if err != nil || !bytes.Equal(onDisk, embedded) {
			stale = append(stale, name)
		}
	}
	return stale
}

// WriteLibraryContext renders the context library and writes it to context/library.md.
func (s *FSStore) WriteLibraryContext(data core.LibraryData) error {
	tmplContent, err := assets.FS.ReadFile("library.tmpl.md")
	if err != nil {
		return fmt.Errorf("failed to read embedded library template: %w", err)
	}

	tmpl, err := template.New("library").Parse(string(tmplContent))
	if err != nil {
		return fmt.Errorf("failed to parse library template: %w", err)
	}

	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		return fmt.Errorf("failed to execute library template: %w", err)
	}

	ctxDir := filepath.Join(s.dossierHome, "context")
	if err := os.MkdirAll(ctxDir, 0755); err != nil {
		return fmt.Errorf("failed to create context directory: %w", err)
	}

	libraryPath := filepath.Join(ctxDir, "library.md")
	if err := os.WriteFile(libraryPath, rendered.Bytes(), 0644); err != nil {
		return fmt.Errorf("failed to write library.md: %w", err)
	}

	return nil
}

// ReadWorkingFile returns the bytes of one file under a Dossier's files/
// directory. relPath is the WorkingFile.Path form ("files/notes.md"). Anything
// that is not a regular file inside files/ is refused: absolute paths, ".."
// escapes, and symlinks that resolve outside files/.
func (s *FSStore) ReadWorkingFile(dossierID, relPath string) ([]byte, error) {
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return nil, err
	}
	slashed := filepath.ToSlash(relPath)
	clean := path.Clean(slashed)
	if filepath.IsAbs(relPath) || strings.HasPrefix(slashed, "/") || !strings.HasPrefix(clean, "files/") {
		return nil, core.NewError(core.ErrInvalidFrontmatter, fmt.Sprintf("working file path %q must be a normalized path under files/", relPath))
	}
	root, err := filepath.EvalSymlinks(filepath.Join(dossierDir, "files"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, core.NewError(core.ErrNotFound, fmt.Sprintf("working file %q not found", relPath))
		}
		return nil, err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(dossierDir, filepath.FromSlash(clean)))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, core.NewError(core.ErrNotFound, fmt.Sprintf("working file %q not found", relPath))
		}
		return nil, err
	}
	if rel, err := filepath.Rel(root, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, core.NewError(core.ErrInvalidFrontmatter, fmt.Sprintf("working file path %q resolves outside files/", relPath))
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, core.NewError(core.ErrInvalidFrontmatter, fmt.Sprintf("working file %q is not a regular file", relPath))
	}
	return os.ReadFile(target)
}

// ListWorkingFiles enumerates a Dossier's files/ directory recursively. Paths are
// relative to the Dossier directory with forward slashes, matching the form the
// Distilled State's ## Files index uses. Dotfiles and dot-directories are skipped,
// and a missing files/ directory is an empty listing, not an error.
func (s *FSStore) ListWorkingFiles(dossierID string) ([]core.WorkingFile, error) {
	dossierDir, err := s.findDossierDir(dossierID)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(dossierDir, "files")
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, nil
	}
	var out []core.WorkingFile
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path != root && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dossierDir, path)
		if err != nil {
			return err
		}
		out = append(out, core.WorkingFile{Path: filepath.ToSlash(rel), Size: info.Size(), Modified: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list files for dossier %s: %w", dossierID, err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
