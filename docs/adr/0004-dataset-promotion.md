# ADR 0004: Dataset promotion — plan, apply, rollback, and audit

- Status: Accepted
- Date: 2026-12-17
- Bead: `sandman-9j9.3.8`
- Implemented by: `sandman-9j9.3.9` (plan), `sandman-9j9.3.10` (apply +
  audit), `sandman-9j9.3.11` (rollback), `sandman-9j9.3.12` (CLI/JSON
  contracts), `sandman-9j9.3.13` (promotion × downstream/conflict tests);
  quality integration `sandman-9j9.3.18`
- Related: [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (watched-branch identity, bindings, manifests), [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (frozen execution intent), historical-execution regression combination 11
  and the explicit branch-promotion boundary in
  [`../historical-execution-regressions.md`](../contributing/historical-execution-regressions.md),
  deployment idempotency B3 (`sandman-9j9.1.13`–`.1.15`),
  [`../json-contracts.md`](../reference/json-contracts.md), and the state ownership
  contract in [`../state-ownership.md`](../operations/state-ownership.md).

## Context

Sandman already has the primitives a promotion needs, but no user-facing
promotion contract:

- A finished commit is an immutable revision whose resolved view is a set
  of paths backed by content-addressed blobs (`internal/store`: `CommitRec`,
  `fileOp`, `ResolveView`, `ReadBlob`). A branch is one pointer file under
  `repos/<repo>/refs/<branch>`.
- `Store.RetargetBranch` validates that a target commit is finished and in
  the same repository, then moves the branch pointer atomically under the
  store write lock. `createBranch` adds a retarget journal and calls the
  durable delivery path (`triggerForCommit` → `notifyCommit` →
  `consumeCommitDelivery`), which is idempotent per
  `(repo, watchedBranch, commitId)` delivery key.
- Delivery records have states `pending`, `delivering`, `delivered`, and
  `suppressed`; per-subscriber outcomes are recorded durably and a
  suppressed record can be promoted with `Record.Promoted()`. Branch
  retargeting onto a watched branch triggers each consuming pipeline once
  for the watched branch identity, never once per origin branch.
- A finished pipeline output commit carries `Provenance` (its input commits
  and their transitive provenance), and the producing job owns an immutable
  reproducibility manifest and execution plan identity.
- Project apply (`internal/project/deploy.go`, `internal/transactions`)
  established the lost-response/idempotency pattern: persistent deployment
  identity, a request fingerprint that refuses key reuse for a different
  request, durable terminal outcomes discoverable by transaction id or key,
  and reconciliation before any compensating action.

What is missing is a controlled, auditable way to move a destination branch
to a dataset revision. Operators need to see exactly what will change
(file-level diff and size deltas), who produced the revision (pipeline
provenance), whether quality gates pass, which downstream pipelines are
affected, what destination head the operation expects, and what rollback
would restore — before any mutation. Apply must refuse stale preconditions
and failed/unavailable validation, move the branch atomically at most once,
journal downstream delivery exactly once, and persist a durable audit
manifest that survives crashes and lost responses. Rollback must restore
the recorded prior revision safely without replaying unintended history.

This ADR fixes the promotion model, schemas, preconditions, reconciliation,
triggers, CLI/API surfaces, and the required test matrix for
`sandman-9j9.3.9`–`.3.13`. It does not define the project quality
expectation schema or check execution (those are `sandman-9j9.3.14`–`.3.19`);
promotion consumes their recorded outcomes.

## Decision

### 1. Promotion is a guarded, idempotent branch CAS

A promotion moves a destination branch pointer from the revision it
currently names (`expectedDestinationHead`) to an existing finished source
revision (`resultRevision`) in the **same repository**. It does not create a
new commit or rewrite history:

- Source revisions are immutable commits. Promoting an existing commit keeps
  its commit id, view, provenance, and manifest evidence intact.
- The destination is a branch ref in the same repository. Its current head
  is the revision being replaced; that head is also the recorded rollback
  revision.
- The branch-pointer CAS is the linearization point of apply. It must be
  performed under the store write lock with an explicit expected-head check,
  so a concurrent commit finish, branch retarget, or competing promotion
  cannot be lost or silently overwritten.
- Cross-repository promotion is **not** part of schema version 1. Commits
  belong to one repository and `Store.RetargetBranch` requires the commit's
  repository to equal the destination repository. A request whose source
  commit is in another repository fails explicitly with
  `promotion_cross_repo_unsupported`; it is never emulated by copying
  files into a new commit. A future cross-repository promotion would need a
  new materialization contract and schema version.

This deliberately reuses the existing branch-mutation and durable-delivery
primitives rather than adding a second publication mechanism.

#### Revision reference grammar

Both source and destination use the existing `repo@ref` convention:

- **Source** (promote): `<repo>@<branch>` or `<repo>@<16-hex-commit-id>`,
  or a bare `<16-hex-commit-id>` (its repository comes from the commit
  record). A branch ref resolves to that branch's current finished head;
  a 16-hex ref resolves to that exact commit. Path suffixes (`:path`) are
  rejected.
- **Destination** (promote): `<repo>@<branch>` or, when the source resolves
  a repository, a bare `<branch>` in that same repository (canonical output
  always renders `repo@branch`). The destination branch must already exist
  and have a finished head; promotion never creates a branch or repository.
  Creating a destination branch is an explicit `sandman branch create`
  operation.
- **Destination** (rollback): `<repo>@<branch>` (canonical form). A bare
  branch is rejected because rollback has no source ref from which to infer
  the repository.
- Repository names must be valid user repositories (`store.ValidName`);
  the internal `spec` repository is rejected. Branch names follow existing
  validation (non-empty, no path separators, not `.`/`..`).

Resolution happens once at plan creation and again at apply acceptance; the
resolved source commit id is recorded in the plan and audit record. A source
branch moving after plan does not silently change a plan pinned with
`expectedPlanHash` or `expectedSourceCommit` (see §5.4).

#### No-op

If the resolved source commit equals the destination branch's current head,
the plan reports `noChanges: true` and an empty diff. Apply checks the
destination head still equals that commit and returns a terminal `noop`
record without writing the ref, without notifying delivery, and without
creating jobs. A no-op promotion records `applied: false`,
`branchMoved: false`, `downstreamTriggered: false`, and `rollbackRevision:
null`.

### 2. Safety preconditions

These are hard preconditions unless explicitly identified as advisory. Plan
reports their state; apply re-evaluates them server-side and refuses before
mutation on any failure. A client-supplied plan is never trusted.

| # | Precondition | Where enforced | Failure code / effect |
| --- | --- | --- | --- |
| 1 | Request JSON is strict (no unknown fields, no trailing data), refs parse, action/policy/options are valid, `idempotencyKey` is valid for apply | API decode / CLI parse | `invalid_request`, `invalid_source_ref`, `invalid_destination_ref`, `invalid_validation_policy`, `invalid_idempotency_key` (400) |
| 2 | Destination repo exists; destination branch exists and has a finished head | plan and apply | `destination_repo_not_found`, `destination_branch_not_found` (404) |
| 3 | Source revision exists, is a finished commit, and belongs to the destination repo | plan and apply (and rechecked inside store CAS) | `source_not_found` (404); `source_unfinished` (409); `promotion_cross_repo_unsupported` (422) |
| 4 | Source commit is non-empty unless `allowEmpty: true` was explicitly requested | plan blocking + apply | `source_empty` (422); recorded in plan blocking and audit request |
| 5 | Every blob referenced by the source commit's resolved view and its readable view ancestors is present and readable; the resolved view can be computed without gaps (content-addressed CAS complete) | plan (evidence) and apply (pre-CAS) | `source_evidence_unavailable` (409) with structured gap; no mutation |
| 6 | `expectedDestinationHead` (required on apply) equals the live destination branch head at plan and again under the store write lock at CAS | apply | `destination_head_changed` (409) with expected/current heads; no ref move, no delivery |
| 7 | If `expectedSourceCommit` is supplied, the resolved source commit equals it; if `expectedPlanHash` is supplied, the recomputed plan hash equals it | apply | `source_revision_changed` / `plan_stale` (409); no mutation |
| 8 | Validation outcome is `passed` or `skipped` when `validationPolicy` is `require`; `failed`/`unavailable` is refused. With explicit `validationPolicy: advisory`, failed/unavailable is allowed, recorded as `overridden: true` with warning evidence | plan `applyable`/`blocking`, apply | `validation_failed` / `validation_unavailable` (422); advisory override recorded in audit |
| 9 | Idempotency key lookup: an existing record with the same deterministic id must have the same `requestHash`, or the request is refused | apply (before mutation) | `idempotency_conflict` (409) |
| 10 | Rollback only: an active (latest completed) promotion exists for the destination, its `resultingHead` equals the current destination head, no later rollback has already reverted it, and its `rollbackRevision` is a valid finished in-repo commit with complete evidence | rollback plan and apply | `rollback_unavailable` / `rollback_stale` (409); no mutation |
| 11 | Same destination branch mutations are serialized with existing branch retargets; the store CAS and commit finalization use the same store write lock | apply | one wins; loser gets `destination_head_changed` (409) |
| 12 | Open commits on the destination branch do not block promotion, but they will become stale when they finish | plan warning; no block | warning lists open commit ids; finishing an open commit then returns the existing `StaleHeadError` and remains recoverable by rebase |

Empty commits are refused by default because an empty commit has no view
at all; `allowEmpty` exists only for explicit workflows (for example,
rolling back to a prior empty marker revision).

### 3. Plan: deterministic, read-only preview

`POST /api/v1/promotions/plan` and `sandman promote plan` (or
`sandman promote rollback --dry-run`) compute a plan using reads only. No
branch ref, delivery record, job, quarantine state, or promotion audit
record is created or modified by planning. Plan output is deterministic:
identical live state and identical request options produce byte-identical
JSON and the same `planHash`.

Determinism rules:

- Arrays are sorted by the documented key and are always emitted as arrays
  (`[]`), never `null`, except explicitly nullable fields
  (`rollbackRevision`, `imageDigest`) which are always emitted as `null`
  when absent.
- No wall-clock timestamps, generated request ids, durations, or random
  values appear in a plan. Evidence timestamps come only from immutable
  stored commit/job/manifest records.
- Quality validation is collected from recorded/read-only evidence; plan
  never runs transforms, custom check commands, or mutates quarantine state
  (see §3.4).
- `planHash` is the lower-case hex SHA-256 of the canonical compact JSON of
  the plan with `planHash` omitted. Structs avoid maps so field order is
  deterministic; all maps in input are normalized into sorted arrays before
  hashing. Additive fields change the hash, so an `expectedPlanHash` pin
  detects any change to reviewed content.

#### 3.1 Diff and size deltas

The plan diff compares the **destination's current resolved view** (the
base revision) with the **source revision's resolved view** (the head
revision). When the destination branch has no prior view (not possible in
v1 because destinations must exist; an empty base view is still handled
correctly), the base is empty.

