package store

import (
	"context"
	"dossier/internal/core"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyncConflictFileStoreBoundsPathsAndRestoresFiles(t *testing.T) {
	home := t.TempDir()
	store := NewFSStore(home)
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	path := "topic/files/shared.txt"
	if err := os.MkdirAll(filepath.Join(home, "topic", "files"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, filepath.FromSlash(path)), []byte("shared"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteSyncConflictFile(path, []byte("restored")); err != nil {
		t.Fatal(err)
	}
	got, err := store.ReadSyncConflictFile(path)
	if err != nil || string(got) != "restored" {
		t.Fatalf("read = %q, %v", got, err)
	}
	if err := store.RemoveSyncConflictFile(path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadSyncConflictFile(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read after remove = %v", err)
	}
	for _, invalid := range []string{"../outside", "/absolute", "topic/../outside"} {
		if _, err := store.ReadSyncConflictFile(invalid); err == nil {
			t.Errorf("accepted unsafe path %q", invalid)
		}
	}
}

func TestReadOnlyReplacementCanReplaceExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dossier.md")
	if err := os.WriteFile(path, []byte("old"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := replaceReadOnlyFile(path, []byte("new")); err != nil {
		t.Fatalf("replaceReadOnlyFile() error = %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("content = %q, want new", got)
	}
}

func TestConflictRoundTripPreservesProposalBody(t *testing.T) {
	home := t.TempDir()
	store := NewFSStore(home)
	if err := store.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	conflict := &core.Conflict{
		ID: "conf_roundtrip", DossierID: "dos_roundtrip", Kind: "sync_concurrent_edit",
		TS:           time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		RejectedBody: "manager edit 1\ncolleague edit 2\n", DiffAgainstCurrent: "- shared\n+ mine\n",
	}
	dossierDir := filepath.Join(home, "roundtrip")
	if err := os.MkdirAll(dossierDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dossierDir, "dossier.md"), []byte("---\nid: dos_roundtrip\nslug: roundtrip\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteConflict(conflict); err != nil {
		t.Fatalf("WriteConflict() error = %v", err)
	}
	got, err := store.ReadConflict(conflict.ID)
	if err != nil {
		t.Fatalf("ReadConflict() error = %v", err)
	}
	if got.RejectedBody != conflict.RejectedBody {
		t.Fatalf("RejectedBody = %q, want %q", got.RejectedBody, conflict.RejectedBody)
	}
	if got.DiffAgainstCurrent != conflict.DiffAgainstCurrent {
		t.Fatalf("DiffAgainstCurrent = %q, want %q", got.DiffAgainstCurrent, conflict.DiffAgainstCurrent)
	}
}

func TestFSStoreResolveUsesProposalBody(t *testing.T) {
	for _, choice := range []string{core.ConflictChoiceRestoreMine, core.ConflictChoiceKeepBoth} {
		t.Run(choice, func(t *testing.T) {
			home := t.TempDir()
			store := NewFSStore(home)
			if err := store.Init(); err != nil {
				t.Fatalf("Init() error = %v", err)
			}
			fm := core.Frontmatter{ID: "dos_resolve", Name: "Resolve", Slug: "resolve", Status: core.StatusSpark, Priority: core.PriorityMedium}
			file, err := FormatDossierFile(fm, "shared\n")
			if err != nil {
				t.Fatal(err)
			}
			dossierDir := filepath.Join(home, "resolve")
			if err := os.MkdirAll(dossierDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dossierDir, "dossier.md"), []byte(file), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := store.WriteConflict(&core.Conflict{ID: "conf_resolve", DossierID: fm.ID, Kind: "sync_concurrent_edit", RejectedBody: "mine", DiffAgainstCurrent: "diff"}); err != nil {
				t.Fatal(err)
			}
			svc := core.NewService(store, dummySearcher{}, dummyTok{}, dummyHreg{}, dummyClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}, core.Config{DossierHome: home, Author: "tester"}, nil)
			if _, err := svc.ResolveConflict(context.Background(), core.ResolveConflictReq{ConflictID: "conf_resolve", Choice: choice}); err != nil {
				t.Fatalf("ResolveConflict() error = %v", err)
			}
			got, _, err := store.Read(fm.ID)
			if err != nil {
				t.Fatal(err)
			}
			if choice == core.ConflictChoiceRestoreMine && got.DistilledState.Body != "mine\n" {
				t.Fatalf("restored body = %q, want %q", got.DistilledState.Body, "mine\\n")
			}
			if choice == core.ConflictChoiceKeepBoth && strings.Count(got.DistilledState.Body, "## Rejected proposal") != 0 {
				t.Fatalf("keep_both retained conflict file heading: %q", got.DistilledState.Body)
			}
		})
	}
}

func TestFSStoreInit(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-home-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	if err := store.Init(); err != nil {
		t.Fatalf("FSStore.Init() failed: %v", err)
	}

	dirs := []string{
		tempHome,
		filepath.Join(tempHome, "context"),
		filepath.Join(tempHome, "sessions"),
	}
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			t.Errorf("expected directory %s to exist: %v", dir, err)
		} else if !info.IsDir() {
			t.Errorf("expected %s to be a directory", dir)
		}
	}

	guidePath := filepath.Join(tempHome, "context", "guide.md")
	guideBytes, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatalf("failed to read guide.md: %v", err)
	}
	if !strings.Contains(string(guideBytes), "Dossier Distillation Guide") {
		t.Errorf("expected guide.md to contain signature title")
	}
}

func TestPromoteScans500DossiersUnderTwoSeconds(t *testing.T) {
	tempHome := t.TempDir()
	fs := NewFSStore(tempHome)
	if err := fs.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	old := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 500; i++ {
		id := fmt.Sprintf("dos_scale_%03d", i)
		slug := fmt.Sprintf("existing-%03d", i)
		dir := filepath.Join(tempHome, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		content, err := FormatDossierFile(core.Frontmatter{
			ID: id, Name: fmt.Sprintf("Existing %03d", i), Slug: slug,
			CreatedAt: old, UpdatedAt: old, Status: core.StatusExecute, Priority: core.PriorityLow,
		}, "# Active\n\n## References\n- [ticket: OPS](https://example.test/ops) — Ticket.\n\n## Active Monitors\n- [comms: #ops](https://example.test/ops-feed) — Watch. (Last polled: 2026-09-30)\n")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dossier.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	svc := core.NewService(fs, dummySearcher{}, dummyTok{}, dummyHreg{},
		dummyClock{now: time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)},
		core.Config{DossierHome: tempHome}, nil)
	start := time.Now()
	listResult, err := svc.List(context.Background(), core.ListReq{Include: []string{"monitors", "references"}})
	if err != nil {
		t.Fatalf("List() with routing views error = %v", err)
	}
	if len(listResult.Data.([]core.ListItem)) != 500 {
		t.Fatalf("routing list returned %d dossiers, want 500", len(listResult.Data.([]core.ListItem)))
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("500-Dossier routing list took %s, want <2s", elapsed)
	}
	start = time.Now()
	if _, err := svc.Promote(context.Background(), core.PromoteReq{Name: "Novel target"}); err != nil {
		t.Fatalf("Promote() error = %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("Promote() took %s, want <2s", elapsed)
	}
}

// TestFSStoreListReportsOpenDelegationContract guards that List derives the
// open-ask signal from the same file read it already does to get frontmatter,
// rather than requiring (or silently skipping) a second read over the body.
func TestFSStoreListReportsOpenDelegationContract(t *testing.T) {
	home := t.TempDir()
	store := NewFSStore(home)
	if err := store.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	now := time.Now().Truncate(time.Second)

	open := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_open", Name: "Has Open Ask", Slug: "has-open-ask",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusExecute, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "" +
			"## Delegation Contracts\n" +
			"### Task — owner: A, agreed 2026-01-01\n" +
			"- Scope: [decided] Entire Dossier.\n" +
			"- Acceptance: [decided] Accepted against rev_123.\n" +
			"- Decision Rights: [decided] Rights.\n" +
			"- Escalation: [proposed] Not yet discussed.\n" +
			"- Return Expectations: [decided] Return validation and output.\n",
		},
	}
	closed := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_closed", Name: "No Open Ask", Slug: "no-open-ask",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusExecute, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "## Situation\nNothing delegated.\n"},
	}
	if _, err := store.Write(open, ""); err != nil {
		t.Fatalf("Write(open) error = %v", err)
	}
	if _, err := store.Write(closed, ""); err != nil {
		t.Fatalf("Write(closed) error = %v", err)
	}

	list, err := store.List("all")
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	got := map[string]bool{}
	for _, fm := range list {
		got[fm.ID] = fm.HasOpenDelegationContract
	}
	if !got["dos_open"] {
		t.Error("expected dos_open to report HasOpenDelegationContract = true")
	}
	if got["dos_closed"] {
		t.Error("expected dos_closed to report HasOpenDelegationContract = false")
	}
	for _, fm := range list {
		switch fm.ID {
		case "dos_open":
			if len(fm.ContractRefs) != 1 || fm.ContractRefs[0] != (core.ContractRef{Owner: "A", Open: true}) {
				t.Errorf("dos_open ContractRefs = %+v, want one open contract owned by A", fm.ContractRefs)
			}
		case "dos_closed":
			if len(fm.ContractRefs) != 0 {
				t.Errorf("dos_closed ContractRefs = %+v, want none", fm.ContractRefs)
			}
		}
	}
}

func TestParseDossierFileRejectsHistoricalAliases(t *testing.T) {
	content := `---
id: dos_alias
name: Legacy
slug: legacy
aliases:
  - old-legacy
created_at: 2026-09-04T00:00:00Z
updated_at: 2026-09-04T00:00:00Z
status: spark
next_action: continue
priority: medium
---
State
`
	if _, _, err := ParseDossierFile(content); err == nil {
		t.Fatal("historical aliases were accepted by the strict frontmatter parser")
	}
}

func TestFSStoreRenameSlugMovesCompleteDirectory(t *testing.T) {
	home := t.TempDir()
	store := NewFSStore(home)
	if err := store.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	now := time.Now().Truncate(time.Second)
	d := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_rename", Name: "Rename Me", Slug: "old-slug",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusSpark, Priority: core.PriorityMedium,
		},
		DistilledState: core.DistilledState{Body: "# State\n"},
	}
	rev, err := store.Write(d, "")
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	sentinels := map[string]string{
		"artifacts/sentinel.txt": "artifact", "files/work.txt": "work",
		"conflicts/conf_test.md": "conflict", "sessions/alice/sess.md": "session",
		"audit/alice.log": "audit", "unknown/nested.txt": "unknown",
	}
	for rel, content := range sentinels {
		path := filepath.Join(home, "old-slug", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", rel, err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("WriteFile(%s): %v", rel, err)
		}
	}

	updated, newRev, err := store.RenameSlug(d.Frontmatter.ID, "clearer-slug", rev)
	if err != nil {
		t.Fatalf("RenameSlug() error = %v", err)
	}
	if updated.Frontmatter.ID != d.Frontmatter.ID || updated.Frontmatter.Slug != "clearer-slug" {
		t.Fatalf("renamed frontmatter = %+v", updated.Frontmatter)
	}
	if newRev == rev {
		t.Fatal("rename did not change revision")
	}
	if _, err := os.Stat(filepath.Join(home, "old-slug")); !os.IsNotExist(err) {
		t.Fatalf("old directory still exists: %v", err)
	}
	for rel, want := range sentinels {
		got, err := os.ReadFile(filepath.Join(home, "clearer-slug", filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Fatalf("sentinel %s after rename = %q, %v; want %q", rel, got, err, want)
		}
	}
	for _, ref := range []string{d.Frontmatter.ID, "clearer-slug"} {
		got, gotRev, err := store.Read(ref)
		if err != nil {
			t.Fatalf("Read(%q) error = %v", ref, err)
		}
		if got.Frontmatter.ID != d.Frontmatter.ID || gotRev != newRev {
			t.Fatalf("Read(%q) = id %q rev %q", ref, got.Frontmatter.ID, gotRev)
		}
	}
	if _, _, err := store.Read("old-slug"); err == nil {
		t.Fatal("old slug still resolves after rename")
	}
	if _, err := os.Stat(filepath.Join(home, "clearer-slug", "history", string(rev)+".md")); err != nil {
		t.Fatalf("pre-rename history missing: %v", err)
	}

	updated, _, err = store.RenameSlug(d.Frontmatter.ID, "old-slug", newRev)
	if err != nil {
		t.Fatalf("RenameSlug() back error = %v", err)
	}
	if _, _, err := store.Read("clearer-slug"); err == nil {
		t.Fatal("old slug still resolves after rename-back")
	}
}

