package core

import (
	"context"
	"time"
)

// Revision represents a content revision hash.
type Revision string

// ListedFrontmatter pairs a dossier's frontmatter with signals a Store already
// has in hand from the same file read it did to get the frontmatter, so a
// caller needing them doesn't force a second read over the Archive. Today
// that's just the open-delegation-ask marker, derived from a body a List
// implementation already had to read and parse to extract Frontmatter.
type ListedFrontmatter struct {
	Frontmatter
	// Path is the actual containing directory for stores that can report it.
	// It is adapter metadata, not part of the public serialized list contract.
	Path string `json:"-"`
	// Revision is the current content revision when the store can derive it
	// during its frontmatter scan. List surfaces use it as the optimistic
	// concurrency base when opening an editor without a second read.
	Revision Revision
	// HasOpenDelegationContract reports whether any `## Delegation Contracts`
	// block in the body has a field that isn't yet [decided] (guide.md §4).
	HasOpenDelegationContract bool
	// ContractRefs lists the owner and open state of each Delegation Contract,
	// so the lead filter can also match contract owners.
	ContractRefs []ContractRef
}

// DossierPathResolver is an optional store capability for resolving the
// actual on-disk directory, including archived Dossiers and legacy placement.
type DossierPathResolver interface {
	DossierPath(slugOrID string) (string, error)
}

// Store defines the CRUD contract for persistence.
// RosterStore is the optional store capability for the synced team roster.
// Keeping it optional preserves lightweight in-memory stores used by older
// callers while filesystem-backed services expose the full team API.
type RosterStore interface {
	ReadRoster() (*Roster, error)
	WriteRoster(*Roster) error
}

// RosterSnapshot is the stored roster file as it stood at one moment.
type RosterSnapshot struct {
	Content []byte
	Found   bool
}

// RosterRollbackStore lets team create restore the roster if the initial push
// fails, without bringing serialization or filesystem operations into core.
// RosterAuditStore stores synced root-level audit shards for team.yaml actions,
// which do not belong to any individual Dossier.
type RosterAuditStore interface {
	AppendTeamAudit(AuditEvent) error
}

// TeamJoinReader lists the authors who have a team_created or team_joined
// record in the synced team-audit shards, so doctor can compare them with the
// roster.
type TeamJoinReader interface {
	TeamJoinAuthors() ([]string, error)
}

type RosterRollbackStore interface {
	RosterStore
	SnapshotRoster() (RosterSnapshot, error)
	RestoreRoster(RosterSnapshot) error
}

// RosterConflictStore adds the raw YAML boundary needed to inspect and restore
// a root-level team.yaml conflict without bringing serialization into core.
type RosterConflictStore interface {
	RosterStore
	ReadRosterYAML() (string, error)
	DecodeRosterYAML(string) (*Roster, error)
}

type Store interface {
	Init() error
	Read(slugOrID string) (*Dossier, Revision, error)
	ReadRevision(slugOrID string, rev Revision) (*Dossier, error)
	List(statusFilter string) ([]ListedFrontmatter, error)
	Write(d *Dossier, base Revision) (Revision, error)
	// RenameSlug is the legacy slug-only store operation. Service.Rename uses
	// Renamer when a title and/or slug change must be committed atomically.
	RenameSlug(dossierID string, newSlug string, base Revision) (*Dossier, Revision, error)
	WriteArtifact(dossierID string, a *Artifact) error
	ReadArtifact(dossierID string, artifactID string) (*Artifact, error)
	ListArtifacts(dossierID string) ([]Artifact, error)
	AppendAudit(dossierID string, e AuditEvent) error
	ReadAuditLog(dossierID string) ([]AuditEvent, error)
	ValidateAuditShards(dossierID string) []string
	// ValidateArtifactFiles reports files in artifacts/ that are not artifacts.
	// artifacts/ is frontmatter-only, so such a file is uncitable and absent
	// from the evidence index while still being findable by search.
	ValidateArtifactFiles(dossierID string) []string
	EnsureAuditDir(dossierID string) error
	WriteSessionStash(dossierID string, author string, sessionID string, content string) error

	// Session bindings
	SaveSessionBinding(binding *SessionBinding) error
	GetSessionBinding(sessionID string) (*SessionBinding, error)
	ClearSessionBinding(sessionID string) error

	// Conflicts
	WriteConflict(conflict *Conflict) error
	ReadConflict(conflictID string) (*Conflict, error)
	ListConflicts() ([]Conflict, error)
	ResolveConflict(conflictID string, updated *Conflict) error

	// Context library
	WriteLibraryContext(data LibraryData) error

	// Context assets — the embedded Guide and Operating Instructions projected
	// into <home>/context/. Core cannot reach the embedded originals itself
	// (TestCorePackageIsPure forbids importing dossier/assets), so the adapter
	// owns both the projection and the fallback.
	EnsureContextAssets() ([]string, error)
	ReadContextAsset(name string) (string, error)
	StaleContextAssets() []string
}

