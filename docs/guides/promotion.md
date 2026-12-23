# Dataset promotion

Status: Stable — current dataset-promotion plan, apply, rollback, and audit
contract; destination environment policy includes the bounded approvals and
risk-gate slice documented in the architecture boundary record.

Dataset promotion moves a destination branch pointer to an existing finished
revision in the same repository. It never creates a new commit or rewrites
history. The full contract is fixed by
[`adr/0004-dataset-promotion.md`](../adr/0004-dataset-promotion.md); this page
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
optional rollback `downstreamPolicy` (`none`/`recompute`/`restore`), `allowEmpty`,
`maxDiffFiles`, and an optional audited `override` request).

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
 quarantine state. Plan fields copy observed durable evidence (commit, job,
 manifest, quality report, assessment, disposition), derive comparison and
 impact answers from that evidence, and report missing, truncated, or
 conflicting inputs as `unknown`/`unavailable` with explicit reasons; `unknown`
 never counts as promotable.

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
`expectedSourceCommit`, `expectedPlanHash`, `validationPolicy`, optional rollback
`downstreamPolicy` (`none`/`recompute`/`restore`), `allowEmpty`,
optional `override` (`{actor, reason}`), and required `idempotencyKey`). The CLI generates a random 32-hex key when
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
- execution eligibility and validation outcomes under the selected policy:
  `require` refuses ineligible producers and `failed`/`unavailable`
  validation (`validation_failed`/`validation_unavailable`, HTTP 422);
  explicit `advisory` applies and records `validation.overridden: true` plus
  the failed/unavailable evidence in the audit manifest; an explicit
  `override` (`{actor, reason}`) permits recovery from validation/eligibility
  blocking and records the override in the audit manifest (§ Producer
  execution eligibility);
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
| Header | `schemaVersion`, `id`, `action`, `status` (`open`/`applied`/`completed`/`noop`/`rejected`/`conflict`/`aborted`), `idempotencyKey`, `requestHash`, `planHash`, optional rollback `downstreamPolicy` |
| Revisions | `source`, `destination.{ref,repo,branch,priorHead,resultingHead}`, `expectedDestinationHead`, `resultRevision`, `rollbackRevision` (`null` for no-op), optional `rollbackOf`, `noChanges` |
| Evidence | `diff`, `provenance`, `validation`, `downstream[]` (with rollback `downstreamOutcome`, `restoreTargetRevision`, `recomputeJobId`), `delivery` (preview/outcome snapshot) |
| Result | `result.{applied,branchMoved,fromHead,toHead,downstreamTriggered,deliveryKey?,deliveryAction?,deliveryStateAtCompletion?,downstreamRecomputed?,downstreamRestored?}` |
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
| Header | `schemaVersion`, `dryRun` (`true`), `action` (`promote`), `planHash`, `validationPolicy`, optional rollback `downstreamPolicy`, `allowEmpty` |
| Revisions | `source` (`ref`, `repo`, `branch`, `commit`, `originBranch`, optional `parent`/`description`/`createdAt`, `finished`, `empty`), `destination` (`ref`, `repo`, `branch`, `openCommits`), `expectedDestinationHead`, `resultRevision`, `rollbackRevision` (`null` for a no-op), `noChanges` |
| Outcome | `applyable`, `blocking[]` (`code`, `message`, optional `checkIds`, optional `reasons[]`/`producerJobId`), `warnings[]` |
| Diff | `diff.baseRevision`, `headRevision`, `baseBytes`, `headBytes`, `deltaBytes`, `counts.{added,modified,deleted}`, `totalChanges`, `truncated`, `files[]` (`path`, `change`, optional `baseHash`/`newHash`, `baseSize`, `newSize`, `deltaBytes`) |
| Provenance | `provenance.sourceCommit`, `recordedProvenance[]`, `producerJobs[]` (`jobId`, `pipeline`, `pipelineVersion`, optional `specCommit`, `executionPlanHash`, `executionIdentityKey`, `manifestId`, `manifestAvailable`, `state`, `outputCommit`, optional `image`, `imageDigest`, `inputBindings[]`, `inputCommits[]`, optional `finished`, `datums.{total,processed,recovered,failed,skipped}`, `partialOutput`, `eligible`, `blockingReasons[]`, `qualityState`, optional `qualityContract`), `complete`, `unavailable[]` (`item`, `id`, `pipeline`, `reason`) |
| Validation | `validation.policy`, `outcome`, `revision`, `checks[]` (`id`, `kind`, `pipeline`, `required`, `status`, `reason`, `evidence`), `overridden`, optional `override.{actor,reason,applied,overriddenChecks,policyAllowed,policySource}` |
| Impact | `downstream[]` (`pipeline`, `role`, `hop`, `repo`, `branch`, `state`, `stopped`, `willTrigger`, optional `reason`, `inputKeys[]`, `estimatedJobs`, optional rollback `currentOutputRevision`/`inconsistent`/`inconsistentReason`/`downstreamOutcome`/`restoreTargetRevision`/`recomputeJobId`), `downstreamSummary.{direct,downstream,willTrigger,estimatedJobs,inconsistent,recompute,restore}`, optional `downstreamConsistency[]` (`pipeline`, `outputBranch`, optional `revision`/`destinationRevision`, `consistent`, optional `reason`) |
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
commits, manifest evidence, execution plan hash, execution identity key,
recorded timestamps, datum outcome counts (`datums`), `partialOutput`, and
execution eligibility (`eligible`, `blockingReasons[]`, `qualityState`,
optional `qualityContract`) — see § Producer execution eligibility. Producer
membership is resolved through the durable reverse provenance index
(`<state>/indexes/provenance.jsonl`) for the selected revision, not by
scanning historical job directories: plans verify the indexed entry against
bounded authoritative evidence anchors and re-project a stale or missing
target key in memory, while corrupt/missing/wrong-version indexes rebuild
deterministically (a failed rebuild is an explicit `internal_error`). Derived
index state is not mutated by read-only plan, rollback, or dataset-quality
reads. Retained protected quality evidence whose job record is gone is still
surfaced from the bounded producer candidate set as a `job_record` gap plus a
blocked synthesized producer entry. A
revision with no producing job (an externally uploaded/manual commit) has
`producerJobs: []` and is not itself a gap; manually authored datasets use the
explicit request validation policy and are otherwise skipped. A missing
manifest, unreadable job record, or missing recorded provenance commit is
listed in `unavailable[]` and sets `complete: false`. Missing source blobs or unreadable view ancestors are
a hard `source_evidence_unavailable` (409) error with structured gap details;
planning never guesses or substitutes current state.

