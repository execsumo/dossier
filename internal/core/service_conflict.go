package core

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	ConflictChoiceKeepShared  = "keep_shared"
	ConflictChoiceRestoreMine = "restore_mine"
	ConflictChoiceKeepBoth    = "keep_both"
)

type ResolveConflictReq struct {
	Actor      string
	ConflictID string
	Choice     string
	Author     string
}

// ListConflicts returns unresolved conflicts only; the store owns the archive
// boundary and therefore never exposes conflicts moved under resolved/.
func (s *Service) ListConflicts(ctx context.Context) ([]Conflict, error) {
	return s.store.ListConflicts()
}

// ConflictDetail reads the current shared body and computes a fresh diff
// against the preserved proposal. Resolved or unknown conflicts, and conflicts
// whose dossier no longer exists, all return the typed not_found error.
func (s *Service) ConflictDetail(ctx context.Context, conflictID string) (ConflictDetail, error) {
	conflict, err := s.store.ReadConflict(conflictID)
	if err != nil {
		return ConflictDetail{}, err
	}
	if conflict.Kind == "sync_concurrent_roster_edit" || conflict.DossierID == RosterConflictDossierID {
		rosterStore, ok := s.store.(RosterConflictStore)
		if !ok {
			return ConflictDetail{}, NewError(ErrNotFound, "team roster conflict storage is not available")
		}
		shared := ""
		if conflict.SharedDeleted {
			shared = "[team roster deleted in shared version]"
		} else {
			var err error
			shared, err = rosterStore.ReadRosterYAML()
			if err != nil {
				return ConflictDetail{}, err
			}
		}
		mine := conflict.RejectedBody
		if conflict.RejectedDeleted {
			mine = "[team roster deleted in preserved version]"
		}
		diff := GenerateUnifiedDiff(shared, mine)
		currentConflict := *conflict
		currentConflict.DiffAgainstCurrent = diff
		return ConflictDetail{
			Conflict:    currentConflict,
			DossierName: "Team roster",
			DossierSlug: "team",
			Shared:      shared,
			Mine:        mine,
			Diff:        diff,
		}, nil
	}
	if conflict.Kind == "sync_concurrent_file_edit" && conflict.Path != "" {
		files, ok := s.store.(SyncConflictFileStore)
		if !ok {
			return ConflictDetail{}, NewError(ErrNotFound, "sync conflict file storage is unavailable")
		}
		shared := ""
		if !conflict.SharedDeleted {
			content, readErr := files.ReadSyncConflictFile(conflict.Path)
			if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
				return ConflictDetail{}, readErr
			}
			if utf8.Valid(content) {
				shared = string(content)
			} else {
				shared = fmt.Sprintf("[binary file; active version is %d bytes]", len(content))
			}
		}
		if conflict.SharedDeleted {
			shared = "[file deleted in shared version]"
		}
		mine := conflict.RejectedBody
		if conflict.RejectedEncoding == "base64" {
			mine = "[binary file; preserved version is base64 encoded]"
		}
		if conflict.RejectedDeleted {
			mine = "[file deleted in preserved version]"
		}
		diff := GenerateUnifiedDiff(shared, mine)
		currentConflict := *conflict
		currentConflict.DiffAgainstCurrent = diff
		return ConflictDetail{Conflict: currentConflict, DossierName: "Shared file", DossierSlug: conflict.Path, Shared: shared, Mine: mine, Diff: diff}, nil
	}
	dossier, _, err := s.store.Read(conflict.DossierID)
	if err != nil {
		var domainErr *DomainError
		if errors.As(err, &domainErr) && domainErr.Code == ErrNotFound {
			return ConflictDetail{}, domainErr
		}
		return ConflictDetail{}, WrapError(ErrNotFound, "conflict dossier not found", err)
	}
	shared := dossier.DistilledState.Body
	diff := GenerateUnifiedDiff(shared, conflict.RejectedBody)
	currentConflict := *conflict
	currentConflict.DiffAgainstCurrent = diff
	return ConflictDetail{
		Conflict:    currentConflict,
		DossierName: dossier.Frontmatter.Name,
		DossierSlug: dossier.Frontmatter.Slug,
		Shared:      shared,
		Mine:        conflict.RejectedBody,
		Diff:        diff,
	}, nil
}