func TestFSStoreRenameSlugRejectsCollisionsAndStaleRevision(t *testing.T) {
	home := t.TempDir()
	store := NewFSStore(home)
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	write := func(id, slug string) core.Revision {
		d := &core.Dossier{Frontmatter: core.Frontmatter{
			ID: id, Name: slug, Slug: slug, CreatedAt: now, UpdatedAt: now,
			Status: core.StatusSpark, Priority: core.PriorityMedium,
		}}
		rev, err := store.Write(d, "")
		if err != nil {
			t.Fatalf("Write(%s): %v", slug, err)
		}
		return rev
	}
	revA := write("dos_a", "alpha")
	_ = write("dos_b", "beta")

	assertCode := func(err error, want core.ErrorCode) {
		t.Helper()
		var domainErr *core.DomainError
		if !errors.As(err, &domainErr) || domainErr.Code != want {
			t.Fatalf("error = %v, want code %s", err, want)
		}
	}
	_, _, err := store.RenameSlug("dos_a", "beta", revA)
	assertCode(err, core.ErrInvalidFrontmatter)
	_, _, err = store.RenameSlug("dos_a", "Bad Slug", revA)
	assertCode(err, core.ErrInvalidFrontmatter)
	_, _, err = store.RenameSlug("dos_a", "gamma", core.Revision("rev_stale"))
	assertCode(err, core.ErrConcurrentEdit)
	if got, _, err := store.Read("alpha"); err != nil || got.Frontmatter.Slug != "alpha" {
		t.Fatalf("failed rename changed original dossier: %+v, %v", got, err)
	}
}

