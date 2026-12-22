# Promotion assessment and eligibility duplication inventory

Status: G10.1 analysis report (inventory and mapping only; no code, tests, or
other documentation changed). Worktree: `/tmp/sandman-fifth-g101`, detached at
`50ff048`. Scan date: 2026-12-22.

This report maps where promotion assessment and eligibility rules live, which
copies are authoritative, which are projections or re-derivations, and where
the copies can diverge. Proposed boundaries and an order for later
consolidation are recommendations; none are applied here.

## 1. Scope and method

Inspected surfaces:

- API promotion orchestration: `api_promote.go`, `api_promote_plan.go`,
  `api_promote_apply.go`, `api_promote_rollback.go`,
  `api_promote_approvals.go`, `promotion_assessment.go`.
- Pure rules: `internal/assessment/*`, `internal/promotion/*`,
  `internal/approvals/*`, `internal/disposition/*`, `internal/quality/*`,
  `internal/provenance/*`.
- Revision/provenance/disposition materialization: `revision_assessment.go`,
  `provenance_index.go`, `assessment_surface.go`, `producer_disposition.go`,
  `producer_disposition_backfill.go`, `producer_disposition_promotion.go`,
  `workspace_integration.go`.
- Normative documents: [promotion guide](../guides/promotion.md),
  [revision assessment guide](../guides/revision-assessment.md),
  [correctness invariants](../architecture/correctness-invariants.md),
  [producer disposition design](../architecture/producer-disposition-design.md),
  [ADR 0004](../adr/0004-dataset-promotion.md),
  [ADR 0009](../adr/0009-revision-assessment.md).
- Tests were read for pinned contracts; no Go test or full conformance suite
  was run for this inventory.

Terms used in this report:

- **Assessment decision:** the closed `classification`, explicit
  `productionEligible`, blocking `reasons[]`, and evidence gaps for one
  terminal producing job.
- **Promotion projection:** the producer-level `eligible` /
  `blockingReasons[]` fields and required validation checks produced for a
  promotion plan, including assessment, quality, manifest, and disposition
  contributions.
- **Final promotion gate:** `plan.applyable` / `plan.blocking` and the apply
  refusal path, which additionally include destination policy, source-empty,
  approval/risk, and plan/head/CAS checks.

## 2. Authority map