// SessionBindingStore is an optional bulk-read capability used by archive and
// doctor to clear completed work's bindings and report missing Dossier targets.
type SessionBindingStore interface {
	ListSessionBindings() ([]SessionBinding, error)
}

// DossierScanner is an optional bulk-read capability for use-cases that need
// every Distilled State body. It lets a filesystem store parse each dossier
// once without forcing the N+1 List-then-Read pattern. The callback keeps
// bodies streaming rather than retaining the whole store in memory.
type DossierScanner interface {
	ScanDossiers(statusFilter string, visit func(*Dossier) error) error
}

// LibraryDossier represents a dossier summarized in the context library.
type LibraryDossier struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status"`
	Slug        string `json:"slug"`
	NextAction  string `json:"next_action"`
	Priority    string `json:"priority"`
}

// LibraryData is the input data used to render the context library.md template.
type LibraryData struct {
	Harness      string           `json:"harness"`
	Capabilities map[string]bool  `json:"capabilities"`
	Warnings     []string         `json:"warnings"`
	OpenDossiers []LibraryDossier `json:"open_dossiers"`
}

// SearchScope limits the scope of search operations.
type SearchScope struct {
	DossierID string // Empty means global search
}

// Hit represents a single search result.
type Hit struct {
	DossierID   string `json:"dossier_id"`
	DossierName string `json:"dossier_name"`
	Lead        string `json:"lead,omitempty"`
	LeadFormer  bool   `json:"lead_former,omitempty"`
	ArtifactID  string `json:"artifact_id,omitempty"`
	Title       string `json:"title"`
	Path        string `json:"path"`
	Snippet     string `json:"snippet"`
	LineNumber  int    `json:"line_number,omitempty"`
}

// Searcher defines the interface for text searches.
type Searcher interface {
	Search(ctx context.Context, query string, scope SearchScope) ([]Hit, error)
}

// Tokenizer defines the interface for token estimation.
type Tokenizer interface {
	Estimate(text string) int
}

// InstallOpts controls hook installation options.
type InstallOpts struct {
	Interactive      bool
	YesToAll         bool
	StableBinaryPath string
}

// Harness defines the capability detection and integration lifecycle for a client.
type Harness interface {
	Name() string
	Detect() (Capabilities, error)
	Install(opts InstallOpts) error
	Uninstall(opts InstallOpts) error
}

// PostInstallAdvisor lets a harness adapter report notes about an install that
// only it can know — e.g. that the harness must restart to load what was written.
type PostInstallAdvisor interface {
	PostInstallNotes() []string
}

// HarnessRegistry manages the set of supported client harnesses.
type HarnessRegistry interface {
	All() []Harness
	Get(name string) (Harness, error)
}