func TestFSStoreDossierLifecycle(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-lifecycle-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	if err := store.Init(); err != nil {
		t.Fatalf("failed to init store: %v", err)
	}

	now := time.Now().Truncate(time.Second)
	fm := core.Frontmatter{
		ID:          "dos_test123",
		Name:        "Pricing model refresh",
		Description: "Pricing strategy summary",
		Slug:        "pricing-model-refresh",
		CreatedAt:   now,
		UpdatedAt:   now,
		Status:      core.StatusActive, Priority: core.PriorityHigh,
		NextAction: "Compare revised pricing scenarios",
	}
	body := "# Pricing model refresh\n\n## Situation\nInitial alignment."

	dossier := &core.Dossier{
		Frontmatter:    fm,
		DistilledState: core.DistilledState{Body: body},
	}

	// 1. Write new dossier
	rev1, err := store.Write(dossier, "")
	if err != nil {
		t.Fatalf("Store.Write failed: %v", err)
	}
	if !strings.HasPrefix(string(rev1), "rev_") {
		t.Errorf("expected revision to start with rev_, got %q", rev1)
	}

	// 2. Read back and check values
	readDossier, revRead, err := store.Read("dos_test123")
	if err != nil {
		t.Fatalf("Store.Read failed: %v", err)
	}
	t.Logf("Write FM:\n%s", core.CanonicalFrontmatter(dossier.Frontmatter))
	t.Logf("Read FM:\n%s", core.CanonicalFrontmatter(readDossier.Frontmatter))
	if revRead != rev1 {
		t.Errorf("expected read revision %q to match write revision %q", revRead, rev1)
	}
	if readDossier.Frontmatter.Name != fm.Name {
		t.Errorf("expected name %q, got %q", fm.Name, readDossier.Frontmatter.Name)
	}
	if readDossier.Frontmatter.Description != fm.Description {
		t.Errorf("expected description %q, got %q", fm.Description, readDossier.Frontmatter.Description)
	}
	if readDossier.Frontmatter.Priority != core.PriorityHigh {
		t.Errorf("expected migrated priority %q, got %q", core.PriorityHigh, readDossier.Frontmatter.Priority)
	}
	if strings.TrimSpace(readDossier.DistilledState.Body) != strings.TrimSpace(body) {
		t.Errorf("expected body %q, got %q", body, readDossier.DistilledState.Body)
	}

	// 3. Concurrency check: try to write again with wrong base revision
	_, err = store.Write(dossier, "rev_wrong_base_hash")
	if err == nil {
		t.Errorf("expected concurrency check to fail on wrong base revision")
	}

	// 4. Update successfully
	readDossier.DistilledState.Body = "# Updated Title\n\n## Situation\nUpdated situation."
	rev2, err := store.Write(readDossier, rev1)
	if err != nil {
		t.Fatalf("Store.Write update failed: %v", err)
	}
	if rev2 == rev1 {
		t.Errorf("expected new revision to be different from old revision")
	}

	// 5. Read back again
	updatedDossier, revRead2, err := store.Read("pricing-model-refresh") // check by slug
	if err != nil {
		t.Fatalf("Store.Read by slug failed: %v", err)
	}
	if revRead2 != rev2 {
		t.Errorf("expected revision %q to match %q", revRead2, rev2)
	}
	if !strings.Contains(updatedDossier.DistilledState.Body, "Updated situation") {
		t.Errorf("expected body to contain updated text")
	}
}

