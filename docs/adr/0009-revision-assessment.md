# ADR 0009: Immutable revision assessment and production eligibility

- Status: Accepted (design contract; implementation covers schema, persisted
  settlement, and promotion/query integration)
- Date: 2026-12-19
- Scope: Immutable revision assessment and production eligibility.
- Related:
  [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (bindings, manifests, replay identity),
  [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (frozen intent and plan identity),
  [`0004-dataset-promotion.md`](0004-dataset-promotion.md)
  (promotion audit, producer eligibility, quality evidence),
  [`0007-deep-consistency-check.md`](0007-deep-consistency-check.md)
  (evidence graph and historical-deletion allowances),
  [`0010-reverse-provenance-index.md`](0010-reverse-provenance-index.md)
  (revision-to-producer query projection),
  [JSON Schema proposal](../revision-assessment.schema.json),
  [promotion](../guides/promotion.md), [quality gates](../reference/quality-gates.md),
  [JSON contracts](../reference/json-contracts.md),
  [migrations](../operations/migrations.md),
  [state ownership](../operations/state-ownership.md),
  [storage retention](../operations/storage-retention.md),
  [persistence classification](../architecture/persistence-classification.md), and
  [correctness invariants](../architecture/correctness-invariants.md).

## Context

A terminal job's eligibility for production use is currently reconstructed on
demand from several independent durable artifacts:

- the job record (`state`, `reason`, `outputCommit`, datum counts, freeze
  timestamp, execution plan hash, execution identity, manifest link);
- the embedded reproducibility manifest and its per-datum results;
- the quality summary, quality report sidecar, quality contract, and protected
  `.quality-evidence` mirror;
- the archived pipeline version/specification and declared quality policy;
- the managed output commit's lifecycle (`finished`, `abandoned`, `retained`,
  `discarded`) and the job's three-dimensional `JobOutcome`
  (`execution`, `dataQuality`, `publication`);
- the publication policy that resolved partial-output, quarantine, historical
  isolation, and side-effect behavior.

Promotion planning (`api_promote_plan.go`, documented in
[promotion.md](../guides/promotion.md)) re-derives producer eligibility from those
records and the existing C1/C2 rules. That duplication works for a single
query, but it has no immutable, addressable decision document:

1. **No single audit record of the decision.** Consumers must know which
   combination of job, quality, plan, policy, and commit fields formed the
   verdict at terminal settlement. Later evidence loss, partial deletion, or
   policy changes can make the re-derived answer differ from the decision the
   daemon acted on.
2. **Publish and promote can disagree.** Terminal publication policy is
   applied while settling a job, while promotion classifies producers again
   from stored evidence. A gap in code paths (new terminal mode, zero-datum,
   deadline, replay, backfill) can let publication and promotion use different
   rules.
3. **Publication policy is implicit.** Whether a revision was allowed to
   advance a branch, be retained as partial output, be quarantined, or be
   suppressed is spread across `JobOutcome`, quality settings, pipeline
   partial-output policy, and commit lifecycle. The policy snapshot that
   produced the outcome is not stored as one value with the evidence.
4. **Failed or unverified output must be blocked by default.** The revision
   assessment contract requires failed, killed, skipped, partial-output, and unverified
   producer revisions to be ineligible under required validation. That rule
   needs one implemented classifier, not per-consumer interpretations.

This ADR defines a first-class **RevisionAssessment**: an immutable,
content-addressed, write-once document fixed for a terminal producing job.
It combines the execution result, datum outcome, quality classification,
provenance/identity, publication policy, publication outcome, evidence
integrity anchors, classification, `productionEligible`, and structured
`reasons`. It is computed once at terminal settlement, before any branch move
or downstream notification, and is the authoritative input to publication
eligibility, promotion eligibility, and status/audit queries.

## Decision

### 1. Three documents: intent, observed evidence, and assessed eligibility

| Document | Fixed when | Answers | Mutable? |
|---|---|---|---|
| **Execution plan** (`internal/execution.Plan`, ADR 0002) | Before dispatch | What work was requested | Never |
| **Reproducibility manifest** (`client.ReproducibilityManifest`) | On first terminal save | What ran and what it produced | Never |
| **Revision assessment** (`RevisionAssessment`, this ADR) | At terminal settlement, after quality/report/manifest/commit evidence is fixed and before publication/delivery | What the revision's evidence proves, what publication policy was applied, and whether it is production-eligible | Never |

The assessment does not replace or duplicate the manifest, quality report,
execution plan, artifact manifest, or commit record. It is a compact,
verified **decision snapshot** over them: identity fields, policy snapshot,
counts, evidence anchors/digests, outcome, classification, and reasons.
Quality reports, datum results, plans, and artifact entries remain in their
existing authoritative locations and are addressed by identity/digest.

External/manual commits and commits produced by connectors are not jobs and do
not receive a job assessment. They remain governed by existing explicit
promotion validation/`allowEmpty` policy and connector provenance (ADR 0008).
A revision's eligibility view distinguishes `external` from job-produced
assessments (§8).

### 2. Cardinality, identity, and storage

An assessment is **per producing job**, not a mutable per-revision singleton:
one revision can have more than one producing job record (duplicate/repair
producers, or a later replay/backfill producing the same content address),
and an immutable singleton could not represent a second producer without
rewriting history. A revision-level query aggregates the producer assessments
(§8).

- `id` is deterministic from the subject pair:
  `ra-<first 32 lowercase hex of SHA-256("sandman-revision-assessment" || NUL || repo || NUL || jobId)>`.
  Job ids are unique, so a retry/attempt is a new job and a new assessment;
  one job can never have two assessments.
- `assessmentHash` is the lowercase hex SHA-256 of the canonical compact JSON
  of the assessment with `assessmentHash` omitted. It is verified on read.
- `assessedAt` copies the durable terminal job timestamp; assessment building
  reads no wall clock, so re-evaluating the same frozen evidence produces the
  same canonical document.
- Storage is under a new authoritative root:

```text
<state>/assessments/
  <jobId>.json              immutable RevisionAssessment (schemaVersion 1)
```

`<jobId>` is the job directory identity (validated as a safe single path
component, never `"."`/`".."`). A zero-datum terminal job with no output
commit still gets an assessment with `subject.outputCommit: ""` so the
zero-datum quality/publication decision is durable; it is classified as
non-producing (`no_output`, §5).

Writes are atomic same-directory temp + fsync + rename. A writer first checks
for an existing record: identical bytes/hash is an idempotent success;
different bytes for the same id is an integrity conflict that is never
overwritten and never silently accepted (fail closed, surface through health
and consistency checks). The job record gains additive optional fields
`assessmentId` and `assessmentHash` once persisted; legacy job records remain
unchanged.

The `assessments` root is declared in `internal/stateinventory` as
authoritative: backup-included (`directory`), restored by extraction, wiped
by reset, GC-protected, and never age-pruned. Assessment records are
historical audit evidence like promotion records and protected quality
evidence: they survive job scratch/history retention, blob GC, and explicit
job-record deletion; only whole-state reset (or a future explicit audit
retention feature) removes them. Deep consistency checking treats missing
referenced evidence after explicit deletion as a documented historical
allowance (ADR 0007), never as permission to mutate the assessment.

### 3. Document shape (schema version 1)

The normative JSON Schema proposal is
[`../revision-assessment.schema.json`](../revision-assessment.schema.json).
Any new field or semantic change requires a new `schemaVersion`; version 1
readers reject unknown fields and any version other than `1`. Consumers that
encounter an unsupported assessment schema treat the producer as `unverified`
(never eligible under required validation).

| Area | Fields | Purpose |
|---|---|---|
| Header | `schemaVersion`, `id`, `assessmentHash`, `rulesVersion`, `assessedAt` | Versioning, deterministic identity, integrity, rule set used. |
| Subject | `repo`, `pipeline`, `pipelineVersion`, `specCommit`, `jobId`, `outputCommit`, `outputBranch`, optional plan mode, `executionPlanHash`, `executionIdentityKey`, `manifestId`, `image`, `imageDigest`, optional `inputBindingVersion`/`replayOf`/`backfillId` | Binds the decision to one job, pipeline version/spec, plan, manifest, identity, and output revision. `imageDigest` is explicit `null` when unknown. |
| Execution | `state`, `outcome`, `reason`, `startedAt`, `finishedAt`, `timedOut`, optional `zeroDatumCategory` | Independent execution result copied from durable terminal job/outcome evidence. |
| Datums | `total`, `processed`, `recovered`, `failed`, `skipped`, optional `retried`/`maxTries`, `partialOutput`, `datumResultsHash` | Datum accounting, partial-output fact, and anchor to manifest `datumResults`. |
| Quality | `declared`, `required`, `evidenceState`, `policyHash`, `reportHash`, `contract` snapshot, summary `state`/`passed`/`quarantined`, `failedChecks`, `reportAvailable`, `protectedMirrorAvailable` | Six-state quality evidence classification, contract identity, and report/mirror integrity evidence. |
| Provenance | `inputBindings[]`, `inputCommits[]`, `commitProvenance[]`, `artifactManifest{available,digest,count}` | Frozen source commitments (manual/cron/git/replay/binding identity + immutable commits), commit derivation, artifact evidence reference. |
| Publication policy | `requireValidEvidence` (const `true`), `historical`, `qualityRequired`, `qualityPolicyHash`, `partialOutputPolicy`, `quarantine` policy, `sideEffects` | Policy snapshot evaluated by the classifier; makes why-publication behavior explicit. |
| Publication result | `outcome`, `outputCommitLifecycle`, `reason`, `quarantine` evidence | Resolved disposition matching `JobOutcome.Publication` and managed commit lifecycle. |
| Evidence | `complete`, `gaps[]` (`code`/`source`/`message`), `digests{manifest,qualityReport,qualityContract,executionPlan,pipelineVersion,commit,artifactManifest}` | Completeness and integrity anchors that let consumers verify the snapshot against durable evidence; null marks absent/unreadable evidence. |
| Decision | `classification`, `productionEligible`, `reasons[]` (`code`, `blocking`, `message`), `warnings[]` | Closed classification, eligibility boolean, sorted structured reasons, non-blocking observations. |

Arrays are always emitted as arrays (`[]`), never `null`, except explicitly
nullable fields (`imageDigest`, several quality/contract/publication fields,
digest anchors, and `outputCommitLifecycle`). The document contains only
redacted identities, names, hashes, counts, policy, and bounded reason text:
never environment values, secret values, secret mount keys, file contents,
SQL rows, or unbounded logs.

### 4. Classification and reasons

`classification` is a closed enum with one deterministic precedence. The
first matching rule wins; later rules do not overwrite earlier evidence
failures.

| Order | Classification | Predicate | `productionEligible` |
|---|---|---|---|
| 1 | `unverified` | Any required evidence is missing/unreadable, identity disagrees with the subject/source evidence, an evidence digest/hash mismatches, a quality/wrong-revision or tampered-mirror state is detected, the plan or archived pipeline version required for a persisted assessment is unavailable, or schema/rules are unsupported (`evidence.complete=false` or integrity mismatch). | `false` |
| 2 | `quality_rejected` | Verified quality evidence reports failure: quality `evidenceState` is `failed`, or quality summary state is `failed`/`quarantined`/`quarantine_failed`. | `false` |
| 3 | `execution_failed` | Terminal state is not `success` (`failure`, `killed`, `skipped`), execution outcome is not `success`, or `datums.partialOutput` is true. | `false` |
| 4 | `no_output` | Terminal success with no output commit (`subject.outputCommit == ""`, including accepted zero-datum/empty jobs). | `false` (not a revision) |
| 5 | `not_published` | Terminal success with an output commit that is not published and finished (publication `suppressed`/`retained`/`quarantined`, commit lifecycle `abandoned`/`retained`/`discarded`, or commit itself unfinished/absent from the output repo). | `false` |
| 6 | `production_ready` | Terminal success, no partial output, complete verified evidence, quality `passed` or `absent_policy`, output commit published and `finished`, and no blocking reasons. | `true` |

`productionEligible` is stored explicitly and is true **iff**
`classification == "production_ready"` and no blocking reason exists. Every
non-`production_ready` classification carries at least one blocking reason;
warnings never make a ready revision ineligible.

Stable reason codes (extendable by a rules version, never repurposed):

| Reason code | Blocking | Meaning |
|---|---|---|
| `manifest_missing`, `execution_plan_missing`, `pipeline_version_unavailable` | yes | Required identity/evidence record is absent or unreadable. |
| `quality_evidence_unavailable`, `quality_evidence_wrong_revision`, `quality_evidence_mismatched_hash` | yes | Required quality evidence missing, bound to another revision/identity, or fails contract/report/mirror hash verification. |
| `evidence_digest_mismatch`, `subject_mismatch`, `assessment_schema_unsupported` | yes | Evidence anchor mismatch, assessment does not describe the producer it claims, or reader cannot support its schema/rules. |
| `quality_rejected` | yes | Verified quality gate failure. |
| `producer_failed`, `producer_killed`, `producer_skipped`, `partial_output` | yes | Execution failure state or partial output. Cancelled/timeout executions record their existing terminal state and reason plus the corresponding producer/partial code. |
| `not_published`, `output_commit_unfinished`, `output_commit_unpublished` | yes | Success execution whose output was suppressed/retained/quarantined or the commit is not a finished published revision. |
| `no_output_commit`, `zero_datum_empty` | yes | Successful terminal job that produced no revision. |
| `quality_policy_absent` | no (warning) | No quality block was declared; quality `absent_policy` is not a blocker. |
| `empty_output_commit` | no (warning) | Published revision is an explicitly empty commit; promotion's existing `source_empty`/`allowEmpty` policy still governs it. |

Reasons are deduplicated and sorted by `(code, message)`. Human messages are
bounded and redacted; codes are the stable machine contract. Existing
promotion blocking codes (`producer_failed`, `producer_killed`,
`producer_skipped`, `partial_output`, `quality_rejected`,
`quality_evidence_unavailable`, `quality_evidence_wrong_revision`,
`quality_evidence_mismatched_hash`, `manifest_missing`) remain accepted
projections of assessment reason codes so existing API/CLI consumers do not
regress; the assessment is the single source producing them.

### 5. Policy decisions

1. **Conservative required-evidence evaluation is fixed in schema 1.**
   `publicationPolicy.requireValidEvidence` is `true`. A failed, killed,
   skipped, cancelled, partial-output, or unverified producer is never
   `production_ready`. Advisory/override acceptance is a consumer decision and
   never mutates or annotates the immutable assessment; promotion audit
   records carry `validation.overridden` and the override actor/reason as they
   do today.
2. **Pipeline partial-output `publish` does not imply production
   eligibility.** If a failed execution's partial output is published to a
   branch under explicit `partialOutput.onFailure: publish`, the assessment
   still classifies `execution_failed` with `partial_output` and blocks
   promotion under `require`. Advisory promotion or explicit audited override
   remains the only path to use it downstream.
3. **Quality policy absence is not failure; required evidence absence is.**
   `absent_policy` with no required report is `production_ready`-compatible
   (with warning). A declared required quality contract with missing,
   unreadable, wrong-revision, or hash-mismatched evidence classifies
   `unverified`, never skipped/passed.
4. **Evidence integrity is fail closed.** Hash/identity mismatch, unsupported
   schema/rules, conflicting assessment bytes, or an assessment whose
   `productionEligible` disagrees with its classification/reasons is
   `unverified`/blocking. Readers never repair or rewrite an assessment.
5. **Publication decision precedes branch publication and delivery.** The
   assessment is persisted before the managed commit is finalized/abandoned
   or retained and before any branch compare-and-swap or downstream delivery.
   A failed assessment persistence write fails the job closed before
   publication (the failure is recorded through the existing durable failure
   path) rather than publishing an unassessed revision. Recovery may
   idempotently write the exact deterministic assessment for a crash between
   assessment write and settlement, but must verify existing bytes and never
   overwrite a conflict.
6. **Zero-datum and empty outputs are assessed.** Zero-datum jobs with a
   declared quality block are evaluated before settlement and assessed; a
   successful zero-datum job is `no_output` (not a promotable revision). An
   explicitly published empty commit is `production_ready` with an
   `empty_output_commit` warning; existing `source_empty`/`allowEmpty`
   promotion gating remains separate.
7. **Multiple producers aggregate conservatively.** A job-produced revision is
   production-eligible only when every producing job's assessment is
   `production_ready`; one failed/unverified/partial producer blocks the
   revision under `require`. Duplicate producers are listed deterministically.
8. **External/manual commits remain outside job assessment.** A revision with
   no producing job has no persisted assessment and is exposed as
   `classification: "external"`, `productionEligible: false`,
   `reasons: ["external_unassessed"]` in the revision view, while promotion
   preserves its existing explicit manual/validation/`allowEmpty` behavior
   documented in [promotion.md](../guides/promotion.md). Connector commits likewise
   carry connector provenance, not a fabricated job assessment.
9. **No wall-clock or environment reads in classification.** Everything that
   determines the classification is already frozen in durable job, manifest,
   quality, plan, pipeline-version, policy, and commit evidence. This makes
   legacy derivation and persisted assessment agree and makes tests
   deterministic.
10. **Immutable audit retention.** Assessments are never age-pruned, GC'd, or
    rewritten by job history retention or explicit job-record deletion; see
    §2. They share the promotion audit trust model (authoritative,
    backup-included, operator-reset only).

### 6. Settlement and verification flow

For a new terminal job, the daemon performs:

1. Finish datum execution, resolve deadline/cancellation precedence, and
   settle staged output/applicable quarantine as today.
2. Fix durable evidence: manifest, job record evidence fields, quality
   report/contract/protected mirror (when a quality block is declared),
   artifact manifest, pipeline-version archive reference, and managed commit
   record/proposed lifecycle.
3. Build the assessment purely from this evidence and the resolved policy
   snapshot. Verify all evidence anchors (manifest id/hash, quality report
   contract/report/mirror hashes, execution plan hash, pipeline version
   archive presence, commit record identity, artifact manifest digest).
   Missing or mismatched required evidence yields `unverified`; it is not
   patched over.
4. Persist `assessments/<jobId>.json` atomically (write-once). Re-verify on
   read: schema/rules, `assessmentHash`, subject identity, recomputed
   classification/eligibility consistency, and evidence digests against
   durable evidence when consumers need trust.
5. Persist the terminal job record with `assessmentId`/`assessmentHash` and
   consistent `outcome`/quality summary. The job's publication decision is
   taken from the assessment: `production_ready` may publish; failed or
   quality-rejected dispositions abandon/retain/quarantine per publication
   policy; `unverified` defaults to suppressed/blocked and never advances a
   production branch.
6. Finalize/abandon/retain the managed commit, perform the branch CAS, and
   enqueue downstream delivery exactly as today. The assessment is never
   updated after settlement; publication delivery evidence remains in the
   existing delivery ledger.

Crash recovery:
- crash before assessment file write: no durable assessment; retry/recovery
  re-evaluates freeze evidence and writes the identical deterministic record
  before publication;
- crash after assessment write before job terminal save/publication: recovery
  verifies the existing assessment, finishes idempotent journal/commit
  reconciliation, and completes terminal settlement without a second
  assessment or branch publish;
- conflicting assessment bytes or hash failure: recovery refuses to
  overwrite, leaves publication blocked, and surfaces an integrity error for
  operator/consistency handling.

### 7. Promotion enforcement and compatibility

Promotion planning/apply (`api_promote_plan.go`, `api_promote_apply.go`) and
rollback continue to use the existing strict request, plan-hash, CAS, audit,
and idempotency contracts. Producer classification changes source:

- **Persisted assessment present:** verify schema/hash/identity and evidence
  anchors; use `productionEligible`, `classification`, and `reasons` to build
  the existing required `producer:<jobId>` checks and `blockingReasons[]`.
  Additive fields on `producerJobs[]` expose `assessmentId`,
  `assessmentHash`, `classification`, and `productionEligible`. Refusals keep
  existing promotion error codes (`validation_failed` for verified rejection
  such as quality/execution failure, `validation_unavailable` for unverified/
  missing evidence), with `validation.overridden`, `override`, and audit
  records unchanged.
- **Assessment absent, job is legacy/unassessed:** run the same pure
  evaluator in read-only **legacy-derived** mode over durable job/quality/
  manifest/commit evidence and return an assessment-like response marked
  `origin: "legacy_derived"`, `persisted: false`. Documented legacy field
  absences (pre-plan/pre-quality-contract records) are warnings rather than
  new hard failures so existing promotion behavior does not regress; all
  existing producer-state, partial-output, manifest, and required-quality
  checks still apply and unverified evidence still blocks under `require`.
  Reads never fabricate or write a persisted assessment.
- **Assessment present but unreadable/tampered/unsupported:** block under
  `require` as `validation_unavailable` (`assessment_unverified` reason);
  explicit audited override remains the only escape hatch, matching current
  override semantics.
- **External/manual revision:** no producer assessments; existing explicit
  validation/`allowEmpty` path unchanged (§5.8).

Derived legacy evaluation is cache-free and read-only, so restoring an older
backup or downgrading behavior never mutates legacy state. Only new terminal
settlements write the new root. Downstream consumers (explain, artifacts,
quality inspection, reverse provenance index ADR 0010) read the persisted
assessment where present and otherwise use the same legacy derivation or
explicit gaps.

### 8. Query/API surface

The implementation fixes exact route/client naming; the contract is:

- **Per-job assessment** (`GET /api/v1/jobs/{jobId}/assessment`,
  `client.GetJobAssessment`): `schemaVersion: 1` response containing
  `origin: "persisted" | "legacy_derived"`, `persisted` boolean, and the
  `RevisionAssessment` document. Missing job is 404. Terminal legacy jobs
  return a derived view (`persisted:false`); non-terminal jobs return 409/
  not-applicable because assessments are terminal records.
- **Revision eligibility view** (`GET /api/v1/revisions/{repo}/{commit}/assessment`
  or an equivalent query route fixed by implementation): aggregates all
  producer assessments matching `(repo, commit)` from the reverse provenance
  index (ADR 0010) plus authoritative lookup fallback:
  `schemaVersion`, `repo`, `commit`, `found`, `external`, `classification`,
  `productionEligible`, `reasons[]`, `producers[]` (sorted by `jobId`,
  `pipeline`, each carrying assessment `id`/`hash`/`classification`/
  `productionEligible`/`origin`), `complete`, and `gaps[]`. Aggregate
  classification follows the §4 precedence (most severe first); `external`
  revisions return no producers, `classification: "external"`,
  `productionEligible: false`, reason `external_unassessed`. Arrays are
  always arrays; output is deterministic.
- **Additive existing surfaces:** promotion plans/records embed the assessment
  summary/hash in producer evidence and audit manifests; `explain job`/
  `explain commit` and quality/job inspection may expose an additive
  `assessment` summary; job records carry additive `assessmentId`/
  `assessmentHash`. Existing `schemaVersion: 1` document fields are not
  renamed or removed. JSON contracts follow
  [json-contracts.md](../reference/json-contracts.md) (camelCase, deterministic
  ordering, shared error envelope, redaction).
- No endpoint mutates an assessment. Assessment creation is daemon-internal
  at terminal settlement only.

### 9. State ownership, backup, migration, and compatibility

- **State root:** add `assessments` to `internal/stateinventory` (authoritative,
  backup-included directory, restore extract, retention none, reset wipe, GC
  protected). Regenerate [state-ownership.md](../operations/state-ownership.md) through
  the documented sync command; do not hand-edit generated docs. Backups
  include assessments and restore them by extraction like promotions/jobs;
  older backups lack the root and startup treats it as empty (legacy
  derivation applies).
- **Migration registry:** register an `assessments` metadata family at version
  1 with a `0→1` baseline step (no existing records rewritten; records are
  created only by new terminal settlements; unknown newer record
  `schemaVersion`/`rulesVersion` is refused and classified `unverified`).
  Because this is a new authoritative family, a framework-aware older binary
  refuses newer state explicitly (`ErrNewerVersion`) per
  [migrations.md](../operations/migrations.md); recover by restoring a pre-upgrade
  backup or keeping the new binary. No in-place rewrite of historical
  job/commit/pipeline/quality records occurs.
- **Legacy compatibility:** existing records remain readable and unchanged.
  Promotion/query paths derive read-only legacy views where no persisted
  assessment exists (§7); no job is blocked merely for predating the feature
  while its existing required evidence is valid and verified. Missing or
  tampered evidence blocks as today. A later optional offline backfill may
  materialize assessments for legacy terminal jobs by writing the same
  deterministic documents; it is not required for correctness and is never
  performed automatically by reads or startup.
- **Backup/restore and downgrade:** restored assessments remain valid when
  their referenced evidence exists; missing evidence after explicit deletion
  is an explicit gap/historical allowance, not a mutation trigger. Old
  binaries that do not know `assessments` ignore the root, but framework
  downgrade refusal applies as above.
- **Determinism/verification:** canonical JSON and hash rules follow the
  existing plan/quality contract style. Non-ASCII, control characters, and
  unbounded strings are rejected in strict decode; diagnostics name fields
  and safe identities only. Persistence failures follow
  [persistence-classification.md](../architecture/persistence-classification.md):
  assessment write failure is an authoritative failure before publication,
  never a best-effort index write.

### 10. Rejected alternatives

- **Recompute eligibility on every read without a durable assessment.**
  Rejected: promotion, publication, status, and rollback could observe
  different evidence/policy states, and historical evidence loss/deletion
  would silently change the recorded decision. The pure evaluator is still
  reused for legacy derivation.
- **Store assessment fields on the output commit record.** Rejected: the
  commit record is an immutable repository object written under the store
  lock and may be produced before quality/assessment settlement; projects
  would have to rewrite immutable commit history. Multiple producers also
  cannot share one mutable assessment. A separate write-once job-keyed
  document avoids rewriting commits and keeps store/commit contracts intact.
- **One mutable assessment per revision.** Rejected: second producers,
  duplicate records, and replays would either overwrite an audit decision or
  lose their own evidence. Revision-level eligibility is an immutable
  aggregation of all producer assessments.
- **Let promotion advisory/override mutate the assessment or mark it
  eligible.** Rejected: the assessment is evidence; advisory/override is a
  consumer policy decision already audited in promotion records. Mutating the
  assessment would erase the default-policy truth.
- **Treat missing assessments (or unsupported schemas) as eligible.**
  Rejected: required validation must fail closed for unverified evidence.
  Legacy records receive a read-only evidence-verifying derivation, not blind
  trust.
- **Copy full quality reports, manifests, logs, or artifact blobs into the
  assessment.** Rejected: duplicates tamper surface and multi-megabyte
  evidence into one record. Digests + identity references preserve
  verification while authoritative evidence remains single-source.
- **Only assess successful jobs.** Rejected: failed, killed, partial,
  quarantined, and zero-datum jobs need immutable classification for
  promotion blocking, audit, rollback, and consistency checking.
- **Apply wall-clock time or external policy config at read time.**
  Rejected: assessments must be reproducible from frozen evidence and stable
  across restarts/upgrades; policy snapshot and rule version are stored in the
  document.

### 11. Consequences and enforcement

- `internal/assessment` (or equivalent isolated package) owns the schema
  types, canonical JSON/hash/id derivation, strict decode, pure classifier,
  evidence digest verification, legacy-derived evaluator, and immutable record
  storage: path derivation, validated reads, and atomic write-once
  persistence. The daemon owns producer identity/binding, ensure
  orchestration, evidence gathering, settlement integration, query
  aggregation, promotion wiring, and state inventory/migration registration.
- The schema document `docs/revision-assessment.schema.json` is the contract
  fixture source; Go types and golden fixtures lock the exact JSON shape and
  deterministic field order.
- Contract and regression tests:
  - table-driven classification/precedence/reason-sorting tests for every
    terminal mode: success, quality pass/fail, no quality, failure/killed/
    skipped, deadline/cancelled, partial output `publish`/`retain`/`quarantine`,
    zero-datum categories, empty commit, historical replay/backfill;
  - evidence integrity tests for missing/corrupt/wrong-revision report,
    protected mirror mismatch, report/contract/policy hash mismatch, missing
    manifest/plan/version/artifact manifest, subject mismatch, and unsupported
    schema/rules;
  - write-once immutability/tamper/idempotent-recovery/conflicting-bytes and
    pre-publication ordering tests (assessment persistence failure never
    advances a branch or enqueues downstream);
  - promotion/rollback require/advisory/override parity tests consuming
    persisted and legacy-derived assessments, preserving existing promotion
    error codes and audit evidence (`promotion_eligibility_evidence_test.go`
    C1/C2 fixtures, `promotion_policy_matrix_test.go`, and
    `internal/promotion/policy_test.go` cover the destination-policy and
    assessment eligibility matrices and override audit paths);
  - state inventory backup/restore/reset/GC, migration newer-version refusal,
    redaction sentinel tests (no secret/env values in assessments, API JSON,
    reasons, or logs), and deep-check consistency validation of assessment
    hashes/evidence anchors.
- Implementation order: schema/classifier + persisted
  settlement write and fail-closed publication ordering; promotion/query
  integration with legacy derivation; state inventory/migration/backup
  wiring; optional offline legacy backfill and reverse-provenance index
  projection (ADR 0010).