### Validation outcomes

Validation consumes recorded, read-only evidence (quality reports under job
evidence and provenance gaps). A producer job's `quality.json` sidecar
contributes `kind: "quality"` checks; missing provenance evidence produces a
required `pipeline_provenance` `kind: "provenance"` check with status
`unavailable`, and missing required quality evidence produces a required
`quality_report` check with status `unavailable` (never silently skipped).
Producer execution eligibility contributes required `kind: "producer"` checks
as described above. Every check evidence object may carry `qualityState`,
`policyHash`, `reportHash`, and `expectedReportHash` for contract-verified
evidence.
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

### Producer execution eligibility

Promotion planning enforces execution eligibility for every producer job that
contributed to the source revision. Eligibility is routed through the
immutable revision assessment: a persisted `<state>/assessments/<jobId>.json`
assessment is strictly decoded, subject-bound to the producer job/output
revision, and authoritative (unreadable, invalid, or subject-mismatched
assessments fail closed as `assessment_unavailable` /
`assessment_subject_mismatch`); terminal records without a persisted
assessment receive a read-only legacy-derived assessment using the same
classifier rules. Quality report-hash anchors recorded by a persisted
assessment are re-verified so post-assessment evidence tampering still
blocks. A producer is eligible only when its job
state is `success`, its manifest/evidence is readable, and its recorded
quality evidence is valid. Under the default `require` policy the following
states are blocked and add required validation checks (`kind: "producer"`,
`id: "producer:<jobId>"`) plus structured producer fields
(`eligible: false`, `blockingReasons[]`):