func TestFSStoreLegacyReadAndLazyCanonicalSavePreserveHistory(t *testing.T) {
	tempHome := t.TempDir()
	dossierDir := filepath.Join(tempHome, "legacy-topic")
	if err := os.MkdirAll(dossierDir, 0755); err != nil {
		t.Fatal(err)
	}
	legacy := `---
id: dos_legacy
name: Legacy Topic
slug: legacy-topic
created_at: 2026-01-01T00:00:00Z
updated_at: 2026-01-02T00:00:00Z
last_touched_at: 2026-01-03T00:00:00Z
status: active
lead: Alice
interfaces:
  - Pricing WBR
next_action: Review old state
open_questions:
  - Already in body?
  - Only in frontmatter?
  - Only in frontmatter?
importance: high
urgency: low
due_date: 2026-01-10
token_target: 100000
---
# Legacy Topic

## Open Questions

- Already in body?

## Current State

Still active.
`
	dossierPath := filepath.Join(dossierDir, "dossier.md")
	if err := os.WriteFile(dossierPath, []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}

	store := NewFSStore(tempHome)
	dossier, legacyRevision, err := store.Read("legacy-topic")
	if err != nil {
		t.Fatalf("Read() rejected origin/main-shaped dossier: %v", err)
	}
	if dossier.Frontmatter.Priority != core.PriorityHigh {
		t.Fatalf("legacy high/low priority = %q, want high", dossier.Frontmatter.Priority)
	}
	if strings.Count(dossier.DistilledState.Body, "Already in body?") != 1 || strings.Count(dossier.DistilledState.Body, "Only in frontmatter?") != 1 {
		t.Fatalf("legacy questions were not merged without duplicates:\n%s", dossier.DistilledState.Body)
	}
	unchanged, err := os.ReadFile(dossierPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(unchanged) != legacy {
		t.Fatal("Read() eagerly rewrote the legacy dossier")
	}

	dossier.Frontmatter.NextAction = "Save canonical state"
	newRevision, err := store.Write(dossier, legacyRevision)
	if err != nil {
		t.Fatalf("Write() failed: %v", err)
	}
	if newRevision == legacyRevision {
		t.Fatal("canonical edit did not advance revision")
	}
	canonical, err := os.ReadFile(dossierPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, legacyKey := range []string{"last_touched_at:", "open_questions:", "importance:", "urgency:", "token_target:"} {
		if strings.Contains(string(canonical), legacyKey) {
			t.Fatalf("canonical write re-emitted %s:\n%s", legacyKey, canonical)
		}
	}
	if !strings.Contains(string(canonical), "priority: high") || strings.Count(string(canonical), "Only in frontmatter?") != 1 {
		t.Fatalf("canonical write lost converted data:\n%s", canonical)
	}

	historyPath := filepath.Join(dossierDir, "history", string(legacyRevision)+".md")
	history, err := os.ReadFile(historyPath)
	if err != nil {
		t.Fatalf("legacy revision was not archived: %v", err)
	}
	if string(history) != legacy {
		t.Fatal("history did not preserve the original legacy bytes")
	}
	historical, err := store.ReadRevision("legacy-topic", legacyRevision)
	if err != nil {
		t.Fatalf("ReadRevision() could not load legacy history: %v", err)
	}
	if historical.Frontmatter.Priority != core.PriorityHigh || strings.Count(historical.DistilledState.Body, "Only in frontmatter?") != 1 {
		t.Fatalf("historical compatibility view was destructive: %+v\n%s", historical.Frontmatter, historical.DistilledState.Body)
	}
}

// artifacts/ is a frontmatter-only namespace. A working file hand-written there
// is skipped by the evidence index, so ValidateArtifactFiles is what stops the
// store from reporting healthy over evidence that was silently never captured.
// files/ and dotfiles are legitimate and must not be flagged.
func TestFSStoreValidateArtifactFiles(t *testing.T) {
	tempHome := t.TempDir()
	store := NewFSStore(tempHome)
	if err := store.Init(); err != nil {
		t.Fatalf("init: %v", err)
	}

	now := time.Now().Truncate(time.Second)
	d := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_loose", Name: "Loose Files", Slug: "loose-files",
			CreatedAt: now, UpdatedAt: now,
			Status: core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "# Loose files"},
	}
	if _, err := store.Write(d, ""); err != nil {
		t.Fatalf("write dossier: %v", err)
	}

	// A real artifact, written through the store, must never be flagged.
	if err := store.WriteArtifact("dos_loose", &core.Artifact{
		Type:          core.ArtifactTypeSourceSnapshot,
		Title:         "Real artifact",
		ContentFormat: core.ContentFormatText,
		Provenance:    core.Provenance{Origin: "test"},
		Content:       "line one\n",
	}); err != nil {
		t.Fatalf("write artifact: %v", err)
	}

	// files/ is created for the dossier and is the correct home for loose work.
	filesDir := filepath.Join(tempHome, "loose-files", "files")
	if _, err := os.Stat(filesDir); err != nil {
		t.Fatalf("expected files/ to exist for a new dossier: %v", err)
	}
	if err := os.WriteFile(filepath.Join(filesDir, "scratch.md"), []byte("scratch\n"), 0644); err != nil {
		t.Fatalf("write files/scratch.md: %v", err)
	}

	if issues := store.ValidateArtifactFiles("dos_loose"); len(issues) != 0 {
		t.Fatalf("clean artifacts/ reported issues: %v", issues)
	}

	// Now simulate the failure mode: a working file dropped into artifacts/.
	artifactsDir := filepath.Join(tempHome, "loose-files", "artifacts")
	if err := os.WriteFile(filepath.Join(artifactsDir, "benchmark-notes.md"),
		[]byte("# Benchmark results\nlatency p99 = 412ms\n"), 0644); err != nil {
		t.Fatalf("write loose file: %v", err)
	}
	// Dotfiles are skipped by the listing too, so they are not false positives.
	if err := os.WriteFile(filepath.Join(artifactsDir, ".DS_Store"), []byte("junk"), 0644); err != nil {
		t.Fatalf("write dotfile: %v", err)
	}

	issues := store.ValidateArtifactFiles("dos_loose")
	if len(issues) != 1 {
		t.Fatalf("ValidateArtifactFiles() = %d issues, want 1: %v", len(issues), issues)
	}
	if !strings.Contains(issues[0], "benchmark-notes.md") {
		t.Errorf("issue does not name the offending file: %q", issues[0])
	}

	// And confirm the premise: the listing really does not see it.
	arts, err := store.ListArtifacts("dos_loose")
	if err != nil {
		t.Fatalf("list artifacts: %v", err)
	}
	if len(arts) != 1 {
		t.Errorf("ListArtifacts() = %d, want 1 (the loose file must not register)", len(arts))
	}
}