| Concern | Authoritative rule | Duplicated or derived copies | Main consumers and fields | Tests pinning the boundary | Divergence risk |
| --- | --- | --- | --- | --- | --- |
| Revision classification, reason taxonomy, eligibility | `internal/assessment.Classify` (`internal/assessment/assessment.go:124`), constants in `internal/assessment/types.go`, strict `Decode`/`Validate` (`assessment.go:366`, `:413`) | Multi-producer precedence maps in `provenance_index.go:637` and `assessment_surface.go:229`; manual quality/state reason switches in `api_promote_plan.go:1288`, `:1351`, `:1362`; settlement/backfill `classifyDisposition` (`producer_disposition.go:728`) and backfill assessment-to-disposition mapping (`producer_disposition_backfill.go:835`) | Persisted `assessments/<jobId>.json`; job record `assessmentId`/`assessmentHash`; API `AssessmentSummary`; plan `provenance.producerJobs[].classification`/`productionEligible`/`assessment*` | `internal/assessment/*_test.go`; `revision_assessment_test.go`; `revision_assessment_matrix_test.go`; `assessment_surfaces_test.go` | Two aggregators invert documented `no_output` vs `not_published` precedence; duplicated state/reason switches can drift from `Classify` |
| Consumer projection of assessment into promotion eligibility | `internal/promotion.EvaluateAssessment` (`internal/promotion/eligibility.go:24`) | `legacyPromotionAssessment` (`promotion_assessment.go:79`); plan fallback state/quality/manifest switch (`api_promote_plan.go:1288`-`:1377`); `promotionQualityState` local mapping (`internal/promotion/eligibility.go:87`) | Plan `provenance.producerJobs[].eligible`, `blockingReasons[]`, `status` of `producer:<jobId>` validation checks; validation aggregate; final plan blocking | `internal/promotion/policy_test.go:149`; `promotion_policy_matrix_test.go`; `promotion_eligibility_evidence_test.go` | Final `eligible` can be blocked for reasons already implied by the assessment or disposition; status (`failed` vs `unavailable`) is reassigned in several places |
| Legacy assessment derivation | Persisted assessment is authoritative; terminal records without one get read-only derivation | Two different derivations: `promotion_assessment.go:79` (`legacyPromotionAssessment`, minimal promotion evidence) vs `revision_assessment.go:638` (`buildRevisionAssessment`, full evidence incl. pipeline version/execution plan) used by `provenance_index.go:1024` and `assessment_surface.go:106` | Plan producer `assessmentOrigin:"legacy_derived"`; provenance entry; job inspect/explain summaries | `promotion_policy_matrix_test.go:265`; `assessment_surfaces_test.go:147`; `promotion_provenance_index_test.go` | Same legacy job is `production_ready` in promotion but `unverified` (`pipeline_version_unavailable`) in inspect/explain; direct evidence of divergent derivations |
| Quality evidence verification and quality-state vocabulary | `revision_assessment.go:308` (`buildAssessmentQuality`) is the assessment builder verifier; quality constants in `internal/quality/contract.go`; assessment quality constants in `internal/assessment/types.go` | Independent verification loop in `api_promote_plan.go:960`-`:1190`; digest-only mirror/report checks in `provenance_index.go:982`-`:1070` and `verifyProvenanceEntry` (`:1217`); four local state maps (`promotion_assessment.go:225`, `producer_disposition_promotion.go:371`, `internal/promotion/eligibility.go:87`, `provenance_index.go:1149`) | Plan quality check IDs/Evidence (`PolicyHash`, `ReportHash`, `ExpectedReportHash`, `QualityState`); producer `qualityState`/`qualityContract`; assessment `quality`; provenance `quality`; disposition `quality` | `promotion_eligibility_evidence_test.go:497`, `:603`, `:755`, `:817`; `promotion_policy_matrix_test.go:453`; `revision_assessment_test.go:258`, `:403` | Tamper, mirror, and hash checks can accept/reject differently; quality outcome mapping can drift across surfaces |
| Producer disposition authority and promotion gate | Commit-keyed disposition record and validation in `internal/disposition/disposition.go`; settlement/backfill construction in `producer_disposition.go:392`, `:728`, `producer_disposition_backfill.go:835` | Promotion gate re-derives state/quality/publication reasons from disposition fields in `producer_disposition_promotion.go:543`-`:835`; split disposition candidate synthesis in `api_promote_plan.go:629`-`:930` | Persisted `dispositions/<commit>/<producer>.json`; plan producer `disposition*` fields; plan blocking reasons; provenance gaps and disposition summaries | `producer_disposition_promotion_gate_test.go`; `producer_disposition_promotion_invariant_matrix_test.go`; `producer_disposition_promotion_test.go`; `producer_disposition_backfill_test.go`; `producer_disposition_test.go` | Promotion adds a second completeness/reason classifier; code intake (`producer_cancelled`, disposition-specific codes) differs from assessment taxonomy; resynchronization risk during any rule change |
| Destination promotion policy and override authorization | Pure resolver in `internal/promotion/policy.go:61`, `:78`; workspace mapping in `workspace_integration.go:355`; daemon wrapper `resolvePromotionEnvironmentPolicy` (`workspace_integration.go:413`) | Policy resolution invoked in plan (`api_promote_plan.go:54`), apply (`api_promote_apply.go:376`), rollback plan/apply (`api_promote_rollback.go:51`, `:240`), and again inside plan builders; request policy normalization duplicated in promote/apply/approval decoders (`api_promote.go`, `api_promote_apply.go`, `api_promote_approvals.go`) | Request/plan `validationPolicy`, `allowEmpty`; plan/audit `validation.override.policyAllowed`/`policySource`; approval binding `policySource`/`policyHash`; destination policy source `destination_environment` or `destination_default` | `internal/promotion/policy_test.go:9`; `promotion_policy_matrix_test.go:314`; `workspace_integration_test.go:297`; `api_promote_rollback_test.go:448` | A policy floor/default/override change can be applied twice or missed in one entrypoint; request hash uses pre-resolution values only in one place; policy source audit drift |
| Approval stages and risk gates | `internal/approvals` policy validation/hash and `EvaluatePlan` (`internal/approvals/risk.go:26`), state binding in `internal/approvals/state.go` (`PrepareNew`:202, `Consume`:663, `BindingDiff`:683) | Approval plan recreation calls full `buildPromotionPlan`/`buildRollbackPromotionPlan` (`api_promote_approvals.go:722`); risk condition interprets both `job.Eligible` and `job.ProductionEligible` (`internal/approvals/risk.go:230`) | Persisted `approvals/<id>.json`; approval API `policyHash`, `evidenceDigest`, `planHash`, `findings`, stages; plan `approval` block and `risk_*` blocking | `internal/approvals/approvals_test.go`; `api_promote_approvals_test.go`; `api_promote_apply_test.go:414` | Any assessment/eligibility projection change alters plan hashes/evidence digests and invalidates approvals; risk gates can encode assumptions about two eligibility fields |

