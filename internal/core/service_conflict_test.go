package core

import (
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"
)

type fakeSyncConflictStore struct {
	*localFakeStore
	files map[string][]byte
}

func (s *fakeSyncConflictStore) ReadSyncConflictFile(path string) ([]byte, error) {
	content, ok := s.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return content, nil
}
func (s *fakeSyncConflictStore) WriteSyncConflictFile(path string, content []byte) error {
	s.files[path] = append([]byte(nil), content...)
	return nil
}
func (s *fakeSyncConflictStore) RemoveSyncConflictFile(path string) error {
	delete(s.files, path)
	return nil
}

type sharedFileReportSyncer struct{ report SyncReport }

func (s sharedFileReportSyncer) Sync(context.Context) (SyncReport, error)       { return s.report, nil }
func (sharedFileReportSyncer) Status(context.Context) (SyncStatus, error)       { return SyncStatus{}, nil }
func (sharedFileReportSyncer) CheckRemoteEmpty(context.Context, string) error   { return nil }
func (sharedFileReportSyncer) Create(context.Context, string, string) error     { return nil }
func (sharedFileReportSyncer) Clone(context.Context, string, string, int) error { return nil }

func TestSyncRoutesRootSharedFileConflict(t *testing.T) {
	store := &rosterTestStore{localFakeStore: newLocalFakeStore()}
	service := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{}, Config{Author: "alice"}, sharedFileReportSyncer{report: SyncReport{Conflicts: []SyncConflict{{Path: "team-audit/alice.log", LocalContent: []byte("local"), RemoteContent: []byte("remote")}}}})
	if _, err := service.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.conflicts) != 1 {
		t.Fatalf("root shared-file conflicts = %+v", store.conflicts)
	}
	var conflict *Conflict
	for _, item := range store.conflicts {
		conflict = item
	}
	if conflict.DossierID != SyncFileConflictID || conflict.Kind != "sync_concurrent_file_edit" || conflict.Path != "team-audit/alice.log" || conflict.RejectedBody != "local" {
		t.Fatalf("stored conflict = %+v", conflict)
	}
}

func TestSyncFileConflictDetailAndRestore(t *testing.T) {
	store := &fakeSyncConflictStore{localFakeStore: newLocalFakeStore(), files: map[string][]byte{"topic/files/shared.txt": []byte("shared")}}
	store.conflicts["conf_file"] = &Conflict{ID: "conf_file", DossierID: "dos_fake_id", Kind: "sync_concurrent_file_edit", Path: "topic/files/shared.txt", RejectedBody: "mine", TS: time.Now()}
	svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{}, Config{Author: "alice"}, nil)
	detail, err := svc.ConflictDetail(context.Background(), "conf_file")
	if err != nil || detail.Shared != "shared" || detail.Mine != "mine" || detail.DossierSlug != "topic/files/shared.txt" {
		t.Fatalf("file conflict detail = %+v, err=%v", detail, err)
	}
	if _, err := svc.ResolveConflict(context.Background(), ResolveConflictReq{ConflictID: "conf_file", Choice: ConflictChoiceRestoreMine}); err != nil {
		t.Fatal(err)
	}
	if got := string(store.files["topic/files/shared.txt"]); got != "mine" {
		t.Fatalf("restored content = %q", got)
	}
	if store.resolvedConflicts["conf_file"].Path != "topic/files/shared.txt" {
		t.Fatal("file conflict was not archived with its path")
	}
}

func TestSyncFileConflictRestoresBinaryBytes(t *testing.T) {
	store := &fakeSyncConflictStore{localFakeStore: newLocalFakeStore(), files: map[string][]byte{"topic/files/blob.bin": {0, 1, 2}}}
	store.conflicts["conf_binary"] = &Conflict{ID: "conf_binary", DossierID: "dos_fake_id", Kind: "sync_concurrent_file_edit", Path: "topic/files/blob.bin", RejectedEncoding: "base64", RejectedBody: base64.StdEncoding.EncodeToString([]byte{3, 4, 5})}
	svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{}, Config{}, nil)
	if _, err := svc.ResolveConflict(context.Background(), ResolveConflictReq{ConflictID: "conf_binary", Choice: ConflictChoiceRestoreMine}); err != nil {
		t.Fatal(err)
	}
	if got := store.files["topic/files/blob.bin"]; string(got) != string([]byte{3, 4, 5}) {
		t.Fatalf("restored bytes = %v", got)
	}
}

