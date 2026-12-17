# Dataset promotion

Dataset promotion moves a destination branch pointer to an existing finished
revision in the same repository. It never creates a new commit or rewrites
history. The full contract is fixed by
[`adr/0004-dataset-promotion.md`](adr/0004-dataset-promotion.md); this page
documents the read-only plan and the atomic, idempotent apply with its
durable audit manifest.

## Preview a promotion

```sh
sandman promote plan <source> --to <destination> \
  [--validation-policy require|advisory] [--allow-empty] \
  [--max-diff-files 1000] [--json]
```

The API exposes the same preview as
`POST /api/v1/promotions/plan` with a JSON body matching
`PromotionPlanRequest` (`source`, `destination`, optional `validationPolicy`,
`allowEmpty`, `maxDiffFiles`).

References use the `repo@ref` convention:

- Source: `<repo>@<branch>`, `<repo>@<16-hex-commit>`, a bare
  `<16-hex-commit>`, or a tag resolved as `<repo>@<tag>` then `<tag>` after
  the branch lookup. A branch resolves its current finished head; a commit or
  tag pins that exact revision.
- Destination: `<repo>@<branch>`, or a bare `<branch>` in the source
  repository for `promote`. The destination repository and branch must
  already exist and have a finished head.
- Path suffixes (`:path`) and the internal `spec` repository are rejected.
- Cross-repository promotion is refused with
  `promotion_cross_repo_unsupported`; v1 promotion is a same-repository branch
  CAS only.

Plan is deterministic and read-only: identical live state and request options
produce byte-identical JSON and the same `planHash`, and planning never moves
a branch, creates a delivery/job, writes a promotion audit record, or mutates
quarantine state.

## Apply a promotion

```sh
sandman promote apply <source> --to <destination> --expect-head <commit> \
  [--expect-source <commit>] [--expect-plan <plan-hash>] \
  [--validation-policy require|advisory] [--allow-empty] \
  [--idempotency-key <key>] [--json]
```

The API exposes the same mutation as `POST /api/v1/promotions` with a strict
JSON body matching `PromotionApplyRequest` (`action` defaults to `promote`,
`source`, `destination`, required `expectedDestinationHead`, optional
`expectedSourceCommit`, `expectedPlanHash`, `validationPolicy`, `allowEmpty`,
and required `idempotencyKey`). The CLI generates a random 32-hex key when
`--idempotency-key` is omitted and reports it in results and failure
envelopes. `--expect-head` is required and must equal the reviewed plan's
`expectedDestinationHead`.

Apply re-plans server-side from live state and never trusts a client plan.
Before any branch mutation it enforces:

- strict request/key/ref/plan pin validation (`expectedPlanHash` is a
  64-hex lowercase SHA-256 over the plan with `planHash` omitted);
- destination repository/branch existence and a finished destination head;
- source commit existence, finished state, same repository
  (`promotion_cross_repo_unsupported` for another repository), and complete
  readable content-addressed evidence;
- non-empty source unless `allowEmpty` is explicit;
- `expectedDestinationHead == live destination head` and optional
  `expectedSourceCommit == resolved source commit` pins;
- validation outcomes under the selected policy: `require` refuses
  `failed`/`unavailable` (`validation_failed`/`validation_unavailable`,
  HTTP 422); explicit `advisory` applies and records `validation.overridden:
  true` plus the failed/unavailable evidence in the audit manifest;
- a no-op (`source commit == destination head`) returns terminal `noop`
  without writing the ref, creating a delivery, or spawning jobs.

The linearization point is the store write-lock compare-and-swap
`RetargetBranchExpected(repo, branch, head, expectedHead)`: the current head
must equal the expected head, the target commit must be finished and in the
same repository, and the ref is replaced atomically. A concurrent commit
finish, retarget, or competing promotion makes one writer win; the loser gets
`destination_head_changed` (409) with expected/current heads and no ref move.
The destination branch-mutation lifecycle lock serializes promotions with
existing branch retargets.

### Idempotency, lost responses, and reconciliation

The promotion record id is deterministic from the key:
`promo-<first 32 lowercase hex of sha256("sandman-promotion" ||
NUL || idempotencyKey)>`. `requestHash` covers normalized `action`,
canonical source/destination, `promotionId`, `expectedDestinationHead`,
`expectedSourceCommit`, `expectedPlanHash`, `validationPolicy`, and
`allowEmpty` (never the key, time, or live-resolved source head). Same key +
same hash:

