# Standing merge authorization

## Status

Accepted, 2026-12-29 ([issue 10](https://github.com/mfittko/g-way/issues/10), [PR 11](https://github.com/mfittko/g-way/pull/11))

Amended by [0050](./0050-merge-after-base-refresh.md) for the draft_gate head condition

## Context

The dev-loops default `autonomy.humanMergeOnly: true` refuses every agent merge, so each PR waits for a manual merge. The operator `mfittko` granted a standing authorization on 2026-12-29, on the condition that all gates are clean.

The [dev-loops merge preconditions](https://github.com/mfittko/dev-loops/blob/main/skills/docs/merge-preconditions.md) accept a standing authorization only when `autonomy.humanMergeOnly` is `false` and an accepted decision record names the condition. The config alone authorizes nothing.

## Decision

The operator `mfittko` authorizes the orchestrator (main agent) to merge through the dev-loops merge wrapper when all of these hold at the current head:

- a clean `draft_gate` verdict
- a clean `pre_approval_gate` verdict
- zero unresolved review threads
- a green gate evidence audit
- green CI

If a commit lands after the `draft_gate` verdict, either `draft_gate` runs clean again at the new head or the operator gives a fresh approval. The merge wrapper does not check this, so the orchestrator does.

Subagents never merge.

Each of these needs a fresh operator approval for that merge:

- a PR over the size budget
- a PR that touches a T1 (high-risk) path; none is configured today
- a stable release

## Consequences

- Every change inside the size budget, including token, proxy, migration and workflow changes, merges without a human review. The approvals listed above still apply.
- Copilot review rounds are off, so the local gates are the only review.
- A merge to `main` also triggers the Docker and Pages workflows.
- Rollback: set `autonomy.humanMergeOnly: true` in `.devloops` and supersede this record.