func TestConflictDetailUsesCurrentSharedBody(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := newLocalFakeStore()
	store.dossiers["dos_detail"] = &Dossier{
		Frontmatter:    Frontmatter{ID: "dos_detail", Name: "Detail", Slug: "detail", Status: StatusSpark, Priority: PriorityMedium},
		DistilledState: DistilledState{Body: "shared old\n"},
	}
	store.conflicts["conf_detail"] = &Conflict{
		ID: "conf_detail", DossierID: "dos_detail", Kind: "merge_conflict", TS: now,
		RejectedBody: "mine\n", DiffAgainstCurrent: "stale diff",
	}
	svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{now: now}, Config{}, nil)

	cases := []struct {
		name       string
		body       string
		wantShared string
		wantDiff   string
	}{
		{"initial", "shared old\n", "shared old\n", "- shared old\n+ mine\n  "},
		{"moved shared body", "shared current\n", "shared current\n", "- shared current\n+ mine\n  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store.dossiers["dos_detail"].DistilledState.Body = tc.body
			detail, err := svc.ConflictDetail(context.Background(), "conf_detail")
			if err != nil {
				t.Fatalf("ConflictDetail: %v", err)
			}
			if detail.DossierName != "Detail" || detail.DossierSlug != "detail" || detail.Shared != tc.wantShared || detail.Mine != "mine\n" {
				t.Fatalf("detail = %+v", detail)
			}
			if detail.Diff != tc.wantDiff {
				t.Fatalf("diff = %q, want %q", detail.Diff, tc.wantDiff)
			}
		})
	}
}

func TestConflictDetailNotFoundCases(t *testing.T) {
	cases := []struct {
		name       string
		conflictID string
		setup      func(*localFakeStore)
	}{
		{name: "unknown conflict", conflictID: "missing"},
		{name: "missing dossier", conflictID: "conf_missing", setup: func(store *localFakeStore) {
			store.conflicts["conf_missing"] = &Conflict{ID: "conf_missing", DossierID: "gone", RejectedBody: "mine"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newLocalFakeStore()
			if tc.setup != nil {
				tc.setup(store)
			}
			svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{}, Config{}, nil)
			_, err := svc.ConflictDetail(context.Background(), tc.conflictID)
			if err == nil {
				t.Fatal("ConflictDetail unexpectedly succeeded")
			}
			var domainErr *DomainError
			if !errors.As(err, &domainErr) || domainErr.Code != ErrNotFound {
				t.Fatalf("error = %T %v, want not_found", err, err)
			}
		})
	}
}

func TestResolveConflictChoices(t *testing.T) {
	choices := []struct {
		name string
		want string
	}{
		{ConflictChoiceKeepShared, "shared"},
		{ConflictChoiceRestoreMine, "mine\n"},
		{ConflictChoiceKeepBoth, "shared\n\n## Unresolved disagreement (conflict conf_test)\n\nThe version below was preserved from a concurrent edit on 2026-01-02 03:04:05; reconcile and remove this section.\n\nmine\n"},
	}
	for _, tc := range choices {
		t.Run(tc.name, func(t *testing.T) {
			store := newLocalFakeStore()
			now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			store.dossiers["dos_test"] = &Dossier{
				Frontmatter:    Frontmatter{ID: "dos_test", Name: "Test", Slug: "test", Status: StatusSpark, Priority: PriorityMedium},
				DistilledState: DistilledState{Body: "shared"},
			}
			store.revisions["dos_test"] = "rev_current"
			store.conflicts["conf_test"] = &Conflict{ID: "conf_test", DossierID: "dos_test", TS: now, RejectedBody: "mine"}
			svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{now: now}, Config{DossierHome: "/tmp", Author: "Alice"}, nil)

			_, err := svc.ResolveConflict(context.Background(), ResolveConflictReq{ConflictID: "conf_test", Choice: tc.name})
			if err != nil {
				t.Fatalf("ResolveConflict: %v", err)
			}
			if _, ok := store.conflicts["conf_test"]; ok {
				t.Fatal("active conflict still present")
			}
			if _, ok := store.resolvedConflicts["conf_test"]; !ok {
				t.Fatal("resolved conflict was not archived by fake store")
			}
			if got := store.dossiers["dos_test"].DistilledState.Body; got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
			var resolved *AuditEvent
			for i := range store.audits["dos_test"] {
				if store.audits["dos_test"][i].Event == AuditEventConflictResolved {
					resolved = &store.audits["dos_test"][i]
				}
			}
			if resolved == nil || resolved.Author != "Alice" || !strings.Contains(resolved.Message, tc.name) {
				t.Fatalf("resolution audit = %+v", resolved)
			}
			active, err := svc.ListConflicts(context.Background())
			if err != nil || len(active) != 0 {
				t.Fatalf("ListConflicts = %v, %v", active, err)
			}
		})
	}
}

