package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type SaveReq struct {
	Actor                  string
	ID                     string
	BaseRevision           Revision
	DistilledStateMarkdown string
	FrontmatterUpdates     map[string]any
	Artifacts              []Artifact
	SessionID              string
}

// GenerateUnifiedDiff produces a line-by-line diff of two strings using LCS.
func GenerateUnifiedDiff(a, b string) string {
	aLines := strings.Split(strings.ReplaceAll(a, "\r\n", "\n"), "\n")
	bLines := strings.Split(strings.ReplaceAll(b, "\r\n", "\n"), "\n")

	n := len(aLines)
	m := len(bLines)

	if n*m > 10000000 {
		return fmt.Sprintf("--- Diff too large to compute for files of %d and %d lines ---\n\n(See Rejected Proposal for the attempted body)", n, m)
	}

	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}

	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			if aLines[i-1] == bLines[j-1] {
				dp[i][j] = dp[i-1][j-1] + 1
			} else {
				if dp[i-1][j] > dp[i][j-1] {
					dp[i][j] = dp[i-1][j]
				} else {
					dp[i][j] = dp[i][j-1]
				}
			}
		}
	}

	var diff []string
	i, j := n, m
	for i > 0 || j > 0 {
		if i > 0 && j > 0 && aLines[i-1] == bLines[j-1] {
			diff = append(diff, "  "+aLines[i-1])
			i--
			j--
		} else if j > 0 && (i == 0 || dp[i][j-1] >= dp[i-1][j]) {
			diff = append(diff, "+ "+bLines[j-1])
			j--
		} else if i > 0 && (j == 0 || dp[i-1][j] >= dp[i][j-1]) {
			diff = append(diff, "- "+aLines[i-1])
			i--
		}
	}

	for l, r := 0, len(diff)-1; l < r; l, r = l+1, r-1 {
		diff[l], diff[r] = diff[r], diff[l]
	}

	return strings.Join(diff, "\n")
}

func getFMField(fm Frontmatter, field string) any {
	switch field {
	case "name":
		return fm.Name
	case "description":
		return fm.Description
	case "status":
		return string(fm.Status)
	case "lead":
		return fm.Lead
	case "interfaces":
		return strings.Join(fm.Interfaces, "|||")
	case "next_action":
		return fm.NextAction
	case "priority":
		return string(fm.Priority)
	case "due_date":
		return fm.DueDate
	case "repos":
		return strings.Join(fm.Repos, "|||")
	case "attention":
		if fm.Attention == nil {
			return ""
		}
		return fmt.Sprintf("%s|%s|%s|%s", fm.Attention.Level, fm.Attention.Summary, fm.Attention.Since.Format(time.RFC3339Nano), fm.Attention.By)
	default:
		return nil
	}
}

func applyFrontmatterUpdates(d *Dossier, updates map[string]any) {
	if val, ok := updates["name"]; ok {
		if strVal, ok := val.(string); ok {
			d.Frontmatter.Name = strVal
		}
	}
	if val, ok := updates["description"]; ok {
		if strVal, ok := val.(string); ok {
			d.Frontmatter.Description = strVal
		}
	}
	if val, ok := updates["status"]; ok {
		if strVal, ok := val.(string); ok {
			d.Frontmatter.Status = NormalizeStatus(Status(strVal))
		}
	}
	if val, ok := updates["lead"]; ok {
		if strVal, ok := val.(string); ok {
			d.Frontmatter.Lead = strVal
		}
	}
	if val, ok := updates["interfaces"]; ok {
		d.Frontmatter.Interfaces = interfaceNamesFromValue(val)
	}
	if val, ok := updates["next_action"]; ok {
		if strVal, ok := val.(string); ok {
			d.Frontmatter.NextAction = strVal
		}
	}
	if val, ok := updates["priority"]; ok {
		if strVal, ok := val.(string); ok {
			d.Frontmatter.Priority = Priority(strVal)
		}
	}
	if val, ok := updates["due_date"]; ok {
		if strVal, ok := val.(string); ok {
			d.Frontmatter.DueDate = strVal
		}
	}
	if val, ok := updates["repos"]; ok {
		// Normalized and checked in validateConfiguredFrontmatterUpdates.
		repos, _ := strictStringSlice(val)
		if normalized, err := NormalizeRepoList(repos); err == nil {
			d.Frontmatter.Repos = normalized
		}
	}
	if val, ok := updates["attention"]; ok {
		attention, _ := attentionFromValue(val)
		if attention == nil || attention.Level == "none" {
			d.Frontmatter.Attention = nil
		} else {
			d.Frontmatter.Attention = attention
		}
	}
}