func TestFSStoreArtifacts(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-artifacts-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	_ = store.Init()

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID:        "dos_art_test",
			Name:      "Artifact Testing",
			Slug:      "artifact-testing",
			CreatedAt: now,
			UpdatedAt: now,
			Status:    core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "# Artifact testing"},
	}

	_, _ = store.Write(dossier, "")

	art := &core.Artifact{
		ID:            "art_test123",
		Type:          core.ArtifactTypeTranscript,
		Title:         "Sample transcript",
		ContentFormat: core.ContentFormatText,
		Content:       "Hello agent transcript contents",
	}

	// 1. Write artifact
	err = store.WriteArtifact(dossier.Frontmatter.ID, art)
	if err != nil {
		t.Fatalf("WriteArtifact failed: %v", err)
	}

	// 2. Read artifact back
	readArt, err := store.ReadArtifact(dossier.Frontmatter.ID, "art_test123")
	if err != nil {
		t.Fatalf("ReadArtifact failed: %v", err)
	}
	if readArt.Title != art.Title {
		t.Errorf("expected title %q, got %q", art.Title, readArt.Title)
	}
	if readArt.Content != art.Content {
		t.Errorf("expected content %q, got %q", art.Content, readArt.Content)
	}

	// 3. List artifacts
	list, err := store.ListArtifacts(dossier.Frontmatter.ID)
	if err != nil {
		t.Fatalf("ListArtifacts failed: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("expected 1 artifact, got %d", len(list))
	}
	if list[0].ID != art.ID {
		t.Errorf("expected artifact ID %q, got %q", art.ID, list[0].ID)
	}
}

// TestFSStoreListArtifactsDoesNotLoadBodies guards the evidence-index path
// used by Recall: it must be able to report each artifact's line count
// without reading the artifact body off disk. The Lines field persisted at
// write time is what makes that possible.
func TestFSStoreListArtifactsDoesNotLoadBodies(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-list-no-body-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	_ = store.Init()

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID:        "dos_list_no_body",
			Name:      "List No Body",
			Slug:      "list-no-body",
			CreatedAt: now,
			UpdatedAt: now,
			Status:    core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "# List no body"},
	}
	if _, err := store.Write(dossier, ""); err != nil {
		t.Fatalf("Write failed: %v", err)
	}

	art := &core.Artifact{
		ID:            "art_list_no_body",
		Type:          core.ArtifactTypeTranscript,
		Title:         "Sample transcript",
		ContentFormat: core.ContentFormatText,
		Content:       "line one\nline two\nline three",
	}
	if err := store.WriteArtifact(dossier.Frontmatter.ID, art); err != nil {
		t.Fatalf("WriteArtifact failed: %v", err)
	}

	list, err := store.ListArtifacts(dossier.Frontmatter.ID)
	if err != nil {
		t.Fatalf("ListArtifacts failed: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 artifact, got %d", len(list))
	}
	if list[0].Content != "" {
		t.Errorf("ListArtifacts loaded the artifact body; recall must stay metadata-only. Content = %q", list[0].Content)
	}
	if list[0].Lines != 3 {
		t.Errorf("Lines = %d, want 3 (from persisted frontmatter, not a body read)", list[0].Lines)
	}
}

func TestFSStoreListArtifactsStreamCountsLegacyLinesWithoutMutation(t *testing.T) {
	tempHome := t.TempDir()
	store := NewFSStore(tempHome)
	if err := store.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_legacy_lines", Name: "Legacy Lines", Slug: "legacy-lines",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "## Findings\n- [observed] trailing blank exists. [src:art_legacy_lines#L2]"},
	}
	if _, err := store.Write(dossier, ""); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	// The final newline terminates the second (blank) line; it does not create
	// a third. The very long first line also guards against Scanner-sized body
	// buffering in the legacy fallback.
	content := strings.Repeat("x", 128*1024) + "\n\n"
	artifact := &core.Artifact{
		ID: "art_legacy_lines", Type: core.ArtifactTypeDecisionEvidence, Title: "Legacy evidence",
		ContentFormat: core.ContentFormatText, Content: content,
		Provenance: core.Provenance{Origin: "legacy fixture"}, CapturedAt: now, RefreshedAt: now,
	}
	if err := store.WriteArtifact(dossier.Frontmatter.ID, artifact); err != nil {
		t.Fatalf("WriteArtifact() error = %v", err)
	}

	artifactPath := filepath.Join(tempHome, dossier.Frontmatter.Slug, "artifacts", artifact.ID+".txt")
	modernBytes, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	legacyBytes := []byte(strings.Replace(string(modernBytes), "lines: 2\n", "", 1))
	if string(legacyBytes) == string(modernBytes) {
		t.Fatal("fixture did not remove lines metadata")
	}
	if err := os.Chmod(artifactPath, 0644); err != nil {
		t.Fatalf("Chmod writable fixture: %v", err)
	}
	if err := os.WriteFile(artifactPath, legacyBytes, 0444); err != nil {
		t.Fatalf("write legacy fixture: %v", err)
	}

	artifacts, err := store.ListArtifacts(dossier.Frontmatter.ID)
	if err != nil {
		t.Fatalf("ListArtifacts() error = %v", err)
	}
	if len(artifacts) != 1 || artifacts[0].Lines != core.ArtifactLineCount(content) {
		t.Fatalf("legacy line count = %+v, want %d", artifacts, core.ArtifactLineCount(content))
	}
	if artifacts[0].Content != "" {
		t.Fatalf("legacy listing loaded body into memory: %d bytes", len(artifacts[0].Content))
	}
	after, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("ReadFile() after listing error = %v", err)
	}
	if string(after) != string(legacyBytes) {
		t.Fatal("ListArtifacts mutated immutable legacy artifact metadata")
	}

	// Doctor must bound citation ranges by the body's real line count, never
	// treating missing lines metadata as 0. (It reads cited artifacts once to
	// check that count against the content.)
	if err := store.AppendAudit(dossier.Frontmatter.ID, core.AuditEvent{
		TS: now, Event: core.AuditEventCreate, DossierID: dossier.Frontmatter.ID,
	}); err != nil {
		t.Fatalf("AppendAudit() error = %v", err)
	}
	svc := core.NewService(store, nil, nil, nil, nil, core.Config{DossierHome: tempHome}, nil)
	result, err := svc.Doctor(context.Background())
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if !result.OK {
		t.Fatalf("Doctor() rejected valid legacy range: warnings=%v", result.Warnings)
	}
}