// ActiveHarnessResolver is the optional registry capability that names the
// harness owning the *current process*, as opposed to the ones merely present
// on the device.
//
// It exists because Detect() is deliberately device-level: Claude Code reports
// its full capability set from the existence of ~/.claude.json, which is the
// right answer for "what can this machine do" (init, doctor, harness list) and
// the wrong one for "which harness is this session running under". Without this
// port, any question of the second kind degenerated into scanning the registry
// for the first harness with Capabilities.LiveSession() — which on a machine
// with Claude Code configured always answered "claude-code", including inside a
// live Pi session, because registration order decided it.
//
// Adapters answer from process-level evidence (session environment variables,
// the Pi session pointer) rather than from files on disk. Implementations
// return ok=false when no harness owns this process; callers must then fall
// back rather than treat the first registered harness as the answer.
//
// Separate from HarnessRegistry for compatibility with the lightweight test
// registries that predate it, which supply only All/Get.
type ActiveHarnessResolver interface {
	ActiveHarness() (Harness, Capabilities, bool)
}

// Evaluator runs one isolated model call for an automatic session eval
// (ADR 0016). Prompts and scoring live in core; the adapter only executes the
// call, and must keep it isolated from the user's harness configuration (no
// hooks, MCP servers, memory, or tools) so an eval can neither recurse into
// Dossier nor be contaminated by it.
type Evaluator interface {
	Complete(ctx context.Context, call EvalCall) (text string, costUSD float64, err error)
}

// EvalCall is one isolated model call.
type EvalCall struct {
	Model string
	// Effort is the reasoning effort level; empty uses the model's default.
	Effort string
	Prompt string
}

// Clock defines a mockable interface for wall time.
type Clock interface {
	Now() time.Time
}

// SyncConflict captures a both-modified file.
type SyncConflict struct {
	Path           string
	LocalContent   []byte
	RemoteContent  []byte
	LocalDeleted   bool
	RemoteDeleted  bool
	LocalRevision  string
	RemoteRevision string
}

// SyncExcluded describes an oversized file refused from the commit.
type SyncExcluded struct {
	Path    string
	Size    int64
	Warning string
}

// SyncReport is the result of one Sync run.
type SyncReport struct {
	Pulled        bool
	Pushed        bool
	CommitSHA     string
	CommitMessage string
	Conflicts     []SyncConflict
	Excluded      []SyncExcluded
	Ahead         int
	Behind        int
	Error         string
	AuthFailed    bool
}

// SyncStatus is a read-only snapshot.
type SyncStatus struct {
	Ahead               int
	Behind              int
	LastAttempt         time.Time
	LastSuccessPull     time.Time
	LastSuccessPush     time.Time
	LastError           string
	AuthState           string
	Conflicts           []SyncConflict
	UnresolvedConflicts int
	Dirty               int
}

// Renamer is the optional atomic rename capability implemented by stores that
// can update a dossier's title and/or slug in one operation. It is separate
// from Store for compatibility with lightweight test and third-party stores
// that predate title renames.
type Renamer interface {
	Rename(dossierID string, newSlug string, newName string, base Revision) (*Dossier, Revision, error)
}

// Syncer defines the port for synchronizing the dossier store with a remote.
type Syncer interface {
	Sync(ctx context.Context) (SyncReport, error)
	Status(ctx context.Context) (SyncStatus, error)
	CheckRemoteEmpty(ctx context.Context, url string) error
	Create(ctx context.Context, url, branch string) error
	Clone(ctx context.Context, url, dir string, depth int) error
}

// RemoteAccessChecker is an optional sync capability used to verify access
// before a join changes the local store. Optional keeps lightweight test
// Syncers and older adapters source-compatible.
type RemoteAccessChecker interface {
	CheckRemoteAccess(ctx context.Context, url string) error
}

// RemoteAccessError is implemented by sync adapters that preserve typed
// authentication versus visibility failures without importing their package.
type RemoteAccessError interface {
	error
	AccessKind() string
}

// LocalSyncStatuser is the optional no-network status capability used by
// session and MCP attention paths. A normal Status may fetch the remote, which
// is not acceptable while returning an interactive response.
type LocalSyncStatuser interface {
	LocalStatus(ctx context.Context) (SyncStatus, error)
}

// SyncConflictFileStore lets conflict resolution inspect/restore a shared file
// without giving core direct filesystem access.
type SyncConflictFileStore interface {
	ReadSyncConflictFile(path string) ([]byte, error)
	WriteSyncConflictFile(path string, content []byte) error
	RemoveSyncConflictFile(path string) error
}