func attentionFromValue(value any) (*Attention, bool) {
	if value == nil {
		return nil, true
	}
	if attention, ok := value.(*Attention); ok {
		return attention, true
	}
	if attention, ok := value.(Attention); ok {
		return &attention, true
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var attention Attention
	if err := json.Unmarshal(data, &attention); err != nil {
		return nil, false
	}
	return &attention, true
}

func interfaceNamesFromValue(value any) []string {
	var names []string
	switch values := value.(type) {
	case []string:
		names = append(names, values...)
	case []any:
		for _, value := range values {
			if name, ok := value.(string); ok {
				names = append(names, name)
			}
		}
	}
	return names
}

func configuredValueAllowed(value string, allowed []string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func strictStringSlice(value any) ([]string, bool) {
	switch values := value.(type) {
	case []string:
		return append([]string{}, values...), true
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			name, ok := value.(string)
			if !ok {
				return nil, false
			}
			result = append(result, name)
		}
		return result, true
	default:
		return nil, false
	}
}

func updatesStatusDone(updates map[string]any) bool {
	status, ok := updates["status"].(string)
	return ok && NormalizeStatus(Status(status)) == StatusDone
}

func (s *Service) validateConfiguredFrontmatterUpdates(updates map[string]any) error {
	if updates == nil {
		return nil
	}
	roster, hasRoster := s.currentRoster()
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	if value, ok := updates["interfaces"]; ok {
		names, valid := strictStringSlice(value)
		if !valid {
			return fmt.Errorf("interfaces must be a list of strings")
		}
		for _, name := range names {
			if !configuredValueAllowed(name, s.cfg.Interfaces) {
				return fmt.Errorf("invalid interface: %q (configure available values in config.yaml)", name)
			}
		}
	}
	if value, ok := updates["repos"]; ok {
		repos, valid := strictStringSlice(value)
		if !valid {
			return fmt.Errorf("repos must be a list of strings")
		}
		normalized, err := NormalizeRepoList(repos)
		if err != nil {
			return err
		}
		updates["repos"] = normalized
	}
	if value, ok := updates["attention"]; ok {
		attention, valid := attentionFromValue(value)
		if !valid {
			return fmt.Errorf("attention must include level and summary; use null to clear")
		}
		if attention != nil {
			if attention.Level != "none" && attention.Level != "fyi" && attention.Level != "decide" && attention.Level != "blocked" {
				return fmt.Errorf("attention.level must be none, fyi, decide, or blocked")
			}
			if utf8.RuneCountInString(attention.Summary) > 140 {
				return fmt.Errorf("attention.summary must be at most 140 characters")
			}
		}
	}
	if value, ok := updates["lead"]; ok {
		lead, valid := value.(string)
		if !valid {
			return fmt.Errorf("lead must be a string")
		}
		if lead != "" {
			if hasRoster {
				if !roster.Has(lead) {
					return fmt.Errorf("invalid lead: %q (choose a current team member)", lead)
				}
			} else if len(s.cfg.Leads) > 0 && !configuredValueAllowed(lead, s.cfg.Leads) {
				return fmt.Errorf("invalid lead: %q (configure available values in config.yaml)", lead)
			}
		}
	}
	return nil
}

// describeFrontmatterChanges returns a human-readable, audit-friendly summary of
// which frontmatter fields changed between before and after.
func describeFrontmatterChanges(before, after Frontmatter) string {
	var parts []string
	add := func(field, oldVal, newVal string) {
		if oldVal != newVal {
			parts = append(parts, fmt.Sprintf("%s %q→%q", field, oldVal, newVal))
		}
	}
	add("name", before.Name, after.Name)
	add("description", before.Description, after.Description)
	add("status", string(before.Status), string(after.Status))
	add("lead", before.Lead, after.Lead)
	if strings.Join(before.Interfaces, "|||") != strings.Join(after.Interfaces, "|||") {
		parts = append(parts, fmt.Sprintf("interfaces %q→%q", strings.Join(before.Interfaces, ", "), strings.Join(after.Interfaces, ", ")))
	}
	add("next_action", before.NextAction, after.NextAction)
	add("priority", string(before.Priority), string(after.Priority))
	add("due_date", before.DueDate, after.DueDate)
	if strings.Join(before.Repos, "|||") != strings.Join(after.Repos, "|||") {
		parts = append(parts, fmt.Sprintf("repos %q→%q", strings.Join(before.Repos, ", "), strings.Join(after.Repos, ", ")))
	}
	return strings.Join(parts, "; ")
}

func (s *Service) Save(ctx context.Context, req SaveReq) (Result, error) {
	result, _, err := s.save(ctx, req)
	return result, err
}

// save is the single write path. It additionally returns the immutable dossier
// ID so internal creation workflows do not need a second full-store scan.
func (s *Service) save(ctx context.Context, req SaveReq) (Result, string, error) {
	if updates, err := s.normalizeLeadUpdate(req.FrontmatterUpdates); err != nil {
		return Result{}, "", err
	} else {
		req.FrontmatterUpdates = updates
	}
	actor := NormalizeActor(req.Actor, s.cfg.Author)
	if err := ValidateActor(actor); err != nil {
		return Result{}, "", NewError(ErrInvalidFrontmatter, err.Error())
	}
	if _, changesAttention := req.FrontmatterUpdates["attention"]; changesAttention && ActorIsHuman(actor) {
		return Result{}, "", NewError(ErrInvalidFrontmatter, "attention is managed by agent or system actors, not humans")
	}
	if updatesStatusDone(req.FrontmatterUpdates) {
		if err := Authorize(actor, "set_done"); err != nil {
			return Result{}, "", NewError(ErrInvalidFrontmatter, err.Error())
		}
	}
	if _, ok := req.FrontmatterUpdates["slug"]; ok {
		return Result{}, "", NewError(ErrInvalidFrontmatter, "slug cannot be changed through Save; use Rename")
	}
	if _, ok := req.FrontmatterUpdates["aliases"]; ok {
		return Result{}, "", NewError(ErrInvalidFrontmatter, "slug aliases are not supported")
	}
	if err := s.validateConfiguredFrontmatterUpdates(req.FrontmatterUpdates); err != nil {
		return Result{}, "", WrapError(ErrInvalidFrontmatter, "invalid frontmatter details", err)
	}

	// An explicit priority is user input and must be one of the canonical values.
	if value, ok := req.FrontmatterUpdates["priority"]; ok {
		priority, validType := value.(string)
		if !validType || !Priority(priority).IsValid() {
			return Result{}, "", NewError(ErrInvalidFrontmatter, fmt.Sprintf("invalid priority: %q", priority))
		}
	}

	var d *Dossier
	var baseRev Revision
	var beforeFM Frontmatter
	var err error

	isNew := req.ID == ""
	sessID := req.SessionID
	if sessID == "" {
		sessID = "sess_default"
	}

	if isNew {
		d = &Dossier{
			Frontmatter: Frontmatter{
				Status:   StatusSpark,
				Priority: PriorityMedium,
			},
		}
	} else {
		d, baseRev, err = s.store.Read(req.ID)
		if err != nil {
			return Result{}, "", err
		}
		beforeFM = d.Frontmatter

		if req.DistilledStateMarkdown != "" {
			acceptanceChanged := changedDelegationAcceptance(d.DistilledState.Body, req.DistilledStateMarkdown)
			if acceptanceChanged && !ActorIsHuman(actor) && !ActorIsAgent(actor) {
				return Result{}, "", NewError(ErrInvalidFrontmatter, "accepting a Delegation Contract requires a human actor")
			}
			sections := changedProtectedSections(d.DistilledState.Body, req.DistilledStateMarkdown)
			if acceptanceChanged {
				sections = append(sections, "Delegation Contracts / Acceptance")
			}
			if ActorIsAgent(actor) && len(sections) > 0 {
				conflictID := fmt.Sprintf("conf_%d_agent_proposal", s.clock.Now().UnixNano())
				conflict := &Conflict{
					ID: conflictID, DossierID: d.Frontmatter.ID, Kind: "agent_proposal",
					BaseRevision: string(req.BaseRevision), AttemptedRevision: string(baseRev), Session: sessID,
					TS: s.clock.Now(), RejectedBody: req.DistilledStateMarkdown,
					DiffAgainstCurrent: GenerateUnifiedDiff(d.DistilledState.Body, req.DistilledStateMarkdown),
				}
				if err := s.store.WriteConflict(conflict); err != nil {
					return Result{}, "", err
				}
				_ = s.store.AppendAudit(d.Frontmatter.ID, AuditEvent{TS: s.clock.Now(), Event: AuditEventConflictCreated, Actor: actor, Author: s.cfg.Author, DossierID: d.Frontmatter.ID, SessionID: sessID, BeforeRevision: string(req.BaseRevision), AfterRevision: string(baseRev), Message: fmt.Sprintf("Agent proposal %s touches protected sections: %s", conflictID, strings.Join(sections, ", "))})
				return Result{OK: true, Data: map[string]any{"proposal_id": conflictID, "applied": false, "protected_sections": sections}, NextActions: []NextAction{"Ask a human to review the proposal and accept or reject it with dossier_resolve_conflict."}}, d.Frontmatter.ID, nil
			}
		}

		if req.BaseRevision != "" && baseRev != req.BaseRevision {
			// Concurrency mismatch! Attempt to read the dossier at the user's base revision.
			dBase, readRevErr := s.store.ReadRevision(req.ID, req.BaseRevision)
			hasConflict := false
			mergedBody := ""
			bodyMerged := false

			if readRevErr != nil {
				// Base revision not found, treat as conflict
				hasConflict = true
			} else {
				// Check for body conflict:
				// Did body change in store?
				bodyChangedInStore := (d.DistilledState.Body != dBase.DistilledState.Body)
				// Did user change body?
				userBodyChanged := (req.DistilledStateMarkdown != "" && req.DistilledStateMarkdown != dBase.DistilledState.Body)
				// Merge edits to different level-two sections; overlapping or
				// structurally ambiguous edits remain explicit conflicts.
				if bodyChangedInStore && userBodyChanged && req.DistilledStateMarkdown != d.DistilledState.Body {
					var mergeOK bool
					mergedBody, mergeOK = MergeMarkdownSections(dBase.DistilledState.Body, d.DistilledState.Body, req.DistilledStateMarkdown)
					bodyMerged = mergeOK
					hasConflict = !mergeOK
				}

				// Check for frontmatter conflict:
				if !hasConflict && req.FrontmatterUpdates != nil {
					for f, proposedVal := range req.FrontmatterUpdates {
						storeVal := getFMField(d.Frontmatter, f)
						baseVal := getFMField(dBase.Frontmatter, f)

						if storeVal != baseVal {
							var normProposedVal any = proposedVal
							if f == "status" || f == "priority" || f == "lead" || f == "description" {
								if sVal, ok := proposedVal.(string); ok {
									normProposedVal = sVal
								}
							}

							if normProposedVal != storeVal {
								hasConflict = true
								break
							}
						}
					}
				}
			}

			if hasConflict {
				confID := "conf_" + s.clock.Now().Format("20060102150405")
				proposedBody := req.DistilledStateMarkdown
				if proposedBody == "" {
					proposedBody = d.DistilledState.Body
				}

				diff := GenerateUnifiedDiff(d.DistilledState.Body, proposedBody)

				conflict := &Conflict{
					ID:                 confID,
					DossierID:          d.Frontmatter.ID,
					Kind:               "distilled_state_concurrent_edit",
					BaseRevision:       string(req.BaseRevision),
					AttemptedRevision:  string(baseRev),
					Session:            sessID,
					TS:                 s.clock.Now(),
					RejectedBody:       proposedBody,
					DiffAgainstCurrent: diff,
				}

				writeErr := s.store.WriteConflict(conflict)
				if writeErr == nil {
					_ = s.store.AppendAudit(d.Frontmatter.ID, AuditEvent{
						TS:             s.clock.Now(),
						Event:          AuditEventConflictCreated,
						Actor:          actor,
						Author:         s.cfg.Author,
						DossierID:      d.Frontmatter.ID,
						SessionID:      sessID,
						BeforeRevision: string(req.BaseRevision),
						AfterRevision:  string(baseRev),
						Message:        fmt.Sprintf("Conflict %s created due to concurrent edit", conflict.ID),
					})
				}

				return Result{
					OK:   false,
					Data: conflict,
				}, d.Frontmatter.ID, NewError(ErrConcurrentEdit, fmt.Sprintf("concurrency mismatch: base is %q, current is %q. Conflict artifact %s created.", req.BaseRevision, baseRev, conflict.ID))
			}

			// Auto-merge non-overlapping changes!
			if req.DistilledStateMarkdown != "" && dBase != nil && req.DistilledStateMarkdown != dBase.DistilledState.Body {
				if bodyMerged {
					req.DistilledStateMarkdown = mergedBody
				} else {
					d.DistilledState.Body = req.DistilledStateMarkdown
				}
			}
			if req.FrontmatterUpdates != nil {
				applyFrontmatterUpdates(d, req.FrontmatterUpdates)
			}
			// Write with the current revision as the base to succeed
		}
	}

	if req.FrontmatterUpdates != nil {
		applyFrontmatterUpdates(d, req.FrontmatterUpdates)
	}
	if d.Frontmatter.Attention != nil && req.FrontmatterUpdates != nil {
		if _, changed := req.FrontmatterUpdates["attention"]; changed {
			d.Frontmatter.Attention.Since = s.clock.Now()
			d.Frontmatter.Attention.By = actor
		}
	}

	if req.DistilledStateMarkdown != "" {
		d.DistilledState.Body = req.DistilledStateMarkdown
	}

	if err := validateNextActionLength(d.Frontmatter.NextAction); err != nil {
		return Result{}, "", WrapError(ErrInvalidFrontmatter, "invalid frontmatter details", err)
	}

	var warnings []Warning
	newRev, err := s.store.Write(d, baseRev)
	if err != nil {
		return Result{}, "", err
	}

	var addedArtifactIDs []string
	for _, art := range req.Artifacts {
		art.DossierID = d.Frontmatter.ID
		if err := s.store.WriteArtifact(d.Frontmatter.ID, &art); err != nil {
			return Result{}, d.Frontmatter.ID, err
		}
		addedArtifactIDs = append(addedArtifactIDs, art.ID)
	}
	if len(addedArtifactIDs) > 0 {
		_, refreshedRev, err := s.store.Read(d.Frontmatter.ID)
		if err != nil {
			return Result{}, d.Frontmatter.ID, err
		}
		newRev = refreshedRev
	}

	event := AuditEvent{
		TS:             s.clock.Now(),
		DossierID:      d.Frontmatter.ID,
		Actor:          actor,
		Author:         s.cfg.Author,
		BeforeRevision: string(baseRev),
		AfterRevision:  string(newRev),
		ArtifactsAdded: addedArtifactIDs,
		TokenEstimate:  s.tok.Estimate(d.DistilledState.Body),
		// The caller's real session (not the default bucket) attributes the
		// save, so per-session save counts can be derived (ADR 0016).
		SessionID: req.SessionID,
	}
	if isNew {
		event.Event = AuditEventCreate
	} else {
		event.Event = AuditEventSave
		if req.FrontmatterUpdates != nil {
			if msg := describeFrontmatterChanges(beforeFM, d.Frontmatter); msg != "" {
				event.Message = msg
			}
			// SPEC §11 (status §300): a lifecycle status change must be auditable as
			// status_changed, even when it arrives via the unified Save path.
			if beforeFM.Status != d.Frontmatter.Status {
				event.Event = AuditEventStatusChanged
			}
		}
	}
	_ = s.store.AppendAudit(d.Frontmatter.ID, event)

	// A save is the moment the curated view and the Archive can drift apart.
	// Surface evidence the Distilled State does not point at rather than let
	// it accumulate unreachably.
	if artifacts, listErr := s.store.ListArtifacts(d.Frontmatter.ID); listErr == nil {
		if msg := uncitedArtifactWarning(d.DistilledState.Body, artifacts); msg != "" {
			warnings = append(warnings, Warning(msg))
		}
	}

	return Result{
		OK:       true,
		Data:     newRev,
		Warnings: warnings,
	}, d.Frontmatter.ID, nil
}

// RenameReq changes a dossier's title and/or canonical slug. At least one of
// NewName and NewSlug must be supplied. BaseRevision is optional for interactive
// callers; when provided it protects against a stale rename.
type RenameReq struct {
	Actor        string
	ID           string
	NewSlug      string
	NewName      string
	BaseRevision Revision
}

// RenameSlugReq remains an alias for callers of the original slug-only API.
type RenameSlugReq = RenameReq

// RenameResult describes the committed rename. The immutable ID remains the
// durable identity; callers must use the new canonical slug after a rename.
type RenameResult struct {
	ID       string   `json:"id"`
	OldName  string   `json:"old_name,omitempty"`
	Name     string   `json:"name"`
	OldSlug  string   `json:"old_slug,omitempty"`
	Slug     string   `json:"slug"`
	Revision Revision `json:"revision"`
	Path     string   `json:"path"`
}

// RenameSlugResult remains an alias for callers of the original slug-only API.
type RenameSlugResult = RenameResult

// Rename changes the title and/or slug through one concurrency-checked store
// operation. Keeping this separate from Save ensures a slug change cannot update
// frontmatter without moving the backing directory.
func (s *Service) Rename(ctx context.Context, req RenameReq) (Result, error) {
	actor := NormalizeActor(req.Actor, s.cfg.Author)
	if err := ValidateActor(actor); err != nil {
		return Result{}, NewError(ErrInvalidFrontmatter, err.Error())
	}
	if err := Authorize(actor, "rename"); err != nil {
		return Result{}, NewError(ErrInvalidFrontmatter, err.Error())
	}
	if req.ID == "" {
		return Result{}, NewError(ErrInvalidFrontmatter, "dossier id or slug is required")
	}
	if req.NewSlug == "" && req.NewName == "" {
		return Result{}, NewError(ErrInvalidFrontmatter, "new slug or title is required")
	}
	if req.NewSlug != "" {
		if err := ValidateCanonicalSlug(req.NewSlug); err != nil {
			return Result{}, WrapError(ErrInvalidFrontmatter, "invalid slug", err)
		}
	}
	if req.NewName != "" && strings.TrimSpace(req.NewName) == "" {
		return Result{}, NewError(ErrInvalidFrontmatter, "title cannot be blank")
	}

	current, currentRev, err := s.store.Read(req.ID)
	if err != nil {
		return Result{}, err
	}
	old := current.Frontmatter
	newSlug := req.NewSlug
	if newSlug == "" {
		newSlug = old.Slug
	}
	newName := req.NewName
	if newName == "" {
		newName = old.Name
	}
	if newSlug == old.Slug && newName == old.Name {
		path, pathErr := s.resolveDossierPath(old.ID, old)
		if pathErr != nil {
			return Result{}, pathErr
		}
		return Result{OK: true, Data: RenameResult{
			ID: old.ID, Name: old.Name, Slug: old.Slug,
			Revision: currentRev, Path: path,
		}}, nil
	}

	base := req.BaseRevision
	if base == "" {
		base = currentRev
	}
	var updated *Dossier
	var newRev Revision
	if renamer, ok := s.store.(Renamer); ok {
		updated, newRev, err = renamer.Rename(old.ID, newSlug, newName, base)
	} else if req.NewName == "" {
		// Preserve compatibility with stores that only implement the original port.
		updated, newRev, err = s.store.RenameSlug(old.ID, newSlug, base)
	} else if newSlug == old.Slug {
		// A title-only rename is safely representable by the older Save port.
		saved, saveErr := s.Save(ctx, SaveReq{Actor: actor, ID: old.ID, BaseRevision: base, FrontmatterUpdates: map[string]any{"name": newName}})
		err = saveErr
		if err == nil {
			newRev = saved.Data.(Revision)
			updated, _, err = s.store.Read(old.ID)
		}
	} else {
		err = NewError(ErrInvalidFrontmatter, "store does not support combined title and slug renames")
	}
	if err != nil {
		return Result{}, err
	}

	path, pathErr := s.resolveDossierPath(updated.Frontmatter.ID, updated.Frontmatter)
	if pathErr != nil {
		return Result{}, pathErr
	}
	result := RenameResult{
		ID: updated.Frontmatter.ID, OldName: old.Name, Name: updated.Frontmatter.Name,
		OldSlug: old.Slug, Slug: updated.Frontmatter.Slug,
		Revision: newRev, Path: path,
	}
	var warnings []Warning
	event := AuditEventSlugRenamed
	if req.NewName != "" {
		event = AuditEventRenamed
	}
	if err := s.store.AppendAudit(updated.Frontmatter.ID, AuditEvent{
		TS: s.clock.Now(), Event: event, Actor: actor, Author: s.cfg.Author,
		DossierID: updated.Frontmatter.ID, BeforeRevision: string(base),
		AfterRevision: string(newRev), Message: describeFrontmatterChanges(old, updated.Frontmatter),
	}); err != nil {
		warnings = append(warnings, Warning(fmt.Sprintf("Dossier was renamed, but the audit event could not be written: %v", err)))
	}
	return Result{OK: true, Data: result, Warnings: warnings}, nil
}

// RenameSlug is the backwards-compatible slug-only spelling.
func (s *Service) RenameSlug(ctx context.Context, req RenameSlugReq) (Result, error) {
	return s.Rename(ctx, req)
}

type LinkReq struct {
	Actor        string
	ID           string
	FromFilePath string
	Content      string
	Title        string
}

func (s *Service) Link(ctx context.Context, req LinkReq) (Result, error) {
	actor := NormalizeActor(req.Actor, s.cfg.Author)
	if err := ValidateActor(actor); err != nil {
		return Result{}, NewError(ErrInvalidFrontmatter, err.Error())
	}
	now := s.clock.Now()

	if req.ID == "" {
		var suggestions []Suggestion
		scorer := newDossierScorer(req.Content, now)
		scanWarnings, err := s.scanDossiers("all", func(d *Dossier) error {
			suggestions = keepTopSuggestions(suggestions, scorer.Score(d), 3)
			return nil
		})
		if err != nil {
			return Result{}, err
		}

		return Result{
			OK:       false,
			Data:     suggestions,
			Warnings: scanWarnings,
		}, NewError(ErrAmbiguousTarget, "Multiple likely Dossiers match this link request.")
	}

	d, baseRev, err := s.store.Read(req.ID)
	if err != nil {
		return Result{}, err
	}

	newRev, err := s.store.Write(d, baseRev)
	if err != nil {
		return Result{}, err
	}

	title := req.Title
	if title == "" {
		title = "Linked Session Content"
	}

	art := Artifact{
		DossierID:     d.Frontmatter.ID,
		Type:          ArtifactTypeSourceSnapshot,
		Title:         title,
		Provenance:    Provenance{Origin: "linked session content"},
		ContentFormat: ContentFormatText,
		Content:       req.Content,
		CapturedAt:    now,
		RefreshedAt:   now,
	}

	if err := s.store.WriteArtifact(d.Frontmatter.ID, &art); err != nil {
		return Result{}, err
	}

	_ = s.store.AppendAudit(d.Frontmatter.ID, AuditEvent{
		TS:             now,
		Event:          AuditEventSave,
		Actor:          actor,
		Author:         s.cfg.Author,
		DossierID:      d.Frontmatter.ID,
		BeforeRevision: string(baseRev),
		AfterRevision:  string(newRev),
		ArtifactsAdded: []string{art.ID},
	})

	return Result{
		OK:   true,
		Data: newRev,
	}, nil
}

type MergeReq struct {
	Actor             string
	SourceID          string
	TargetID          string
	ResolvedConflicts []string
}

func (s *Service) Merge(ctx context.Context, req MergeReq) (Result, error) {
	actor := NormalizeActor(req.Actor, s.cfg.Author)
	if err := ValidateActor(actor); err != nil {
		return Result{}, NewError(ErrInvalidFrontmatter, err.Error())
	}
	if err := Authorize(actor, "merge"); err != nil {
		return Result{}, NewError(ErrInvalidFrontmatter, err.Error())
	}
	sourceD, sourceRev, err := s.store.Read(req.SourceID)
	if err != nil {
		return Result{}, WrapError(ErrNotFound, "failed to read source dossier", err)
	}
	targetD, targetRev, err := s.store.Read(req.TargetID)
	if err != nil {
		return Result{}, WrapError(ErrNotFound, "failed to read target dossier", err)
	}

	// Conflict detection
	hasConflict := false
	var conflictReason []string

	if sourceD.Frontmatter.Status != targetD.Frontmatter.Status {
		hasConflict = true
		conflictReason = append(conflictReason, fmt.Sprintf("incompatible statuses: source is %q, target is %q", sourceD.Frontmatter.Status, targetD.Frontmatter.Status))
	}
	if sourceD.Frontmatter.NextAction != "" && targetD.Frontmatter.NextAction != "" && sourceD.Frontmatter.NextAction != targetD.Frontmatter.NextAction {
		hasConflict = true
		conflictReason = append(conflictReason, fmt.Sprintf("divergent next actions: source is %q, target is %q", sourceD.Frontmatter.NextAction, targetD.Frontmatter.NextAction))
	}

	isResolved := false
	if hasConflict {
		confID := "conf_merge_" + s.clock.Now().Format("20060102150405")
		for _, rc := range req.ResolvedConflicts {
			if rc == confID || rc == "all" {
				isResolved = true
				break
			}
		}

		if !isResolved {
			diff := GenerateUnifiedDiff(targetD.DistilledState.Body, sourceD.DistilledState.Body)
			conflict := &Conflict{
				ID:                 confID,
				DossierID:          targetD.Frontmatter.ID,
				Kind:               "merge_conflict",
				BaseRevision:       string(targetRev),
				AttemptedRevision:  string(sourceRev),
				TS:                 s.clock.Now(),
				RejectedBody:       sourceD.DistilledState.Body,
				DiffAgainstCurrent: diff,
			}

			_ = s.store.WriteConflict(conflict)

			_ = s.store.AppendAudit(targetD.Frontmatter.ID, AuditEvent{
				TS:             s.clock.Now(),
				Event:          AuditEventMergeConflict,
				Actor:          actor,
				Author:         s.cfg.Author,
				DossierID:      targetD.Frontmatter.ID,
				BeforeRevision: string(targetRev),
				AfterRevision:  string(targetRev),
				Message:        fmt.Sprintf("Merge conflict %s with source %s: %s", confID, req.SourceID, strings.Join(conflictReason, "; ")),
			})

			return Result{
				OK:   false,
				Data: conflict,
			}, NewError(ErrConflictDetected, fmt.Sprintf("Merge conflict: %s. Conflict artifact %s created.", strings.Join(conflictReason, "; "), confID))
		}
	}

	_ = s.store.AppendAudit(targetD.Frontmatter.ID, AuditEvent{
		TS:        s.clock.Now(),
		Event:     AuditEventMergeStarted,
		Actor:     actor,
		Author:    s.cfg.Author,
		DossierID: targetD.Frontmatter.ID,
		Message:   fmt.Sprintf("Starting merge of source %s into target %s", req.SourceID, req.TargetID),
	})

	if targetD.Frontmatter.NextAction == "" {
		targetD.Frontmatter.NextAction = sourceD.Frontmatter.NextAction
	}
	if sourceD.DistilledState.Body != targetD.DistilledState.Body {
		targetD.DistilledState.Body += "\n\n## Merged Distilled State (" + sourceD.Frontmatter.Name + ")\n" + sourceD.DistilledState.Body
	}

	srcArts, _ := s.store.ListArtifacts(sourceD.Frontmatter.ID)
	for _, art := range srcArts {
		fullArt, err := s.store.ReadArtifact(sourceD.Frontmatter.ID, art.ID)
		if err == nil {
			fullArt.DossierID = targetD.Frontmatter.ID
			_ = s.store.WriteArtifact(targetD.Frontmatter.ID, fullArt)
		}
	}

	newTargetRev, err := s.store.Write(targetD, targetRev)
	if err != nil {
		return Result{}, err
	}

	sourceD.Frontmatter.Status = StatusArchived
	sourceD.Frontmatter.NextAction = "Merged into " + targetD.Frontmatter.ID
	_, _ = s.store.Write(sourceD, sourceRev)

	_ = s.store.AppendAudit(targetD.Frontmatter.ID, AuditEvent{
		TS:             s.clock.Now(),
		Event:          AuditEventMergeCompleted,
		Actor:          actor,
		Author:         s.cfg.Author,
		DossierID:      targetD.Frontmatter.ID,
		BeforeRevision: string(targetRev),
		AfterRevision:  string(newTargetRev),
		Message:        fmt.Sprintf("Completed merge of source %s into target %s", req.SourceID, req.TargetID),
	})

	return Result{
		OK:   true,
		Data: newTargetRev,
	}, nil
}

type RecallReq struct {
	ID string
	// HumanView omits agent-facing advisories (uncited artifacts) for callers
	// that render for a person, such as the TUI. Agents and doctor keep them.
	HumanView bool
}

func (s *Service) Recall(ctx context.Context, req RecallReq) (Result, error) {
	d, rev, err := s.store.Read(req.ID)
	if err != nil {
		return Result{}, err
	}

	tokens := s.tok.Estimate(d.DistilledState.Body)

	var warnings []Warning
	target := s.TokenLimit()
	if tokens > target {
		warnings = append(warnings, Warning(fmt.Sprintf("Distilled State exceeds token target (%d > %d tokens). Consider condensing.", tokens, target)))
	}

	index, indexWarnings := s.evidenceIndex(d.Frontmatter.ID, d.DistilledState.Body, !req.HumanView)
	warnings = append(warnings, indexWarnings...)
	if !req.HumanView {
		if msg := s.UnsavedSessionsNotice(d.Frontmatter.ID, d.Frontmatter.Name); msg != "" {
			warnings = append(warnings, Warning(msg))
		}
	}
	externalLinks := ParseExternalLinks(d.DistilledState.Body)

	var files []WorkingFile
	if fileStore, ok := s.store.(FileStore); ok {
		listed, err := fileStore.ListWorkingFiles(d.Frontmatter.ID)
		if err != nil {
			warnings = append(warnings, Warning(fmt.Sprintf("files/ could not be listed: %v", err)))
		} else {
			files = listed
		}
	}

	dossierPath, err := s.resolveDossierPath(d.Frontmatter.ID, d.Frontmatter)
	if err != nil {
		return Result{}, err
	}
	roster, hasRoster := s.currentRoster()
	leadView := s.displayLead(roster, hasRoster, d.Frontmatter.Lead)
	frontmatter := d.Frontmatter
	frontmatter.Lead = leadView.DisplayName
	return Result{
		OK:       true,
		Data:     RecallResult{DistilledState: d.DistilledState.Body, Frontmatter: frontmatter, LeadFormer: leadView.Former, Revision: rev, TokenEstimate: tokens, Path: dossierPath, Artifacts: index, Files: files, References: externalLinks.References, ActiveMonitors: externalLinks.ActiveMonitors},
		Warnings: warnings,
	}, nil
}

// splitContentLines is the canonical split of artifact content into physical
// lines. Every line-addressing path goes through it so a citation, a search
// hit, and a fetch cannot disagree about which line is line N. A single
// trailing newline terminates the last line rather than starting a new empty
// one; any blank line before that is a real line and is preserved.
func splitContentLines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(content, "\n"), "\n")
}