| Producer state | Classification | Blocking reason | Check status |
| --- | --- | --- | --- |
| `success` + valid evidence | eligible | — | — |
| `failure` (including partial output revision) | ineligible | `producer_failed`, `partial_output` when successful datums were published | `failed` |
| `killed` | ineligible | `producer_killed` | `failed` |
| `skipped` | ineligible | `producer_skipped` | `failed` |
| `running` | ineligible | `producer_running` | `unavailable` |
| `queued` | ineligible | `producer_queued` | `unavailable` |
| quality gate rejected | ineligible | `quality_rejected` | `failed` |
| manifest missing | ineligible | `manifest_missing` | provenance check `unavailable` |
| required quality evidence missing/unavailable | ineligible | `quality_evidence_unavailable` | `unavailable` |
| quality evidence wrong revision/identity | ineligible | `quality_evidence_wrong_revision` | `unavailable` |
| quality evidence hash/tamper mismatch | ineligible | `quality_evidence_mismatched_hash` | `unavailable` |

Plan/apply APIs expose the producer's `state`, datum counts, `partialOutput`,
`eligible`, `blockingReasons`, `qualityState`, and expected `qualityContract`
in `provenance.producerJobs[]`. These fields are projections of the revision
assessment decision, and existing producer eligibility, quality evidence, and
outcome refusal codes are preserved.
Additive assessment evidence on each producer job carries `assessmentOrigin`
(`persisted` or `legacy_derived`), `assessmentId` / `assessmentHash` for the
persisted immutable record, `classification`, and `productionEligible`.
Unreadable/tampered persisted assessments fail closed with
`assessmentOrigin: "absent"` and `classification: "unverified"`.
`classification`/`productionEligible` mirror the assessment decision while
`eligible`/`blockingReasons` remain the final promotion projection (including
destination policy and other checks). `running`/`queued` producers have no
terminal assessment yet and remain `unavailable`, omitting the
origin/classification/id/hash fields. Blocking entries carry `checkIds`,
`reasons`, and `producerJobId` when they come from a single producer check.
A failed or partial producer revision never becomes applyable by default;
recovery requires the explicit audited override below. The `sandman promote
plan` human output and `--json` document render the same producer assessment
fields (see `docs/reference/json-contracts.md`).

#### Durable producer disposition authority (managed outputs)

Promotion eligibility for every job-managed output revision is anchored by
its immutable, commit-keyed producer disposition under
`<state>/dispositions/<sourceCommit>/<producer>.json`, not by the producing
job directory. Candidate producers are resolved from the source commit's
managed markers (`managedJobId`/`managedPipeline`), the disposition directory,
the reverse provenance index, surviving job records, and retained protected
quality evidence; planning and apply work after the producer job record is
deleted. A direct manual/external revision with no managed markers requires
no disposition, stays `external_unassessed` (`ownership: "manual"`,
`required: false`), and is governed by the existing explicit
validation/`allowEmpty`/override policy; a manual pipeline run
(`manualRun: true`) is still managed for eligibility.

Plan and apply enforce the following fail-closed contract (the full permanent
contract, record schema, lifecycle, and limitations are in
[correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention)
and [producer-disposition-design.md](../architecture/producer-disposition-design.md)):

- A managed producer needs a valid sealed schema-version-1 disposition.
  Missing, unreadable/corrupt, unsupported newer schema/format, conflicting
  duplicate producer records, path/subject/hash/anchor mismatch, mismatch
  with the durable commit lifecycle or surviving assessment/job anchors, and
  explicit `unknown` completeness are all ineligible. They add required
  `kind: "producer"` checks and blocking reasons
  `producer_disposition_missing`, `producer_disposition_unreadable`,
  `producer_disposition_schema_unsupported`, `producer_disposition_conflict`,
  `producer_disposition_mismatch`, `producer_disposition_unknown`,
  `producer_record_deleted`/`producer_state_missing` as applicable, with
  validation outcome `unavailable` (or `failed` for proven negative
  outcomes), never `passed` or `skipped`.
- `complete`, `partial`, `failed`, and `abandoned` completeness are evaluated
  with surviving job/manifest/quality/assessment evidence and the actual
  commit lifecycle; `complete` is necessary but never sufficient. Negative
  producers retain the existing structured reasons (`producer_failed`,
  `partial_output`, `quality_rejected`, `not_published`, `producer_killed`,
  `producer_skipped`) plus disposition evidence. Multiple producers all must
  be eligible.