## 3. Detailed surface inventory

### 3.1 Revision assessment (`internal/assessment`, `revision_assessment.go`)

**Authoritative rules**

- `internal/assessment/types.go` owns schema/rules version, closed
  classification enum, stable reason and warning codes, and the document shape.
- `internal/assessment.Classify` (`internal/assessment/assessment.go:124`)
  is the single pure rule set for classification precedence, blocking reasons,
  evidence completeness, and `productionEligible` (`:338`).
- `Decode` (`:366`) is strict: unknown fields, null arrays, unsupported
  schema/rules versions, hash/id mismatch, sorting, and classification/
  eligibility consistency are refused. `Validate` (`:413`) checks consistency
  of the sealed decision; it does not re-run `Classify`, so the advice is:
  **persisted assessment remains the authority; do not replace it with a
  recomputation in consumers.**
- `revision_assessment.go` gathers durable job/commit/quality/plan evidence,
  uses `buildAssessmentQuality` (`:308`) to verify quality evidence, builds
  gaps, classifies, seals, and persists the record at terminal settlement.
  The job record stores `assessmentId`/`assessmentHash`
  (`job_record.go:175`-`:179`).

**Persisted and API fields**

- `<state>/assessments/<jobId>.json` (`assessment.Assessment`,
  `internal/assessment/types.go:86`): subject identity/anchors, execution,
  datums, quality snapshot, provenance, publication policy/outcome, evidence
  gaps/digests, `classification`, `productionEligible`, `reasons[]`,
  `warnings[]`, deterministic `id` and `assessmentHash`.
- `client.AssessmentSummary` (`client/assessment.go:20`) projects compact
  `available`, `origin`, `persisted`, `id`, `assessmentHash`, `rulesVersion`,
  `classification`, `productionEligible`, `reasons[]`, `warnings[]` to job
  inspect/explain and promotion producer evidence.
- Plan producer fields: `assessmentOrigin`, `assessmentId`,
  `assessmentHash`, `classification`, `productionEligible`.

**Downstream copies**

- `promotion_assessment.go` loads a persisted assessment, subject-binds it,
  and on absence derives a minimal legacy assessment
  (`legacyPromotionAssessment`, `:79`). It does not add gaps for missing
  archived pipeline version/execution plan even though the full legacy
  builder does.
- `internal/promotion/eligibility.go` projects assessment reasons/status into
  promotion vocabulary. This projection is a deliberate consumer adapter, but
  its local `promotionReasonCode`, `promotionQualityState`, and
  `eligibilityStatus` tables are a second copy of reason/status rules.
- `provenance_index.go` and `assessment_surface.go` use
  `buildRevisionAssessment` for legacy derivation and separately aggregate
  multiple producers.

### 3.2 Promotion plan and apply (`api_promote_plan.go`, `api_promote_apply.go`)

**Plan path**

`buildPromotionPlan` (`api_promote_plan.go:41`):

1. Resolve source/destination and destination policy
   (`resolvePromotionEnvironmentPolicy`, `:54`), then apply effective
   `validationPolicy`/`allowEmpty`.
2. Read provenance candidates from the reverse provenance index via
   `promotionProvenance` (`:551`); under managed sources, scan durable
   dispositions and synthesize candidate producer entries (`:629`-`:930`).
3. Run `promotionValidationChecks` (`:892`) for provenance gaps, quality
   report/contract verification, producer assessment, and (managed sources)
   `evaluateProducerDisposition`.
4. Aggregate checks with `promotion.AggregateValidationWithOverride`
   (`:98`), annotate destination override authorization (`:102`), add
   source-empty and other blocks, evaluate approval/risk policy (`:193`),
   then compute `planHash`.

`promotionValidationChecks` contains duplicated economic rules:

- Quality verification loop (`:960`-`:1190`) repeats identity, report hash,
  policy hash, contract outcome, protected mirror, and summary comparisons
  already performed by `buildAssessmentQuality`.
- Producer state conversion (`:1288`-`:1350`) creates
  `producer_failed`/`producer_killed`/`producer_skipped`/
  `producer_running`/`producer_queued`, `partial_output`, and state detail in
  addition to `promotion.EvaluateAssessment` reasons.
- Quality summary/state checks (`:1351`-`:1377`) add
  `quality_rejected`, `quality_evidence_unavailable`,
  `quality_evidence_wrong_revision`, and `quality_evidence_mismatched_hash`
  again.