// artifactLineCount reports the number of physical lines in artifact content.
// These are the coordinates a [src:art_x#L10-L20] citation addresses.
func artifactLineCount(content string) int {
	return len(splitContentLines(content))
}

// ArtifactLineCount is the exported form of artifactLineCount, for adapters
// (e.g. the filesystem store) that need to persist the same line count the
// core uses to bound citations.
func ArtifactLineCount(content string) int {
	return artifactLineCount(content)
}

// numberLines renders lines with absolute 1-indexed numbers, so the span a
// caller reads is the span they can cite back without counting by hand.
func numberLines(lines []string, startLine int) string {
	var sb strings.Builder
	for i, line := range lines {
		sb.WriteString(fmt.Sprintf("%d\t%s\n", startLine+i, line))
	}
	return sb.String()
}

// artifactOutline renders the Markdown headings of an artifact with their line
// numbers, skipping fenced code. A compiled transcript is outlined by its turn
// headings ("## [n] role") only, since the tool output inside it carries
// headings of its own. An artifact without headings is previewed by its first
// lines instead. Long outlines are capped, and the cap is stated.
func artifactOutline(art *Artifact) string {
	lines := splitContentLines(art.Content)
	nodesOnly := false
	if art.Type == ArtifactTypeTranscript {
		for _, line := range lines {
			if strings.HasPrefix(line, compiledTurnHeading) {
				nodesOnly = true
				break
			}
		}
	}

	var entries []string
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(line, "#") {
			continue
		}
		if nodesOnly && !strings.HasPrefix(line, compiledTurnHeading) {
			continue
		}
		if r := []rune(line); len(r) > outlineMaxHeading {
			line = string(r[:outlineMaxHeading]) + "…"
		}
		entries = append(entries, fmt.Sprintf("%d\t%s\n", i+1, line))
	}

	var sb strings.Builder
	if len(entries) == 0 {
		n := len(lines)
		if n > outlinePreviewLines {
			n = outlinePreviewLines
		}
		sb.WriteString(fmt.Sprintf("(no headings; first %d of %d lines)\n", n, len(lines)))
		sb.WriteString(numberLines(lines[:n], 1))
		return sb.String()
	}
	shown := entries
	if len(shown) > outlineMaxEntries {
		shown = shown[:outlineMaxEntries]
	}
	for _, e := range shown {
		sb.WriteString(e)
	}
	if more := len(entries) - len(shown); more > 0 {
		sb.WriteString(fmt.Sprintf("(+%d more headings after line %s; fetch a later range to see them)\n",
			more, strings.SplitN(shown[len(shown)-1], "\t", 2)[0]))
	}
	return sb.String()
}