// ResolveConflict applies one explicit choice, then archives the conflict.
// Choice validation deliberately happens before reading anything so malformed
// requests cannot produce partial reads or writes.
func (s *Service) ResolveConflict(ctx context.Context, req ResolveConflictReq) (Result, error) {
	if req.Choice != ConflictChoiceKeepShared && req.Choice != ConflictChoiceRestoreMine && req.Choice != ConflictChoiceKeepBoth {
		return Result{OK: false}, NewError(ErrInvalidFrontmatter,
			"invalid conflict choice: must be keep_shared, restore_mine, or keep_both")
	}

	actorIdentity := req.Author
	if actorIdentity == "" {
		actorIdentity = s.cfg.Author
	}
	actor := NormalizeActor(req.Actor, actorIdentity)
	if err := ValidateActor(actor); err != nil {
		return Result{OK: false}, NewError(ErrInvalidFrontmatter, err.Error())
	}
	conflict, err := s.store.ReadConflict(req.ConflictID)
	if err != nil {
		return Result{OK: false}, err
	}
	if conflict.Kind == "agent_proposal" {
		if err := Authorize(actor, "accept_agent_proposal"); err != nil {
			return Result{OK: false}, NewError(ErrInvalidFrontmatter, err.Error())
		}
	}
	if conflict.Kind == "sync_concurrent_roster_edit" || conflict.DossierID == RosterConflictDossierID {
		if err := Authorize(actor, "team_admin"); err != nil {
			return Result{OK: false}, NewError(ErrInvalidFrontmatter, err.Error())
		}
		req.Actor = actor
		return s.resolveRosterConflict(conflict, req)
	}
	if conflict.Kind == "sync_concurrent_file_edit" && conflict.Path != "" {
		return s.resolveSyncFileConflict(conflict, req, actor)
	}

	dossier, currentRevision, err := s.store.Read(conflict.DossierID)
	if err != nil {
		var domainErr *DomainError
		if errors.As(err, &domainErr) && domainErr.Code == ErrNotFound {
			return Result{OK: false}, domainErr
		}
		return Result{OK: false}, WrapError(ErrNotFound, "conflict dossier not found", err)
	}

	var result Result
	switch req.Choice {
	case ConflictChoiceKeepShared:
		result = Result{OK: true, Data: currentRevision}
	case ConflictChoiceRestoreMine:
		restoredBody := conflict.RejectedBody
		if !strings.HasSuffix(restoredBody, "\n") {
			restoredBody += "\n"
		}
		result, err = s.Save(ctx, SaveReq{
			Actor:                  actor,
			ID:                     dossier.Frontmatter.ID,
			BaseRevision:           currentRevision,
			DistilledStateMarkdown: restoredBody,
		})
	case ConflictChoiceKeepBoth:
		body := fmt.Sprintf("%s\n\n## Unresolved disagreement (conflict %s)\n\nThe version below was preserved from a concurrent edit on %s; reconcile and remove this section.\n\n%s\n",
			dossier.DistilledState.Body,
			conflict.ID,
			conflict.TS.Format("2006-01-02 15:04:05"),
			conflict.RejectedBody,
		)
		result, err = s.Save(ctx, SaveReq{
			Actor:                  actor,
			ID:                     dossier.Frontmatter.ID,
			BaseRevision:           currentRevision,
			DistilledStateMarkdown: body,
		})
	}
	if err != nil {
		return Result{OK: false}, err
	}

	author := req.Author
	if author == "" {
		author = s.cfg.Author
	}
	now := s.clock.Now()
	conflict.ResolvedAt = &now
	conflict.ResolvedBy = author
	conflict.Choice = req.Choice
	if err := s.store.ResolveConflict(conflict.ID, conflict); err != nil {
		return Result{OK: false}, err
	}
	if err := s.store.AppendAudit(conflict.DossierID, AuditEvent{
		TS:             now,
		Event:          AuditEventConflictResolved,
		Actor:          actor,
		Author:         author,
		DossierID:      conflict.DossierID,
		BeforeRevision: string(currentRevision),
		AfterRevision:  revisionFromResult(result, currentRevision),
		Message:        fmt.Sprintf("Resolved conflict %s with %s", conflict.ID, req.Choice),
	}); err != nil {
		return Result{OK: false}, err
	}
	return result, nil
}