func TestFSStoreLegacyLineCountMakesDoctorRejectOutOfRange(t *testing.T) {
	tempHome := t.TempDir()
	store := NewFSStore(tempHome)
	if err := store.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_legacy_range", Name: "Legacy Range", Slug: "legacy-range",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "## Findings\n- [observed] impossible line. [src:art_legacy_range#L3]"},
	}
	if _, err := store.Write(dossier, ""); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	artifact := &core.Artifact{
		ID: "art_legacy_range", Type: core.ArtifactTypeDecisionEvidence, Title: "Two lines",
		ContentFormat: core.ContentFormatText, Content: "first\n\n",
		Provenance: core.Provenance{Origin: "legacy fixture"}, CapturedAt: now, RefreshedAt: now,
	}
	if err := store.WriteArtifact(dossier.Frontmatter.ID, artifact); err != nil {
		t.Fatalf("WriteArtifact() error = %v", err)
	}
	artifactPath := filepath.Join(tempHome, dossier.Frontmatter.Slug, "artifacts", artifact.ID+".txt")
	data, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	data = []byte(strings.Replace(string(data), "lines: 2\n", "", 1))
	if err := os.Chmod(artifactPath, 0644); err != nil {
		t.Fatalf("Chmod writable fixture: %v", err)
	}
	if err := os.WriteFile(artifactPath, data, 0444); err != nil {
		t.Fatalf("write legacy fixture: %v", err)
	}
	if err := store.AppendAudit(dossier.Frontmatter.ID, core.AuditEvent{
		TS: now, Event: core.AuditEventCreate, DossierID: dossier.Frontmatter.ID,
	}); err != nil {
		t.Fatalf("AppendAudit() error = %v", err)
	}

	svc := core.NewService(store, nil, nil, nil, nil, core.Config{DossierHome: tempHome}, nil)
	result, err := svc.Doctor(context.Background())
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	if result.OK || !strings.Contains(strings.Join(warningsAsStrings(result.Warnings), "\n"), "has only 2 line(s)") {
		t.Fatalf("Doctor() did not reject range past streamed legacy count: ok=%v warnings=%v", result.OK, result.Warnings)
	}
}

// TestFSStoreDoctorBoundsCitationByContentNotStaleMetadata: an artifact whose
// recorded lines: disagrees with its body (stale metadata) must be bounds-checked
// against the body, which is what `dossier artifact -L` serves. The count is
// body lines only: the on-disk file is longer because of its frontmatter.
func TestFSStoreDoctorBoundsCitationByContentNotStaleMetadata(t *testing.T) {
	tempHome := t.TempDir()
	store := NewFSStore(tempHome)
	if err := store.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_stale_lines", Name: "Stale Lines", Slug: "stale-lines",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "## Findings\n- [observed] last body line. [src:art_stale_lines#L3]\n- [observed] past the body. [src:art_stale_lines#L10-L12]"},
	}
	if _, err := store.Write(dossier, ""); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	artifact := &core.Artifact{
		ID: "art_stale_lines", Type: core.ArtifactTypeDecisionEvidence, Title: "Three lines",
		ContentFormat: core.ContentFormatText, Content: "b1\nb2\nb3\n",
		Provenance: core.Provenance{Origin: "stale fixture"}, CapturedAt: now, RefreshedAt: now,
	}
	if err := store.WriteArtifact(dossier.Frontmatter.ID, artifact); err != nil {
		t.Fatalf("WriteArtifact() error = %v", err)
	}
	artifactPath := filepath.Join(tempHome, dossier.Frontmatter.Slug, "artifacts", artifact.ID+".txt")
	data, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	stale := strings.Replace(string(data), "lines: 3\n", "lines: 40\n", 1)
	if stale == string(data) {
		t.Fatal("fixture did not change lines metadata")
	}
	if err := os.Chmod(artifactPath, 0644); err != nil {
		t.Fatalf("Chmod writable fixture: %v", err)
	}
	if err := os.WriteFile(artifactPath, []byte(stale), 0444); err != nil {
		t.Fatalf("write stale fixture: %v", err)
	}
	if onDisk := strings.Count(stale, "\n"); onDisk <= 3 {
		t.Fatalf("fixture must carry frontmatter lines on disk, got %d lines", onDisk)
	}
	if err := store.AppendAudit(dossier.Frontmatter.ID, core.AuditEvent{
		TS: now, Event: core.AuditEventCreate, DossierID: dossier.Frontmatter.ID,
	}); err != nil {
		t.Fatalf("AppendAudit() error = %v", err)
	}

	svc := core.NewService(store, nil, nil, nil, nil, core.Config{DossierHome: tempHome}, nil)
	result, err := svc.Doctor(context.Background())
	if err != nil {
		t.Fatalf("Doctor() error = %v", err)
	}
	joined := strings.Join(warningsAsStrings(result.Warnings), "\n")
	if result.OK || !strings.Contains(joined, "has only 3 line(s)") || !strings.Contains(joined, "records lines: 40 but its content has 3 line(s)") {
		t.Fatalf("Doctor() trusted stale lines metadata: ok=%v warnings=%v", result.OK, result.Warnings)
	}
	if strings.Contains(joined, "#L3 ") {
		t.Fatalf("the last body line is citable; only the range past it may be flagged: %v", result.Warnings)
	}
	after, err := os.ReadFile(artifactPath)
	if err != nil || string(after) != stale {
		t.Fatalf("Doctor() must not rewrite the artifact: err=%v", err)
	}
}

func warningsAsStrings(warnings []core.Warning) []string {
	out := make([]string, len(warnings))
	for i, warning := range warnings {
		out[i] = string(warning)
	}
	return out
}

func TestFSStoreArtifactWriteAdvancesRevisionAndPreservesHistory(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-artifact-revision-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	if err := store.Init(); err != nil {
		t.Fatalf("failed to init store: %v", err)
	}

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID:        "dos_art_rev",
			Name:      "Artifact Revision",
			Slug:      "artifact-revision",
			CreatedAt: now,
			UpdatedAt: now,
			Status:    core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "# Artifact Revision\n\n## Situation\nBody before artifact."},
	}

	revBefore, err := store.Write(dossier, "")
	if err != nil {
		t.Fatalf("write failed: %v", err)
	}

	art := &core.Artifact{
		ID:            "art_revision",
		Type:          core.ArtifactTypeSourceSnapshot,
		Title:         "Revision evidence",
		Provenance:    core.Provenance{Origin: "unit test"},
		ContentFormat: core.ContentFormatText,
		Content:       "evidence",
	}
	if err := store.WriteArtifact(dossier.Frontmatter.ID, art); err != nil {
		t.Fatalf("WriteArtifact failed: %v", err)
	}

	_, revAfter, err := store.Read(dossier.Frontmatter.ID)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if revAfter == revBefore {
		t.Fatalf("expected artifact write to advance revision")
	}

	historical, err := store.ReadRevision(dossier.Frontmatter.ID, revBefore)
	if err != nil {
		t.Fatalf("expected pre-artifact revision to be readable from history: %v", err)
	}
	if historical.DistilledState.Body != dossier.DistilledState.Body {
		t.Fatalf("unexpected historical body: %q", historical.DistilledState.Body)
	}
}

