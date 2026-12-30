# ADR 0001: Input binding, retarget identity, replay, and manifest preservation

- Status: Accepted
- Date: 2026-12-16
- Scope: Input binding at durable request creation, watched-branch retarget
  identity, replay versus current-pipeline rerun, and manifest preservation.
- Related: input-binding and retarget enforcement (commit `b3e2085`),
  queued-head suppression and explicit unresolved inputs (commit `41968d0`),
  manifest and replay schemas (commit `419f315`), replay lineage
  (commit `a2ee4a3`), rebuildable recovery projections, and
  [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (immutable execution plan: intent fixed before dispatch, manifest
  remains observed evidence)

## Context

Two conflicting readings of the input contract were possible. One reading
resolved each input side's branch head at dispatch or first execution; the
other froze the pairing when the job request was created. The dispatch-time
reading let a queued job expand to a newer branch head, and it made replay
ambiguous. Reconstructing inputs from a commit's original
`repo/branch` also loses the watched branch identity after a branch retarget
(for example a commit created on `staging` and promoted to `production`).

Immutable job manifests and replay depend on one
unambiguous answer to four questions:

1. When and how are input bindings fixed?
2. Is any late-binding state supported?
3. What identity does a branch retarget bind?
4. When is re-execution a replay versus a current-pipeline rerun, and what
   does a manifest preserve?

This ADR fixes those answers for input-binding schema version 1, manifest
schema version 1, and reproduce schema version 1. It codifies the behavior
established by durable input binding, retarget enforcement, and immutable
manifests and replay rather than introducing a new execution model.

## Decision

### 1. Bind once, at durable job-request creation

A job's execution request is created and persisted before the job can be
queued for dispatch: in `newJobRec` for triggered, manual, and replay jobs.
This is the single bind point.

- The daemon walks the pipeline's input declaration into its repo-scoped
  leaves, including leaves nested in cross, join, group, and union inputs.
  Each leaf's declaration order path and view key are preserved.
- For every leaf, the request records one immutable binding
  (`inputBinding`, `inputBindingsVersion = 1`):
  - `path`: the leaf's index path from the root input through nested
    containers;
  - `key` and `name`: the leaf's view key and declared input name;
  - `repo` and `branch`: the **watched** repository and branch declared by
    that leaf, not the commit record's origin branch;
  - `commit`: the immutable commit ID fixed for that leaf at request
    creation, or the empty string when that side had no finished head at
    request creation.
- The pairing inputs are:
  - a trigger fired by a finished watched commit: the firing commit on
    every leaf whose watched `repo/branch` matches, and each other leaf's
    current finished head at that moment;
  - a manual run: current finished heads, explicit provenance revisions,
    or the frozen input revision set of an existing job;
  - a replay: the original job's recorded bindings (see section 3).
- `InputCommits` remains the deduplicated, ordered list of non-empty bound
  commit IDs for compatibility, provenance, and API surfaces. It is not the
  authority for which input leaf or watched branch a commit belongs to.
  `InputBindings` is that authority.
- A versioned binding set must cover every declared input leaf exactly
  once and must match each leaf's declared repo/branch. A missing binding,
  duplicate binding, watched-identity mismatch, unsupported binding version,
  or bound commit that cannot be loaded is an explicit execution-request
  error. It is never repaired by reading a current branch head.
- After the durable job record is written, bindings are immutable. Dispatch,
  queue wait, restart, retry, and replay only load the recorded binding
  commit IDs. They never re-resolve a branch head.
- A commit-finished on a non-watched branch produces no job. Branch
  movement after request creation does not change any existing job's
  inputs; it can only affect jobs whose requests are created later.

This supersedes the old dispatch-time language in
`docs/architecture/correctness-invariants.md`; the enforcement points are
`newJobRec`, `requestBindings`, and `requestHeads` in `execution_plan.go`,
`validateInputBindings` in `internal/execution`, and the frozen-binding
dispatch in `execute.go`.

### 2. No implicit late binding; empty is final for that job

Input-binding version 1 supports no late-binding state.

- A leaf with no finished head at request creation is bound with an empty
  `commit`. That is an explicitly empty side, not a pending binding. It
  stays empty for the life of that job even if the branch gains a head
  while the job is queued or running. An empty side contributes no datums;
  a cross or pairing with an empty side still follows the existing
  lone-job / no-datum rules.
- A missing binding entry is invalid rather than a placeholder. It fails
  the execution request explicitly.
- A side cannot be upgraded from empty to a commit after enqueue. If a
  future workflow needs genuine late binding (for example a durable
  "wait for first input" scheduler state), it must be represented by a new
  binding schema version and an explicit durable state with its own tests
  and semantics. It must not be added as an implicit fallback inside
  `requestHeads` or `runJob`.
- Waiting for placement, a host, or a pipeline slot is late **execution**,
  not late input binding. The input bindings remain frozen in all of those
  states.

This removes queued-time head expansion and keeps an unresolved input
an explicit request property.

### 3. Branch retarget identity is the watched branch, not the commit's origin

A commit record keeps the repository and branch on which it was started.
A branch retarget (`CreateBranch` / `RetargetBranch`) moves a branch ref to
an existing finished commit; it does not rewrite the commit's origin
branch. The retarget contract (commit `b3e2085`) enforces that the target
must be finished and journals the retarget durably.

Input binding identity is the tuple:

```text
(leaf path, leaf key, watched repo, watched branch, immutable commit ID)
```

It is not `(commit's original repo, commit's original branch)`. Therefore:

- A commit created on `staging` and retargeted onto a watched `production`
  branch is bound as `watched repo/ production @ <commit ID>`. A job that
  consumes it reconstructs the production side as that exact commit, not
  an empty side and not a later production head.
- A retarget is a trigger for pipelines watching the target branch,
  carrying the watched branch identity on the trigger event. A retarget to
  the same head is idempotent (no duplicate wave); a commit not placed on a
  watched branch triggers nothing. The retarget journal and durable delivery
  record keep recovery from firing the same retarget notification twice.
- Retargeting a branch later never changes an earlier job's bindings.
- If one commit is reachable from more than one watched branch, each input
  leaf binds its own watched identity plus the same immutable commit ID.

The binding schema stores the watched identity independently from the
commit record so retarget reconstruction never guesses from the commit's
origin branch.

### 4. Replay is exact reproduction; current-pipeline rerun is not replay

These are two distinct operations and must not share fallback semantics.

#### Replay (`sandman job replay`, `POST /api/v1/jobs/{id}/replay`)

Replay reproduces a terminal job's recorded execution as a **new** job,
never mutating the original job record or manifest. It:

- uses the original job's recorded per-leaf input bindings (watched repo,
  watched branch, and immutable commit), not current branch heads;