// evidenceIndex summarizes a dossier's archived artifacts and flags the ones
// the Distilled State never cites.
func (s *Service) evidenceIndex(dossierID string, body string, advise bool) ([]ArtifactSummary, []Warning) {
	artifacts, err := s.store.ListArtifacts(dossierID)
	if err != nil {
		return nil, []Warning{Warning(fmt.Sprintf("Artifacts could not be listed for the evidence index: %v", err))}
	}
	cited := citedArtifactIDs(body)

	var (
		index    []ArtifactSummary
		warnings []Warning
	)
	for _, art := range artifacts {
		// The store persists the line count in frontmatter so listing an
		// evidence index never has to load an artifact's body. When Content
		// is populated (e.g. a store that returns full bodies from list),
		// prefer counting it directly so it can't disagree with Lines.
		lines := art.Lines
		if art.Content != "" {
			lines = artifactLineCount(art.Content)
		}
		index = append(index, ArtifactSummary{
			ID:            art.ID,
			Type:          string(art.Type),
			Title:         art.Title,
			ContentFormat: string(art.ContentFormat),
			Lines:         lines,
			CapturedAt:    art.CapturedAt,
			Origin:        art.Provenance.Origin,
			URL:           art.Provenance.URL,
			Cited:         cited[art.ID],
		})
	}

	if msg := uncitedArtifactWarning(body, artifacts); advise && msg != "" {
		warnings = append(warnings, Warning(msg))
	}
	return index, warnings
}