- terminal `completed`/`noop` returns the stored record with response-only
  `replayed: true`, without a branch move or delivery;
- terminal `rejected`/`conflict`/`aborted` returns the same structured
  refusal (`promotionId`, `replayed: true`) without mutation;
- same key + different request hash returns `idempotency_conflict` (409)
  and leaves the stored record untouched.

An interrupted `open` record whose destination head is still the expected
head is finalized `aborted` (`promotion_aborted`, 409); it is never
auto-applied. If the head already equals `resultRevision`, recovery ensures
the durable delivery and finalizes `completed` with `replayed: true`. Any
other head finalizes `conflict` (`destination_head_changed`) and never
rewrites or compensates the ref. Discovery is available through
`GET /api/v1/promotions/by-key/{key}` or retrying the same request/key.

### Exactly-once downstream delivery

Apply reuses the durable publication journal for the key
`(destination.repo, destination.branch, resultRevision)`:

- absent → create `pending` with `Notify: true`, then consume;
- suppressed or non-notify → `Promoted()`, then consume;
- pending/delivering → resume/reconcile through the existing claim and
  per-subscriber ledger;
- `delivered` → no new wave/jobs (`downstreamTriggered: false`,
  `delivery.action: "already_delivered"`).

The trigger carries the **destination branch** as the watched branch
identity (not the source commit's origin branch), so each subscriber job
binds `(destination repo/branch, resultRevision)`. No-op and rollback apply
never create, promote, or consume a delivery. Retries, replays, duplicate
keys, and recovery reconciliation cannot spawn a second job for the same
delivery because the existing subscriber ledger and durable job records are
authoritative.

### CLI apply result and failures

`promote apply` prints the same `PromotionRecord` as JSON (`schemaVersion: 1`,
one indented object on stdout) or a human rendering derived from it: audit
id, idempotency key, replay flag, source/destination refs and heads,
expected/result/rollback revisions, diff and size totals, provenance,
validation outcome/checks, downstream entries, delivery action/key/state,
and audit timestamps. `completed` and `noop` (including replayed) exit 0.
Definite refusals emit the shared JSON error envelope on stderr with
`error.code` `api_error` (or `not_found`/`unauthorized`), `error.reason` set
to the daemon promotion code, and additive `promotionId`,
`idempotencyKey`, `expectedDestinationHead`, `currentDestinationHead`, and
`blocking` fields; exit 1. Usage/ref/local-pin errors are `usage_error`
exit 2. Connection/EOF/timeout and 5xx outcomes are ambiguous: the CLI
names the idempotency key and never compensates; retry the same request/key
or query `GET /api/v1/promotions/by-key/{key}`.

Read-only audit inspection is served by `GET /api/v1/promotions/{id}`,
`GET /api/v1/promotions/by-key/{key}`, and `GET /api/v1/promotions`
(`destination`, `status`, `limit` default 50 max 200; newest-first by
`createdAt` then `id`, `truncated` marks omissions). CLI wrappers are
`sandman promote inspect` and `sandman promote list`.

### Audit manifest and persistence

Every apply attempt that passes request validation and reaches plan
preconditions persists a terminal immutable audit manifest (and transitional
`open`/`applied` intent records) under
`<state>/promotions/<promotionId>.json` using atomic tmp+rename writes. The
`promotions` root is declared in `internal/stateinventory` as authoritative:
backed up (`directory` capture), restored by extract, wiped by reset, never
age-pruned or compacted, and GC-protected. The manifest embeds the plan
snapshots (diff, provenance, validation, downstream, delivery) so audit
evidence survives later state changes:

| Area | Fields |
| --- | --- |
| Header | `schemaVersion`, `id`, `action`, `status` (`open`/`applied`/`completed`/`noop`/`rejected`/`conflict`/`aborted`), `idempotencyKey`, `requestHash`, `planHash` |
| Revisions | `source`, `destination.{ref,repo,branch,priorHead,resultingHead}`, `expectedDestinationHead`, `resultRevision`, `rollbackRevision` (`null` for no-op), optional `rollbackOf`, `noChanges` |
| Evidence | `diff`, `provenance`, `validation`, `downstream[]`, `delivery` (preview/outcome snapshot) |
| Result | `result.{applied,branchMoved,fromHead,toHead,downstreamTriggered,deliveryKey?,deliveryAction?,deliveryStateAtCompletion?}` |
| Error/audit | `error` (`null` on success; otherwise `{code,message,blocking?,expectedDestinationHead?,currentDestinationHead?}`), `createdAt`, optional `appliedAt`, optional `completedAt`; `replayed` is response-only and never persisted |

Plan/evidence/ref-resolution errors that occur before record reservation
(e.g. `source_not_found`, `source_evidence_unavailable`,
`destination_branch_not_found`) return the structured error without creating
an audit record. Precondition/validation/conflict refusals persist a terminal
`rejected`/`conflict` record that is replayed by key; `open`/`applied`
records are reconciled on startup against the live destination head and
delivery journal. Startup recovery is wired by calling
`d.reconcilePromotionRecords()` from `runStartupRecovery` before the
coordinator's delivery reconciliation pass; same-key retries and by-key
discovery also reconcile lazily.

## Plan document (`schemaVersion: 1`)

The response is a `PromotionPlan`:

| Area | Fields |
| --- | --- |
| Header | `schemaVersion`, `dryRun` (`true`), `action` (`promote`), `planHash`, `validationPolicy`, `allowEmpty` |
| Revisions | `source` (`ref`, `repo`, `branch`, `commit`, `originBranch`, optional `parent`/`description`/`createdAt`, `finished`, `empty`), `destination` (`ref`, `repo`, `branch`, `openCommits`), `expectedDestinationHead`, `resultRevision`, `rollbackRevision` (`null` for a no-op), `noChanges` |
| Outcome | `applyable`, `blocking[]` (`code`, `message`, optional `checkIds`), `warnings[]` |
| Diff | `diff.baseRevision`, `headRevision`, `baseBytes`, `headBytes`, `deltaBytes`, `counts.{added,modified,deleted}`, `totalChanges`, `truncated`, `files[]` (`path`, `change`, optional `baseHash`/`newHash`, `baseSize`, `newSize`, `deltaBytes`) |
| Provenance | `provenance.sourceCommit`, `recordedProvenance[]`, `producerJobs[]` (`jobId`, `pipeline`, `pipelineVersion`, optional `specCommit`, `executionPlanHash`, `manifestId`, `manifestAvailable`, `state`, `outputCommit`, optional `image`, `imageDigest`, `inputBindings[]`, `inputCommits[]`, optional `finished`), `complete`, `unavailable[]` (`item`, `id`, `pipeline`, `reason`) |
| Validation | `validation.policy`, `outcome`, `revision`, `checks[]` (`id`, `kind`, `pipeline`, `required`, `status`, `reason`, `evidence`), `overridden` |
| Impact | `downstream[]` (`pipeline`, `role`, `hop`, `repo`, `branch`, `state`, `stopped`, `willTrigger`, optional `reason`, `inputKeys[]`, `estimatedJobs`), `downstreamSummary.{direct,downstream,willTrigger,estimatedJobs}` |
| Delivery preview | `delivery.{key,existing,existingState,notify,action,reason}` |

Arrays are always emitted as arrays (`[]`), never `null`, except explicitly
nullable `rollbackRevision` and `imageDigest`, which are emitted as `null`
when absent.

### Diff and size deltas

The diff compares the destination branch's current resolved view (the base)
with the source revision's resolved view (the head), using resolved content
rather than raw operation lists. Paths are sorted lexicographically. An
append that changes content is a modification; a rename is a delete plus an
add. `baseBytes`/`headBytes` cover the full views and `deltaBytes` is signed.
`maxDiffFiles` (default `1000`, accepted range `1..10000`) bounds only the
`files` list; counts and byte totals remain exact and `truncated` marks a
bounded list.

### Provenance and evidence

`producerJobs[]` lists jobs whose `outputCommit` is the source revision,
sorted by `jobId` then `pipeline`, with their frozen input bindings, input
commits, manifest evidence, execution plan hash, and recorded timestamps. A
revision with no producing job (an externally uploaded/manual commit) has
`producerJobs: []` and is not itself a gap. A missing manifest, unreadable job
record, or missing recorded provenance commit is listed in `unavailable[]` and
sets `complete: false`. Missing source blobs or unreadable view ancestors are
a hard `source_evidence_unavailable` (409) error with structured gap details;
planning never guesses or substitutes current state.

### Validation outcomes

Validation consumes recorded, read-only evidence (quality reports under job
evidence and provenance gaps). A producer job's `quality.json` sidecar
contributes `kind: "quality"` checks; missing evidence produces a required
`pipeline_provenance` `kind: "provenance"` check with status `unavailable`.
Aggregation rules:

1. No checks → `skipped`.
2. Any required check `failed` → `failed`.
3. Else any required check `unavailable`/`skipped` → `unavailable`.
4. Else → `passed`.

Under the default `require` policy, `failed`/`unavailable` add a blocking
`validation_failed`/`validation_unavailable` entry with `checkIds` and set
`applyable: false`. Under explicit `advisory`, the plan remains applyable
with `validation.overridden: true` and a warning naming the overridden
checks. An empty source adds blocking `source_empty` unless `allowEmpty` is
true (which adds an `allowEmpty` warning). Open destination commits produce a
warning; finishing them after the branch moves requires rebase.

### Downstream impact and delivery preview

Downstream impact is derived from live pipeline definitions and the static
fabric graph (no history walk). Direct entries watch the destination
repository and branch; multiple matching leaves collapse into one entry with
sorted `inputKeys`. Downstream entries follow each affected pipeline's output
repository and output branch breadth-first, shortest hop first, unique and
sorted by role, hop, then pipeline. `willTrigger` mirrors durable delivery
skip eligibility: stopped pipelines, `failure`/`crashed` pipelines, services,
and size-trigger inputs watching the destination branch are listed with
`willTrigger: false` and a reason. No-op plans and revisions already
`delivered` on the destination branch make every entry `willTrigger: false`.

`delivery` previews the durable delivery key
`(repo, destination branch, result revision)` without mutating the journal:
`create`, `promote`, `resume`, `already_delivered`, or `none` (no-op). Plan
never consumes a delivery.

## Errors

Errors use the existing `{"error": ...}` response shape with an additive
`code` and optional promotion fields:

| Code | HTTP | Meaning |
| --- | --- | --- |
| `invalid_request` | 400 | Malformed/strict JSON, unknown field, trailing data, missing field, invalid action, invalid `maxDiffFiles` |
| `invalid_source_ref` | 400 | Invalid source ref grammar, path suffix, internal repo, or tag payload |
| `invalid_destination_ref` | 400 | Invalid destination ref grammar/name |
| `invalid_validation_policy` | 400 | Policy is not `require` or `advisory` |
| `destination_repo_not_found` | 404 | Destination repository does not exist |
| `destination_branch_not_found` | 404 | Destination branch does not exist or has no finished head |
| `source_not_found` | 404 | Source branch, tag, or commit not found |
| `source_unfinished` | 409 | Source commit is still open |
| `source_evidence_unavailable` | 409 | Source view/ancestor/blob evidence is unreadable; `details[]` carries structured gaps |
| `promotion_cross_repo_unsupported` | 422 | Source commit belongs to a different repository than the destination |
| `invalid_idempotency_key` | 400 | Missing, over-long, control-character, invalid UTF-8, or outer-whitespace apply key |
| `destination_head_changed` | 409 | Expected destination head did not match at plan check or CAS; includes expected/current heads |
| `source_revision_changed` | 409 | `expectedSourceCommit` does not match the resolved source commit |
| `plan_stale` | 409 | `expectedPlanHash` does not match the recomputed plan |
| `idempotency_conflict` | 409 | Idempotency key reused for a different request hash |
| `promotion_in_progress` | 409 | Same-key attempt still open/applied and not yet reconcilable |
| `promotion_aborted` | 409 | Recorded definite not-applied outcome from an interrupted open attempt |
| `validation_failed` / `validation_unavailable` | 422 | Required quality/provenance checks failed or were unavailable under `require` |
| `source_empty` | 422 | Empty source revision without explicit `allowEmpty` |
| `persistence_failed` | 500 | Authoritative audit/delivery write failed; after CAS the outcome is ambiguous and reconciled by retry/key |
| `promotion_not_found` | 404 | Inspect/by-key promotion record not found |

CLI mapping follows the shared product contract: usage/local ref parse errors
are `usage_error` exit 2; a computed plan with `applyable: false` prints the
plan on stdout and emits a `validation_failed` error envelope on stderr with
exit 1; daemon 404 is `not_found`; other daemon refusals are `api_error` with
`status` and `reason` (the daemon promotion code); unreachable/connection
errors are `daemon_unreachable`. Configured credentials are redacted from
stdout and stderr.