- One entry per changed path, sorted lexicographically by path.
- `change` is `added`, `modified`, or `deleted` using the same semantic as
  commit recovery diffs (`internal/store` resolved-view comparison):
  compare resolved content (not raw op lists); an append that changes
  content is a modification, a delete is `deleted`, a new path is `added`.
- `baseHash`/`newHash` are the SHA-256 content hashes of the resolved file
  content (matching `ViewEntry.Hash`), omitted for the absent side.
- `baseSize`/`newSize` are the resolved content byte counts (`ViewEntry.Size`),
  always emitted (`0` for the absent side). `deltaBytes` is
  `int64(newSize) - int64(baseSize)` (signed; negative for deletions).
- Totals are computed from the full diff, not the truncated list:
  `baseBytes`, `headBytes`, `deltaBytes = headBytes - baseBytes`, counts of
  added/modified/deleted paths, and `totalChanges`.
- `files` is bounded (default 1000 entries; an optional request/CLI
  `maxDiffFiles` in the implementable range may lower/raise it, with the
  same default in CLI and API). When truncated, `truncated: true`, and the
  counts/totals remain exact. `files` contains the first entries in sorted
  path order.

Existing `Store.DiffCommit` compares an **open** commit against a
rebase target and includes conflict metadata; it is not a finished-revision
diff. Implementation adds a store-level finished-revision diff that reuses
`ResolveView`/`diffViews` semantics and computes sizes/hashes deterministically.

#### 3.2 Pipeline provenance

The plan includes what is known about how the source revision was produced,
without scanning unbounded history:

- `sourceCommit` and `recordedProvenance` (the source commit's recorded
  input commits in stored order).
- `producerJobs[]`: jobs whose `outputCommit` equals the source revision,
  sorted by `jobId` then `pipeline`. Each entry records the durable
  evidence available: `jobId`, `pipeline`, `pipelineVersion`, optional
  `specCommit`, `executionPlanHash`, `manifestId`, `manifestAvailable`,
  `state`, `outputCommit`, optional `image`, `imageDigest` (explicit `null`
  when unknown), `inputBindings[]` (per-leaf watched repo/branch + commit,
  same shape as execution bindings), `inputCommits[]`, and optional
  `finished` timestamp.