// ReadArtifactReq addresses an artifact, optionally narrowing to a line range.
type ReadArtifactReq struct {
	DossierID  string
	ArtifactID string
	// Fragment is the raw citation fragment (e.g. "L10-L20"), accepted so a
	// caller can paste a [src:] pointer straight through.
	Fragment  string
	StartLine int
	EndLine   int
	// Full returns an unranged fetch in full however large the artifact is.
	// Without it, a large artifact yields an outline (ArtifactContent.Withheld).
	Full bool
}

// ArtifactContent is a fetched artifact span.
type ArtifactContent struct {
	ArtifactSummary
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Ranged    bool   `json:"ranged"`
	Content   string `json:"content"`
	// Withheld is set when an unranged fetch of a large artifact returned its
	// Outline instead of its Content; see ReadArtifactReq.Full.
	Withheld bool `json:"withheld,omitempty"`
	// Outline lists "<line>\t<heading>" entries (or, for an artifact without
	// headings, its first lines) so the caller can choose a range to fetch.
	Outline string `json:"outline,omitempty"`
}

// An unranged fetch past either limit returns an outline instead of the
// content. The Distilled State exists so a session does not have to reload the
// raw record; a whole multi-thousand-line transcript pulled in by default
// defeats that. Nothing is cut silently: the response says it was withheld,
// gives the line count and an outline to pick a range from, and Full fetches
// everything on explicit request.
const (
	largeArtifactLines  = 500
	largeArtifactBytes  = 32 * 1024
	outlineMaxEntries   = 100
	outlineMaxHeading   = 120
	outlinePreviewLines = 20
	compiledTurnHeading = "## ["
)

