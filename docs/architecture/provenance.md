# Provenance and reproducibility evidence

Status: Stable — architecture contract for commit provenance, execution
plans, manifests, per-datum evidence, reverse provenance projection,
producer dispositions, and traceability.

This document describes how Sandman records what produced a revision, how
that evidence is preserved and queried, and what the evidence does and does
not guarantee. The authoritative behavioral contracts remain
[correctness-invariants.md](correctness-invariants.md), especially
[exact input-set semantics](correctness-invariants.md#2-exact-input-set-semantics-and-immutable-input-bindings),
[historical execution](correctness-invariants.md#3-historical-execution-isolation-replay-and-backfill),
[promotion and quality evidence](correctness-invariants.md#12-promotion-and-quality-evidence),
[producer disposition authority and retention](correctness-invariants.md#producer-disposition-authority-and-retention),
and [revision assessment and production eligibility](correctness-invariants.md#revision-assessment-and-production-eligibility).

Related decisions and guides:
[ADR 0001](../adr/0001-input-binding-late-binding-replay.md) (bindings and
manifest preservation), [ADR 0002](../adr/0002-immutable-execution-plan.md)
(immutable plan), [ADR 0004](../adr/0004-dataset-promotion.md) (promotion),
[ADR 0008](../adr/0008-source-connectors.md) (connector provenance),
[ADR 0009](../adr/0009-revision-assessment.md) (revision assessment),
[ADR 0010](../adr/0010-reverse-provenance-index.md) (reverse provenance
index), [ADR 0021](../adr/0021-durable-producer-authority-and-evidence-retention.md)
(producer disposition authority and retention),
[ADR 0022](../adr/0022-quality-gated-outcomes-and-managed-output-disposition.md)
(outcomes and managed output disposition),
[reproduce and replay](../guides/reproduce-replay.md),
[file-level provenance trace](../guides/trace.md),
[promotion](../guides/promotion.md), and
[revision assessment](../guides/revision-assessment.md).

## Guarantees

### Durable provenance graph

Every commit belongs to a repository and branch and records parentage and the
input commits that produced it; derived output commits record their input
commits and pipeline version. Commit records are immutable history: a branch
retarget moves only a branch ref to an existing finished commit and never
rewrites the commit's origin branch or provenance. Input binding identity is
therefore the watched repository/branch plus immutable commit id carried by
the job record and manifest, not the commit record's origin branch. See
[branch expected-head conflict and retarget](correctness-invariants.md#1-branch-expected-head-conflict-and-retarget-contract).

### Plan is intent; manifest is observed evidence

Two immutable documents describe an execution:

- **Execution plan** (schema version 1) is fixed before dispatch and records
  intended work: mode, pipeline version and specification commit, image
  identity/digest, complete per-leaf bindings, cache policy, output branch,
  side-effect policy, resources, and redacted transform intent, with a
  deterministic `executionPlanHash`. It contains no observations, timestamps,
  worker identity, output commit, datum outcomes, or secret values.
- **Reproducibility manifest** (schema version 1) is assigned once on the
  first terminal save and records what actually ran and produced: bindings,
  archived pipeline version reference, image and observed digest, redacted
  transform snapshot, worker/runtime identity, output commit, datum summary
  and per-datum results, attempts, timestamps, side-effect policy, execution
  identity, replay lineage on replay jobs, and plan hash plus deterministic
  plan-versus-manifest comparison.

The manifest is never rewritten to match a plan, and a new plan is never
derived by mutating an old manifest. Replay creates a new job and a new plan
while preserving the original job, plan, and manifest unchanged. Missing
archived version, missing or invalid image digest, or unreconstructable
binding fails explicitly; there is no fallback to current definitions,
current branch heads, or the latest image tag digest. A plan that disagrees
with the dispatched pipeline, lineage, or recorded manifest identity produces
a structured mismatch error (`ExecutionPlanMismatchError`), not a silent
reconciliation.

### Frozen inputs, per-datum results, and redaction

Per-leaf input bindings (version 1) are the authority for which commit belongs
to which input and watched branch; the deduplicated `InputCommits` list is a
compatibility and provenance summary, not the authority. An empty side is
explicit and final for the job. Each terminal job also owns an immutable
per-datum result map (`datumResults`) from datum id to outcome, input content
hash and files, output file refs and hashes, owning output commit, execution
identity, timings/reason, and replay-carried source fields. Later pipeline
versions or live dedup updates never rewrite an older job's per-datum results
or manifest; failed-only replay, trace, job compare, and promotion consume
that durable record.

Plans, manifests, trace responses, promotion records, and provenance entries
are redacted: environment variables and secret bindings are recorded by name
only, runtime and worker evidence carries names/versions/labels rather than
addresses or host paths, and error messages carry safe identities rather than
document contents or secret material. Secret isolation and the public/private
boundary remain governed by
[security, trust boundaries, and secret isolation](correctness-invariants.md#15-security-trust-boundaries-and-secret-isolation)
and [authentication and trust boundary](../operations/authentication.md).

### Quality, outcome, assessment, and disposition evidence

Execution, data quality, and publication are independent durable outcome
dimensions. A declared quality contract is bound to producing execution and
revision identity and persisted in the job record, embedded quality report,
and an independent protected mirror outside job scratch/view trees;
protected evidence survives job-record deletion, retention, scratch removal,
and garbage collection. Missing, wrong-revision, corrupt, or hash-mismatched
quality evidence is classified explicitly (`absent_policy`, `passed`,
`failed`, `unavailable`, `wrong_revision`, `mismatched_hash`) and is never
treated as passed.

Revision assessment is immutable per terminal job and records production
eligibility and reasons from that job's evidence. A durable producer
disposition is sealed once per output commit/producer at settlement or
deletion-guard time and survives job deletion, retention, GC, restart, and
backup/restore. Deletion invariance is the key rule: removing a job record,
scratch tree, log, artifact manifest, or unprotected evidence cannot improve
producer eligibility or erase why a revision is blocked. Managed output
commits always reach an explicit terminal lifecycle (`abandoned`, `retained`,
or `discarded`) so their disposition remains interpretable.

### Reverse provenance projection

`<state>/indexes/provenance.jsonl` (`sandman.provenance.index` version 1,
with projection and classifier-rules versions) is a checksummed,
rebuildable projection keyed by `(repo, commit)`. An entry deterministically
projects the commit record, every known job or connector producer, pipeline
version availability and digest, execution plan hash, manifest reference and
digest, outcome and datum counts, quality evidence, assessment summary,
input bindings/source commitments, artifact manifest reference, connector
provenance, completeness, gaps, and bounded evidence digests. Arrays and
ordering are deterministic and entries are replaced whole; lines carry
CRC-32 envelopes and a torn or corrupt log triggers rebuild rather than
partial trust.

Gap normalization and revision-level producer aggregation are pure
functions owned by `internal/provenance`; the daemon keeps index locking and
authoritative store reads around them.

The projection is never authority: authoritative records always commit
first, projection observations happen afterwards, and an index failure
invalidates or rebuilds the derived file rather than failing the
authoritative write. Lookups verify bounded evidence digests against
authoritative records and repair stale entries in memory or by re-projection;
entries list explicit gaps for missing, unreadable, or corrupt evidence, and
absence of a producer is never inferred from an index alone. Query and
maintenance surfaces are read-only lookup/status plus derived rebuild:
`GET /api/v1/repos/{repo}/commits/{commit}/provenance`,
`GET /api/v1/provenance/status`, and `POST /api/v1/provenance/rebuild`.
Lineage, impact, trace, and promotion use this index and bounded job/commit
indexes instead of scanning all historical job directories. Promotion
resolves producer membership from the verified projection and reports
unavailable evidence explicitly.

### Trace, reproduce, compare, and promotion consumption

`sandman job reproduce` is a read-only export of the immutable manifest
(schema version 1) with explicit `missingFields`; `--export` writes atomically.
`sandman trace <repo>@<revision>:<path>` is a read-only bounded evidence walk
from a file path to the producing job, datum, input bindings, transform and
worker metadata, bounded logs, and earlier versions along the parent chain;
it reports explicit gap codes and never fabricates missing evidence.
Promotion planning consumes recorded outcomes, quality evidence, producer
dispositions, and revision assessments; under default `require`, failed,
killed, skipped, incomplete, unassessed, missing, or tampered evidence blocks
with structured reasons, while an explicit audited override is the only
exceptional path and never overrides plan/head/ref/CAS pins. See
[promotion and quality evidence](correctness-invariants.md#12-promotion-and-quality-evidence).

## Boundaries and scope

In scope: commit provenance links and immutable commit records; execution
plans; reproducibility manifests and reproduce export; per-leaf bindings and
per-datum results; outcome, quality, protected evidence, revision assessment,
and producer dispositions; reverse provenance index and its query/rebuild
surface; trace, lineage, impact, compare, promotion, and connector provenance
consumption; redaction of evidence documents.

Adjacent authorities:

- Execution ordering, settlement, cancellation, replay/backfill execution,
  and publication mechanics: [execution-lifecycle.md](execution-lifecycle.md).
- Durable storage, atomic records, migration/refusal, backup/restore, and
  recovery of evidence: [durability.md](durability.md) and
  [state ownership](../operations/state-ownership.md).
- Backups, retention planning, and protected-root declarations:
  [backup](../operations/backup.md),
  [storage retention](../operations/storage-retention.md), and
  [state ownership](../operations/state-ownership.md).
- Schema/protocol/backup compatibility and migration boundaries:
  [compatibility.md](compatibility.md).
- Dataset contracts and drift evaluation: [dataset contracts](../guides/dataset-contracts.md)
  and [ADR 0011](../adr/0011-dataset-contracts.md); dataset replication
  provenance sidecars are a separate bounded path
  ([ADR 0024](../adr/0024-cross-installation-dataset-replication.md)).

Authoritative sources are job records, commit records, manifests, quality
reports and protected mirrors, archived pipeline versions, assessments,
dispositions, artifact manifests, and connector manifests. Reverse/index files,
checkpoints, compacted delivery tombstones, and in-memory caches are derived
or minimal acknowledgement state and never replace those records.

## Failure and recovery semantics

| Situation | Behavior | Recovery |
| --- | --- | --- |
| Missing plan, invalid plan schema, or hash mismatch on load | Job load fails explicitly; dispatch never falls back to current pipeline state. | Repair the record only through a valid supported workflow; do not fabricate a plan. |
| Missing archived pipeline version, unpinned/invalid image digest, or unresolvable binding on replay | Replay fails explicitly; failed-only reports selected datums unreplayable; no silent fallback to current heads/definitions/latest digest. | Restore retained immutable versions/commits with matching release or create a new current-pipeline run. |
| Missing, corrupt, or hash-mismatched quality evidence; missing assessment; missing or unknown producer disposition | Evidence is classified unavailable/invalid; promotion under `require` blocks with structured reasons; managed commits with missing disposition remain ineligible. | Restore verified evidence/backup or rerun; use explicit audited override only where policy permits. Never delete evidence to improve eligibility. |
| Missing manifest, producer job, worker, binding commit, or artifact blob during trace | Report an explicit gap (`missing_manifest`, `missing_producer_job`, `missing_worker`, `missing_input_commit`, `missing_artifact`, and related codes); `complete` is false; requested missing revisions are HTTP 404. | Restore the missing record/blob from backup or rerun; logs past retention report `logs_expired` rather than being fabricated. |
| Reverse provenance index missing, torn, corrupt, wrong version, or stale | Index is rebuilt deterministically from authoritative records; lookup verifies bounded digests and re-projects stale entries; write failure invalidates derived file without failing authoritative write. | No authoritative migration; rebuild is automatic on lookup/observer or via the derived rebuild endpoint. Wrong-version files are rebuilt, never trusted. |
| Producer deletion or evidence retention | Sealed dispositions and protected quality mirrors survive; promotion cannot improve because history was removed; reverse projection updates/deletes entries and records gaps. | Restore from backup if evidence is needed; otherwise maintain explicit blocked/unknown state. |
| Legacy records lacking plan, datum results, or dispositions | Read-only compatible path derives defaults without mutating stored records; missing carried evidence is reported unavailable/unreplayable; bounded disposition backfill creates records only where evidence supports them and writes `unknown` otherwise. | Run bounded, resumable disposition backfill; review reported conflicts; never rewrite settlement-written records. |
| Retention/GC/backup boundary | Job records, manifests, per-datum results, referenced blobs/artifacts, protected quality evidence, dispositions, assessments, and promotion audit manifests are protected; restore preserves sealed records byte-for-byte and never fabricates a missing disposition. | Restore verified backup; evidence gaps remain explicit fail-closed until supplied by verified restore/backfill. |

Startup recovery and crash-consistency ordering live in
[durability.md](durability.md) and
[recovery expectations](correctness-invariants.md#9-recovery-expectations-bounded-indexes-and-state-ownership).
Index rebuild never repairs a corrupt authoritative record; authoritative
repair is an explicit operator recovery path or backup restore.

## Enforcing tests

Evidence contracts are pinned by deterministic, bounded tests and fixture
maps:

- Plan, manifest, and binding evidence:
  `TestPlanGoldenShapes`, `TestPlanModeDefaults`,
  `TestPlanSecretRedaction`, `TestPlanRoundTripIdentityAndDeterminism`,
  `TestPlanBuildersFreezeCallerStateAndCloneIsDeep`,
  `TestPlanRejectsUnknownFieldsTrailingDataAndBadSchema`,
  `TestPlanRejectsEveryUnsafeHistoricalSideEffectAndCacheOverride`,
  `TestExecutionPlanCreatedForNormalManualAndTransaction`,
  `TestExecutionPlanLoadValidationAndLegacyCompatibility`,
  `TestJobManifestLifecycleAndImmutability`,
  `TestJobManifestDatumResultsImmutableAndRestart`,
  `TestJobManifestIncompleteAndIdentity`,
  `TestJobManifestLegacyRecordWithoutDatumResultsCompatible`,
  `TestADRReplayPinsRecordedIdentityAndPreservesOriginalManifest`,
  `TestReplayEvidenceSummarySurfacesPlanComparison`,
  `TestReplayRefusesPlanManifestMismatch`,
  `TestReplayFailedOnlyCarriesOriginalImmutableOutputs`,
  `TestReplayFailedOnlyRejectsWrongVersionCarriedOutput`.
- Outcomes, quality evidence, assessment, and disposition:
  `TestJobOutcomeIndependentDimensions`, `TestJobOutcomeLegacyDerivedOnRead`,
  `TestJobOutcomeManifestAndWireContract`,
  `TestPartialFailureQualityEvaluationBeforePublication`,
  `TestQualityContractPolicyAndReportHashes`,
  `TestProtectedQualityEvidenceSurvivesOutsideScratch`,
  `TestPromotionQualityEvidenceContractPersistedAndPlanEvidence`,
  `TestPromotionQualityEvidenceFailureTaxonomyAndApply`,
  `TestPromotionQualityEvidenceRetainedSurvivesRetentionAndGC`,
  `TestPromotionQualityEvidenceRetainedBlocksWhenJobRecordMissing`,
  `TestPromotionEligibilityConsumesPersistedAssessment`,
  `TestPromotionAssessmentFailClosed`,
  `TestPromotionPersistedAssessmentQualityAnchorTamper`,
  `TestPromotionManagedDispositionEligibilityMatrix`,
  `TestPromotionManagedDispositionPlanApplyParity`,
  `TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`,
  `TestProducerDeletionCannotBypassPromotionValidation`,
  `TestProducerDispositionPromotionInvariantMatrix`,
  `TestProducerDispositionPromotionInvariantAcrossLifecycle`,
  `TestProducerDispositionPromotionInvariantLegacyBackfill`,
  `TestProducerDispositionBackfillIdempotentAcrossRestart`,
  `TestProducerDispositionBackfillDoesNotRewriteValidRecord`,
  `TestProducerDispositionRejectNewerSchemaAndMigrationFamily`,
  `TestProducerDispositionUnknownFailsClosed`,
  `TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs`,
  `TestSemanticVerifierValidatesDispositions`.
- Provenance lookup and reverse provenance index:
  `TestPromotionProducerEligibilityStateMatrix`,
  `TestPromotionPlanProvenanceUsesIndexWithoutHistoricalJobScan`,
  `TestPromotionProvenanceIndexedMatchesReconstruction`,
  `TestPromotionProvenanceVerifiesFreshnessAndRepairsCorruptIndex`,
  `TestPromotionProvenanceIndexUnavailableReturnsExplicitError`,
  `TestProvenanceIndexCorruptionRecovery`,
  `TestProvenanceIndexRestartRebuildAndLegacyBackfill`,
  `TestProvenanceIndexWriteFailureDoesNotFailAuthoritativeWrites`,
  `TestProvenanceIndexWritesOnTerminalPublicationAndQualityChanges`,
  `TestProvenanceHTTPStatusLookupRebuild`,
  `TestProvenanceLookupRepairsStaleEvidenceAndTracksDeletion`,
  `TestDatasetLineageTraceUseIndexesWithoutHistoricalJobScan`,
  `TestDatasetImpactUsesPrerequisiteIndexesAndMatchesReconstruction`,
  `TestJobCompareResolveUsesIndexesWithoutHistoricalJobScan`,
  `TestPromotionPlanProvenanceUsesIndexWithoutHistoricalJobScan`.
- Fixture maps and gates:
  [promotion-quality-recovery-fixtures.md](../contributing/promotion-quality-recovery-fixtures.md),
  [historical-execution-regressions.md](../contributing/historical-execution-regressions.md),
  [workflow-invariants.md](../contributing/workflow-invariants.md),
  `make qualify-promotion-quality`, `make test-historical-execution`,
  `make test-workflow-invariants`, `make test-deep-check`, and the `correctness`
  CI job described in
  [correctness invariants enforcement](correctness-invariants.md#16-enforcement-and-ci).

## Compatibility expectations

- Plan schema version 1 is strict: unknown fields, trailing data, missing
  required fields, and newer schema versions are rejected; new fields or modes
  require a schema-version change. Legacy planless job records remain readable
  and executable through their persisted request path.
- Manifest schema version 1, reproduce/export schema version 1, trace schema
  version 1, and the provenance index format/version/projection/classifier
  header are independent compatibility contracts. Manifests are immutable once
  written; additive wire fields are ignored by older decoders where allowed,
  and new evidence requires a schema-version change. Legacy records without
  `datumResults`, `outcome`, plan, or disposition fields load through explicit
  read compatibility paths and fail closed when required evidence is missing.
- Input binding version 1 is written for new records; version 0 uses the
  bounded legacy read path, and unsupported binding versions are rejected.
  Producer disposition and assessment records refuse newer record schemas
  fail-closed rather than downgrading or reinterpreting them.
- Derived indexes and checkpoints are rebuildable and add no authoritative
  migration family; missing/corrupt/wrong-version files rebuild. A projection
  or classifier-rules change bumps the index header and triggers rebuild, not
  authoritative state rewriting.
- JSON outputs follow versioned envelopes, empty collections as `[]`, and
  shared error/exit-code contracts; see
  [JSON output contracts](../reference/json-contracts.md) and
  [compatibility.md](compatibility.md).

## Limitations

- The reverse provenance index is a derived acceleration, not authority;
  every returned entry is bounded by authoritative verification, and
  consumer integration is additive. A corrupt or missing index costs a
  deterministic rebuild. No index repairs corrupt authoritative records.
- Missing evidence is reported explicitly, not fabricated. Trace bounds
  (`logsLimit`, `versionsLimit`, input file listings, datum candidates, and
  the 10,000-commit ancestor-walk cap) can truncate evidence and set
  `truncated`/gap fields. Expired logs report `logs_expired`.
- Plans, manifests, and per-datum results document intent and observed
  control-plane evidence; they do not prove bit-reproducible external
  execution or sandbox transform external writes. Replay/backfill require
  retained immutable pipeline versions, pinned digests, reachable commits,
  and blobs. Operators must review transform safety and idempotence before
  relying on historical execution for side-effecting transforms.
- Producer dispositions govern job-managed output commits; direct
  manual/external commits remain subject to existing explicit
  validation/`allowEmpty` policy. Legacy disposition backfill is a bounded,
  explicit, resumable operator pass; unknown or conflicting evidence stays
  ineligible and is never rewritten to look complete.
- Quality protection and retention guarantees apply within the declared
  protection scope; evaluators must not fabricate absent evidence. Backups
  exclude secrets and rebuildable indexes; restore never invents missing
  dispositions or manifests.
- Provenance is control-plane evidence for one installation. It is not a
  signed attestation of host/container integrity or a general cross-database
  provenance system; bounded replication and object-store mirrors carry their
  own explicit non-claims in [feature-boundaries.md](feature-boundaries.md).
- There is no stable order for datum enumeration or provenance listing beyond
  the documented deterministic sorting of evidence fields, and a job's input
  set never includes commits appearing after request creation.