func TestFSStoreAuditLog(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-audit-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	_ = store.Init()

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID:        "dos_audit_test",
			Name:      "Audit Testing",
			Slug:      "audit-testing",
			CreatedAt: now,
			UpdatedAt: now,
			Status:    core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "# Audit testing"},
	}

	_, _ = store.Write(dossier, "")

	event := core.AuditEvent{
		TS:             now,
		Event:          core.AuditEventCreate,
		DossierID:      dossier.Frontmatter.ID,
		Actor:          "agent:unit-test",
		BeforeRevision: "",
		AfterRevision:  "rev_init_1",
	}

	// Append audit
	err = store.AppendAudit(dossier.Frontmatter.ID, event)
	if err != nil {
		t.Fatalf("AppendAudit failed: %v", err)
	}

	// Read log back
	events, err := store.ReadAuditLog(dossier.Frontmatter.ID)
	if err != nil {
		t.Fatalf("ReadAuditLog failed: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 audit event, got %d", len(events))
	}
	if events[0].Event != core.AuditEventCreate {
		t.Errorf("expected event %q, got %q", core.AuditEventCreate, events[0].Event)
	}
	if events[0].Actor != "agent:unit-test" {
		t.Errorf("expected actor %q, got %q", "agent:unit-test", events[0].Actor)
	}
}

func TestSanitizeAuthorString(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"Alice", "alice"},
		{"Bob-Smith", "bob-smith"},
		{"user@domain.com", "user-domain-com"},
		{"  Spaces! ", "spaces"},
		{"", "unknown"},
		{"---", "unknown"},
		{"a_b_c", "a-b-c"},
	}
	for _, tc := range tests {
		actual := SanitizeAuthorString(tc.input)
		if actual != tc.expected {
			t.Errorf("SanitizeAuthorString(%q) = %q, expected %q", tc.input, actual, tc.expected)
		}
	}
}

func TestFSStoreAuditLogShardsAndLegacy(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-audit-shards-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	_ = store.Init()

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID:     "dos_audit_shards",
			Name:   "Audit Shards",
			Slug:   "audit-shards",
			Status: core.StatusActive, Priority: core.PriorityHigh,
			CreatedAt: now,
			UpdatedAt: now,
		},
		DistilledState: core.DistilledState{Body: "# Body"},
	}
	_, err = store.Write(dossier, "")
	if err != nil {
		t.Fatalf("write failed: %v", err)
	}

	// 1. Manually write legacy audit.log
	legacyPath := filepath.Join(tempHome, "audit-shards", "audit.log")
	e1 := core.AuditEvent{TS: now.Add(-10 * time.Minute), Event: core.AuditEventCreate, Actor: "legacy"}
	err = AppendAuditLine(legacyPath, e1)
	if err != nil {
		t.Fatalf("failed to write legacy audit: %v", err)
	}
	legacyStatBefore, _ := os.Stat(legacyPath)

	// 2. Write new shards
	e2 := core.AuditEvent{TS: now.Add(-5 * time.Minute), Event: core.AuditEventSave, Author: "Alice"}
	e3 := core.AuditEvent{TS: now.Add(-2 * time.Minute), Event: core.AuditEventSave, Author: "Bob"}

	_ = store.AppendAudit(dossier.Frontmatter.ID, e3) // Write Bob's first to test sorting
	_ = store.AppendAudit(dossier.Frontmatter.ID, e2)

	// 3. Read back
	events, err := store.ReadAuditLog(dossier.Frontmatter.ID)
	if err != nil {
		t.Fatalf("ReadAuditLog failed: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 audit events, got %d", len(events))
	}
	if events[0].Actor != "legacy" || events[1].Author != "Alice" || events[2].Author != "Bob" {
		t.Errorf("unexpected event ordering or missing events: %+v", events)
	}

	// 4. Verify legacy file untouched
	legacyStatAfter, _ := os.Stat(legacyPath)
	if legacyStatBefore.Size() != legacyStatAfter.Size() || legacyStatBefore.ModTime() != legacyStatAfter.ModTime() {
		t.Errorf("legacy audit.log was modified!")
	}
}

func TestFSStoreSessionStash(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-session-stash-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	store := NewFSStore(tempHome)
	_ = store.Init()

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID:     "dos_stash",
			Name:   "Stash",
			Slug:   "dos-stash",
			Status: core.StatusActive, Priority: core.PriorityHigh,
			CreatedAt: now,
			UpdatedAt: now,
		},
		DistilledState: core.DistilledState{Body: "# Body"},
	}
	_, err = store.Write(dossier, "")
	if err != nil {
		t.Fatalf("write failed: %v", err)
	}

	err = store.WriteSessionStash("dos_stash", "Alice@Work", "sess-123", "transcript content here")
	if err != nil {
		t.Fatalf("WriteSessionStash failed: %v", err)
	}

	path := filepath.Join(tempHome, "dos-stash", "sessions", "alice-work", "sess-123.md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Failed to read expected stash file: %v", err)
	}
	if string(b) != "transcript content here" {
		t.Errorf("unexpected content: %s", string(b))
	}
}

type dummySearcher struct{}

func (dummySearcher) Search(ctx context.Context, q string, scope core.SearchScope) ([]core.Hit, error) {
	return nil, nil
}

type dummyTok struct{}

func (dummyTok) Estimate(t string) int { return len(t) }

type dummyHreg struct{}

func (dummyHreg) All() []core.Harness                   { return nil }
func (dummyHreg) Get(name string) (core.Harness, error) { return nil, nil }

type dummyClock struct{ now time.Time }

func (d dummyClock) Now() time.Time { return d.now }