// ReadArtifact resolves an artifact citation to its content.
//
// This is what makes elision safe. The Distillation Guide asks the author to
// compress aggressively and cite what was compressed away; that trade is only
// honest if the citation can be followed back to the verbatim record. Content
// is returned line-numbered so the span read is the span cited.
func (s *Service) ReadArtifact(ctx context.Context, req ReadArtifactReq) (Result, error) {
	if req.ArtifactID == "" {
		return Result{}, NewError(ErrInvalidFrontmatter, "artifact id is required")
	}

	d, _, err := s.store.Read(req.DossierID)
	if err != nil {
		return Result{}, err
	}
	dossierID := d.Frontmatter.ID

	art, err := s.store.ReadArtifact(dossierID, req.ArtifactID)
	if err != nil {
		var domainErr *DomainError
		if errors.As(err, &domainErr) {
			return Result{}, domainErr
		}
		return Result{}, WrapError(ErrInternal, fmt.Sprintf("failed to read artifact %s in dossier %s", req.ArtifactID, dossierID), err)
	}

	start, end := req.StartLine, req.EndLine
	if req.Fragment != "" {
		ref, parseErr := ParseProvenanceRef(req.ArtifactID, strings.TrimPrefix(req.Fragment, "#"))
		if parseErr != nil {
			return Result{}, NewError(ErrInvalidFrontmatter, parseErr.Error())
		}
		if ref.HasRange {
			start, end = ref.StartLine, ref.EndLine
		}
	}

	total := artifactLineCount(art.Content)
	summary := ArtifactSummary{
		ID:            art.ID,
		Type:          string(art.Type),
		Title:         art.Title,
		ContentFormat: string(art.ContentFormat),
		Lines:         total,
		CapturedAt:    art.CapturedAt,
		Origin:        art.Provenance.Origin,
		URL:           art.Provenance.URL,
		Cited:         citedArtifactIDs(d.DistilledState.Body)[art.ID],
	}

	if start > 0 && end > 0 && start > end {
		return Result{}, NewError(ErrInvalidFrontmatter, fmt.Sprintf(
			"requested range start_line=%d ends before it starts (end_line=%d)", start, end))
	}

	var warnings []Warning
	ranged := start > 0 || end > 0

	if !ranged {
		large := total > largeArtifactLines || len(art.Content) > largeArtifactBytes
		if large && !req.Full {
			warnings = append(warnings, Warning(fmt.Sprintf(
				"Artifact %s is %d lines (%d bytes); its content was withheld and an outline returned instead. Fetch the range you need (fragment \"L<start>-L<end>\"), or request it in full only if the whole artifact is genuinely needed.",
				art.ID, total, len(art.Content))))
			return Result{
				OK: true,
				Data: ArtifactContent{
					ArtifactSummary: summary,
					Withheld:        true,
					Outline:         artifactOutline(art),
				},
				Warnings: warnings,
			}, nil
		}
		if large {
			warnings = append(warnings, Warning(fmt.Sprintf(
				"Artifact %s is %d lines and was returned in full on request. Cite and fetch a range (#L<start>-L<end>) to keep the working context small.",
				art.ID, total)))
		}
		return Result{
			OK: true,
			Data: ArtifactContent{
				ArtifactSummary: summary,
				StartLine:       1,
				EndLine:         total,
				Content:         numberLines(splitContentLines(art.Content), 1),
			},
			Warnings: warnings,
		}, nil
	}

	if start < 1 {
		start = 1
	}
	if end < 1 || end > total {
		if end > total {
			warnings = append(warnings, Warning(fmt.Sprintf(
				"Requested range ends at line %d but artifact %s has %d line(s); returning through the last line.", end, art.ID, total)))
		}
		end = total
	}
	if start > total {
		return Result{}, NewError(ErrNotFound, fmt.Sprintf(
			"artifact %s has %d line(s); requested range starts at line %d", art.ID, total, start))
	}

	span := splitContentLines(art.Content)[start-1 : end]

	return Result{
		OK: true,
		Data: ArtifactContent{
			ArtifactSummary: summary,
			StartLine:       start,
			EndLine:         end,
			Ranged:          true,
			Content:         numberLines(span, start),
		},
		Warnings: warnings,
	}, nil
}

