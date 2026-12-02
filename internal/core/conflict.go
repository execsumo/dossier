package core

import "time"

// RosterConflictDossierID identifies a root-level team.yaml conflict.
const (
	RosterConflictDossierID = "__team_roster__"
	SyncFileConflictID      = "__sync_file__"
)

// Conflict represents a rejected concurrent edit or merge conflict preserved for human resolution.
type Conflict struct {
	ID                 string     `yaml:"id" json:"id"`
	DossierID          string     `yaml:"dossier_id" json:"dossier_id"`
	Kind               string     `yaml:"kind" json:"kind"`
	Path               string     `yaml:"path,omitempty" json:"path,omitempty"`
	BaseRevision       string     `yaml:"base_revision" json:"base_revision"`
	AttemptedRevision  string     `yaml:"attempted_revision" json:"attempted_revision"`
	Session            string     `yaml:"session,omitempty" json:"session,omitempty"`
	TS                 time.Time  `yaml:"ts" json:"ts"`
	RejectedBody       string     `yaml:"-" json:"rejected_body,omitempty"`
	RejectedEncoding   string     `yaml:"rejected_encoding,omitempty" json:"rejected_encoding,omitempty"`
	RejectedDeleted    bool       `yaml:"rejected_deleted,omitempty" json:"rejected_deleted,omitempty"`
	SharedDeleted      bool       `yaml:"shared_deleted,omitempty" json:"shared_deleted,omitempty"`
	DiffAgainstCurrent string     `yaml:"-" json:"diff_against_current,omitempty"`
	ResolvedAt         *time.Time `yaml:"resolved_at,omitempty" json:"resolved_at,omitempty"`
	ResolvedBy         string     `yaml:"resolved_by,omitempty" json:"resolved_by,omitempty"`
	Choice             string     `yaml:"choice,omitempty" json:"choice,omitempty"`
}

// ConflictDetail is the current, side-by-side view of a conflict. The stored
// diff is intentionally not reused: the shared body may have changed since
// the conflict was created.
type ConflictDetail struct {
	Conflict    Conflict `json:"conflict"`
	DossierName string   `json:"dossier_name"`
	DossierSlug string   `json:"dossier_slug"`
	Shared      string   `json:"shared"`
	Mine        string   `json:"mine"`
	Diff        string   `json:"diff"`
}