- `complete` is false when expected evidence is missing or unreadable (for
  example a producer job exists but its manifest is unreadable, or a
  recorded provenance commit's producer evidence is truncated/unavailable).
  `unavailable[]` lists structured gaps (`item`, `id`, `pipeline`, `reason`)
  rather than silently substituting current pipeline state.
- A source commit with no producing job (an externally uploaded/manual
  commit) has `producerJobs: []` and is not itself an evidence gap; it has
  no pipeline producer to reconstruct. If a producing job record exists but
  its manifest is missing, `manifestAvailable: false` and the gap is
  reported and passed into validation as a provenance check (see §3.4).
- Promotion never derives provenance from the commit record's origin branch
  alone; input bindings use the recorded watched identity per ADR 0001.

#### 3.3 Destination and rollback fields

- `expectedDestinationHead` is the destination branch's resolved head at
  plan time. It is the value apply requires as its CAS precondition.
- `destination.openCommits` lists open commits targeting the destination
  branch (sorted), with a plan warning that finishing them will require
  rebase after the branch moves.
- `resultRevision` is the commit the destination will name after apply
  (`source.commit` for promote and rollback; equal to the head for no-op).
- `rollbackRevision` is the revision a subsequent rollback would restore:
  for a non-no-op promote it equals `expectedDestinationHead` (the prior
  destination head); for a no-op promote and for rollback plans it is
  `null`. `rollbackOf` names the promotion id only on rollback plans.

#### 3.4 Quality validation outcomes

Promotion does not define or execute quality checks itself. It consumes the
quality expectation/check outcomes owned by `sandman-9j9.3.14`–`.3.19`
(built-in metrics such as `minFiles`, `minDatums`, `maxFailureRatio`,
`requiredPaths`, custom check outcomes, and quarantine state). The
validation collector is read-only: it reads recorded quality evaluation
evidence for the source revision and its producing pipelines; it never
executes check commands, transforms, or mutates quarantine state. A
required expectation with no recorded evaluation is `unavailable`, not
silently passed.

Every plan and audit record carries:

| Field | Type | Meaning |
| --- | --- | --- |
| `validation.policy` | string | `require` (default) or `advisory`. |
| `validation.outcome` | string | Aggregate: `passed`, `failed`, `unavailable`, or `skipped`. |
| `validation.revision` | string | Commit evaluated (source commit; rollback target for rollback). |
| `validation.checks[]` | object[] | Sorted checks (by `kind`, `pipeline`, `id`). Empty array when none. |
| `validation.checks[].id` | string | Check identifier from the quality/gate contract or `pipeline_provenance`. |
| `validation.checks[].kind` | string | `quality`, `provenance`, or `policy`. |
| `validation.checks[].pipeline` | string (optional) | Producing/owning pipeline for the check. |
| `validation.checks[].required` | bool | Whether a `failed`/`unavailable` result blocks apply under `require`. |
| `validation.checks[].status` | string | `passed`, `failed`, `unavailable`, or `skipped`. |
| `validation.checks[].reason` | string (optional) | Safe, bounded explanation; never secret values. |
| `validation.checks[].evidence` | object | Safe evidence refs: optional `jobId`, `outputCommit`, `manifestId`, `checkId`, `definitionHash`, `exitCode`, `state` (e.g. quarantine state). Always an object. |
| `validation.overridden` | bool | True when policy is `advisory` and aggregate outcome is `failed`/`unavailable`. |

Aggregation rules:

1. If no checks apply, `outcome` is `skipped` (applyable under both
   policies).
2. Any required check `failed` → aggregate `failed`.
3. Else any required check `unavailable` (including required checks with
   `skipped`, or missing recorded evaluation) → aggregate `unavailable`.
4. Else aggregate `passed` (optional failed/unavailable checks are
   displayed but do not block).
5. Under `require`, `failed`/`unavailable` add blocking entries (codes
   `validation_failed` / `validation_unavailable`) and set
   `applyable: false`; apply refuses with 422.
6. Under explicit `advisory`, the plan remains applyable with
   `validation.overridden: true`, a warning naming the overridden checks,
   and apply proceeds while recording the same override and evidence in the
   audit manifest.
7. Provenance gaps from §3.2 produce a required `kind: "provenance"` check
   `id: "pipeline_provenance"` whose status is `unavailable` when expected
   evidence is missing; this blocks under `require` and is overridable only
   by explicit `advisory`.

Quality rules/check identifiers are owned by the quality schema; promotion
only requires each check to expose a stable outcome and safe evidence refs.
This keeps promotion validation testable before and after `.3.18` lands.

#### 3.5 Downstream impact and delivery preview

Downstream impact is computed from live pipeline definitions using the
static fabric graph (`internal/dag` for propagation; direct subscription
uses the same watched repo/branch predicate as delivery subscribers),
without walking commit history:

- **Direct** entries: pipelines with at least one input leaf watching
  `(destination.repo, destination.branch)` (branch defaults to `master` as
  in `client.InputBranch`). `inputKeys[]` lists the matched leaf keys,
  sorted; multiple leaves in one pipeline collapse to one entry.
- **Downstream** entries: BFS from affected pipelines' output repositories
  through consuming pipelines, shortest hop first, unique pipelines, sorted
  deterministically (role, hop, pipeline). `repo`/`branch` identify the
  consumer's watched side that creates the dependency; `hop` is 0 for direct
  and >= 1 downstream. Static graph estimates follow existing backfill
  semantics and are labeled estimates; actual downstream jobs depend on
  runtime outputs, stopping, dedup, and datum skipping.
- Each entry reports live `state`, `stopped`, `willTrigger`, `reason` (when
  it will not trigger), `estimatedJobs` (1 when `willTrigger`, else 0),
  and `inputKeys`.
- Eligibility mirrors durable delivery skip rules: stopped pipelines,
  non-running (`failure`/`crashed`) pipelines, service pipelines, and
  pipelines that do not consume the side are listed with `willTrigger:
  false` and a reason. Size-trigger inputs watching the destination branch
  are listed as direct impact with a reason noting that they accumulate
  bytes and only create a job when a threshold unit fires.
- `willTrigger` is false for every entry when the operation is a no-op, a
  rollback (rollback does not notify downstream), or when the durable
  delivery for `(destination.repo, destination.branch, sourceCommit)` is
  already `delivered` (exactly-once policy; no duplicate wave). It is true
  when apply will create/promote/resume a notify-enabled delivery and the
  pipeline is eligible.
- `downstreamSummary` reports `direct`, `downstream`, `willTrigger`, and
  `estimatedJobs` counts.

`delivery` previews the durable delivery action without mutating the
delivery journal:

| Field | Meaning |
| --- | --- |
| `key` | Publication delivery key for `(repo, destination branch, result revision)`; empty only when no result revision applies. |
| `existing` | Whether a durable delivery record for that key already exists. |
| `existingState` | `pending`, `delivering`, `delivered`, or `suppressed` when existing; omitted otherwise. |
| `notify` | Whether the downstream wave will be notify-enabled after apply. |
| `action` | `create` (new pending+notify record), `promote` (existing suppressed/non-notify record becomes notify/pending), `resume` (existing pending/delivering notify record is consumed/reconciled), `already_delivered` (no new wave), or `none` (rollback/no-op). |
| `reason` | Safe explanation when `action` is `already_delivered` or `none`. |

#### 3.6 Plan JSON schema (`schemaVersion: 1`)

`dryRun` is always `true`. Empty arrays are `[]`. Nullable fields are always
emitted as `null`. Objects with optional subfields omit them when empty
unless stated “always emitted”.

| Field | Type | Required | Meaning |
| --- | --- | --- | --- |
| `schemaVersion` | int | yes | `1`. |
| `dryRun` | bool | yes | `true`. |
| `action` | string | yes | `promote` or `rollback`. |
| `planHash` | string | yes | Lower-case hex SHA-256 canonical plan identity. |
| `validationPolicy` | string | yes | `require` or `advisory`. |
| `allowEmpty` | bool | yes | Whether an empty revision was explicitly allowed. |
| `source` | object | yes | Revision being promoted/restored: `ref`, `repo`, `branch` (ref branch, empty for explicit commit ref), `commit`, `originBranch`, `parent?`, `description?`, `createdAt?`, `finished`, `empty`. |
| `destination` | object | yes | `ref` (`repo@branch`), `repo`, `branch`, `openCommits` (sorted string array). |
| `expectedDestinationHead` | string | yes | Head commit apply must observe under CAS. |
| `resultRevision` | string | yes | Commit the destination branch will name after apply (or already names for no-op). |
| `rollbackRevision` | string or `null` | yes | Prior destination head a rollback restores; `null` for no-op/rollback plans. |
| `rollbackOf` | string | rollback only | Original promotion record id being rolled back. |
| `noChanges` | bool | yes | Source already equals destination head. |
| `applyable` | bool | yes | True iff `blocking` is empty under the selected policy. |
| `blocking[]` | object[] | yes | `{code, message, checkIds?}` entries explaining why apply would refuse; `[]` when applyable. |
| `warnings[]` | string[] | yes | Deterministic warnings (open commits, advisory override, estimate note, empty allowed, etc.). |
| `diff` | object | yes | Diff and size deltas (§3.1): `baseRevision`, `headRevision`, `baseBytes`, `headBytes`, `deltaBytes`, `counts.{added,modified,deleted}`, `totalChanges`, `truncated`, `files[]` (`path`, `change`, `baseHash?`, `newHash?`, `baseSize`, `newSize`, `deltaBytes`). |
| `provenance` | object | yes | `sourceCommit`, `recordedProvenance[]`, `producerJobs[]`, `complete`, `unavailable[]` (§3.2). |
| `validation` | object | yes | Validation outcomes (§3.4). |
| `downstream[]` | object[] | yes | Affected pipeline entries (§3.5), sorted by role then hop then pipeline. |
| `downstreamSummary` | object | yes | `direct`, `downstream`, `willTrigger`, `estimatedJobs`. |
| `delivery` | object | yes | Delivery preview (§3.5). |

`planHash` excludes itself only; all other fields (including `applyable`,
warnings, diff, provenance, validation, downstream, delivery) are covered
so any change to reviewed evidence invalidates an `expectedPlanHash` pin.

Illustrative plan JSON (fabricated identifiers and byte counts; shape only):

```json
{
  "schemaVersion": 1,
  "dryRun": true,
  "action": "promote",
  "planHash": "6c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
  "validationPolicy": "require",
  "allowEmpty": false,
  "source": {
    "ref": "data@staging",
    "repo": "data",
    "branch": "staging",
    "commit": "1111222233334444",
    "originBranch": "staging",
    "parent": "0000111122223333",
    "description": "training split",
    "createdAt": "2026-12-16T12:00:00Z",
    "finished": true,
    "empty": false
  },
  "destination": {
    "ref": "data@production",
    "repo": "data",
    "branch": "production",
    "openCommits": []
  },
  "expectedDestinationHead": "aaaabbbbccccdddd",
  "resultRevision": "1111222233334444",
  "rollbackRevision": "aaaabbbbccccdddd",
  "noChanges": false,
  "applyable": true,
  "blocking": [],
  "warnings": [],
  "diff": {
    "baseRevision": "aaaabbbbccccdddd",
    "headRevision": "1111222233334444",
    "baseBytes": 100,
    "headBytes": 160,
    "deltaBytes": 60,
    "counts": {"added": 1, "modified": 1, "deleted": 0},
    "totalChanges": 2,
    "truncated": false,
    "files": [
      {
        "path": "/labels.csv",
        "change": "added",
        "newHash": "5c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
        "baseSize": 0,
        "newSize": 40,
        "deltaBytes": 40
      },
      {
        "path": "/train.csv",
        "change": "modified",
        "baseHash": "0d1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
        "newHash": "9e1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
        "baseSize": 100,
        "newSize": 120,
        "deltaBytes": 20
      }
    ]
  },
  "provenance": {
    "sourceCommit": "1111222233334444",
    "recordedProvenance": ["2222333344445555"],
    "producerJobs": [
      {
        "jobId": "node-job-0001",
        "pipeline": "train",
        "pipelineVersion": 2,
        "executionPlanHash": "plan-hash-example",
        "manifestId": "manifest-example",
        "manifestAvailable": true,
        "state": "success",
        "outputCommit": "1111222233334444",
        "image": "python:3.12-slim",
        "imageDigest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        "inputBindings": [
          {
            "path": [0],
            "key": "training",
            "repo": "raw",
            "branch": "master",
            "commit": "2222333344445555"
          }
        ],
        "inputCommits": ["2222333344445555"],
        "finished": "2026-12-16T12:00:00Z"
      }
    ],
    "complete": true,
    "unavailable": []
  },
  "validation": {
    "policy": "require",
    "outcome": "passed",
    "revision": "1111222233334444",
    "checks": [
      {
        "id": "train.requiredPaths",
        "kind": "quality",
        "pipeline": "train",
        "required": true,
        "status": "passed",
        "reason": "all required paths present",
        "evidence": {
          "jobId": "node-job-0001",
          "outputCommit": "1111222233334444",
          "manifestId": "manifest-example",
          "checkId": "requiredPaths",
          "state": "passed"
        }
      }
    ],
    "overridden": false
  },
  "downstream": [
    {
      "pipeline": "serve",
      "role": "direct",
      "hop": 0,
      "repo": "data",
      "branch": "production",
      "state": "running",
      "stopped": false,
      "willTrigger": true,
      "inputKeys": ["production_data"],
      "estimatedJobs": 1
    },
    {
      "pipeline": "report",
      "role": "downstream",
      "hop": 1,
      "repo": "serve",
      "branch": "master",
      "state": "running",
      "stopped": false,
      "willTrigger": true,
      "inputKeys": [],
      "estimatedJobs": 1
    }
  ],
  "downstreamSummary": {
    "direct": 1,
    "downstream": 1,
    "willTrigger": 2,
    "estimatedJobs": 2
  },
  "delivery": {
    "key": "example-delivery-key",
    "existing": false,
    "notify": true,
    "action": "create"
  }
}
```

### 4. Apply: atomic CAS, idempotent audit, exactly-once delivery

`POST /api/v1/promotions` and `sandman promote apply` accept a promotion
request, re-plan server-side from live state, enforce preconditions, and
apply. Rollback uses the same endpoint with `action: "rollback"`.

#### 4.1 Idempotency and request identity

- Every apply request requires an `idempotencyKey` (non-empty, <= 256 bytes,
  no control characters, no leading/trailing whitespace). The CLI generates
  a random 32-hex key when `--idempotency-key` is omitted and reports it in
  the result and on failure.
- The promotion record id is deterministic from the key:
  `promo-<first 32 lowercase hex chars of sha256("sandman-promotion" || NUL || idempotencyKey)>`.
  Thus key lookup needs no separate index: compute the id, load
  `promotions/<id>.json`. A hash collision or key reuse with a different
  request is caught by `requestHash`.
- `requestHash` is the SHA-256 of canonical compact JSON of the normalized
  request identity: `action`, canonical `source`, canonical `destination`,
  `promotionId` (rollback selection), `expectedDestinationHead`,
  `expectedSourceCommit`, `expectedPlanHash`, `validationPolicy`,
  `allowEmpty`. It excludes `idempotencyKey`, wall-clock time, and
  live-resolved source heads (so retrying the same command string with the
  same key after a source branch moves still discovers the original
  outcome).
- Same key + same request hash:
  - terminal `completed`/`noop` → return the stored record as-is with
    response-only `replayed: true`; no branch move and no new delivery.
  - terminal `conflict`/`rejected` → return the same structured refusal
    (with `promotionId`, `replayed: true`); no mutation.
  - terminal `aborted` → return the recorded `promotion_aborted` refusal;
    this is a definite not-applied outcome; retry requires a new key.
  - `open`/`applied` → reconcile from live destination head and delivery
    journal as in §4.5, then return the resulting outcome (a same-key retry
    may resume a still-open, not-yet-applied attempt only if the destination
    head still equals `expectedDestinationHead`; after a restart an open
    record with unchanged head is finalized `aborted` as described below).
- Same key + different request hash → `idempotency_conflict` (409), no
  mutation.
- Different key for the same destination and expected head: the store CAS
  makes exactly one branch move; the other gets `destination_head_changed`
  (or sees a `noop` if it targets the now-current head).
- A client must treat EOF/timeout/connection reset/5xx as **ambiguous**, not
  as definite failure: reconcile via `GET /api/v1/promotions/by-key/{key}`
  or retry the exact same request/key. The server never compensates an
  applied branch move on an ambiguous outcome.

#### 4.2 Apply sequence and atomicity boundary

Promotion does **not** open `/api/v1/transactions` (that transaction layer
stages pipeline create/update operations and head scheduling). The atomic
commit point for promotion is the destination branch CAS in the store,
wrapped by a durable promotion intent record and existing durable delivery
journal. Sequence (numbering matches the failure/recovery table below):

```text
client                         daemon                                    store/publication
  |  POST /promotions            |                                           |
  |  {idempotencyKey, ...}       |                                           |
  |----------------------------->| 1. validate request + key                 |
  |                              | 2. load record by deterministic id        |
  |                              |    (replay / hash check / resume)         |
  |                              | 3. build live plan (read-only)            |
  |                              |    source/dest/evidence/diff/impact       |
  |                              | 4. check expectedDestinationHead,         |
  |                              |    expectedSourceCommit, expectedPlanHash,|
  |                              |    validation policy, no-op               |
  |                              | 5. persist record status=open ----------->| promotions/<id>.json
  |                              | 6. lock destination serialization         |
  |                              | 7. CAS: retarget branch from expected --->| store write lock:
  |                              |    head to resultRevision                 | check head==expected,
  |                              |                                           | write ref atomically
  |                              | 8. persist record status=applied -------->| promotions/<id>.json
  |                              | 9. ensure durable delivery for key ------>| delivery record:
  |                              |    (create / promote / resume)            | create/promote pending+notify
  |                              |    consume delivery (existing path)       | spawn jobs once, ledger
  |                              |10. persist record status=completed ------>| promotions/<id>.json
  |<-----------------------------| return PromotionRecord (200)              |
```

Rules:

- Step 5 persists the intent and full pre-mutation plan snapshot before any
  ref mutation. If this write fails, apply returns 500 and does not touch
  the branch.
- Step 7 uses a new store primitive
  `RetargetBranchExpected(repo, branch, head, expectedHead)`: under the
  store write lock it loads/validates the target commit (finished, same
  repo), reads the current branch head, requires `current == expectedHead`,
  and atomically writes the ref with the existing temp+rename ref writer.
  It returns a structured branch-head conflict (expected/current) without
  changing the ref on mismatch. Existing `RetargetBranch` remains for
  callers that do not require CAS; promotion must not use it without the
  expected-head guard.
- Step 9 uses the existing durable publication/delivery primitives
  (`internal/publication.Record`, `publication.Key`,
  `Record.Promoted()`, `notifyCommit`/`consumeCommitDelivery`). Promotion
  never creates subscriber jobs directly.
- The destination serialization lock (reusing/extending the existing
  branch-retarget lifecycle lock per repo+branch) orders promotion against
  branch retargets; commit finalization and CAS share the store write lock,
  so all are linearizable. Lock order is: destination serialization lock →
  store write lock (inside CAS only) → release store lock → delivery claim
  and job spawning. No delivery consume or job spawn is called while holding
  the store lock.
- Delivery record persistence is the durable link between branch movement
  and downstream work. If step 9 fails after the CAS, the apply response is
  an ambiguous 500; the record remains `open`/`applied`, the branch is
  already at `resultRevision`, and recovery/retry finishes the delivery
  intent and record exactly once.
- Step 10 is the terminal audit snapshot. If it fails after delivery is
  ensured, retry/recovery reconstructs the terminal snapshot from the
  durable `open`/`applied` record + live branch head + delivery record.
- No other daemon state is mutated: no pipelines, jobs, dedup tables,
  secrets, or quarantine state are changed outside the existing delivery
  path's normal job creation. Planning is strictly read-only.

#### 4.3 Promotion record state machine

`PromotionRecord` states (persisted `status`):

```
                      rejected (terminal)
                     /
request -> open -----+-- conflict (terminal)
             |       \
             |        aborted (terminal: recovery found no ref move)
             v
          applied (branch moved; delivery/audit completion owed)
             |
             v
         completed (terminal)
             
open --(no-op, no ref move)--> noop (terminal)
```

| State | Meaning | Allowed transitions |
| --- | --- | --- |
| `open` | Intent persisted before branch CAS; full plan snapshot stored. | `applied` (CAS success), `noop` (source already head, no CAS), `conflict` (CAS/precondition conflict), `rejected` (validation/evidence refusal), `aborted` (recovery finds branch still at prior head). |
| `applied` | Branch CAS succeeded; destination head equals `resultRevision`; delivery intent/audit completion still owed. | `completed` after delivery ensured and record finalized; `conflict` if recovery finds the head was changed elsewhere before finalization (never re-move the branch). |
| `completed` | Terminal success: branch at `resultRevision` and promotion delivery intent durable (for promote) or rollback applied (for rollback). Immutable. | none. |
| `noop` | Terminal success: source already equaled destination head; no ref write, no delivery change. Immutable. | none. |
| `rejected` | Terminal refusal before mutation: validation/evidence/idempotency/request-policy failure. Immutable. | none. |
| `conflict` | Terminal refusal before mutation due to CAS/precondition conflict (stale head, source/plan mismatch, concurrent movement). Immutable. | none. |
| `aborted` | Terminal definite not-applied outcome: recovery found an `open` record whose destination head is still the prior expected head (crash before CAS). Immutable. | none. |

Inspection may briefly observe `open`/`applied`; normal successful apply
returns `completed` or `noop`. Errors never leave a partially moved branch:
either the CAS wrote the ref or it did not.

#### 4.4 Audit manifest schema (`schemaVersion: 1`)

Every apply attempt with a valid idempotency key and syntactically valid
request persists one immutable terminal audit manifest (and transitional
`open`/`applied` records) under `<state>/promotions/<promotionId>.json`.
The manifest embeds the plan snapshots (diff, provenance, validation,
downstream, delivery) so the audit remains self-contained even if later
state changes or evidence is pruned; missing evidence is represented as
explicit gaps, never invented.

| Field | Type | Required | Meaning |
| --- | --- | --- | --- |
| `schemaVersion` | int | yes | `1`. |
| `id` | string | yes | Deterministic `promo-...` id from the idempotency key. |
| `action` | string | yes | `promote` or `rollback`. |
| `status` | string | yes | `open`, `applied`, `completed`, `noop`, `rejected`, `conflict`, `aborted`. |
| `idempotencyKey` | string | yes | Request idempotency key. |
| `requestHash` | string | yes | Canonical request identity hash. |
| `planHash` | string | yes | Hash of the plan accepted/recomputed for this attempt. |
| `source` | object | yes | Revision snapshot (same shape as plan `source`). For rollback, the restored target revision. |
| `destination` | object | yes | `{ref, repo, branch, priorHead, resultingHead}`. `priorHead` is the expected head/first head; `resultingHead` is the head after apply (`resultRevision` for applied/completed/noop, prior head for rejected/conflict/aborted). |
| `expectedDestinationHead` | string | yes | CAS precondition supplied/recorded for this attempt. |
| `resultRevision` | string | yes | Intended/actual result commit. |
| `rollbackRevision` | string or `null` | yes | Prior destination head a subsequent rollback restores; `null` for rollback/no-op. |
| `rollbackOf` | string | rollback only | Promotion record id restored by this rollback. |
| `noChanges` | bool | yes | Whether the attempt was a no-op. |
| `diff` | object | yes | Diff/size snapshot of base `destination.priorHead` vs `resultRevision` (same shape as plan `diff`; empty diff for no-op/rejected before diff). |
| `provenance` | object | yes | Provenance snapshot (same shape as plan). |
| `validation` | object | yes | Validation snapshot including policy, outcome, checks, override evidence. |
| `downstream` | object[] | yes | Downstream impact snapshot at apply. |
| `delivery` | object | yes | Delivery preview/outcome snapshot: `key`, `existing`, `existingState?`, `notify`, `action`, `reason?`. |
| `result` | object | yes | `{applied, branchMoved, fromHead, toHead, downstreamTriggered, deliveryKey?, deliveryAction?, deliveryStateAtCompletion?}`. |
| `error` | object or `null` | yes | `null` for success; for refused/conflict/aborted: `{code, message, blocking?, expectedDestinationHead?, currentDestinationHead?}`. |
| `createdAt` | string | yes | UTC RFC3339Nano when the record intent was created. |
| `appliedAt` | string (optional) | when branch moved | UTC RFC3339Nano of CAS success. |
| `completedAt` | string (optional) | terminal | UTC RFC3339Nano when terminal status was recorded. |
| `replayed` | bool | response only | `true` when returned from an existing record; never persisted (`omitted` otherwise). |

`result.downstreamTriggered` is true when this apply created, promoted, or
resumed a notify-enabled delivery (downstream may run asynchronously and
can later fail/retry); false for `already_delivered`, `noop`, `rollback`,
and refusals. `deliveryStateAtCompletion` snapshots the durable delivery
state observed when terminalizing (`pending`, `delivering`, `delivered`,
`suppressed`, or omitted when no delivery action occurred).

Illustrative audit fragment (fabricated ids; shape only):

```json
{
  "schemaVersion": 1,
  "id": "promo-3f6a1c2d4e5f60718293a4b5c6d7e8f9",
  "action": "promote",
  "status": "completed",
  "idempotencyKey": "example-idempotency-key",
  "requestHash": "9c8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e2f1a0b9c8d",
  "planHash": "6c1f4a7d1f5c0a2f6a0f1f4b2c4d6e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
  "source": {
    "ref": "data@staging",
    "repo": "data",
    "branch": "staging",
    "commit": "1111222233334444",
    "originBranch": "staging",
    "finished": true,
    "empty": false
  },
  "destination": {
    "ref": "data@production",
    "repo": "data",
    "branch": "production",
    "priorHead": "aaaabbbbccccdddd",
    "resultingHead": "1111222233334444"
  },
  "expectedDestinationHead": "aaaabbbbccccdddd",
  "resultRevision": "1111222233334444",
  "rollbackRevision": "aaaabbbbccccdddd",
  "noChanges": false,
  "result": {
    "applied": true,
    "branchMoved": true,
    "fromHead": "aaaabbbbccccdddd",
    "toHead": "1111222233334444",
    "downstreamTriggered": true,
    "deliveryKey": "example-delivery-key",
    "deliveryAction": "create",
    "deliveryStateAtCompletion": "pending"
  },
  "error": null,
  "createdAt": "2026-12-17T10:00:00Z",
  "appliedAt": "2026-12-17T10:00:00.001Z",
  "completedAt": "2026-12-17T10:00:00.002Z"
}
```

(The `diff`, `provenance`, `validation`, `downstream`, and `delivery`
objects are present in the real record with the same shapes as the plan
example above; omitted here for brevity.)

#### 4.5 Persistence, recovery, and lost-response reconciliation

State location: `<state>/promotions/<promotionId>.json`, one atomic
(tmp+rename) JSON record per attempt. This is a new authoritative root
owned by the promotion service; implementation must declare it in
`internal/stateinventory` (authoritative directory, backup included,
restore extract, no automatic retention, reset wipe, GC protected,
consistency check that records parse and no recoverable transient states
remain after startup reconciliation, diagnostics via `sandman promote
inspect/list`, health/doctor). The existing append-only mutation audit log
(`audit/mutations.jsonl`) also records the mutating HTTP calls; the
promotion record is the durable domain audit manifest.

Recovery rules (startup and same-key reconciliation):

1. Load every record with status `open` or `applied`; do not touch terminal
   records.
2. Read the destination branch's current head (and repo/branch existence).
3. For action `promote`:
   - head == `resultRevision`: the CAS succeeded. Ensure the durable
     delivery for `(repo, destination.branch, resultRevision)` exists and is
     notify-enabled (create pending+notify if absent, `Promoted()` if
     suppressed/non-notify, leave pending/delivering to normal delivery
     reconciliation, no-op if delivered). Finalize `completed` with the
     delivery snapshot. This is idempotent across repeated crashes.
   - head == `expectedDestinationHead` (prior head): no ref move occurred.
     For an `open` record, finalize `aborted` with
     `{"code":"promotion_aborted","message":"operation was not applied
     before restart"}`; never auto-apply on restart. For an `applied` record
     this is an external change after apply: finalize `conflict` and do not
     re-move the ref.
   - any other head: finalize `conflict` with `destination_head_changed`
     carrying expected/current heads; never overwrite another writer's ref.
4. For action `rollback`:
   - head == `resultRevision`: finalize `completed` (no delivery step).
   - head == `expectedDestinationHead`: finalize `aborted` (open) or
     `conflict` (applied).
   - any other head: finalize `conflict`.
5. Delivery reconciliation remains owned by the existing publication/delivery
   recovery loop. A crash after creating/promoting the delivery record but
   before consuming it is completed exactly once by that loop; a crash after
   spawning jobs is reconciled from durable job records carrying the delivery
   key. The promotion record's finalization does not replace delivery
   recovery.

Lost-response reconciliation table:

| Lost-response case | Server state after crash/restart | Retry with same key |
| --- | --- | --- |
| Response lost before record persisted | No record, ref unchanged | Same key creates fresh record and applies (still safe: CAS checks expected head). |
| Record persisted `open`; crash before CAS | `open` + head still expected; recovery marks `aborted` | Returns recorded `promotion_aborted` (not applied); caller starts a new attempt with a new key. |
| CAS succeeded; crash before `applied`/delivery record saved | `open` + head == `resultRevision`; recovery creates delivery intent and finalizes `completed` | Returns `completed` with `replayed: true`; delivery exactly once. |
| `applied`; crash before delivery consume | Head == result; delivery pending; promotion recovery finalizes after ensuring intent; delivery recovery consumes once | Returns `completed` with `replayed: true`; one job per subscriber. |
| Response lost after `completed` | Terminal record exists | Returns identical record with `replayed: true`; no ref write, no new delivery. |
| Ambiguous error after CAS (delivery/audit save failure) | Branch moved, `open`/`applied` recoverable | Retry same key reconciles from ref+delivery; never move branch back automatically. |

Conflict/refusal outcomes are persisted terminally with the same key when
the request reached idempotency reservation; retrying the same key repeats
the same refusal without mutation. A new attempt against changed state
requires a new key (and, where applicable, a new plan hash/expected head).

#### 4.6 Structured errors and HTTP statuses

Daemon error responses use the existing JSON error shape plus stable
promotion fields (additive; existing `decodeError` must parse `code` and
promotion fields into a typed `*client.PromotionError` with the underlying
`*client.Error`/conflict status preserved):

```json
{
  "error": "destination branch head changed",
  "code": "destination_head_changed",
  "promotionId": "promo-3f6a1c2d4e5f60718293a4b5c6d7e8f9",
  "idempotencyKey": "example-idempotency-key",
  "expectedDestinationHead": "aaaabbbbccccdddd",
  "currentDestinationHead": "eeeeffff00001111",
  "replayed": false
}
```

Additional optional fields: `blocking[]` (`{code, message, checkIds?}`) for
validation refusals, `reason` for `rollback_unavailable`, and `action`,
`source`, `destination` for context. Fields are omitted when empty. Stable
codes:

| Code | HTTP | Meaning |
| --- | --- | --- |
| `invalid_request` | 400 | Malformed JSON, unknown field, trailing data, missing required field, invalid action/values. |
| `invalid_source_ref` | 400 | Source ref grammar/name invalid. |
| `invalid_destination_ref` | 400 | Destination ref grammar/name invalid or bare branch on rollback. |
| `invalid_validation_policy` | 400 | Not `require` or `advisory`. |
| `invalid_idempotency_key` | 400 | Empty/too long/control characters/outer whitespace. |
| `destination_repo_not_found` | 404 | Destination repository does not exist. |
| `destination_branch_not_found` | 404 | Destination branch does not exist/has no head (promotion never creates branches). |
| `source_not_found` | 404 | Source commit or source branch/head not found. |
| `promotion_not_found` | 404 | Inspect/rollback-selected promotion id not found. |
| `source_unfinished` | 409 | Source commit is open/unfinished. |
| `destination_head_changed` | 409 | Expected destination head did not match at plan check or CAS; includes expected/current. |
| `source_revision_changed` | 409 | `expectedSourceCommit` does not match resolved source commit. |
| `plan_stale` | 409 | `expectedPlanHash` does not match recomputed plan. |
| `idempotency_conflict` | 409 | Key already used for a different request hash. |
| `promotion_in_progress` | 409 | Same-key attempt is still open/applied and could not yet be reconciled (typically transient; retry). |
| `promotion_aborted` | 409 | Recorded terminal not-applied outcome from interrupted open attempt. |
| `rollback_unavailable` | 409 | No active promotion/prior revision available (details in `reason`: `no_active_promotion`, `already_rolled_back`, `destination_head_moved`, `rollback_revision_unavailable`). |
| `rollback_stale` | 409 | Explicit promotion id is not the latest active promotion for the destination or head moved. |
| `source_evidence_unavailable` | 409 | Source commit view cannot be resolved/read; missing blob/parent/malformed record. Includes structured gap list in `blocking` or `details`. |
| `promotion_cross_repo_unsupported` | 422 | Source commit belongs to a different repository than the destination. |
| `source_empty` | 422 | Source commit is empty and `allowEmpty` was not requested. |
| `validation_failed` | 422 | Required quality/provenance/policy checks failed under `require`. |
| `validation_unavailable` | 422 | Required checks/evaluation evidence unavailable under `require`. |
| `persistence_failed` | 500 | Authoritative record persistence failed; after any CAS the outcome is ambiguous—reconcile with same key. |

Auth errors (401/403) and unknown endpoints keep existing API behavior.
Promotion validate/plan errors that occur before record reservation may
return no audit record; refusals after reservation persist a terminal
`rejected`/`conflict` record and are replayed by key.

#### 4.7 Triggers and downstream behavior

- Promotion apply creates or promotes exactly one durable delivery for
  `(destination.repo, destination.branch, resultRevision)` using the
  existing publication key and ledger:
  - absent → create `pending` with `Notify: true`, then consume;
  - suppressed or `Notify: false` → `Promoted()` then consume;
  - pending/delivering → resume/reconcile via existing delivery claim and
    per-subscriber ledger;
  - delivered → no-op; no new jobs.
- The trigger event carries the **destination branch** as the watched branch
  identity (as `createBranch` does), not the source commit's origin branch.
  Therefore ADR 0001 binding identity is `(watched destination repo/branch,
  resultRevision)` and each subscriber gets one job per pairing.
- Jobs spawned are normal jobs; their existing input binding creation,
  delivery dedup key, subscriber ledger, stopped/failing/service skips, and
  size-trigger accumulation rules are unchanged. Promotion does not bypass
  the delivery ledger or create jobs directly.
- Repeated apply with the same key, a replayed lost response, a recovery
  finalization, or a concurrent duplicate cannot deliver the revision twice.
  A retarget/re-promotion of a revision already `delivered` on that branch
  does not create a duplicate downstream wave.
- Rollback and no-op never create, promote, or consume a delivery; they do
  not trigger downstream pipelines. Existing pending/delivering/delivered
  delivery records for either revision are not cancelled or replayed by
  rollback; they remain governed by the normal delivery recovery path.
  Operators wanting downstream to reprocess restored data must explicitly
  request a new promotion or another supported trigger.

### 5. Rollback semantics

Rollback restores the destination branch to the promotion record's recorded
`rollbackRevision` (the prior destination head) through the same CAS,
validation, audit, and idempotency path, but **does not notify downstream**.

#### 5.1 Selecting the promotion to roll back

`promotion rollback` resolves a promotion record for the destination:

- With `--promotion <id>` / `promotionId`: that record must exist, be
  `action: "promote"`, `status: "completed"`, match the destination, be the
  latest completed promotion for that destination (no later completed
  promotion or rollback record), have a non-null `rollbackRevision`, and
  the live destination head must equal its `resultingHead`. Otherwise fail
  `rollback_stale` / `rollback_unavailable` (409) naming the reason.
- Without an id: select the most recent completed operation record for the
  destination ordered by `completedAt` (tie-break: `id`). It must be a
  `promote` record, have a non-null valid `rollbackRevision`, and the live
  destination head must equal its `resultingHead`. If the latest record is
  itself a rollback, or the head has since moved, fail `rollback_unavailable`
  with `already_rolled_back` / `destination_head_moved`. There is no
  recursive multi-level rollback: after rolling back, another rollback is
  refused until a new promotion is applied (a new promotion of the earlier
  revision is the explicit forward action).

The rollback target commit must be finished, in the destination repository,
non-empty unless `allowEmpty`, and have complete readable blob evidence;
otherwise `rollback_unavailable` (with reason) or `source_evidence_unavailable`.

#### 5.2 Rollback preview and apply

- `POST /api/v1/promotions/plan` with `action: "rollback"` (and optional
  `promotionId`) returns the same `PromotionPlan` shape (`schemaVersion: 1`,
  `action: "rollback"`, `dryRun: true`, `rollbackOf`, source = target
  revision, expectedDestinationHead = current head, resultRevision = target,
  rollbackRevision = null, diff from current head to target, provenance,
  validation for target under policy, downstream impact with
  `willTrigger: false` and reason `"rollback does not notify downstream"`,
  delivery action `none`, `applyable`/`blocking`/`warnings`).
- `sandman promote rollback <destination> --dry-run` / `--json` renders that
  plan. It is read-only and deterministic.
- Rollback apply (`POST /api/v1/promotions` with `action: "rollback"`, or CLI
  without `--dry-run`) requires `expectedDestinationHead` (equal to the
  selected promotion's `resultingHead` and current head), optional
  `expectedPlanHash`, `idempotencyKey`, and validation policy. It performs
  the same idempotency/precondition/CAS flow; the CAS moves the destination
  from the current head to `rollbackRevision`. No delivery is created,
  promoted, or consumed.
- Rollback plan/audit records: `action: "rollback"`, `rollbackOf:
  "<promotion-id>"`, `destination.priorHead` = prior promoted head,
  `destination.resultingHead` = restored target, `result.applied: true,
  branchMoved: true, downstreamTriggered: false`, `rollbackRevision: null`.
  The original promotion record is never modified; rollback appends a new
  immutable audit record referencing it. `rollbackOf` looks up the original
  promotion; inspecting either record shows the chain.
- Rollback refuses stale state: if the head moved after selecting the
  promotion, CAS/precondition fails `destination_head_changed`; if the
  target commit/blobs were deleted (`DeleteCommit`), evidence proof fails
  `source_evidence_unavailable`; if the latest operation changed, selection
  fails `rollback_stale`/`rollback_unavailable`. Retrying the same rollback
  key after lost response returns the recorded terminal rollback record
  (`replayed: true`) if the CAS succeeded, or the recorded conflict/abort
  if not.
- Rollback triggers: none. The branch pointer changes, so subsequent new
  commits/retargets and direct branch observers see the restored head, but
  no Sandman pipeline is notified and no historical revision is replayed.
  Already-delivered records for the restored revision stay delivered; a
  later promotion of the same revision is a delivery no-op (no duplicate
  job).

### 6. CLI contract

Register `promote` in the data-plane command tree. All commands follow
shared JSON rules: human and `--json` render the same report value;
success JSON is one indented object on stdout with `schemaVersion: 1`;
errors in JSON mode emit one envelope on stderr and exit nonzero; no secret
values appear.

```sh
sandman promote plan <source> --to <destination> \
  [--validation-policy require|advisory] [--allow-empty] [--json]

sandman promote apply <source> --to <destination> --expect-head <commit> \
  [--expect-source <commit>] [--expect-plan <plan-hash>] \
  [--validation-policy require|advisory] [--allow-empty] \
  [--idempotency-key <key>] [--json]

sandman promote rollback <destination> [--promotion <promotion-id>] \
  [--dry-run] [--expect-head <commit>] [--expect-plan <plan-hash>] \
  [--validation-policy require|advisory] [--allow-empty] \
  [--idempotency-key <key>] [--json]

sandman promote inspect <promotion-id> [--json]
sandman promote list [--destination <repo@branch>] [--status <status>] \
  [--limit <n>] [--json]
```

| Command | Dry-run/read-only | JSON document | Success exit | Failure behavior |
| --- | --- | --- | --- | --- |
| `promote plan` | Yes | `PromotionPlan` (`schemaVersion: 1`) | 0 if `applyable` true; if plan computed with `applyable: false`, print the plan on stdout then emit `validation_failed` error envelope on stderr and exit 1 (same pattern as `validate`). | Missing/malformed refs/evidence produces only the error envelope on stderr, exit 1 (usage errors exit 2). |
| `promote apply` | No; atomic mutation | `PromotionRecord` (`schemaVersion: 1`, response-only `replayed` when duplicate) | 0 for `completed`/`noop` (including replayed). | Definite refusal (`conflict`/`rejected`/`conflict`/`aborted`) emits error envelope on stderr, exit 1; ambiguous connection/EOF/5xx is `daemon_unreachable` or `api_error` exit 1 with the idempotency key named; no compensating action. |
| `promote rollback --dry-run` | Yes | `PromotionPlan` (`action: "rollback"`) | Same as `promote plan`. | Same as `promote plan`; no-prior/ambiguous selection errors are structured. |
| `promote rollback` (no dry-run) | No; atomic mutation | `PromotionRecord` (`action: "rollback"`) | 0 for `completed` (including replayed). | Same failure rules as apply; `--expect-head` is a required safety precondition on apply (usage error exit 2 if omitted in a real binary invocation). |
| `promote inspect` | Yes | `PromotionRecord` (`schemaVersion: 1`) | 0. | 404 `promotion_not_found` classified as `not_found`, exit 1. |
| `promote list` | Yes | `PromotionList` (`{schemaVersion: 1, promotions: PromotionRecord[], truncated: bool}`) | 0. | API errors classified as usual, exit 1. |

Flag details:

| Flag | Applies to | Default | Meaning |
| --- | --- | --- | --- |
| `--to <destination>` | plan, apply | required | Destination `repo@branch` (or bare branch in source's repo for promote). |
| `--promotion <id>` | rollback | latest active promotion | Explicit promotion record to restore. |
| `--dry-run` | rollback | false | Preview rollback plan without mutation. |
| `--expect-head <commit>` | apply, rollback apply | required on mutation | Exact destination head CAS precondition (copy from plan's `expectedDestinationHead`). |
| `--expect-source <commit>` | apply | empty | Pin resolved source commit (in addition to or without plan hash). |
| `--expect-plan <plan-hash>` | apply, rollback apply | empty | Pin exact reviewed plan; server recomputes and compares `planHash`. |
| `--validation-policy <policy>` | all | `require` | `require` refuses failed/unavailable validation; `advisory` explicitly overrides with audit warning. |
| `--allow-empty` | all | false | Explicitly allow an empty source/rollback revision. |
| `--idempotency-key <key>` | apply, rollback apply | generated 32-hex | Persistent idempotency key; retry the same command with the same key after ambiguous responses. Generated key is reported in results and failure envelopes. |
| `--json` | all | false | Stable JSON output. |

Human output is rendered from the same plan/record/list values: source and
destination refs/commits, expected head, result/rollback revision, diff
counts and file lines, size deltas, provenance producers/gaps, validation
outcome/checks, affected downstream (`willTrigger` reasons), delivery
action, applyability/blocking, and (for apply/rollback) promotion id,
idempotency key, replay indicator, and audit timestamps. Human output never
prints secret values.

CLI error envelope adds optional additive fields at `schemaVersion: 1`
(`error.reason`, `error.promotionId`, `error.idempotencyKey`,
`error.expectedDestinationHead`, `error.currentDestinationHead`,
`error.blocking`) mapping the daemon `code` into `error.reason` while
keeping existing `error.code` categories:

| Condition | `error.code` | Exit |
| --- | --- | --- |
| Flag/arg/usage/local ref parse error | `usage_error` | 2 |
| Plan computed but `applyable` false (validation blocked) | `validation_failed` | 1 |
| Daemon 400/409/422 refusal | `api_error` (with `status` + `reason`) | 1 |
| Daemon 404 | `not_found` | 1 |
| Daemon 401/403 | `unauthorized` | 1 |
| Connection refused/reset/timeout/EOF/5xx ambiguous | `daemon_unreachable` (5xx classified by HTTP status as `api_error` while still naming retry key) | 1 |
| Other command failure | `operation_failed` | 1 |

`sandman-9j9.3.12` owns updating `docs/reference/json-contracts.md`,
`docs/guides/workflows.md`, help text, and contract tests for these exact fields
and envelopes.

### 7. API contract

All promotion routes are registered in `apiHandler` behind existing auth
and `auditHTTP`; `plan` is read-only and returns no mutation audit record.

| Method and path | Body | Success | Notes |
| --- | --- | --- | --- |
| `POST /api/v1/promotions/plan` | `PromotionPlanRequest` | 200 `PromotionPlan` | Read-only dry-run for promote or rollback; deterministic; strict decode. |
| `POST /api/v1/promotions` | `PromotionApplyRequest` | 200 `PromotionRecord` | Apply promote or rollback; idempotent; returns stored record with `replayed: true` on duplicate; 409/422 structured errors on refusal. |
| `GET /api/v1/promotions/{id}` | — | 200 `PromotionRecord` | Inspect audit manifest (including transient `open`/`applied` if visible). |
| `GET /api/v1/promotions/by-key/{key}` | — | 200 `PromotionRecord` | Lost-response discovery by idempotency key (hash key to deterministic id). |
| `GET /api/v1/promotions` | query `destination`, `status`, `limit` | 200 `PromotionList` | Bounded (default 50, max 200), deterministic newest-first by `createdAt` then `id`; `truncated` marks omissions. |

`PromotionPlanRequest`:

| Field | Type | Required | Meaning |
| --- | --- | --- | --- |
| `action` | string | no | `promote` (default) or `rollback`. |
| `source` | string | promote only | Source ref (grammar §1); forbidden for rollback. |
| `destination` | string | yes | Destination ref; canonicalized in response. |
| `promotionId` | string | rollback only | Explicit promotion to roll back; omitted selects latest active. |
| `validationPolicy` | string | no | `require` (default) or `advisory`. |
| `allowEmpty` | bool | no | Default false. |
| `maxDiffFiles` | int | no | Bounded diff file list size (default 1000; values < 1 or above implementation cap return `invalid_request`). |

`PromotionApplyRequest`:

| Field | Type | Required | Meaning |
| --- | --- | --- | --- |
| `action` | string | no | `promote` (default) or `rollback`. |
| `source` | string | promote only | Source ref. |
| `destination` | string | yes | Destination ref. |
| `promotionId` | string | rollback only | Promotion selection for rollback. |
| `expectedDestinationHead` | string | yes | 16-hex commit; mandatory CAS precondition. |
| `expectedSourceCommit` | string | no | 16-hex commit pin. |
| `expectedPlanHash` | string | no | 64-hex lowercase SHA-256 pin of reviewed plan. |
| `validationPolicy` | string | no | `require` (default) or `advisory`. |
| `allowEmpty` | bool | no | Default false. |
| `idempotencyKey` | string | yes | Required key; CLI generates if omitted. |

Returned `PromotionRecord` is the authoritative audit manifest; clients
must not synthesize audit fields from local state. HTTP 200 is used for
both new and replayed success so idempotent retries share one contract.

### 8. Implementation boundaries

The design maps onto existing components as follows; implementation beads
own the code and tests, this ADR owns the contract:

| Component | Responsibility |
| --- | --- |
| `internal/store` | Add `RetargetBranchExpected(repo, branch, head, expectedHead)` under the existing store write lock (reusing target validation and atomic ref write; structured expected/current conflict, no ref change on mismatch). Add finished-revision resolved-view diff with sizes/hashes (reuse `ResolveView`/`diffViews`), open-commit listing for a branch, and readable-view/blob completeness validation (`ReadBlob` existence). |
| `internal/publication` / daemon delivery | Reuse `Key`, record states/`Promoted()`, delivery claim, per-subscriber ledger, `notifyCommit`/`consumeCommitDelivery`; no new delivery schema. Promotion record holds the delivery key/action; recovery uses existing delivery recovery for downstream jobs. |
| `internal/promotion` (new package) | Schema version 1 types, canonical JSON/plan/request hash, validation policy aggregation, deterministic ordering/truncation helpers, pure precondition/rollback selection helpers. Server-side plan builder takes read-only evidence from daemon/store/jobs/quality. |
| daemon promotion service (root `promotion.go`) | HTTP handlers/routes, plan assembly (diff, provenance, validation, downstream, delivery preview), deterministic record store `<state>/promotions/`, apply sequence/locks, rollback selection, idempotency/reconciliation, structured errors. Reuse `branchRetargetMu`/per-branch serialization and publication lock ordering. |
| recovery | New promotion record reconciler for `open`/`applied` records per §4.5; runs startup alongside existing publication/retarget/transaction reconciliation; never auto-applies, never compensates an applied CAS. |
| `internal/stateinventory` | Declare the new `promotions` authoritative root (backup included, restore extract, no retention, reset wipe, GC protected, consistency/diagnostics, schema v1) and regenerate `docs/operations/state-ownership.md` in the implementation change. |
| `internal/dag` / pipeline inspection | Reuse static graph/downstream propagation for impact preview; publish/subscription predicate mirrors delivery subscriber matching; no new graph model. |
| quality subsystem (`.3.14`–`.3.19`) | Owns expectation schema, built-in/custom checks, persisted evaluation outcomes and quarantine state. Promotion reads outcomes/evidence only and records check IDs/status/evidence in plan/audit. |
| `client` | Wire types (`PromotionPlan`, `PromotionRecord`, `PromotionList`, request/response types, `PromotionError`/conflict fields), `PromotePlan`, `ApplyPromotion`, `InspectPromotion`, `GetPromotionByKey`, `ListPromotions`; extend error decoding for promotion codes. |
| `internal/cli` | `promote` command group (`promote.go`), human/JSON rendering from one report value, flags, generated idempotency key reporting, `json_contracts.go` schema constants/additive envelope fields; `.3.12` docs updates. |
| `.3.13` tests | Promotion × delivery/conflict/lost-response cross-feature tests and any needed store/recovery fault hooks (see matrix §9). |

No implementation may add a second delivery model, a promotion-specific job
spawner, or a hidden branch-creation shortcut. All line numbers/paths should
be treated as ownership guidance, not a substitute for reading current code
when implementing.

### 9. Required test matrix (`sandman-9j9.3.9`–`.3.13`)

These are **planned contract tests** for the implementation beads (not
existing or measured results). Implementers may refine names, but each
behavior must be covered deterministically with isolated fixtures (temporary
state dir, fake/real daemon as appropriate), no retries/`continue-on-error`.

#### `.3.9` Promote plan dry-run and impact preview

| Planned test | Scenario and required assertions |
| --- | --- |
| `TestPromotePlanDeterministicReadOnly` | Build fixture repo/branches/commits/pipelines/jobs/manifests/quality outcomes; call plan twice with identical request; assert byte-identical JSON, equal `planHash`, sorted arrays/no timestamps; snapshot repo refs, deliveries, jobs, promotions dir, quarantine state before/after and assert unchanged; assert server plan path performs only reads. |
| `TestPromotePlanDiffAndSizeDeltas` | Base destination head vs source revision with added, modified (overwrite and append), deleted files; assert sorted `files`, correct `change`/hashes/sizes/`deltaBytes`, exact `baseBytes`/`headBytes`/summary counts even with low `maxDiffFiles` truncation; test empty base view and no-op (empty diff). |
| `TestPromotePlanProvenanceAndEvidenceGaps` | Producer job + manifest + input bindings/provenance emitted; external commit with no producer job is complete with empty array; missing manifest or unreadable evidence yields `complete:false`, structured `unavailable`, required provenance check `unavailable`; missing source/blob returns structured `source_evidence_unavailable`; open source commit returns `source_unfinished`; cross-repo commit returns `promotion_cross_repo_unsupported`; empty source blocked unless `allowEmpty`. |
| `TestPromotePlanQualityOutcomes` | Passed/failed/unavailable/skipped quality outcomes; required vs optional checks; `require` sets `applyable:false` + blocking; `advisory` sets `overridden:true` + warning and stays applyable; missing recorded evaluation is `unavailable`; plan does not execute custom check commands or mutate quarantine state; evidence refs never contain secrets. |
| `TestPromotePlanDownstreamImpact` | Direct subscribers match only destination repo/branch (default branch master); stopped/failing/service/size-trigger reason handling; downstream BFS hops/sorting/estimates; delivery preview create/promote/resume/already_delivered/none; rollback preview lists watchers with `willTrigger:false`; open destination commits produce warning. |
| `TestPromotePlanCLIJSONContract` | `promote plan --json` emits exact `PromotionPlan` shape/schemaVersion on stdout; `applyable:false` prints plan then `validation_failed` envelope on stderr exit 1; missing refs/evidence emits structured envelope; human output renders same values; usage errors exit 2; redaction sentinel absent from stdout/stderr. |
| `TestPromotePlanRollbackPreview` | After a completed promotion, rollback plan (`--dry-run`/API action rollback) resolves latest active promotion, target `rollbackRevision`, diff from current head to target, validation on target, `willTrigger:false`, action `none`, deterministic/read-only; no promotion/rollback state mutation. |

#### `.3.10` Atomic apply and audit manifest

| Planned test | Scenario and required assertions |
| --- | --- |
| `TestPromoteApplyCASAdvancesOnceAndAudits` | Valid request with expected head advances destination ref exactly once and returns completed record with `replayed:false`; audit file persisted with plan snapshots, expected/result heads, rollbackRevision, delivery key/action, timestamps; same key retry returns identical record + `replayed:true` without second ref move/delivery/job; one delivery record and one job per subscriber; two keys racing on same expected head yield one completed + one conflict. |
| `TestPromoteApplyRefusesStaleHead` | Stale `expectedDestinationHead` returns 409 `destination_head_changed` with expected/current, no ref movement, no delivery; terminal conflict record persisted; same-key retry returns same conflict (`replayed:true`), no mutation. Also test head changes between plan check and CAS (fault/interleave) refuses under store lock. |
| `TestPromoteApplyValidationGate` | Failed/unavailable quality/provenance checks under `require` return 422 `validation_failed`/`validation_unavailable`, no ref move, rejected record with blocking evidence; `advisory` applies, records `overridden:true` and warnings/evidence; `skipped`/`passed` applies; `expectedPlanHash` mismatch after validation change returns 409 `plan_stale` with no mutation. |
| `TestPromoteApplyPreconditionPinsAndNoOp` | `expectedSourceCommit` mismatch → `source_revision_changed`; source branch moved without pin resolves current head; explicit commit ref stays pinned; no-op (source == head) returns `noop`, no ref write, no delivery, expected head still checked; open commit on dest branch stays open and its later finish returns `StaleHeadError`. |
| `TestPromoteApplyIdempotencyConflicts` | Same key + different request hash → 409 `idempotency_conflict`, no mutation; duplicate rejected/conflict records replay same refusal; different key after completed promote targeting old expected head conflicts; invalid keys (empty/long/control/whitespace) return 400. |
| `TestPromoteApplyCrashRecoveryAndLostResponse` | Fault-inject before record persist, after `open` before CAS, after CAS before `applied`, after `applied` before delivery record, after delivery record before consume, after consume before `completed`; restart recovery: open+unchanged head → `aborted`; open/applied+head==result → ensures delivery and finalizes `completed` exactly once; no branch compensation; retry same key returns recorded outcome and never duplicates jobs; `GET /promotions/by-key/{key}` discovers result. |
| `TestPromoteApplyNoOpAndSubmission` | No-op record shape/status; `noop` does not create delivery or jobs; `source_evidence_unavailable` on missing blob does not create ref move; audit list/inspect return schemaVersion 1; mutation audit log has entry for apply only. |

#### `.3.11` Rollback to prior destination revision

| Planned test | Scenario and required assertions |
| --- | --- |
| `TestPromoteRollbackRestoresPriorRevisionOnce` | Promote A→B, rollback destination with expected head B restores A; returned record `action:"rollback"`, `rollbackOf` points to promotion, `result.applied:true`, `downstreamTriggered:false`, original promotion unchanged; retry same key replays; second rollback refused `rollback_unavailable`/`already_rolled_back`; new promotion after rollback works. |
| `TestPromoteRollbackSelectionAndStaleState` | No promotion → `rollback_unavailable`; latest op is rollback → refused; head moved externally after promotion → `rollback_unavailable`/`rollback_stale`; explicit old promotion id after newer promotion → `rollback_stale`; CAS head change between plan and apply → `destination_head_changed`; invalid/missing/empty rollback target requires `allowEmpty` or fails evidence/precondition. |
| `TestPromoteRollbackPreviewAndValidation` | Rollback dry-run/preview deterministic/read-only and returns diff/impact/validation; failed/unavailable validation on rollback target refused under `require` (no ref move) and allowed under `advisory` with audit override; `expectedPlanHash` pin catches changed rollback target/policy. |
| `TestPromoteRollbackLostResponseAndAudit` | Crash after rollback CAS before terminal save: recovery marks completed without re-moving; retry same key returns replayed completed; crash before CAS open → aborted; rollback audit file records prior/result heads and timestamp; `DeleteCommit` of rollback target makes rollback unavailable/evidence error, not a wrong ref move. |
| `TestPromoteRollbackDoesNotReplayDownstream` | Seed delivered delivery for restored revision A and promotion B delivery; rollback B→A creates no delivery record, no jobs, leaves existing delivery records/ledger untouched; pending delivery for B remains governed by delivery recovery, not replayed/duplicated by rollback. |

#### `.3.12` CLI JSON contracts, help text, and docs

| Planned test | Scenario and required assertions |
| --- | --- |
| `TestPromoteCLIContractShapes` | Golden field lists and `schemaVersion: 1` for plan, apply, rollback dry-run, rollback apply, inspect, list; arrays never null; nullable fields explicit null; response-only `replayed` absent/present correctly; exact sort orders. |
| `TestPromoteCLIJSONErrorEnvelopesAndExitCodes` | Usage errors exit 2 (`usage_error`); plan applyable false prints plan + `validation_failed` stderr exit 1; daemon 409/422 maps `api_error` with `error.reason`/details/idempotency key; 404 `not_found`; unreachable/EOF `daemon_unreachable`; generated idempotency key appears on ambiguous failure; no secrets in stdout/stderr (sentinel test). |
| `TestPromoteHumanRenderingMatchesJSON` | Human and JSON outputs derive from same plan/record; human shows refs/commits, diff/size deltas, provenance, validation, downstream reasons, expected/result/rollback revisions, applyability/blocking, replay/audit id; help text states safety preconditions (`--expect-head`, stale preconditions, validation policy, rollback no downstream). |
| `TestPromoteDocsJSONContracts` (or doc-sync guard) | `docs/reference/json-contracts.md` and `docs/guides/workflows.md` promotion sections match constants/field names/error codes/exit codes; contract tests cover every command path from §6. |

#### `.3.13` Promotion × downstream delivery, conflict, and lost-response tests

| Planned test | Scenario and required assertions |
| --- | --- |
| `TestPromoteCrossFeatureDownstreamDeliveryExactlyOnce` | Promoting source commit (origin `staging`) onto watched `production` creates one delivery keyed `(repo, production, commit)`; job per subscriber has watched branch `production` and exact commit; repeated apply/replay/recovery and re-promotion after rollback/retarget create no duplicate job; suppressed delivery (manual/killed output) is promoted and consumed once; stopped/failing subscribers recorded skipped/failed per existing rules. |
| `TestPromoteCrossFeatureRollbackNoHistoryReplay` | Promote A→B→C and rollback; assert no jobs spawned for unintended intermediate/restored history, delivery records for old revisions unchanged; existing watchers observe branch head, existing tests `TestPromotionDeliveryCrossFeature`/`TestBranchRetargetFinishedTriggersAndIsIdempotent`/`TestPublicationBranchRetargetInteraction` remain green. |
| `TestPromoteCrossFeatureConflictWithBranchWrites` | Race promotion CAS with concurrent commit finish, branch retarget, and second promotion; linearizable outcomes (one ref transition, stale writer gets conflict/`StaleHeadError`); no lost head; open commit recovery (rebase/finish) works after promotion; retry safety. |
| `TestPromoteCrossFeatureLostResponseRestart` | Real HTTP client drops response after server CAS; retry same key discovers completed result; daemon restart between CAS and audit/delivery finalization reconciles exactly once; audit one record per key; no duplicate jobs/deliveries; `promote inspect`/list match. |
| `TestPromoteCrossFeatureQualityAndQuarantine` | Revision with persisted failed quality outcome/quarantined state refused under `require` (no ref move, evidence in audit), allowed under explicit `advisory` with `overridden:true`; unavailable evaluation refused; quality evidence snapshot remains in audit if later quality evidence is pruned (explicit gaps reported). |
| `TestPromoteCrossFeatureBackupStateInventory` | Implementation state-inventory guard accepts `promotions` root; backup/restore includes audit records; reset wipes; retention/GC never prune; check/doctor diagnostic surfaces operate without mutating records. |

### Rejected alternatives

- **Promote by creating a new copy commit in the destination repository.**
  Rejected for v1: it changes revision identity, complicates rollback and
  provenance, duplicates CAS/delivery semantics, and contradicts the
  existing retarget primitive that combination 11 already exercises. Same
  repository branch CAS preserves immutable revision identity and rollback
  semantics. Cross-repository copy must be a separately versioned contract.
- **Use generic `createBranch`/`RetargetBranch` without an expected head.**
  Rejected: it permits lost updates/conflicts and offers no audit manifest,
  validation gate, or idempotency discovery. Existing branch create remains
  unchanged for interactive use; promotion uses the new expected-head CAS.
- **Trust a client-supplied plan at apply.** Rejected: live state can move
  between plan and apply. Apply recomputes the plan server-side and checks
  expected head/source/plan hash; a client plan is only a preview/pin.
- **Run quality checks or transforms during apply/plan.** Rejected:
  promotion is a control-plane pointer move; quality evaluation belongs to
  the quality subsystem and must be read-only/persisted. Plan/apply only
  consume recorded outcomes and refuse unavailable required checks unless
  explicitly overridden.
- **Trigger downstream on rollback.** Rejected: rollback restores a
  previously observed branch state and must not replay history or spawn
  duplicate jobs; it also would conflict with exactly-once delivery for the
  restored revision. Explicit new promotions/triggers handle reprocessing.
- **Use `/api/v1/transactions` for promotion.** Rejected: those transactions
  stage pipeline definitions and coordinate head jobs; promotion mutates
  only a branch ref and its delivery/audit evidence. The store CAS plus
  durable intent/delivery is the correct atomic boundary.
- **Succeed silently on stale destination head or failed validation.**
  Rejected by safety requirements; `--expect-head` and policy `require` are
  explicit, and advisory overrides are explicit and audited.
- **Use a separate delivery/job path for promotion.** Rejected: it would
  duplicate subscriber idempotency and risk duplicate/wrong-revision work.
  Promotion reuses the existing durable delivery key and ledger.

### Consequences and enforcement

- Promotion is a guarded branch CAS plus durable audit intent plus existing
  delivery journaling; rollback is the same path with delivery disabled and
  a recorded prior-revision target.
- Branch revisions remain immutable; the destination branch pointer or the
  recorded audit trail are the only changed state. All mutation goes through
  existing daemon locks/store write lock and publication/delivery machinery.
- Idempotency is persistent and discoverable without a new index:
  `promo-` id derived from the key, terminal records immutable, lost
  responses reconciled by retry/key lookup/startup recovery, never by
  compensation.
- Quality/provenance evidence is displayed in plan and snapshotted in audit
  records; missing evidence is explicit and gates apply according to policy.
- Implementation must add the `promotions` state-inventory root and keep
  `docs/operations/state-ownership.md`, `docs/reference/json-contracts.md`, `docs/guides/workflows.md`,
  CLI help, and contract tests in sync (`.3.10`/`.3.12`). This ADR does not
  modify code or shared docs.
- The `.3.13` matrix (plus existing `TestPromotionDeliveryCrossFeature`
  and retarget/delivery tests) must pass before the promotion contract is
  considered complete.