// ListArtifactsReq addresses a dossier's evidence index.
type ListArtifactsReq struct {
	DossierID string
	// HumanView omits agent-facing advisories (uncited artifacts) for callers
	// that render for a person, such as the TUI.
	HumanView bool
}

// ListArtifacts returns the evidence index for a dossier.
func (s *Service) ListArtifacts(ctx context.Context, req ListArtifactsReq) (Result, error) {
	d, _, err := s.store.Read(req.DossierID)
	if err != nil {
		return Result{}, err
	}
	index, warnings := s.evidenceIndex(d.Frontmatter.ID, d.DistilledState.Body, !req.HumanView)
	return Result{OK: true, Data: index, Warnings: warnings}, nil
}

type ListReq struct {
	Status     string
	Interfaces []string
	Query      string
	Lead       string   // "me", a username, display name, or unique first-name prefix
	Include    []string // optional parsed body views: monitors, references
	Attention  string
}

func includesListView(includes []string, view string) bool {
	for _, include := range includes {
		if strings.EqualFold(strings.TrimSpace(include), view) {
			return true
		}
	}
	return false
}

func matchesInterfaces(have, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, requested := range want {
		for _, assigned := range have {
			if requested == assigned {
				return true
			}
		}
	}
	return false
}

func priorityBefore(a, b Priority) bool {
	if a == b {
		return false
	}
	switch a {
	case PriorityMax:
		return true
	case PriorityHigh:
		return b != PriorityMax
	case PriorityMedium:
		return b == PriorityLow
	default:
		return false
	}
}

// frontmatterLess is the shared dashboard/library ordering: priority, then due
// date (undated last), then most-recently-updated last within a tie.
func frontmatterLess(a, b Frontmatter) bool {
	if a.Priority != b.Priority {
		return priorityBefore(a.Priority, b.Priority)
	}
	if a.DueDate != b.DueDate {
		if a.DueDate == "" {
			return false
		}
		if b.DueDate == "" {
			return true
		}
		return a.DueDate < b.DueDate
	}
	return a.UpdatedAt.Before(b.UpdatedAt)
}

func sortFrontmatters(items []Frontmatter) {
	sort.SliceStable(items, func(i, j int) bool { return frontmatterLess(items[i], items[j]) })
}

func sortListedFrontmatters(items []ListedFrontmatter) {
	sort.SliceStable(items, func(i, j int) bool {
		return frontmatterLess(items[i].Frontmatter, items[j].Frontmatter)
	})
}

// contractOwnerUsername resolves a contract header's owner to a roster
// username when the roster can name them, else the normalized literal.
func contractOwnerUsername(roster *Roster, hasRoster bool, owner string) string {
	_, identity := delegationOwner(strings.TrimSpace(owner))
	if hasRoster && roster != nil {
		if username, ok, _ := roster.ResolvePerson(identity); ok {
			return username
		}
	}
	return NormalizeUsername(identity)
}

func (s *Service) resolveDossierPath(id string, fm Frontmatter) (string, error) {
	if resolver, ok := s.store.(DossierPathResolver); ok {
		return resolver.DossierPath(id)
	}
	path := filepath.Join(s.cfg.DossierHome, fm.Slug)
	if NormalizeStatus(fm.Status) == StatusDone {
		path = filepath.Join(s.cfg.DossierHome, "archive", fm.Slug)
	}
	return path, nil
}

func (s *Service) pathForDossier(id string, fm Frontmatter, listedPath string) string {
	if listedPath != "" {
		return listedPath
	}
	path, _ := s.resolveDossierPath(id, fm)
	return path
}

