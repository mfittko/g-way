# Merge after a base refresh

## Status

Accepted, 2026-12-29 ([issue 50](https://github.com/mfittko/g-way/issues/50), [PR 51](https://github.com/mfittko/g-way/pull/51))

Amends [0010](./0010-standing-merge-authorization.md) for the draft_gate head condition

## Context

Record 0010 needs a clean `draft_gate` verdict at the current head, or a fresh operator approval. The merge wrapper refuses a PR that does not contain the current `main`. When another PR merges first, the branch needs a merge of `main`, and the head changes although the PR's own changes stay identical.

The dev-loops rule [`GATE-EXEC-BASE-MERGE-VERDICT-CARRY`](https://github.com/mfittko/dev-loops/blob/main/skills/docs/gate-coordinator-contract.md) already decides whether a verdict stays valid after a base merge. It records `carry_verdict` in the carried-heads comment of the PR when every file of the PR is identical at both heads and `main` changed none of them.

The operator `mfittko` approved this amendment on 2026-12-29.

## Decision

A clean `draft_gate` verdict at an earlier head also counts for the standing authorization when all of these hold:

1. The carried-heads record of the PR holds a `carry_verdict` entry for `draft_gate` from that head to the current head.
2. Every commit that the branch itself added after that head is a merge of `origin/main`. `git rev-list --first-parent --no-merges <old head>..<current head>` prints nothing, and the second parent of each merge is a commit of `origin/main`.
3. A `pre_approval_gate` round that ran at the current head is clean. A carried verdict does not count here.
4. CI is green at the current head.

The orchestrator checks these conditions before the merge, because the merge wrapper does not check conditions 1, 2 and 3 for this case.

All other conditions of record 0010 stay in force.

## Consequences

- A PR that only needs a merge of `main` merges without a second `draft_gate` round or a new approval. It still needs a new `pre_approval_gate` round and a new CI run.
- If `main` changed a file of the PR, or a later commit changes the PR itself, record 0010 applies unchanged: `draft_gate` runs clean again at the new head or the operator gives a fresh approval.
- Rollback: supersede this record. Record 0010 then applies without the amendment.