- Manifest check adds `manifest_missing` (`:1378`); disposition gate can add
  its own overlapping reasons (`:1272`-`:1278`).
- All reasons are deduplicated and sorted (`addReason`, `:1205`; `:1416`)
  before assignment to `pj.Eligible`/`pj.BlockingReasons`; a separate
  `producer:<jobId>` check derives its status/detail from these reasons
  (`:1379`-`:1412`).

**Apply path**

`applyPromotionRequest` (`api_promote_apply.go:352`) resolves destination
policy and normalizes `validationPolicy`/`allowEmpty` before computing
`RequestHash`, then calls `applyNewPromotionLocked` (`:485`), which calls
`buildPromotionPlan` again. The plan builder re-resolves policy and
recomputes eligibility. Apply then checks the approved plan binding, pins
(`expectedDestinationHead`, `expectedSourceCommit`, `expectedPlanHash`),
`plan.applyable` (`:539`), no-op, persistence, approval consumption, and
branch CAS. Thus plan and apply share the plan builder, but the policy/resolver
and producer eligibility rules are duplicated between the apply wrapper and
the builder, and apply's idempotency identity is computed from the
pre-plan resolved values.

**API/persisted fields**

- `client.PromotionPlan` (`client/promotion.go:352`): policy fields,
  `applyable`, `blocking[]`, `warnings[]`, `validation` with checks/override,
  `provenance` with producer fields, `approval`, `planHash`.
- `client.PromotionProducerJob` (`client/promotion.go:166`): source evidence,
  `eligible`, `blockingReasons[]`, `qualityState`, `qualityContract`,
  assessment fields, and `disposition*` fields.
- `client.PromotionRecord` persisted under `promotions/<id>.json` snapshots the
  plan/validation/approval/error evidence for audit and replay.

### 3.3 Reverse provenance index and assessment surfaces

**Persisted index**

`provenance_index.go` maintains the rebuildable
`<state>/indexes/provenance.jsonl` (`internal/provenance` format; header
includes `projectionVersion` and `classifierRulesVersion`). The index is a
derived read model, not authority (`docs/operations/state-ownership.md`
declares indexes rebuildable and assessments/dispositions authoritative).

- `projectProvenanceProducer` (`provenance_index.go:760`) loads the persisted
  assessment or falls back to `buildRevisionAssessment` (`:994`-`:1030`),
  then projects assessment classification/eligibility/reasons into
  `provenance.Producer.Assessment` and quality/outcome fields
  (`:1037`-`:1075`).
- `aggregateProvenanceProducers` (`:637`) chooses the most severe producer
  classification, sets entry-level `ProductionEligible`, aggregates
  `assessmentIds`/`assessmentHashes`, and copies reasons into entry-level
  `reasons[]`.
- `verifyProvenanceEntry` (`:1217`) checks report/mirror/evidence digests to
  decide whether the derived entry is stale and must be re-projected.

**Inspector/explain surface**

`assessment_surface.go` uses the same legacy `buildRevisionAssessment` path
for job inspect/explain (`:96`-`:120`) and its own
`aggregateAssessmentSummaries` (`:229`) for multi-producer commits. It emits
`client.AssessmentSummary` including `blocking` flags and sorted reasons;
provenance entries emit a narrower `provenance.Reason` shape without the
blocking flag (`internal/provenance/types.go:252`).

**Duplication and divergence**

- Two independent copies of multi-producer classification precedence:
  `provenance_index.go:637` and `assessment_surface.go:229`.