- uses the original job's recorded pipeline version. An archived immutable
  version record is authoritative; if it is not archived, the current
  pipeline record is accepted only when its version is the exact recorded
  version, otherwise replay fails explicitly and never falls back to the
  current pipeline head;
- uses the original job's recorded transform snapshot and recorded
  immutable image digest pinned as `repository@digest`. A missing or null
  digest, or an invalid digest, fails replay; replay never falls back to
  the tag's latest digest;
- fails explicitly if a recorded binding or commit cannot be
  reconstructed (a full replay is an error; failed-only reports the
  selected failed items as `unreplayable`);
- creates a new job with `replayOf`, `replayMode` (`full` or `failed-only`),
  and deterministic linked output branch `replay-<original-job-id>`. The
  original output branch and its commits are never moved or overwritten.
  Replay jobs are manual, so their outputs do not propagate downstream;
- carries the original binding schema/version and frozen bindings into the
  replay job record, so the replay job's own dispatch is also frozen;
- preserves the original manifest unchanged and records lineage in the new
  manifest (see section 5). A retry of a failed/killed replay creates a new
  linked attempt; an identical queued/running/successful replay is
  deduplicated. A queued/running replay settled by restart recovery stays
  linked to the original.

#### Current-pipeline rerun (`POST /api/v1/pipelines/{name}/run`)