func TestRosterConflictDetailAndResolutions(t *testing.T) {
	choices := []string{ConflictChoiceKeepShared, ConflictChoiceRestoreMine, ConflictChoiceKeepBoth}
	for _, choice := range choices {
		t.Run(choice, func(t *testing.T) {
			store := &rosterTestStore{
				localFakeStore: newLocalFakeStore(),
				roster: Roster{Manager: "alice", Members: map[string]string{
					"alice": "Alice", "bob": "Bob",
				}, Former: map[string]string{}},
			}
			store.conflicts["conf_roster"] = &Conflict{
				ID: "conf_roster", DossierID: RosterConflictDossierID,
				Kind: "sync_concurrent_roster_edit", RejectedBody: "manager: alice\nmembers:\n  alice: Alice\n  bob: Bobby\n  carol: Carol\nformer:\n  dave: Dave\n",
			}
			svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{}, Config{Author: "reviewer"}, nil)
			detail, err := svc.ConflictDetail(context.Background(), "conf_roster")
			if err != nil || detail.DossierName != "Team roster" || !strings.Contains(detail.Shared, "bob: Bob") || !strings.Contains(detail.Mine, "bob: Bobby") {
				t.Fatalf("roster detail = %+v, err=%v", detail, err)
			}
			result, err := svc.ResolveConflict(context.Background(), ResolveConflictReq{ConflictID: "conf_roster", Choice: choice})
			if err != nil {
				t.Fatalf("ResolveConflict: %v", err)
			}
			if _, ok := store.conflicts["conf_roster"]; ok {
				t.Fatal("roster conflict was not archived")
			}
			resolved, ok := store.resolvedConflicts["conf_roster"]
			if !ok || resolved.Choice != choice || resolved.ResolvedBy != "reviewer" {
				t.Fatalf("resolved roster conflict = %+v", resolved)
			}
			switch choice {
			case ConflictChoiceKeepShared:
				if store.roster.Members["bob"] != "Bob" || len(result.Warnings) != 0 {
					t.Fatalf("keep shared roster/result = %+v, %+v", store.roster, result)
				}
			case ConflictChoiceRestoreMine:
				if store.roster.Members["bob"] != "Bobby" || store.roster.Members["carol"] != "Carol" {
					t.Fatalf("restore mine roster = %+v", store.roster)
				}
			case ConflictChoiceKeepBoth:
				if store.roster.Members["bob"] != "Bob" || store.roster.Members["carol"] != "Carol" || store.roster.Former["dave"] != "Dave" || len(result.Warnings) != 1 || !strings.Contains(string(result.Warnings[0]), "bob") {
					t.Fatalf("keep both roster/result = %+v, %+v", store.roster, result)
				}
			}
		})
	}
}

func TestResolveConflictRejectsInvalidChoiceBeforeLookup(t *testing.T) {
	store := newLocalFakeStore()
	svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{}, Config{}, nil)
	_, err := svc.ResolveConflict(context.Background(), ResolveConflictReq{ConflictID: "missing", Choice: "nope"})
	if err == nil || !strings.Contains(err.Error(), "keep_shared") {
		t.Fatalf("invalid choice error = %v", err)
	}
}

func TestResolveConflictMissingDossierDoesNotArchive(t *testing.T) {
	store := newLocalFakeStore()
	store.conflicts["conf_missing"] = &Conflict{ID: "conf_missing", DossierID: "dos_missing", RejectedBody: "mine"}
	svc := NewService(store, &mockSearcher{}, &mockTokenizer{}, &mockHarnessRegistry{}, &mockClock{}, Config{}, nil)
	_, err := svc.ResolveConflict(context.Background(), ResolveConflictReq{ConflictID: "conf_missing", Choice: ConflictChoiceKeepShared})
	if err == nil {
		t.Fatal("missing dossier unexpectedly resolved")
	}
	if domainErr, ok := err.(*DomainError); !ok || domainErr.Code != ErrNotFound {
		t.Fatalf("error = %T %v, want not_found", err, err)
	}
	if _, ok := store.conflicts["conf_missing"]; !ok {
		t.Fatal("missing-dossier conflict was moved")
	}
}