func TestTwoAuthorSimulation(t *testing.T) {
	tempHome, err := os.MkdirTemp("", "dossier-test-two-author-*")
	if err != nil {
		t.Fatalf("failed to create temp home: %v", err)
	}
	defer os.RemoveAll(tempHome)

	fs := NewFSStore(tempHome)
	_ = fs.Init()

	now := time.Now().Truncate(time.Second)
	dossier := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID:     "dos_sim",
			Name:   "Sim",
			Slug:   "dos-sim",
			Status: core.StatusActive, Priority: core.PriorityHigh,
			CreatedAt: now,
			UpdatedAt: now,
		},
		DistilledState: core.DistilledState{Body: "# Start"},
	}
	_, _ = fs.Write(dossier, "")

	cfgAlice := core.Config{DossierHome: tempHome, Author: "Alice"}
	svcAlice := core.NewService(fs, dummySearcher{}, dummyTok{}, dummyHreg{}, dummyClock{now}, cfgAlice, nil)

	cfgBob := core.Config{DossierHome: tempHome, Author: "Bob"}
	svcBob := core.NewService(fs, dummySearcher{}, dummyTok{}, dummyHreg{}, dummyClock{now}, cfgBob, nil)

	_ = fs.SaveSessionBinding(&core.SessionBinding{
		SessionBindingID: "sess-alice",
		DossierID:        "dos_sim",
		Harness:          "test",
		LastSeenRevision: "rev_fake_1",
	})
	_ = fs.SaveSessionBinding(&core.SessionBinding{
		SessionBindingID: "sess-bob",
		DossierID:        "dos_sim",
		Harness:          "test",
		LastSeenRevision: "rev_fake_2",
	})

	ctx := context.Background()
	_, _ = svcAlice.Save(ctx, core.SaveReq{ID: "dos_sim", BaseRevision: "rev_fake_1", DistilledStateMarkdown: "# Alice"})
	_, _ = svcAlice.SessionEnd(ctx, "sess-alice", "", "alice transcript")

	_, _ = svcBob.Save(ctx, core.SaveReq{ID: "dos_sim", BaseRevision: "rev_fake_2", DistilledStateMarkdown: "# Bob"})
	_, _ = svcBob.SessionEnd(ctx, "sess-bob", "", "bob transcript")

	aliceAuditPath := filepath.Join(tempHome, "dos-sim", "audit", "alice.log")
	bobAuditPath := filepath.Join(tempHome, "dos-sim", "audit", "bob.log")
	aliceStashPath := filepath.Join(tempHome, "dos-sim", "sessions", "alice", "sess-alice.md")
	bobStashPath := filepath.Join(tempHome, "dos-sim", "sessions", "bob", "sess-bob.md")

	for _, p := range []string{aliceAuditPath, bobAuditPath, aliceStashPath, bobStashPath} {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			t.Errorf("expected file to exist: %s", p)
		}
	}
}

func TestFSStoreDoneDossiersLiveUnderArchive(t *testing.T) {
	home := t.TempDir()
	store := NewFSStore(home)
	if err := store.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	now := time.Now().Truncate(time.Second)
	d := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_arch", Name: "Archive Me", Slug: "archive-me",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusExecute, Priority: core.PriorityMedium,
		},
		DistilledState: core.DistilledState{Body: "# State\n"},
	}
	rev, err := store.Write(d, "")
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	live := filepath.Join(home, "archive-me", "dossier.md")
	archived := filepath.Join(home, "archive", "archive-me", "dossier.md")
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("live dossier missing: %v", err)
	}

	d.Frontmatter.Status = core.StatusDone
	rev, err = store.Write(d, rev)
	if err != nil {
		t.Fatalf("Write(done) error = %v", err)
	}
	if _, err := os.Stat(archived); err != nil {
		t.Fatalf("archived dossier missing: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(live)); !os.IsNotExist(err) {
		t.Fatalf("live dir still present: %v", err)
	}
	for _, key := range []string{"archive-me", "dos_arch"} {
		if got, _, err := store.Read(key); err != nil || got.Frontmatter.Status != core.StatusDone {
			t.Fatalf("Read(%s) = %v, %v", key, got, err)
		}
	}
	if list, err := store.List("all"); err != nil || len(list) != 1 {
		t.Fatalf("List(all) = %d, %v", len(list), err)
	}

	if _, _, err := store.RenameSlug("dos_arch", "archived-renamed", rev); err != nil {
		t.Fatalf("RenameSlug() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "archive", "archived-renamed", "dossier.md")); err != nil {
		t.Fatalf("rename left archive: %v", err)
	}

	got, rev, err := store.Read("dos_arch")
	if err != nil {
		t.Fatal(err)
	}
	got.Frontmatter.Status = core.StatusExecute
	if _, err := store.Write(got, rev); err != nil {
		t.Fatalf("reopen Write() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "archived-renamed", "dossier.md")); err != nil {
		t.Fatalf("reopened dossier not back at root: %v", err)
	}
}

func TestFSStoreListWorkingFiles(t *testing.T) {
	home := t.TempDir()
	store := NewFSStore(home)
	if err := store.Init(); err != nil {
		t.Fatalf("init: %v", err)
	}
	now := time.Now().Truncate(time.Second)
	d := &core.Dossier{
		Frontmatter: core.Frontmatter{
			ID: "dos_wf", Name: "Working Files", Slug: "working-files",
			CreatedAt: now, UpdatedAt: now, Status: core.StatusActive, Priority: core.PriorityHigh,
		},
		DistilledState: core.DistilledState{Body: "# Working files"},
	}
	if _, err := store.Write(d, ""); err != nil {
		t.Fatalf("write dossier: %v", err)
	}

	files, err := store.ListWorkingFiles("dos_wf")
	if err != nil || len(files) != 0 {
		t.Fatalf("empty files/ = %v, %v; want no files", files, err)
	}

	filesDir := filepath.Join(home, "working-files", "files")
	for rel, content := range map[string]string{
		"deck.pptx":        "binary\x00data",
		"site/index.html":  "<html></html>",
		".hidden":          "skip",
		".cache/skip.json": "{}",
	} {
		path := filepath.Join(filesDir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	files, err = store.ListWorkingFiles("dos_wf")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	if want := "files/deck.pptx,files/site/index.html"; strings.Join(got, ",") != want {
		t.Fatalf("paths = %v, want %s", got, want)
	}
	if files[0].Size != int64(len("binary\x00data")) {
		t.Errorf("size = %d", files[0].Size)
	}

	if _, err := store.ListWorkingFiles("dos_missing"); err == nil {
		t.Error("expected an error for an unknown dossier")
	}
}