A manual pipeline run, with current heads or explicit provenance, and a
manual run by existing job ID, is a **current-pipeline rerun**:

- it executes with the current pipeline record's transform, version, and
  image resolution rules, not an archived historical version or pinned
  historical digest;
- with no input selector it processes current finished branch heads; with
  provenance or a job ID it processes that explicit input revision set
  resolved against the current input declaration (the recorded job's
  frozen commit set for a job-ID rerun). If a requested revision cannot be
  mapped to a declared input leaf, the run errors rather than silently
  substituting a newer head;
- it publishes with normal manual-run output semantics (manual job, no
  downstream propagation), without replay lineage fields, and does not
  mutate the source job or manifest;
- it is not guaranteed reproducible against the original execution and must
  not be reported as replay.

Compatibility note: replay reconstructs retargeted inputs from recorded
watched bindings. A current-pipeline rerun maps explicit commits into the
current input declaration using the commit record's repository/branch; a
retarget whose watched branch differs from the commit's origin branch is
therefore rejected as outside the current input declaration rather than
silently changing inputs. Callers needing the exact retargeted execution
must use replay.

### 5. Manifest preservation

Every terminal job owns one immutable reproducibility manifest (schema
version 1), assigned on the first terminal save and embedded in the durable
job record. Re-saves, retries, restart recovery, exports, and replays never
recompute or rewrite an existing manifest. `sandman job reproduce` is
read-only.

The manifest records the information needed to answer what bound the job,
what ran, and what it produced, including:

- `inputBindingVersion` and `inputs[]` (`path`, `key`, `name`, watched
  `repo`, watched `branch`, immutable `commit`, empty for an explicitly
  empty side) plus `inputCommits`;
- recorded `pipelineVersion` and `pipelineVersionRef` (spec commit);
- `image`, nullable `imageDigest` (explicit `null` when unknown), and the
  redacted transform snapshot/hash (environment and secret names only);
- worker/runtime identity, output commit, datum summary, timestamps, and
  attempts;
- replay lineage on replay jobs only: `replayOf`, `replayMode`, and
  `replayBranch`.

Lineage is additive on the new job's manifest: the original manifest's
attempts are read and preserved unchanged; the replay job's manifest lists
the original attempt(s), earlier linked replay attempts, and its own
attempt, each by job ID and terminal state. No replay or retry writes to
the original manifest. A missing manifest field is reported by reproduce's
`missingFields` rather than invented; an empty binding commit is reported
as a missing commit binding.

The recovery-projection contract permits rebuildable indexes/checkpoints and
compaction of terminal publication-delivery history. Those structures are
derived acceleration state, never the authority for input bindings,
manifests, retarget identity, replay lineage, or delivery recovery
records. Rebuilding or compacting them must not alter or discard the
durable job-record bindings/manifests or the authoritative recovery
records; replay/reproduce read the job record, not an index. A job's
manifest remains available until the job record itself is removed under
the explicit retention policy.

## Compatibility rules

- **Input bindings:** version 1 is the only written schema for new job
  records. A record with `inputBindingVersion > 1` is rejected explicitly.
  Legacy records with version 0 and no bindings use the documented read
  compatibility path: frozen `InputCommits` are matched to input leaves by
  each commit's original repo/branch, unmatched commits or leaves are
  explicit errors, and current branch heads are never read. Legacy records
  cannot reconstruct a retargeted watched identity; that is an explicit
  error. New records never use the legacy path.
- **Empty sides:** an empty binding is valid in every schema version and
  is never filled later. Reproduce reports it as a missing commit binding;
  replay treats an unresolved binding as an error (full) or unreplayable
  (failed-only).
- **Retarget:** commit records keep their original branch. Bindings,
  triggers, manifests, replay, and explain diagnostics use the watched
  binding identity. Existing branch APIs and retarget idempotency behavior
  remain unchanged.