func (s *Service) resolveRosterConflict(conflict *Conflict, req ResolveConflictReq) (Result, error) {
	rosterStore, ok := s.store.(RosterConflictStore)
	if !ok {
		return Result{OK: false}, NewError(ErrNotFound, "team roster conflict storage is not available")
	}
	shared, err := rosterStore.ReadRoster()
	if err != nil {
		return Result{OK: false}, err
	}
	if shared == nil {
		shared = &Roster{}
	}
	shared.normalize()

	var resolved Roster
	var warnings []Warning
	rosterChanged := req.Choice != ConflictChoiceKeepShared
	switch req.Choice {
	case ConflictChoiceKeepShared:
		resolved = *shared
	case ConflictChoiceRestoreMine:
		if conflict.RejectedDeleted {
			files, ok := s.store.(SyncConflictFileStore)
			if !ok {
				return Result{OK: false}, NewError(ErrNotFound, "sync conflict file storage is unavailable")
			}
			if err := files.RemoveSyncConflictFile("team.yaml"); err != nil {
				return Result{OK: false}, err
			}
		} else {
			decoded, decodeErr := rosterStore.DecodeRosterYAML(conflict.RejectedBody)
			if decodeErr != nil {
				return Result{OK: false}, fmt.Errorf("restore team roster: %w", decodeErr)
			}
			resolved = *decoded
			if err := rosterStore.WriteRoster(&resolved); err != nil {
				return Result{OK: false}, err
			}
		}
	case ConflictChoiceKeepBoth:
		mine, decodeErr := rosterStore.DecodeRosterYAML(conflict.RejectedBody)
		if decodeErr != nil {
			return Result{OK: false}, fmt.Errorf("merge team roster: %w", decodeErr)
		}
		resolved, warnings = unionRosters(*shared, *mine)
		if err := rosterStore.WriteRoster(&resolved); err != nil {
			return Result{OK: false}, err
		}
	}

	author := req.Author
	if author == "" {
		author = s.cfg.Author
	}
	now := s.clock.Now()
	conflict.ResolvedAt = &now
	conflict.ResolvedBy = author
	conflict.Choice = req.Choice
	// There is no dossier to receive an audit shard for a root team.yaml
	// conflict; the archived conflict frontmatter is the resolution audit.
	actor := NormalizeActor(req.Actor, author)
	if err := s.appendTeamAudit(actor, "team_roster_conflict_resolved", fmt.Sprintf("Resolved team roster conflict %s with %s.", conflict.ID, req.Choice)); err != nil {
		if rosterChanged {
			if rollbackErr := rosterStore.WriteRoster(shared); rollbackErr != nil {
				return Result{OK: false}, fmt.Errorf("roster conflict audit failed (%v) and roster rollback failed: %w", err, rollbackErr)
			}
		}
		return Result{OK: false}, err
	}
	if err := s.store.ResolveConflict(conflict.ID, conflict); err != nil {
		return Result{OK: false}, err
	}
	return Result{OK: true, Data: resolved, Warnings: warnings}, nil
}