// contractOwnerNames returns the display names of a dossier's contract owners,
// deduplicated and in document order.
func (s *Service) contractOwnerNames(roster *Roster, hasRoster bool, refs []ContractRef) []string {
	var names []string
	seen := map[string]bool{}
	for _, ref := range refs {
		name := strings.TrimSpace(ref.Owner)
		kind, identity := delegationOwner(name)
		if hasRoster && roster != nil {
			if username, ok, _ := roster.ResolvePerson(identity); ok {
				name = roster.DisplayName(username)
				if kind == "agent" || roster.Kind(username) == "agent" {
					name += " (agent)"
				}
			}
		} else if kind == "agent" {
			name = "agent:" + NormalizeUsername(identity)
		}
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

func (s *Service) contractAssignments(roster *Roster, hasRoster bool, refs []ContractRef) []ContractAssignment {
	assignments := make([]ContractAssignment, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		owner := s.contractOwnerNames(roster, hasRoster, []ContractRef{ref})
		if len(owner) == 0 {
			continue
		}
		state := "accepted"
		if ref.Open {
			state = "open"
		}
		key := owner[0] + "\x00" + state
		if seen[key] {
			continue
		}
		seen[key] = true
		assignments = append(assignments, ContractAssignment{Owner: owner[0], State: state})
	}
	return assignments
}

// leadScopeRoles reports why a dossier matches the active lead filter: as
// lead and/or as owner of a Delegation Contract. It is nil when the filter is
// inactive or nothing matches. "Assigned to me" covers both, so a contract
// addressed to someone is findable without opening every dossier.
func (s *Service) leadScopeRoles(roster *Roster, hasRoster bool, scope leadScope, lead string, refs []ContractRef) []string {
	if !scope.active {
		return nil
	}
	var roles []string
	if scope.matches(lead) {
		roles = append(roles, "lead")
	}
	var open, accepted bool
	for _, ref := range refs {
		if !scope.matches(contractOwnerUsername(roster, hasRoster, ref.Owner)) {
			continue
		}
		if ref.Open {
			open = true
		} else {
			accepted = true
		}
	}
	if open {
		roles = append(roles, "contract (open)")
	}
	if accepted {
		roles = append(roles, "contract (accepted)")
	}
	return roles
}

func (s *Service) List(ctx context.Context, req ListReq) (Result, error) {
	fms, err := s.store.List("all")
	if err != nil {
		return Result{OK: false}, WrapError(ErrInternal, "failed to list dossiers", err)
	}

	var filtered []ListedFrontmatter
	roster, hasRoster := s.currentRoster()
	query := NewQuery(req.Query)
	currentUsername, _ := s.CurrentUser()
	scope, candidates := newLeadScope(roster, hasRoster, req.Lead, currentUsername)
	if len(candidates) > 0 {
		members := make([]RosterMember, 0, len(candidates))
		for _, username := range candidates {
			members = append(members, RosterMember{Username: username, DisplayName: roster.DisplayName(username)})
		}
		return Result{
			OK:   false,
			Data: members,
			NextActions: []NextAction{
				`Ask the user which teammate they mean, naming each candidate's display name.`,
				`Call dossier_list again with lead set to the chosen username.`,
			},
		}, NewError(ErrAmbiguousTarget, fmt.Sprintf("lead %q is ambiguous; candidates: %s", strings.TrimSpace(req.Lead), strings.Join(candidates, ", ")))
	}
	leadMatches := 0
	matchedByID := map[string][]string{}
	attentionFilter := strings.ToLower(strings.TrimSpace(req.Attention))
	if attentionFilter != "" && attentionFilter != "none" && attentionFilter != "fyi" && attentionFilter != "decide" && attentionFilter != "blocked" {
		return Result{OK: false}, NewError(ErrInvalidFrontmatter, "attention filter must be none, fyi, decide, or blocked")
	}
	for _, fm := range fms {
		if attentionFilter != "" {
			level := "none"
			if fm.Attention != nil {
				level = fm.Attention.Level
			}
			if level != attentionFilter {
				continue
			}
		}
		matchedAs := s.leadScopeRoles(roster, hasRoster, scope, fm.Lead, fm.ContractRefs)
		if scope.active && len(matchedAs) == 0 {
			continue
		}
		if scope.unresolved {
			leadMatches++
		}
		if !matchesInterfaces(fm.Interfaces, req.Interfaces) {
			continue
		}
		leadView := s.displayLead(roster, hasRoster, fm.Lead)
		leadDisplay := leadView.DisplayName
		if !query.IsEmpty() && !query.Matches(Haystack(ListItem{
			Name:         fm.Name,
			Slug:         fm.Slug,
			Description:  fm.Description,
			Lead:         leadDisplay,
			LeadUsername: NormalizeUsername(fm.Lead),
			Interfaces:   fm.Interfaces,
		})) {
			continue
		}
		if req.Status == "" {
			if !fm.Status.IsOpen() {
				continue
			}
		} else if !(req.Status == "all" || string(fm.Status) == req.Status || fm.Status == NormalizeStatus(Status(req.Status))) {
			continue
		}
		filtered = append(filtered, fm)
		if scope.active {
			matchedByID[fm.ID] = matchedAs
		}
	}

	sortListedFrontmatters(filtered)

	// Routing views need each listed Dossier's body. Read them in one streaming
	// pass: a point Read per ID rescans the whole store to resolve the ID, which
	// made this O(n²) in file reads.
	var scanWarnings []Warning
	var linksByID map[string]ExternalLinkSet
	if includesListView(req.Include, "monitors") || includesListView(req.Include, "references") {
		wanted := make(map[string]bool, len(filtered))
		for _, listed := range filtered {
			wanted[listed.ID] = true
		}
		linksByID = make(map[string]ExternalLinkSet, len(filtered))
		var scanErr error
		scanWarnings, scanErr = s.scanDossiers("all", func(d *Dossier) error {
			if wanted[d.Frontmatter.ID] {
				linksByID[d.Frontmatter.ID] = ParseExternalLinks(d.DistilledState.Body)
			}
			return nil
		})
		if scanErr != nil {
			return Result{OK: false}, WrapError(ErrInternal, "failed to read dossier routing links", scanErr)
		}
	}

	var items []ListItem
	for _, listed := range filtered {
		fm := listed.Frontmatter
		dossierPath := s.pathForDossier(fm.ID, fm, listed.Path)
		leadView := s.displayLead(roster, hasRoster, fm.Lead)
		item := ListItem{
			ID:                        fm.ID,
			Name:                      fm.Name,
			Slug:                      fm.Slug,
			Status:                    string(fm.Status),
			Description:               fm.Description,
			Lead:                      leadView.DisplayName,
			LeadUsername:              leadView.Username,
			LeadFormer:                leadView.Former,
			Interfaces:                append([]string(nil), fm.Interfaces...),
			NextAction:                fm.NextAction,
			Priority:                  string(fm.Priority),
			DueDate:                   fm.DueDate,
			Attention:                 fm.Attention,
			Path:                      dossierPath,
			Revision:                  listed.Revision,
			HasOpenDelegationContract: listed.HasOpenDelegationContract,
			ContractOwners:            s.contractOwnerNames(roster, hasRoster, listed.ContractRefs),
			ContractAssignments:       s.contractAssignments(roster, hasRoster, listed.ContractRefs),
			MatchedAs:                 matchedByID[fm.ID],
		}
		if links, ok := linksByID[fm.ID]; ok {
			if includesListView(req.Include, "monitors") {
				item.Monitors = links.ActiveMonitors
			}
			if includesListView(req.Include, "references") {
				item.References = links.References
			}
		}
		items = append(items, item)
	}

	warnings := scanWarnings
	if scope.unresolved && leadMatches == 0 {
		warnings = append(warnings, Warning(fmt.Sprintf("lead %q did not match any team member; check dossier_team for the roster.", strings.TrimSpace(req.Lead))))
	}
	return Result{
		OK:       true,
		Data:     items,
		Warnings: warnings,
	}, nil
}

type SearchReq struct {
	Query string
	Scope SearchScope
}

func (s *Service) Search(ctx context.Context, req SearchReq) (Result, error) {
	if req.Scope.DossierID != "" {
		d, _, err := s.store.Read(req.Scope.DossierID)
		if err != nil {
			return Result{}, err
		}
		req.Scope.DossierID = d.Frontmatter.ID
	}

	hits, err := s.search.Search(ctx, req.Query, req.Scope)
	if err != nil {
		return Result{}, WrapError(ErrInternal, "search failed", err)
	}
	roster, hasRoster := s.currentRoster()
	frontmatters, listErr := s.store.List("all")
	if listErr != nil {
		return Result{}, WrapError(ErrInternal, "failed to map search leads", listErr)
	}
	leadsByID := make(map[string]string, len(frontmatters))
	for _, fm := range frontmatters {
		leadsByID[fm.ID] = fm.Lead
	}
	for i := range hits {
		if lead := leadsByID[hits[i].DossierID]; lead != "" {
			view := s.displayLead(roster, hasRoster, lead)
			hits[i].Lead = view.DisplayName
			hits[i].LeadFormer = view.Former
		}
	}

	return Result{
		OK:   true,
		Data: hits,
	}, nil
}
