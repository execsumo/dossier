# Proposal: Automatic Session Observations

**Audience:** Product and Engineering  
**Status:** Discussion proposal; not approved for implementation

## Summary

Make Dossier less dependent on someone remembering to save. For a session bound to a Dossier, capture meaningful work as it happens, retain links to the source transcript, and use those records to keep the operational brief current.

The agent should not be interrupted or prompted to save. Automatic capture should be local-first, source-backed, and safe to sync with a team.

## Why consider this

Today Dossier's Claude Code hooks provide useful lifecycle plumbing:

- `SessionStart` syncs and injects the bound Dossier and its instructions.
- `PreCompact` and `SessionEnd` archive transcript material.
- Neither hook distills that material into the Distilled State. An agent- or user-initiated save is still required.
- Dossier's former `Stop` save nudge was removed because it added friction and did not reliably produce a save.

This preserves raw evidence, but it leaves a gap between “the work happened” and “the brief reflects the work.” Automatic observations could close that gap without bringing back the nudge.

## Proposed experience

For a session bound to a Dossier:

1. Dossier silently notices new session material as turns complete.
2. It extracts meaningful observations—such as decisions, completed work, blockers, and changes to constraints—with references to the source transcript.
3. It keeps those observations as an append-only history.
4. It uses them to maintain the Dossier's current operational brief under explicit section-level rules.
5. On resume, the agent sees the updated brief and can retrieve the supporting source when needed.

Unbound sessions should not be captured into an arbitrary Dossier. No hook should ask the agent to take another turn, and session progress should not wait on network sync.

## Product and data principles

- **Separate history from current state.** Observations are source-linked records; the Distilled State remains the canonical operational brief, not a transcript summary.
- **Keep evidence.** Every extracted observation should point to the transcript material that supports it. Preserve the original transcript; do not replace it with generated text.
- **Use section policies.** Define which sections may be updated automatically, which require schema checks, and which are protected. In particular, changes to objectives, Done When, and constraints must not be silently inferred or discarded.
- **Preserve provenance and conflicts.** Attribute observations to their session and author. Team Sync must remain local-first and conflict-honest; concurrent edits must not become last-write-wins.
- **Keep hooks quiet and bounded.** No user-facing prompt or additional agent turn. Avoid a model call on every turn; process only after enough new material accumulates. A failure must not block Claude Code and must be visible through Dossier diagnostics.
- **Respect existing boundaries.** Capture only for a bound Dossier, keep machine-local session bindings/config local, and continue using files as the source of truth.

## Suggested implementation shape

Use Claude Code's verified `Stop` hook as a low-cost signal that new transcript material may be available. It is not currently installed by Dossier. Track a per-session processing watermark so each source range is handled once. Run extraction only when a configured or fixed material threshold is reached, and append resulting observations with transcript provenance.

The extraction and brief-update policy should be shared core behavior, not Claude-specific business logic. The Claude hook should stay a thin trigger. SessionStart can render the already-prepared brief without waiting for a model call; existing SessionEnd and PreCompact transcript archival remain useful as source capture and fallback.

The exact persistence representation—existing artifacts/audit facilities or a new file format—needs an engineering decision. Do not add a database or a second source of truth.

## Rollout proposal

1. **Validate capture:** prototype silent, bound-session capture in Claude Code. Measure hook latency, extraction cost, duplicate/missed ranges, and transcript provenance. Do not change the Distilled State automatically in this phase.
2. **Validate brief updates:** use real dogfood cases to define section policies and compare generated updates against the existing session-evaluation and resume-evaluation checks. Start with low-risk progress/current-state content; protect work-definition fields until policy and evidence are reliable.
3. **Team Sync pilot:** verify append-only observations, author attribution, local-first behavior, and concurrent-update conflict handling on the existing sandbox before enabling for teammates.

Each stage should be independently useful; stop if automatic capture does not measurably reduce missed saves or if resume quality regresses.

## Success measures

- Fewer sessions end with useful work missing from the Dossier's current state.
- Resume/evaluation quality is maintained or improved versus the current guide and save workflow.
- No extra agent turns; hook latency stays within an agreed small budget, including when extraction is due.
- Observation records are traceable to source, idempotent across retries, and survive Team Sync without silent overwrite.
- Failures and unsupported transcript access are reported rather than silently treated as successful capture.

## Decisions for PM and Engineering

1. Should the first release only capture observations, or also automatically update explicitly safe sections of the Distilled State?
2. Which section types are safe for automatic updates, and what evidence or validation is required for protected fields such as constraints?
3. What is the acceptable extraction latency and inference cost, and should users be able to disable automatic extraction?
4. How should observations appear in the TUI, MCP, and recall/search surfaces without overwhelming the brief?
5. Which existing store and Team Sync mechanisms can represent this append-only data without creating a parallel source of truth?