- **Pipeline versions and images:** replay's exact-version and
  pinned-digest rules are mandatory; no caller-visible fallback to the
  current pipeline version or latest digest is permitted.
- **Manifests:** schema 1 manifests are immutable once written. New
  evidence may be added only by a schema-version change; retries and
  replays link attempts on their own new manifest and never rewrite an
  existing one. Export schema 1 and `missingFields` stay backwards
  compatible.
- **Delivery recovery:** A10 indexes/compaction may change cost, not
  identity or durability. The durable delivery record keyed by
  `(repo, branch, commit id)` and durable job records remain authoritative
  for exactly-once delivery after restart and for retarget replay
  idempotency.

## Rejected alternatives

- **Resolve heads at dispatch or first execution (old A7 behavior).**
  Rejected because a queued job drifts with branch movement, cross/union
  pairings become nondeterministic, and replay cannot know what actually
  ran. Removed in `41968d0`.
- **Implicit late binding for empty or missing sides.** Rejected because it
  reintroduces dispatch-time divergence under another name. An empty side
  is final; genuine late binding requires an explicit schema version and
  state.
- **Store only `InputCommits` and infer sides from commit origin branches
  (old A5 behavior).** Rejected because branch retargeting preserves the
  origin branch and would reconstruct an empty or wrong side.
- **Rewrite a commit's origin branch on retarget.** Rejected because commit
  history and provenance are immutable; only branch refs move.
- **Replay using current heads, current pipeline version, or latest image
  digest.** Rejected because it silently changes the execution being
  reproduced. Replay fails explicitly instead.
- **Replay mutating the original job/manifest or publishing to the normal
  output branch.** Rejected because it destroys historical evidence and
  overwrites outputs. Replay creates a linked job on a linked branch.
- **Conflating replay with current-pipeline rerun.** Rejected because a
  manual/current run uses current definitions and is not exact
  reproduction. They have separate lineage and output semantics.
- **Recompute or rewrite manifests on retry/replay.** Rejected because
  manifests are immutable evidence; attempts are linked additively.
- **Make A10 derived indexes or compacted delivery history authoritative.**
  Rejected because indexes must be rebuildable and compaction must not
  lose pending work or recorded identity.

## Consequences and enforcement

- The binding write point is one function path (`newJobRec`), and dispatch
  consumes only `requestHeads`/`requestBindings` materialized from the
  durable record.
- Replay and reproduce depend on durable job records and archived pipeline
  versions; they do not consult current heads or mutable indexes.
- Tests pin the contract:
  - `TestInputBindingRetargetPreservesWatchedBranchAndCommit`,
    `TestQueuedJobDoesNotReadLaterHead`,
    `TestInitiallyEmptySideStaysEmptyAndPairingStillRuns`,
    `TestLegacyRequestCompatibilityAndUnsatisfiedBindings`,
    `TestRestartAndReplayPreserveBindings` (`input_binding_test.go`);
  - `TestBranchRetargetRejectsUnfinishedCommit`,
    `TestBranchRetargetFinishedTriggersAndIsIdempotent`,
    `TestBranchRetargetJournalRecoveryIdempotent`
    (`branch_integrity_test.go`);
  - `TestReplayFullUsesRecordedVersionDigestAndLinkedBranch`,
    `TestReplayRefusesCurrentHeadFallbackWhenVersionMissing`,
    `TestReplayFailedOnlySkipsSuccessesReportsCountsAndLinksAttempts`,
    `TestReplayRetryAndRestartLineage` (`replay_test.go`);
  - `TestJobManifestLifecycleAndImmutability`
    (`manifest_artifacts_test.go`);
  - ADR contract checks in `adr_input_binding_test.go`
    (`TestADRInputBindingFreezesRequestAndRetargetIdentity`,
    `TestADRReplayPinsRecordedIdentityAndPreservesOriginalManifest`).

See also `docs/architecture/correctness-invariants.md` sections 2, 4, and 7, and
`docs/guides/reproduce-replay.md`.
