package sync

import (
	"dossier/internal/core"
	storepkg "dossier/internal/store"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSync_TwoClonesConverge (DoD i + ii): two clones of one bare repo converge
// after alternating writes+syncs, exercising a clean fast-forward pull in both
// directions.
func TestSync_TwoClonesConverge(t *testing.T) {
	bare, storeA, storeB := setupPair(t)
	syncA := newSyncer(storeA, bare, "alice")
	syncB := newSyncer(storeB, bare, "bob")

	// A writes pricing/dossier.md and syncs.
	writeFile(t, storeA, "pricing/dossier.md", "A-v1")
	repA := mustSync(t, syncA)
	if !repA.Pushed {
		t.Fatalf("A's first sync should push")
	}

	// B writes onboarding/dossier.md and syncs; B pulls A's pricing.
	writeFile(t, storeB, "onboarding/dossier.md", "B-v1")
	repB := mustSync(t, syncB)
	if !repB.Pulled {
		t.Fatalf("B should pull A's changes")
	}
	// B now has both: its own onboarding + A's pricing (merged).
	assertFile(t, storeB, "onboarding/dossier.md", "B-v1")
	assertFile(t, storeB, "pricing/dossier.md", "A-v1")

	// A syncs again: clean fast-forward pull of B's onboarding.
	repA2 := mustSync(t, syncA)
	if !repA2.Pulled {
		t.Fatalf("A should pull B's changes (fast-forward)")
	}
	assertFile(t, storeA, "onboarding/dossier.md", "B-v1")
	assertFile(t, storeA, "pricing/dossier.md", "A-v1")
	assertNoConflictMarkers(t, storeA)
	assertNoConflictMarkers(t, storeB)
}

func TestSync_MergesDisjointDossierSections(t *testing.T) {
	bare, storeA, storeB := setupPair(t)
	fsA, fsB := storepkg.NewFSStore(storeA), storepkg.NewFSStore(storeB)
	if err := fsA.Init(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	d := &core.Dossier{Frontmatter: core.Frontmatter{
		ID: "dos_sync_sections", Name: "Section merge", Slug: "section-merge",
		CreatedAt: now, UpdatedAt: now, Status: core.StatusSpark, Priority: core.PriorityMedium,
	}, DistilledState: core.DistilledState{Body: "# Topic\n\n## Situation\nbase situation\n\n## Findings\nbase findings\n"}}
	if _, err := fsA.Write(d, ""); err != nil {
		t.Fatal(err)
	}
	mustSync(t, newSyncer(storeA, bare, "alice"))
	mustSync(t, newSyncer(storeB, bare, "bob"))
	if err := fsB.Init(); err != nil {
		t.Fatal(err)
	}

	a, revA, err := fsA.Read(d.Frontmatter.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, revB, err := fsB.Read(d.Frontmatter.ID)
	if err != nil {
		t.Fatal(err)
	}
	a.DistilledState.Body = "# Topic\n\n## Situation\nremote situation\n\n## Findings\nbase findings\n"
	b.DistilledState.Body = "# Topic\n\n## Situation\nbase situation\n\n## Findings\nlocal findings\n"
	if _, err := fsA.Write(a, revA); err != nil {
		t.Fatal(err)
	}
	if _, err := fsB.Write(b, revB); err != nil {
		t.Fatal(err)
	}
	mustSync(t, newSyncer(storeA, bare, "alice"))
	report := mustSync(t, newSyncer(storeB, bare, "bob"))
	if len(report.Conflicts) != 0 {
		t.Fatalf("disjoint section sync conflicts = %d", len(report.Conflicts))
	}
	merged, _, err := fsB.Read(d.Frontmatter.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(merged.DistilledState.Body, "remote situation") || !strings.Contains(merged.DistilledState.Body, "local findings") {
		t.Fatalf("sync lost a section edit: %s", merged.DistilledState.Body)
	}
}

func TestSync_ConcurrentSharedFileEditIsReported(t *testing.T) {
	bare, storeA, storeB := setupPair(t)
	path := "pricing/artifacts/art_shared.md"
	writeFile(t, storeA, path, "base")
	mustSync(t, newSyncer(storeA, bare, "alice"))
	mustSync(t, newSyncer(storeB, bare, "bob"))
	writeFile(t, storeA, path, "remote edit")
	writeFile(t, storeB, path, "local edit")
	mustSync(t, newSyncer(storeA, bare, "alice"))
	report := mustSync(t, newSyncer(storeB, bare, "bob"))
	if len(report.Conflicts) != 1 {
		t.Fatalf("conflicts = %d, want 1", len(report.Conflicts))
	}
	c := report.Conflicts[0]
	if c.Path != path || string(c.LocalContent) != "local edit" || string(c.RemoteContent) != "remote edit" || c.LocalDeleted || c.RemoteDeleted {
		t.Fatalf("unexpected conflict record: %+v", c)
	}
	assertFile(t, storeB, path, "remote edit")
}

func TestSync_ConcurrentSharedFileDeleteIsReported(t *testing.T) {
	bare, storeA, storeB := setupPair(t)
	path := "pricing/files/shared.txt"
	writeFile(t, storeA, path, "base")
	mustSync(t, newSyncer(storeA, bare, "alice"))
	mustSync(t, newSyncer(storeB, bare, "bob"))
	writeFile(t, storeB, path, "local edit")
	if err := os.Chmod(filepath.Join(storeA, path), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(storeA, path)); err != nil {
		t.Fatal(err)
	}
	mustSync(t, newSyncer(storeA, bare, "alice"))
	report := mustSync(t, newSyncer(storeB, bare, "bob"))
	if len(report.Conflicts) != 1 {
		t.Fatalf("conflicts = %d, want 1", len(report.Conflicts))
	}
	c := report.Conflicts[0]
	if c.Path != path || string(c.LocalContent) != "local edit" || !c.RemoteDeleted || c.LocalDeleted {
		t.Fatalf("unexpected delete conflict: %+v", c)
	}
	if _, err := os.Stat(filepath.Join(storeB, path)); !os.IsNotExist(err) {
		t.Fatalf("remote deletion did not land: %v", err)
	}
}

// TestSync_BothModifiedDossierMD (DoD iii): when both machines modify the same
// dossier.md, the remote version wins the working tree, the local version is
// captured in a ConflictRecord, and no git conflict markers appear anywhere.
func TestSync_BothModifiedDossierMD(t *testing.T) {
	bare, storeA, storeB := setupPair(t)
	syncA := newSyncer(storeA, bare, "alice")
	syncB := newSyncer(storeB, bare, "bob")

	// Shared base: both have "base" committed.
	writeFile(t, storeA, "pricing/dossier.md", "base")
	mustSync(t, syncA) // A commits+pushes "base".
	mustSync(t, syncB) // B fast-forwards to A's "base".

	// Both now modify the same file to different values.
	writeFile(t, storeA, "pricing/dossier.md", "A-edit")
	writeFile(t, storeB, "pricing/dossier.md", "B-edit")
	mustSync(t, syncA)         // A commits+pushes "A-edit".
	repB := mustSync(t, syncB) // B: divergent remote-wins merge -> conflict.

	// Remote wins the working tree.
	assertFile(t, storeB, "pricing/dossier.md", "A-edit")

	// Exactly one conflict, capturing local "B-edit" and remote "A-edit".
	if len(repB.Conflicts) != 1 {
		t.Fatalf("expected 1 conflict, got %d", len(repB.Conflicts))
	}
	c := repB.Conflicts[0]
	if c.Path != "pricing/dossier.md" {
		t.Fatalf("conflict path = %q, want pricing/dossier.md", c.Path)
	}
	if string(c.LocalContent) != "B-edit" {
		t.Fatalf("local content = %q, want B-edit", string(c.LocalContent))
	}
	if string(c.RemoteContent) != "A-edit" {
		t.Fatalf("remote content = %q, want A-edit", string(c.RemoteContent))
	}
	if c.LocalRevision == "" || c.RemoteRevision == "" {
		t.Fatalf("conflict revisions should be populated: %+v", c)
	}

	// No git conflict markers anywhere in the working tree.
	assertNoConflictMarkers(t, storeB)
}

func TestSync_DivergentSlugRenameFollowsImmutableID(t *testing.T) {
	bare, storeA, storeB := setupPair(t)
	fsA := storepkg.NewFSStore(storeA)
	fsB := storepkg.NewFSStore(storeB)
	if err := fsA.Init(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	d := &core.Dossier{Frontmatter: core.Frontmatter{
		ID: "dos_sync_rename", Name: "Sync Rename", Slug: "old-topic",
		CreatedAt: now, UpdatedAt: now, Status: core.StatusSpark, Priority: core.PriorityMedium,
	}, DistilledState: core.DistilledState{Body: "base\n"}}
	if _, err := fsA.Write(d, ""); err != nil {
		t.Fatal(err)
	}
	mustSync(t, newSyncer(storeA, bare, "alice"))
	mustSync(t, newSyncer(storeB, bare, "bob"))
	if err := fsB.Init(); err != nil {
		t.Fatal(err)
	}

	// B has both a local body edit and an ignored session stash under the old
	// slug while A independently renames the dossier and pushes it.
	local, localRev, err := fsB.Read("old-topic")
	if err != nil {
		t.Fatal(err)
	}
	local.DistilledState.Body = "bob local edit\n"
	if _, err := fsB.Write(local, localRev); err != nil {
		t.Fatal(err)
	}
	stashPath := filepath.Join(storeB, "old-topic", "sessions", "bob", "session.md")
	if err := os.MkdirAll(filepath.Dir(stashPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stashPath, []byte("private session"), 0644); err != nil {
		t.Fatal(err)
	}

	_, aRev, err := fsA.Read("old-topic")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := fsA.RenameSlug("dos_sync_rename", "clearer-topic", aRev); err != nil {
		t.Fatal(err)
	}
	mustSync(t, newSyncer(storeA, bare, "alice"))
	rep := mustSync(t, newSyncer(storeB, bare, "bob"))
	if len(rep.Conflicts) != 0 {
		t.Fatalf("rename plus non-overlapping edit conflicts = %d, want 0", len(rep.Conflicts))
	}
	if _, err := os.Stat(filepath.Join(storeB, "old-topic")); !os.IsNotExist(err) {
		t.Fatalf("old path remains after merge: %v", err)
	}
	if _, _, err := fsB.Read("old-topic"); err == nil {
		t.Fatal("old slug still resolves after synced rename")
	}
	if got, _, err := fsB.Read("clearer-topic"); err != nil || got.Frontmatter.Slug != "clearer-topic" {
		t.Fatalf("new slug did not resolve renamed dossier: %+v, %v", got, err)
	} else if got.DistilledState.Body != "bob local edit\n" {
		t.Fatalf("disjoint body edit lost across rename: %q", got.DistilledState.Body)
	}
	assertFile(t, storeB, "clearer-topic/sessions/bob/session.md", "private session")
	assertNoConflictMarkers(t, storeB)
}

// TestSync_OversizedFileExcluded (DoD iv): a file >100 MB is excluded from the
// commit, reported in SyncReport.Excluded, and never lands in git history.
func TestSync_OversizedFileExcluded(t *testing.T) {
	bare, storeA, _ := setupPair(t)
	syncA := newSyncer(storeA, bare, "alice")

	// 101 MB sparse file (does not allocate 101 MB on disk).
	sparseBigFile(t, storeA, "artifacts/huge.bin", 101*1024*1024)
	// Plus a normal small file so there is something real to commit.
	writeFile(t, storeA, "pricing/dossier.md", "small")

	rep := mustSync(t, syncA)
	if len(rep.Excluded) != 1 {
		t.Fatalf("expected 1 excluded file, got %d", len(rep.Excluded))
	}
	if rep.Excluded[0].Path != "artifacts/huge.bin" {
		t.Fatalf("excluded path = %q, want artifacts/huge.bin", rep.Excluded[0].Path)
	}
	if rep.Excluded[0].Size <= MaxFileSizeBytes {
		t.Fatalf("excluded size %d should be > %d", rep.Excluded[0].Size, MaxFileSizeBytes)
	}
	if rep.Excluded[0].Warning == "" {
		t.Fatalf("excluded file should carry a human-readable warning")
	}

	// The oversized file must NOT be in git history; the small file must be.
	assertNotInGitHistory(t, storeA, "artifacts/huge.bin")
	assertFileInTree(t, storeA, "pricing/dossier.md")
}

// TestSync_ConcurrentSerialize (DoD v): N concurrent Sync() calls on one store
// serialize via the .sync.lock; all complete without corruption and every
// change lands. (Without the lock, concurrent go-git index writes would error or
// corrupt the repo.)
func TestSync_ConcurrentSerialize(t *testing.T) {
	bare, storeA, _ := setupPair(t)
	syncA := newSyncer(storeA, bare, "alice")

	const n = 5
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		i := i
		go func() {
			defer wg.Done()
			if err := writeFileErr(storeA, dirFile(i), contentFor(i)); err != nil {
				errs[i] = err
				return
			}
			<-start // release all goroutines together
			_, errs[i] = syncA.Sync()
		}()
	}
	close(start)
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent sync %d failed: %v", i, e)
		}
	}
	// Every file landed in the HEAD tree.
	repo, tree := headTree(t, storeA)
	for i := 0; i < n; i++ {
		got, err := blobContent(repo, tree, dirFile(i))
		if err != nil {
			t.Fatalf("file %d missing from HEAD tree: %v", i, err)
		}
		if string(got) != contentFor(i) {
			t.Fatalf("file %d content = %q, want %q", i, string(got), contentFor(i))
		}
	}
	assertNoConflictMarkers(t, storeA)
}

func dirFile(i int) string    { return "d" + strconv.Itoa(i) + "/file.txt" }
func contentFor(i int) string { return "data-" + strconv.Itoa(i) }