- Both rank `not_published` ahead of `no_output`, while `Classify` in
  `internal/assessment/assessment.go:284`-`:293` ranks `no_output` before
  `not_published`, and the documented precedence is
  `unverified -> quality_rejected -> execution_failed -> no_output ->
  not_published -> production_ready` ([revision assessment guide](
  ../guides/revision-assessment.md#classification-precedence),
  [correctness invariants](../architecture/correctness-invariants.md)).
- Provenance fallback quality mapping (`provenanceQualityFallback`,
  `provenance_index.go:1149`) is another copy of quality summary-to-state
  conversion, separate from assessment `buildAssessmentQuality` and promotion
  checks.

### 3.4 Producer disposition (`producer_disposition.go`, disposition packages)

**Authoritative rules**

- `internal/disposition` owns schema version, deterministic id/hash,
  validation of completeness, reason codes, quality state, publication
  lifecycle, and anchors.
- `producer_disposition.go` constructs the immutable commit-keyed record at
  settlement (`buildProducerDispositionRecord`, `:392`; `ensureProducerDisposition`,
  `:841`) and uses `classifyDisposition` (`:728`) to derive completeness,
  primary reason, and sorted `blockingReasons`.
- `producer_disposition_backfill.go` reconstructs missing dispositions from
  surviving job/assessment/quality evidence; its assessment path explicitly
  converts `assessment.Assessment` into a disposition and never upgrades a
  deleted job to complete (`:835`-`:1060`).

**Promotion-facing duplicate**

`producer_disposition_promotion.go`:

- scans durable dispositions and reports malformed/missing/conflicting issues
  (`:86`-`:335`);
- synthesizes producer entries from dispositions (`dispositionSynthesizedProducer`,
  `:422`) and records missing/unreadable disposition gaps;
- `evaluateProducerDisposition` (`:543`) independently validates disposition
  anchors/subjects/digests/publication lifecycle, then re-derives blocking
  eligibility from `Completeness` (`Complete`, `Partial`, `Failed`,
  `Abandoned`, `Unknown`) and disposition quality/execution fields
  (`:710`-`:835`), including codes such as `producer_cancelled`,
  `partial_output`, `not_published`, and quality reasons.

**Boundary note**

Assessment and disposition are complementary authorities, not substitutes:
assessment is per-job and survives job directory removal through its own
immutable file; disposition is per-output-commit/producer and is the durable
authority after job-record deletion. Promotion consumes both and must remain
fail-closed if either is missing, unreadable, subject-mismatched, or
conflicting. The duplication to remove is the **second derivation of the same
completeness/eligibility verdict** in promotion, not the existence of both
records.

### 3.5 Destination policies and approvals

**Destination policy path**

- `internal/promotion.DestinationPolicy` and
  `ResolveDestinationPolicy` (`internal/promotion/policy.go:78`) are
  authoritative for default validation policy, environment floor,
  `allowEmpty` inheritance, override authorization, policy source
  (`destination_environment` vs `destination_default`), and owner/approval
  stage/risk-gate carry-through.
- `promotionPolicyForEnvironment` (`workspace_integration.go:355`) converts
  workspace environment policies into `DestinationPolicy`;
  `resolvePromotionEnvironmentPolicy` (`:413`) maps structured policy errors
  to API errors.
- Policy resolution is invoked in `buildPromotionPlan`
  (`api_promote_plan.go:54`), `applyPromotionRequest`
  (`api_promote_apply.go:376`), `buildRollbackPromotionPlan`
  (`api_promote_rollback.go:65`), and `applyRollbackPromotion` (`:253`), and
  indirectly through `buildApprovalPlan` (`api_promote_approvals.go:722`).
  Apply paths resolve before calling a builder that resolves again.

**Approval and risk path**

- `internal/approvals` owns policy validation (`ValidatePolicyProblems`,
  `internal/approvals/policy.go:57`), normalized policy hash (`:328`), risk
  gate criteria evaluation (`EvaluatePlan`, `internal/approvals/risk.go:26`),
  and immutable approval state/binding (`state.go:202`, `:663`, `:683`).
- `evaluatePromotionApprovalPlan` (`api_promote_approvals.go:98`) only adds
  findings/blocks to the plan; it does not evaluate eligibility itself.
  `approvals.EvaluatePlan`'s `producerIneligible` and `partialOutput`
  conditions read frozen producer evidence and require both `job.Eligible`
  and `job.ProductionEligible` (`internal/approvals/risk.go:224`-`:244`).
- `approvalForApply` (`api_promote_approvals.go:135`-`:217`) recomputes the
  plan and checks `approvals.BindingDiff` against the recomputed plan, whose
  `planHash`, `evidenceDigest`, validation policy, and producer evidence
  include eligibility output. This is deliberate frozen-evidence binding, but
  it means any consolidation that changes plan-visible eligibility fields
  invalidates existing approvals.
- Approval policy grammar is already centralized in
  `approvals.ValidatePolicyProblems` and reused by workspace validation, so
  approval-policy validation is not a duplicate-rule hotspot; the
  duplication is in the repeated plan/policy/eligibility orchestration around
  it.

## 4. Persisted and API field map

| Record or API surface | Fields carrying eligibility/assessment rules | Owner / writer | Readers |
| --- | --- | --- | --- |
| `<state>/assessments/<jobId>.json` | `schemaVersion`, `rulesVersion`, `subject`, `execution`, `datums`, `quality`, `publicationPolicy`, `publication`, `evidence`, `classification`, `productionEligible`, `reasons[]`, `warnings[]`, `id`, `assessmentHash` | `revision_assessment.go` -> `internal/assessment` | promotion loader, provenance projection, inspect/explain, deep check/storage diagnostics |
| `<state>/jobs/<jobId>/job.json` | `assessmentId`, `assessmentHash`; terminal state/outcome/quality/manifest/commit evidence | job store/settlement | assessment derivation, promotion plan, provenance, disposition construction |
| `<state>/dispositions/<commit>/<producer>.json` | `repo`, `outputCommit`, `producer`, `execution`, `completeness`, `reason`, `blockingReasons[]`, `publication`, `quality`, `inputs`, `digests`, `source`, `recordHash` | `producer_disposition.go`, `producer_disposition_backfill.go` | promotion disposition gate, provenance/diagnostics, inspect/explain |
| `<state>/promotions/<id>.json` | request identity/hash, plan snapshot, validation/check results, override evidence, approval summary, error/blocking | `api_promote_apply.go` / rollback | replay, audit, reconciliation, API reads |
| `<state>/approvals/<id>.json` | `policySource`, `policyHash`, `evidenceDigest`, `planHash`, validation policy, allowEmpty, override, findings, stages, status/consumption | `internal/approvals` via `api_promote_approvals.go` | approval API, apply binding, audit |
| `<state>/indexes/provenance.jsonl` | entry `classification`, `productionEligible`, `assessmentOrigin`, `assessmentIds`, `assessmentHashes`, `reasons[]`; producer `assessment{available,origin,id,hash,rulesVersion,classification,productionEligible,reasons}` and quality/outcome fields | `provenance_index.go` (derived/rebuildable) | plan producer discovery, explanation/status/rebuild |
| Promotion plan API | `validationPolicy`, `allowEmpty`, `applyable`, `blocking[]`, `provenance.producerJobs[].{eligible,blockingReasons,qualityState,qualityContract,assessmentId,assessmentHash,assessmentOrigin,classification,productionEligible,disposition*}` | `api_promote_plan.go` | plan clients, apply, approvals, CLI/UI |
| Assessment summary API | `available`, `origin`, `persisted`, `id`, `assessmentHash`, `rulesVersion`, `classification`, `productionEligible`, `reasons[]` (`code`,`blocking`,`message`), `warnings[]` | `assessment_surface.go`, plan projection | job inspect/explain, promotion evidence, SDK |

## 5. Divergence risks

Ordered by likelihood and impact; each is tied to observed code or pinned
test expectations rather than a hypothetical refactor.

1. **Legacy derivation already differs across surfaces.**
   `legacyPromotionAssessment` (`promotion_assessment.go:79`) intentionally
   omits gaps such as archived pipeline version/execution plan, whereas
   `buildRevisionAssessment` (`revision_assessment.go:638`) adds them.
   `TestPromotionPlanProducerAssessmentFieldsJSONShape` (`legacy_derived`
   subtest, `promotion_policy_matrix_test.go:265`) expects a legacy plan
   producer to be `production_ready`, while
   `TestRevisionAssessmentInspectExplainLegacyAbsenceAndUnavailable`
   (`assessment_surfaces_test.go:147`) expects the same legacy shape in
   inspect/explain to be `unverified` with
   `pipeline_version_unavailable`. A user comparing plan eligibility to
   `job inspect`/`explain` can therefore see contradictory assessment
   decisions for one job. This is the clearest consolidation target.
2. **Documented classification precedence is inverted in both multi-producer
   aggregators.** `internal/assessment.Classify` applies `no_output` before
   `not_published` (`assessment.go:284`-`:293`) and the guide/invariants list
   that order. `aggregateProvenanceProducers`
   (`provenance_index.go:640`-`:644`) and `aggregateAssessmentSummaries`
   (`assessment_surface.go:232`-`:236`) both rank `not_published` (3) more
   severe than `no_output` (4). A revision with producers in both states gets
   different aggregate classifications in the provenance entry versus job
   inspect/explain. They also differ in reason ordering/blocking projection.
3. **Quality evidence verification is implemented three ways.**
   `buildAssessmentQuality` (`revision_assessment.go:308`), the plan's inline
   quality loop (`api_promote_plan.go:960`-`:1190`), and the provenance
   report/mirror anchor checks (`provenance_index.go:982`-`:1070`,
   `verifyProvenanceEntry`:1217) independently verify report identity, contract
   hash/policy hash, protected mirror, and summary consistency. A fix to one
   path (for example a new contract field or mirror rule) can be missed by the
   others; the plan also separately re-verifies only a persisted assessment's
   quality report hash anchor (`api_promote_plan.go:1248`-`:1265`), creating a
   fourth partial rule.
4. **Producer eligibility reasons are recomputed after the assessment
   projection.** `EvaluateAssessment` maps assessment reasons to promotion
   vocabulary (`internal/promotion/eligibility.go:57`-`:115`), then
   `promotionValidationChecks` re-derives state reasons (`api_promote_plan.go:1288`-`:1350`),
   quality reasons (`:1351`-`:1377`), manifest reasons (`:1378`), and
   disposition reasons (`producer_disposition_promotion.go:710`-`:835`) before
   deduplicating. The final `eligible`/`blockingReasons` are still the
   documented projection, but reason sets/status can drift from assessment
   taxonomy (for example disposition `producer_cancelled` vs assessment
   `producer_killed`), and a change to `Classify` alone does not fully control
   plan output.
5. **Producer disposition rules are classified twice.** Settlement/backfill
   `classifyDisposition` (`producer_disposition.go:728`) and
   promotion `evaluateProducerDisposition`
   (`producer_disposition_promotion.go:543`) both turn completeness,
   execution, publication, and quality evidence into blocking codes. The
   promotion gate also enforces anchor/subject/digest/lifecycle invariants,
   which is legitimate, but its independent completeness switch can diverge
   from what settlement/backfill recorded. After job deletion, assessment and
   disposition are the only surviving authorities; consumers should not
   reconstruct a third verdict that is stricter or weaker without an explicit
   recorded reason.
6. **Destination policy resolution is repeated around one authoritative
   resolver.** Plan, apply, rollback plan/apply, and approval plan builders
   each call `resolvePromotionEnvironmentPolicy`, and the policy decoders for
   promote/apply/approval requests duplicate `NormalizeValidationPolicy` and
   downstream-policy checks. The policy source and effective values are
   audited in plan/approval/override evidence; an entrypoint that resolves
   before hashing (`applyPromotionRequest`) or resolves twice can diverge from
   plan/rollback behavior if defaults or error mapping change. No current
   test demonstrates mismatched values, but the structural duplication makes
   the resolver call order part of the contract by accident.
7. **Approval binding couples all eligibility projections into hashes.**
   `planHash`, `evidenceDigest`, validation checks, and producer eligibility
   fields feed approval records and `BindingDiff`. Any consolidation that
   changes check IDs, reason messages, status selection, or producer ordering
   will invalidate existing approvals or break replay. This is not a rule
   duplication to remove blindly; preserve frozen evidence shape while
   consolidating the logic that produces it.
8. **Semantic overload of eligibility field names.** Assessment
   `productionEligible` is a pure producer decision; plan producer `eligible`
   additionally reflects quality/manifest/disposition checks; entry-level
   provenance `productionEligible` reflects producer aggregation only; final
   plan `applyable` includes destination policy, allowEmpty, approvals, and
   other gates. `approvals.EvaluatePlan` reads both `job.Eligible` and
   `job.ProductionEligible` (`internal/approvals/risk.go:230`). Consolidation
   must preserve these layers rather than collapsing them into one boolean.

## 6. Proposed consolidation boundary and order

### 6.1 Target ownership boundaries

| Boundary | Owns | Must not absorb |
| --- | --- | --- |
| `internal/assessment` | schema/rules version, classification precedence, reason/warning taxonomy, `Classify`, strict `Decode`/`Validate`, deterministic id/hash, pure multi-producer aggregation helper | daemon I/O, destination policy, approvals, disposition record shape |
| `internal/quality` | quality outcome vocabulary and conversion helpers; durable report/contract verification primitives where package-independent | promotion blocking policy, assessment classification precedence |
| `internal/promotion` | consumer projection (`EvaluateAssessment`), validation check aggregation, destination policy resolution, override authorization, request identity/hashing | assessment evidence gathering, approval state machine, producer disposition construction |
| `internal/disposition` | record schema/validation/sealing, completeness and reason mapping rules used to build records | assessment classification rules, destination policy |
| `internal/approvals` | approval policy validation/hash, risk gate evaluation over frozen plan evidence, approval state/binding | recomputing producer eligibility or destination policy; it consumes plan projections |
| Daemon orchestration (`api_promote_*`, `revision_assessment.go`, `provenance_index.go`, `producer_disposition*.go`, `workspace_integration.go`) | evidence loading, subject binding, persistence, translation between records and API summaries | parallel copies of pure rules already owned above |

The key boundary statements:

- Keep **persisted assessment** and **persisted disposition** authoritative in
  their own cardinality. Do not make one overwrite the other; both remain
  fail-closed inputs to a thin promotion assembler.
- Keep **destination policy/override authorization** in
  `internal/promotion/policy.go` and **approval policy/gates** in
  `internal/approvals`; neither is part of the revision assessment.
- Keep **final promotion gating** (`applyable`, source-empty, CAS, approval)
  separate from producer assessment eligibility. Preserve the existing
  distinction between `productionEligible`, producer `eligible`, and plan
  `applyable`.

### 6.2 Ordered consolidation work

1. **Freeze current contracts with parity tests first.** Add tests around the
   known divergence points before moving code: legacy plan vs
   inspect/explain/provenance classification; multi-producer
   `no_output`+`not_published` aggregation; quality tamper/mirror outcomes
   across assessment/plan/provenance; disposition completeness-to-plan reason
   sets; policy resolution and approval hash stability. Existing tests named
   in §2 and §3 are the baseline; no schema or API field names should change.
2. **Centralize pure classification precedence and quality vocabularies.**
   Add one multi-producer aggregation helper in `internal/assessment`
   (usable by provenance and `assessment_surface`) and one quality-state
   conversion helper in `internal/quality` (or `internal/assessment` if the
   state vocabulary stays domain-local), then replace the two precedence maps
   and the four local quality maps. This is the lowest-risk step and can
   immediately remove divergence 2 and the mapping half of divergence 3.
3. **Create one assessment acquisition/derivation boundary in the daemon.**
   A single helper should return `(assessment, origin, source, loadReason)`
   for a terminal producer: persisted assessment strict-decode/subject-bind,
   otherwise one legacy derivation contract. Decide explicitly whether legacy
   derivation for promotion is the full `buildRevisionAssessment` view or a
   documented narrow view; in either case provenance, inspect/explain, and
   promotion must call the same helper. Resolve the current legacy
   `production_ready` vs `unverified` discrepancy rather than maintaining two
   silent answers.
4. **Return one structured quality-verification result from one verifier.**
   `buildAssessmentQuality` and the plan's quality section should consume the
   same result (state, report/policy hashes, contract outcome, mirror status,
   mismatch/wrong-revision reasons, per-check details). Keep the public
   `quality_report`/named check IDs and `PromotionEvidence` fields stable by
   expanding the shared result into checks at the consumer edge. Keep the
   provenance verifier focused on digest freshness, but reuse the same
   quality-state projection.
5. **Collapse producer eligibility to assessment projection + explicit
   addenda.** In `promotionValidationChecks`, consume
   `promotion.EvaluateAssessment` as the primary verdict and retain only
   checks that are genuinely not assessment concerns: manifest availability
   not represented in the persisted record, disposition anchor/integrity
   checks, and any documented legacy evidence. Move disposition
   completeness/record-to-plan translation into one helper in
   `internal/disposition` or a thin promotion adapter that translates the
   recorded verdict; do not re-run the settlement classifier in the plan.
   Keep `eligible`/`blockingReasons`/`producer:<jobId>` check shape and final
   `blocking` codes backward compatible.
6. **Resolve destination policy once per request and pass the resolution
   through.** Introduce one request normalization/resolution helper used by
   promote plan/apply, approval request, and rollback plan/apply; have plan
   builders accept the already-resolved `PolicyResolution` (or resolve exactly
   once internally) and use those values for request identity and plan
   audit fields. Keep `internal/approvals` as a pure consumer of the frozen
   plan; do not move eligibility or policy logic into risk gates.
7. **Remove obsolete local copies only after callers migrate.** Delete the
   superseded precedence maps, quality-state switches, duplicated policy
   decoders, and duplicate producer-state reason derivation; retain
   compatibility tests that assert the documented API fields, reason codes,
   fail-closed behavior, and approval invalidation semantics.

## 7. Verification and residuals

- This is an analysis-only change. No code or tests were modified and no Go
  test suite was run.
- The report links are relative to `docs/audits/` and intentionally point to
  existing normative documents; anchor verification should be performed with
  `scripts/check-markdown-links.sh` (also invoked by
  `scripts/check-lifecycle-docs-policy.sh --static-only`).
- Residual risk: the consolidation plan intentionally separates legacy
  derivation policy (step 3) from pure-rule extraction (steps 2 and 4) so the
  first behavioral decision—whether promotion should adopt the full legacy
  evidence derivation—is explicit and tested rather than folded into a
  mechanical deduplication. Existing persisted assessments and dispositions
  are unchanged by any proposed step.