func (s *Service) resolveSyncFileConflict(conflict *Conflict, req ResolveConflictReq, actor string) (Result, error) {
	files, ok := s.store.(SyncConflictFileStore)
	if !ok {
		return Result{OK: false}, NewError(ErrNotFound, "sync conflict file storage is unavailable")
	}
	before, readErr := files.ReadSyncConflictFile(conflict.Path)
	beforeExists := readErr == nil
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		return Result{OK: false}, readErr
	}

	if req.Choice == ConflictChoiceRestoreMine {
		var err error
		if conflict.RejectedDeleted {
			err = files.RemoveSyncConflictFile(conflict.Path)
		} else {
			content := []byte(conflict.RejectedBody)
			if conflict.RejectedEncoding == "base64" {
				content, err = base64.StdEncoding.DecodeString(conflict.RejectedBody)
				if err != nil {
					return Result{OK: false}, fmt.Errorf("decode preserved conflict bytes: %w", err)
				}
			}
			err = files.WriteSyncConflictFile(conflict.Path, content)
		}
		if err != nil {
			return Result{OK: false}, err
		}
	}

	author := req.Author
	if author == "" {
		author = s.cfg.Author
	}
	now := s.clock.Now()
	conflict.ResolvedAt, conflict.ResolvedBy, conflict.Choice = &now, author, req.Choice
	message := fmt.Sprintf("Resolved shared-file conflict %s on %s with %s", conflict.ID, conflict.Path, req.Choice)
	rollback := func() {
		if req.Choice != ConflictChoiceRestoreMine {
			return
		}
		if beforeExists {
			_ = files.WriteSyncConflictFile(conflict.Path, before)
		} else {
			_ = files.RemoveSyncConflictFile(conflict.Path)
		}
	}
	var auditErr error
	if conflict.DossierID == SyncFileConflictID {
		auditErr = s.appendTeamAudit(actor, AuditEventConflictResolved, message)
	} else {
		auditErr = s.store.AppendAudit(conflict.DossierID, AuditEvent{TS: now, Event: AuditEventConflictResolved, Actor: actor, Author: author, DossierID: conflict.DossierID, Message: message})
	}
	if auditErr != nil {
		rollback()
		return Result{OK: false}, auditErr
	}
	if err := s.store.ResolveConflict(conflict.ID, conflict); err != nil {
		rollback()
		return Result{OK: false}, err
	}
	return Result{OK: true, Data: map[string]any{"path": conflict.Path, "choice": req.Choice}}, nil
}

func unionRosters(shared, mine Roster) (Roster, []Warning) {
	shared.normalize()
	mine.normalize()
	merged := Roster{
		Manager: NormalizeUsername(shared.Manager),
		Members: map[string]string{},
		Former:  map[string]string{},
		Kinds:   map[string]string{},
	}
	if merged.Manager == "" {
		merged.Manager = NormalizeUsername(mine.Manager)
	}

	sharedNames := make(map[string]string, len(shared.Members)+len(shared.Former))
	addShared := func(source map[string]string, target map[string]string) {
		for username, displayName := range source {
			normalized := NormalizeUsername(username)
			if normalized == "" {
				continue
			}
			if _, exists := sharedNames[normalized]; exists {
				continue
			}
			target[normalized] = displayName
			if kind := shared.Kind(normalized); kind == "agent" {
				merged.Kinds[normalized] = kind
			}
			sharedNames[normalized] = displayName
		}
	}
	addShared(shared.Members, merged.Members)
	addShared(shared.Former, merged.Former)

	var clashes []string
	clashSeen := map[string]bool{}
	addMine := func(source map[string]string, target map[string]string) {
		for username, displayName := range source {
			normalized := NormalizeUsername(username)
			if normalized == "" {
				continue
			}
			if sharedName, exists := sharedNames[normalized]; exists {
				if !strings.EqualFold(strings.TrimSpace(sharedName), strings.TrimSpace(displayName)) && !clashSeen[normalized] {
					clashSeen[normalized] = true
					clashes = append(clashes, fmt.Sprintf("roster display-name clash for %s: shared %q wins over preserved %q", normalized, sharedName, displayName))
				}
				continue
			}
			if _, exists := merged.Members[normalized]; exists {
				continue
			}
			if _, exists := merged.Former[normalized]; exists {
				continue
			}
			target[normalized] = displayName
			if kind := mine.Kind(normalized); kind == "agent" {
				merged.Kinds[normalized] = kind
			}
		}
	}
	addMine(mine.Members, merged.Members)
	addMine(mine.Former, merged.Former)
	sort.Strings(clashes)
	warnings := make([]Warning, len(clashes))
	for i, clash := range clashes {
		warnings[i] = Warning(clash)
	}
	return merged, warnings
}

func revisionFromResult(result Result, fallback Revision) string {
	if revision, ok := result.Data.(Revision); ok {
		return string(revision)
	}
	return string(fallback)
}
