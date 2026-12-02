// Package sync implements Dossier Team Sync over go-git (ADR 0005).
//
// It provides a pull → merge → commit → push cycle, store-wide sync locking,
// oversized-file exclusion, and path-aware conflict capture. Non-overlapping
// Dossier field/section changes are merged; other concurrent shared-path edits
// are preserved as conflicts. No Git merge markers land in the store, and core
// routes unresolved conflicts through its normal conflict workflow.
//
// Tests use local bare repositories; no network or GitHub access is required.
package sync