- Under `require`, rejection is HTTP 422 `validation_failed` /
  `validation_unavailable` with `checkIds` and `producerJobId`; the
  destination head is unchanged, no delivery/job is created, and the rejected
  audit record is persisted. Apply re-plans server-side from live state and
  enforces the same disposition/lifecycle checks, so a stale or crafted
  client plan, `expectedPlanHash`, or pre-deletion pin cannot bypass them.
  Deleting the producing job, commit, or pipeline never improves eligibility:
  blocking reasons after deletion are equal to or a superset of those before.
- `advisory` and audited `override` preserve the original failed/unavailable
  outcome, producer check, and blocking reasons in the plan and durable
  promotion manifest (`validation.overridden: true`, actor/reason, policy
  decision); they do not turn missing disposition into a passing check.
  Destination policy `allowOverride: false` still refuses an override
  (`promotion_override_not_allowed`, 403).

Inspection surfaces (`sandman promote inspect`, `sandman explain commit`,
`GET /api/v1/commit*`/inspection APIs, `sandman check`/`doctor`, storage,
and `sandman dispositions backfill`) are read-only and bounded/redacted;
there is no disposition mutation route. Diagnostics and remediation are in
[runbook-operations.md](../operations/runbook-operations.md#health-check-and-doctor) and
[deep-check.md](../operations/deep-check.md). Backfill/migration semantics are in
[migrations.md](../operations/migrations.md#disposition-backfill).

Enforced by: `TestPromotionManagedDispositionEligibilityMatrix`,
`TestPromotionManagedDispositionPlanApplyParity`,
`TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`,
`TestPromotionManagedDispositionOverrideAndPolicy`,
`TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`,
`TestPromotionManualRevisionRemainsPromotable`,
`TestProducerDeletionCannotBypassPromotionValidation`,
`TestProducerDispositionPromotionInvariantMatrix`,
`TestProducerDispositionPromotionInvariantAcrossLifecycle`,
`TestProducerDispositionPromotionInvariantLegacyBackfill`, and
`TestPromotionAssessmentModelDispositionPrecedenceAndDeletion`.

#### Promotion assessment model (inputs, reasons, precedence)

Producer eligibility is one pure decision in `internal/promotion`:
`EvaluateProducerEligibility` combines the revision-assessment projection
(`EvaluateAssessment`), verified quality evidence, manifest availability,
terminal producer state, and (for managed outputs) the durable producer
disposition gate (`EvaluateDispositionGate`). The daemon owns read-only I/O
and hands the component structured evidence; it does not re-derive producer
eligibility or disposition verdicts.

Inputs:

- **Revision assessment** — persisted
  `<state>/assessments/<jobId>.json` (strictly decoded, subject-bound, and
  authoritative) or the read-only promotion legacy derivation. Load failures
  (`assessment_unavailable` / `assessment_subject_mismatch`) fail closed with
  `classification: "unverified"`.
- **Quality evidence** — verified `qualityState` (`passed`, `failed`,
  `absent_policy`, `unavailable`, `wrong_revision`, `mismatched_hash`),
  report-hash availability/current hash anchor, and declared contract outcome.
- **Producer execution evidence** — terminal state, datum counts,
  `partialOutput`, and manifest availability.
- **Durable producer disposition** (managed outputs only) — scan issues
  (missing, unreadable, unsupported, conflict, mismatch), the sealed record's
  completeness/reasons/publication/quality verdict, surviving job and
  assessment anchors, durable commit lifecycle/digest, and job-record
  availability (`producer_record_deleted`). A managed producer with no
  disposition evidence fails closed in the component as
  `producer_disposition_missing`, even when a caller omitted the gate.
- **Unmanaged/manual revisions** require no disposition and remain governed by
  the existing validation/`allowEmpty`/override policy.

Structured reasons:

- Each blocking reason is `{Code, Source}` internally, where `Source` is one of
  `assessment`, `disposition`, `producer`, `quality`, or `manifest`.
- Duplicate codes are deduplicated; each code keeps the most authoritative
  contributor source in order assessment → disposition → producer → quality →
  manifest. The plan API projects sorted `blockingReasons[]` strings, and the
  `producer:<jobId>` check detail carries assessment reasons plus disposition
  detail.
- Assessment reasons map to the stable promotion vocabulary
  (`producer_failed`, `producer_killed`, `producer_skipped`, `partial_output`,
  `quality_rejected`, `quality_evidence_unavailable`,
  `quality_evidence_wrong_revision`, `quality_evidence_mismatched_hash`,
  `manifest_missing`, and classification/evidence codes such as
  `not_published`). Disposition issues add `producer_disposition_missing`,
  `producer_disposition_unreadable`,
  `producer_disposition_schema_unsupported`,
  `producer_disposition_conflict`, `producer_disposition_mismatch`,
  `producer_disposition_unknown`, plus `producer_record_deleted` and
  `producer_state_missing` when the producing job record is gone.

Precedence and fail-closed rules:

1. Assessment classification precedence is
   `unverified → quality_rejected → execution_failed → no_output →
   not_published → production_ready`
   ([revision-assessment.md](revision-assessment.md#classification-precedence)).
2. Producer `eligible` is a conjunction: the assessment must be
   production-eligible with no blocking reasons, state must be `success`,
   quality and manifest evidence must be valid, and the durable disposition
   gate must not block. `productionEligible` mirrors the assessment decision;
   `eligible` is the combined promotion projection.
3. The `producer:<jobId>` check status uses the most severe outcome
   `failed > unavailable > passed`, independent of contributor order. Proven
   negative disposition verdicts (failed/partial/abandoned/quality-rejected)
   and failed assessment classifications are `failed`; missing, unreadable,
   conflicting, mismatched, unknown, deleted-record, or unavailable evidence
   is `unavailable`.
4. Disposition scan/integrity issues take precedence over the recorded verdict
   (the gate reports the issue codes and blocks). Subject, anchor, or lifecycle
   mismatch blocks even when completeness is `complete`.
5. Advisory/override policy changes only `applyable` and override audit state;
   it never rewrites `eligible`, `productionEligible`, or blocking evidence.

Legacy limitations and producer-deletion invariant:

- Promotion's legacy derivation (`DeriveLegacyAssessment`) is intentionally
  narrow: it uses only evidence promotion has verified and does not invent gaps
  for archived pipeline versions or execution plans. A legacy producer can
  therefore be `production_ready` in promotion while the full legacy
  derivation used by inspect/explain reports `unverified`
  (`pipeline_version_unavailable`). This divergence is explicit and tested;
  persisted assessments remain authoritative.
- When assessment and disposition both survive, subject, execution-state, or
  outcome disagreement blocks as `producer_disposition_mismatch`. When the job
  record or assessment is gone, the commit-keyed disposition plus surviving
  evidence still governs, and a missing assessment is never grounds for
  eligibility.
- **Producer-deletion invariant:** deleting a producing job record, pipeline,
  or commit; retention/GC; restart; backup/restore; or backfill never improves
  eligibility and never drops blocking evidence for an existing managed output
  revision. Output commit bytes, branch heads, and disposition bytes remain
  unchanged. A deleted job with a `complete` disposition still fails closed
  (`producer_record_deleted`, `manifest_missing`) because surviving
  job/manifest evidence is gone; a deleted job with a missing disposition adds
  `producer_disposition_missing`, `producer_state_missing`, and
  `producer_record_deleted`. A managed revision is never reclassified as
  manual/external. See
  [correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention).
- A disposition record is immutable authority, not a repair mechanism: the
  promotion gate translates the recorded verdict and evidence and never
  rewrites, backfills, or normalizes a disposition. Operator diagnostics and
  backfill are separate bounded commands.

#### Exceptional override (default off)

An operator may opt in to an exceptional recovery promotion by supplying
`override: {"actor": "...", "reason": "..."}` on the plan/apply request (the
Go client helper is `ApplyPromotionWithOverride`). Both `actor` and `reason`
are required, bounded (actor 256 bytes, reason 2048 bytes), control-character
free, and trimmed. Omitting `override` keeps the default strict behavior.
An invalid override is refused with `invalid_override` (400) before any audit
record reservation or branch mutation.

Destination environment policy is evaluated by the pure
`promotion.ResolveDestinationPolicy` resolver: the environment policy supplies
the default and `require` floor, `allowEmpty`, `requireContracts`, and the
override authorization decision. A destination policy that requires validation
with `allowOverride: false` refuses an explicit override with
`promotion_override_not_allowed` (HTTP 403) before audit reservation.

When the effective validation/eligibility outcome is `failed` or
`unavailable`, a valid override makes the plan applyable (for non-overridable
blockers such as `source_empty`, use `allowEmpty`), sets
`validation.overridden: true`, records
`validation.override.{actor,reason,applied,overriddenChecks,policyAllowed,policySource}`,
where `policySource` is `destination_environment` for an explicit workspace
environment policy or `destination_default` for the legacy request-only scope,
and adds a warning naming the actor/reason. The original validation outcome, checks, and
producer ineligibility evidence remain in the plan/audit manifest; apply
persists the same `validation.override` object in
`<state>/promotions/<promotionId>.json` before the branch CAS, so no branch
moves without durable audit evidence. The override is part of the request
hash and recomputed plan hash (`expectedPlanHash` pins it); reusing an
idempotency key with a different override is `idempotency_conflict` (409).

### Quality evidence contract and durability

A pipeline that declares a `quality` block produces an expected quality
contract bound to the producing execution/revision identity:

```json
"qualityContract": {
  "schemaVersion": 1,
  "required": true,
  "policyHash": "<sha256 of canonical declared quality block>",
  "reportHash": "<sha256 of canonical report with qualityContract.reportHash omitted>",
  "outcome": "passed|failed",
  "jobId": "...",
  "pipeline": "...",
  "pipelineVersion": 2,
  "specCommit": "...",
  "outputCommit": "<16-hex commit>",
  "executionPlanHash": "...",
  "executionIdentityKey": "<sha256 of execution identity>"
}
```

The contract is persisted in three places: the job record
(`jobs/<jobId>/job.json` `qualityContract`), embedded in the structured report
(`jobs/<jobId>/quality.json` `qualityContract`), and in an independent
protected mirror at `jobs/.quality-evidence/<jobId>.json`. The mirror lives
outside the job scratch/view subtrees (`in`, `out`, `view`, `datum`, `tmp`)
and is not a blob, so configured job history retention and blob GC cannot
remove required validation evidence. The report hash covers all report
evidence (checks, quarantine, identity fields) and the contract hash; a
mismatch between the job contract, embedded report contract, report content
hash, policy hash, or protected mirror is classified as evidence tampering.

Promotion classification distinguishes six evidence states, exposed in
`producerJobs[].qualityState` and validation `evidence.qualityState`:

| State | Meaning | Promotion behavior under `require` |
| --- | --- | --- |
| `absent_policy` | producer declared no quality policy and has no required evidence | not a quality blocker |
| `passed` | required report present, identity-bound, hashes verified, passed | eligible |
| `failed` | verified report failed or producer quality gate rejected | `validation_failed` (`quality_rejected`) |
| `unavailable` | expected report missing/unreadable or persistence failed | `validation_unavailable` |
| `wrong_revision` | report output commit/job id/execution identity does not match the producer/source | `validation_unavailable` |
| `mismatched_hash` | policy hash, report hash, contract outcome, or protected mirror mismatch | `validation_unavailable` |

A missing report for a producer with a required contract or persisted quality
summary is never treated as `skipped`: planning adds a required
`quality_report` check with status `unavailable`, `evidence.qualityState:
"unavailable"`, and blocking code `validation_unavailable` with structured
`reasons[]`; apply refuses with HTTP 422 and persists the rejected audit
record. Missing expected evidence always returns `validation_unavailable`.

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

For rollback plans, downstream impact also identifies materialized datasets
that will become inconsistent with the restored destination head. Each entry
carries `currentOutputRevision` when the affected pipeline has an output branch
head, and entries whose current output commit provenance derives transitively
from the revision being removed set `inconsistent: true` with an
`inconsistentReason`; `downstreamSummary.inconsistent` counts them. Datasets
with no current output head, or whose current output does not derive from the
removed revision, are not flagged.

### Rollback downstream policies

```sh
sandman promote rollback <repo@branch> \
  [--promotion <promotion-id>] [--dry-run] [--expect-head <commit>] \
  [--expect-plan <plan-hash>] [--validation-policy require|advisory] \
  [--downstream none|recompute|restore] [--allow-empty] \
  [--idempotency-key <key>] [--json]
```

Rollback requests (`POST /api/v1/promotions/plan` or
`POST /api/v1/promotions` with `action: "rollback"`, and
`sandman promote rollback --downstream ...`) accept an optional
`downstreamPolicy` in `none`, `recompute`, or `restore` (default `none`).
Promote requests accept only the default; any other value is refused with
`invalid_downstream_policy` (400). The normalized policy is part of the
rollback plan hash and, when not `none`, the idempotency request hash.
Rollback plans report `downstreamPolicy`; every downstream entry carries a
deterministic `downstreamOutcome` (`none`, `recompute`, or `restore`), and
`downstreamSummary.recompute`/`restore` count the selected entries.

- `none` (default) preserves the historical rollback behavior: no downstream
  branch is moved, no delivery is created or consumed, no job is spawned, and
  every entry has `downstreamOutcome: "none"`,
  `willTrigger: false`, and reason `"rollback does not notify downstream"`.
  Inconsistent datasets remain for explicit operator action.
- `recompute` marks inconsistent downstream datasets with
  `downstreamOutcome: "recompute"`. Direct inconsistent entries that can be
  triggered (running, not stopped/service, non-size-only inputs) report
  `willTrigger: true`/`estimatedJobs: 1`; transitive inconsistent entries are
  recomputed through normal upstream propagation and report
  `willTrigger: false`. Apply restores the destination branch first, then
  schedules a durable normal recompute job per eligible direct inconsistent
  pipeline bound to the restored watched branch (deduplicating an existing
  active input pairing). It sets `result.downstreamRecomputed` and
  `result.downstreamTriggered` and records each `recomputeJobId`; it never
  rewrites downstream branch heads or creates a destination delivery record.
- `restore` selects `downstreamOutcome: "restore"` for inconsistent entries.
  Promotion plans and records capture durable per-promotion
  `downstreamConsistency[]` evidence (`pipeline`, `outputBranch`, observed
  `revision`, `destinationRevision`, `consistent`, `reason`): for each
  affected downstream pipeline, the output revision present at promotion time
  is recorded as consistent when its transitive provenance derives from the
  destination's prior head and not from the promoted source revision.
  Planning uses the selected promotion record's recorded consistent revision
  and verifies its content-addressed evidence; legacy promotion records
  without the field retain the verified output-branch ancestry walk. Missing,
  mismatched, or unreadable recorded evidence is refused as below. The target
  is reported as `restoreTargetRevision`. Apply restores each
  downstream output branch from `currentOutputRevision` to
  `restoreTargetRevision` with a compare-and-swap after the destination CAS,
  sets `result.downstreamRestored`, and does not create deliveries, notify
  downstream pipelines, or spawn jobs for the restored revisions.

 Emergency operator procedures, tradeoffs, verification, and failure handling
 for all three policies are in [rollback-runbook.md](../operations/rollback-runbook.md).

 `restore` refuses explicitly before any branch mutation when required restore
evidence/targets are missing: the plan/apply returns HTTP 409
`rollback_restore_unavailable` with `reason: "restore_target_missing"` when no
prior finished output derived from the restored revision exists, or
`reason: "restore_evidence_unavailable"` when the candidate target's
ancestry/view/blob evidence cannot be read (including missing, mismatched, or
corrupt recorded `downstreamConsistency` evidence). `details[]` lists the structured
restore gaps (`item`, `id`, `pipeline`, `reason`). No audit record is reserved
and the destination and downstream heads remain unchanged. `restore` never
recomputes or notifies, `recompute` never moves downstream branch heads, and
`none` does neither.

When the destination repository has job-managed output commits, plans also
carry destination-scoped `managedCommits` lifecycle counts (`total`, `open`,
`abandoned`, `retained`, `discarded`) and an `abandoned` count above zero adds
a non-blocking warning. Abandoned commits are retained non-destructively and
never advance a branch; diagnostics do not mutate them.

`delivery` previews the durable delivery key
`(repo, destination branch, result revision)` without mutating the journal:
`create`, `promote`, `resume`, `already_delivered`, or `none` (no-op). Plan
never consumes a delivery.

### Workspace environment promotion policy

When the destination repository is owned by an explicit workspace environment,
the environment's `policies.promotion` declaration is enforced server-side
during both plan and apply (including rollback apply):

- `validationPolicy` supplies the default when the request omits a policy and
  acts as a floor: a request can tighten `advisory` to `require`, but cannot
  weaken an environment `require` policy to `advisory`. The effective policy is
  recorded in `PromotionPlan.validationPolicy` and the request identity hash.
  Resolution is performed by the pure destination-policy resolver and covered
  by the allowed/blocked/override matrix tests in
  `internal/promotion/policy_test.go` and
  `promotion_policy_matrix_test.go`.
- `allowEmpty: true` lets an empty source/target revision proceed without an
  explicit request `allowEmpty`; the effective value is recorded in the plan.
- An explicit audited `override` is refused with
  `promotion_override_not_allowed` (HTTP 403) when the destination environment
  declares a `require` policy (or `requireContracts`) with `allowOverride:
  false`. `allowOverride: true` permits the existing audited override flow;
  allowed overrides record `validation.override.policyAllowed: true` and
  `validation.override.policySource` in the plan and durable audit manifest.
- `policies.branches.protectedBranches` rejects direct branch retarget/delete
  (`protected_branch`, HTTP 409) unless `allowDirectPushes: true` is declared.
  Guarded promotion apply and rollback use their own compare-and-swap path and
  remain allowed.
- `requireContracts` is surfaced in the environment policy summary; contract
  evidence continues to participate through the existing validation/provenance
  checks and override rules.

Repositories/environments without an explicit workspace owner resolve to the
implicit `default/default` scope and keep the legacy request-only policy
behavior unchanged. Environment health (`GET
/api/v1/workspaces/{name}/environments/{environment}/health`) reports failed
promotion/validation conditions through the environment's alert view using its
`health.owner`/`health.runbook` metadata.

### Bounded approval stages and risk gates

The destination environment's `policies.promotion` also accepts optional
`riskGates` and `approvalStages`. Implemented behavior and explicit
non-claims are recorded in
[feature-boundaries.md](../architecture/feature-boundaries.md#approvals-and-risk-gates)
and [deployment-approvals-and-risk-gates.md](../architecture/deployment-approvals-and-risk-gates.md):

- Deterministic fail-closed risk gates evaluate frozen plan evidence with
  `block`, `require-stage`, or `advisory` actions; missing, mismatched, or
  unavailable evidence fails with `risk_evidence_unavailable` and never passes
  silently. Approvals cannot waive hard validation/producer/quality/contract
  blocks, `allowOverride: false`, expected-head/plan pins, rollback evidence
  checks, or idempotency.
- Durable approval requests/decisions live under `<state>/approvals/`
  (schema version 1) with ordered stages, quorum, expiry, invalidation on
  policy/evidence/binding change, single-use atomic consumption, idempotent
  replay, durable `approval.*` events, audit attribution, and the API/CLI
  `POST/GET /api/v1/promotions/approvals` and
  `sandman promote approval request|list|show|approve|reject|cancel|revoke`.
  Environment health summarizes scoped approval counts.
- Principal-bound stages require an authenticated actor
  (`approvals_require_identity`, 403) and refuse self-approval and treating a
  caller-supplied `override.actor` as an approver. The production actor
  resolver currently maps only the legacy HTTP Basic compatibility principal
  and is **not wired to RBAC session/service-token principals**; that single
  principal cannot satisfy distinct requester/approver stages, and complete
  promotion/approval route permission parity remains partial
  ([authentication.md](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)).
  Do not present this as a production-ready multi-user approval workflow or a
  qualification-level upgrade.

## Errors

Errors use the existing `{"error": ...}` response shape with an additive
`code` and optional promotion fields:

| Code | HTTP | Meaning |
| --- | --- | --- |
| `invalid_request` | 400 | Malformed/strict JSON, unknown field, trailing data, missing field, invalid action, invalid `maxDiffFiles` |
| `invalid_source_ref` | 400 | Invalid source ref grammar, path suffix, internal repo, or tag payload |
| `invalid_destination_ref` | 400 | Invalid destination ref grammar/name |
| `invalid_validation_policy` | 400 | Policy is not `require` or `advisory` |
| `invalid_downstream_policy` | 400 | Rollback policy is not `none`, `recompute`, or `restore`, or a non-`none` policy was supplied for promote |
| `invalid_override` | 400 | Override missing actor or reason, too long, invalid UTF-8/control chars, or supplied for rollback |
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
| `rollback_restore_unavailable` | 409 | `downstreamPolicy: restore` lacks required restore targets/evidence (`reason`: `restore_target_missing` or `restore_evidence_unavailable`; `details[]` carries gaps); no mutation or audit record |
| `validation_failed` / `validation_unavailable` | 422 | Required quality/provenance/producer-eligibility checks failed or were unavailable under `require`; blocking entries carry structured `reasons[]` |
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
