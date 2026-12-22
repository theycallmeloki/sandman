# Revision comparison building blocks inventory and unified model

Status: analysis report only (building-block inventory, gap analysis, and
unified-model proposal; no code, tests, schemas, or other documents are
changed).

Worktree: `/tmp/sandman-fifth-g161`, detached at `50ff048`. Scan date:
2026-12-23. This report inventories the comparison-relevant product surfaces
at that commit and proposes one read-only comparison model that reuses them.
Line-level implementation detail is intentionally referenced by file and
symbol rather than line number, because the inventories in this directory are
expected to outlive nearby refactors.

Related current documents:
[dataset analysis](../guides/dataset-analysis.md),
[dataset analysis contracts](../reference/dataset-analysis-contracts.md),
[dataset page APIs](../reference/dataset-page-api.md),
[dataset exploration](../guides/dataset-exploration.md),
[dataset profiling](../reference/dataset-profiling.md),
[dataset contracts](../guides/dataset-contracts.md),
[promotion](../guides/promotion.md),
[revision assessment](../guides/revision-assessment.md),
[cost estimates](../reference/cost-estimates.md),
[usage attribution](../reference/usage-attribution.md),
[usage reports](../reference/usage-reports.md),
[file provenance trace](../guides/trace.md),
[job comparison](../guides/job-compare.md),
[provenance architecture](../architecture/provenance.md),
[correctness invariants](../architecture/correctness-invariants.md),
[ADR 0004](../adr/0004-dataset-promotion.md),
[ADR 0009](../adr/0009-revision-assessment.md),
[ADR 0010](../adr/0010-reverse-provenance-index.md), and
[ADR 0011](../adr/0011-dataset-contracts.md).

## 1. Scope, method, and the eight questions

The comparison audit checklist is not checked into this repository. This
report uses the eight questions enumerated in the assigned epic and child-task
descriptions and maps each one to existing evidence and the proposed unified
answer:

| ID | Question | What the user wants to know |
| --- | --- | --- |
| Q1 | What changed? | Which files were added, modified, or deleted between the base and head revisions, with size and hash evidence. |
| Q2 | Which inputs changed (what caused it)? | The frozen input bindings/commits consumed by each revision's producing job(s), and which binding or input commit differs. |
| Q3 | Which pipeline definition/version produced each revision? | Pipeline name/version, specification commit, archived pipeline-version identity, execution plan/identity, image, manifest, and transform/worker identity where available. |
| Q4 | What schema changed? | The bounded tabular schema comparison between the base and head revisions, with explicit coverage, bounds, and gaps. |
| Q5 | What quality/contract deltas exist? | Producer quality state, quality report evidence, contract bindings, contract/drift evaluations, findings, and gaps for each revision. |
| Q6 | What cost/usage difference exists? | Measured resource usage and estimated cost under one recorded assumption set, with explicit availability and missing-usage evidence. |
| Q7 | Is the head revision suitable for production/promotion? | Revision production eligibility (assessment classification/reasons) separately from destination-specific promotion policy/applyability. |
| Q8 | What downstream impact exists? | Direct and transitive consumers, stopped/blocked state, affected jobs/branches, and changed consumer sets between revisions. |

Method: repository-wide inspection of the read-only APIs, client wire models,
CLI commands, embedded dashboard views/components, durable derivation code,
documentation, and tests at `50ff048`. No behavior was changed and no runtime
command was needed beyond the documentation policy checks at the end of this
report.

## 2. Building-block inventory

Each subsection records the authoritative derivation, the public API and wire
shape, CLI/UI surfaces, documentation, tests, and the concrete gaps that
matter for a unified comparison answer.

### 2.1 File and content diff

**Authoritative derivation and bounds.**

- `datasetDiff` in [`api_dataset.go`](../../api_dataset.go) resolves both
  revisions through `resolveDatasetRevision`, loads both resolved views with
  `store.ListFilesAt`, merges paths in sorted order, and compares
  `(hash, size)`. Rename detection is deliberately `"none"` (a rename is a
  delete plus an add). Summary counts and byte totals always cover the whole
  diff; the returned `changes[]` page is bounded by `limit` (default 200, max
  1000) and `offset`. The same commit compared with itself yields zero
  changes.
- `datasetChangedFiles` in [`api_dataset_pages.go`](../../api_dataset_pages.go)
  is a revision-scoped facade over `datasetDiff`. When `base` is omitted it
  uses the resolved commit's parent (`baseSource: "parent"`); an explicit
  base must resolve in the same repository (`baseSource: "explicit"`). With no
  parent it returns `hasBase: false`, `base: null`, and zeroed summary.
- `promotionBuildDiff` in [`api_promote_plan.go`](../../api_promote_plan.go)
  has a different comparison axis: destination branch's current resolved view
  (base) versus source revision view (head). It computes exact full-view byte
  totals and signed `deltaBytes`, counts, and a file list bounded by
  `maxDiffFiles` (default 1000, accepted `1..10000`); hashes come from
  content-addressed view evidence.
- `explainCommitChanges` in [`explain.go`](../../explain.go) compares one
  commit with its parent for `GET /api/v1/explain/commit/{id}`. It reports
  path/change/size only (no hashes, no pagination) and truncates the file list
  at `explainMaxFileChanges` (50) while keeping exact totals.
- `GET /api/v1/commits/{id}/diff` (`store.DiffCommit`) is an open-commit
  recovery diff with conflict/resolution fields; it is not a general
  revision-to-revision comparison.
- `sandman trace` returns `earlierVersions[]` along the parent chain (newest
  first, bounded), which is adjacent file-version evidence rather than a
  two-revision diff.

**API/wire.**

- `GET /api/v1/datasets/diff?fromRepo=&fromRef=&toRepo=&toRef=[&limit=&offset=]`
  returns `client.DatasetDiff` (`schemaVersion: 1`).
- `GET /api/v1/datasets/changed-files?repo=&ref=[&base=&limit=&offset=]`
  returns `client.DatasetChangedFiles` (`schemaVersion: 1`).
- `GET /api/v1/datasets/overview` embeds only a compact
  `changedFiles.summary` plus base/hasBase metadata.
- Promotion plans embed `client.PromotionDiff`; explain commits embed
  `client.ExplainCommitChanges`.

**CLI.**

- `sandman diff <repo@v1> <repo@v2> [--limit] [--offset] [--json]` in
  [`internal/cli/dataset_analysis.go`](../../internal/cli/dataset_analysis.go)
  renders the same `client.DatasetDiff` value in human and JSON modes.
- `sandman commit diff <id>` exposes open-commit recovery diffs.
- `sandman promote plan` renders the destination-versus-source promotion
  diff.
- There is no CLI wrapper for the page `changed-files` facade.

**UI.**

- [`web/views/Dataset.js`](../../web/views/Dataset.js) Compare tab loads
  `/api/v1/datasets/changed-files` when no explicit `from` is set and
  `/api/v1/datasets/diff` when `from` is set, paging 100 rows at a time and
  computing the displayed size delta client-side. The header renders the
  overview changed-files summary. `PlanDetails` renders the promotion diff
  table and size delta.

**Docs.** [`dataset-analysis.md`](../guides/dataset-analysis.md),
[`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md),
[`dataset-page-api.md`](../reference/dataset-page-api.md), and
[`promotion.md`](../guides/promotion.md).

**Tests.** `api_dataset_test.go`
(`TestDatasetDiffRevisionsRenamesAndPagination`),
`dataset_pages_test.go`, `dataset_page_flow_test.go`,
`client/dataset_analysis_test.go`, `internal/cli/dataset_analysis_test.go`,
promotion plan/apply tests (`api_promote_test.go`, `internal/cli/promote_test.go`,
plus promotion apply/rollback suites), `explain_test.go` (explain commit file
changes), and `web/test/dataset.test.mjs`.

**Gaps and overlaps.**

- Three shapes answer “what changed” (`DatasetDiff`, promotion `Diff`,
  `ExplainCommitChanges`), with different axes (arbitrary base/head vs
  destination head vs parent), different hash/delta fields, and different
  bounds.
- Changed-files is same-repository and parent-defaulted; arbitrary cross-repo
  comparisons exist only on `/datasets/diff`, which is not suitable for the
  same-repo promotion comparison defaults.
- No line-level or tabular-row diff, and no rename detection; a unified answer
  must say “rename detection: none” and link to paginated change evidence
  rather than imply semantic content diff.
- `explainCommitChanges` silently omits hashes and truncates at 50 files while
  its totals remain exact; a unified model must not reuse it as the primary
  change answer without preserving that truncation signal.

### 2.2 Provenance, manifests, and inputs

**Authoritative derivation and bounds.**

- Authoritative evidence is the commit record's recorded `provenance` and
  parent/lifecycle, producing job records (`inputBindings`,
  `inputCommits`, `executionPlanHash`, `executionIdentity`, `image`,
  `imageDigest`, `manifest`, `usage`, `assessment`, quality block), immutable
  reproducibility manifests, archived pipeline versions, and connector
  provenance.
- The durable reverse provenance index (`<state>/indexes/provenance.jsonl`,
  format `sandman.provenance.index` v1) is implemented in
  `internal/provenance` (`types.go`, `query.go`, `index.go`) and projected by
  [`provenance_index.go`](../../provenance_index.go). Its key is
  `(repo, output commit)`; values include commit metadata, sorted producers
  (kind, job/pipeline/version/spec commit, plan/identity, image, manifest,
  outcomes, datums, quality state/hashes, assessment summary, source
  commitments, input commits, artifacts, gaps), aggregate
  `classification` / `productionEligible` / `assessmentOrigin` / reasons,
  completeness, and evidence digests. Projection reads no wall clock and is
  deterministic; lookups verify anchors and rebuild stale/corrupt derived
  state. `lookupProvenanceReadOnly` is the read-only planning helper, while
  `LookupProvenance` may persist a repaired derived entry.
- The reverse provenance HTTP surface already exists in
  `provenance_index.go`:
  `GET /api/v1/repos/{repo}/commits/{commit}/provenance`,
  `GET /api/v1/provenance/status`, and `POST /api/v1/provenance/rebuild`.
  The lookup response is `provenance.RevisionProvenance`, projecting
  `EntryToRevision` (classification/eligibility/reasons, producers,
  sourceCommitments, quality, assessment, gaps, complete/truncated).
- `datasetLineage` ([`api_dataset.go`](../../api_dataset.go)) walks a
  revision's producing jobs and input bindings breadth-first, using recorded
  provenance as fallback when input evidence is missing. It is bounded to
  1000 nodes, per-node `filesLimit` default 200/max 1000, and 100 manifest
  datum results, with explicit gap codes (`missing_producer_job`,
  `missing_manifest`, `missing_worker`, `missing_input_bindings`,
  `missing_input_commit`, `missing_files`, `commit_not_finished`,
  `lineage_truncated`, and corrupt producer/unreadable variants). It loads
  job/manifest evidence per node rather than embedding it in the reverse
  index.
- `datasetTrace` ([`api_trace.go`](../../api_trace.go)) resolves one path to
  datum candidates, exact input files/hashes, job/pipeline/worker/logs, and
  earlier versions; bounds are documented in
  [`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md).
- `promotionProvenance` in [`api_promote_plan.go`](../../api_promote_plan.go)
  consumes the reverse provenance index for the source revision and enriches
  producers with quality contract/assessment/producer-disposition checks for
  promotion validation. It produces `client.PromotionProvenance` with
  `producerJobs[]`, `unavailable[]`, and `complete`.
- `explainCommit` ([`explain.go`](../../explain.go)) reports a bounded
  commit view: producer job id (bounded job scan), `provenance[]` (max 50),
  deliveries, and downstream jobs (max 20; scan up to 2000 job records);
  `explainJob` reports bindings, attempts, manifests, and logs.
  `sandman job compare` compares two jobs' immutable manifests and lineage
  through the manifest API without mutating state.

**API/wire.**

- Revision-level provenance lookup returns `provenance.RevisionProvenance`
  (schema version 1) but there is no `client` wrapper method for it in
  `client/*.go`.
- Lineage/impact/trace return `client.DatasetLineage`,
  `client.DatasetImpact`, and `client.DatasetTrace` (schema version 1).
- Manifests are served by `GET /api/v1/jobs/{id}/manifest` and
  `GET /api/v1/commits/{id}/manifest`; job/commit inspection and explain add
  assessment/disposition summaries.
- Promotion plans carry `provenance.producerJobs[]` with frozen bindings,
  input commits, manifest/plan identity, datum counts, quality/assessment
  fields, and disposition fields.

**CLI.**

- `sandman lineage <repo@rev>`, `sandman trace <repo>@<rev>:<path>`,
  `sandman explain commit|job`, `sandman job compare <job-a> <job-b>`, and
  `sandman promote plan` (which prints provenance/completeness/gaps and
  per-producer assessment/disposition fields).
- There is no CLI command for the reverse provenance lookup, and no
  dataset-level “compare inputs” command.

**UI.**

- Dataset Lineage tab renders `/api/v1/datasets/lineage` nodes/files/gaps.
- Preview exposes a trace link for a file. PlanDetails renders the promotion
  provenance table (`jobId`, `pipeline`, `state`, `eligible`,
  `qualityState`, `blockingReasons`) and provenance gaps. The dataset page
  does not call the reverse provenance lookup or show input-binding
  differences; it does not display the producer assessment identity fields
  that the promotion wire format already carries.

**Docs.** [`dataset-analysis.md`](../guides/dataset-analysis.md) and
[`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md)
(lineage/trace), [`trace.md`](../guides/trace.md),
[`job-compare.md`](../guides/job-compare.md),
[`provenance.md`](../architecture/provenance.md),
[`correctness-invariants.md`](../architecture/correctness-invariants.md),
[ADR 0010](../adr/0010-reverse-provenance-index.md), and
[`promotion.md`](../guides/promotion.md). The reverse provenance lookup API
is documented in ADR 0010/correctness invariants and only partially noted in
[`json-contracts.md`](../reference/json-contracts.md); it is not in the
dataset-analysis guide.

**Tests.** `provenance_index_test.go` (API lookup/status/rebuild),
`api_dataset_test.go` (`TestDatasetLineageMultiStageAndMissingEvidence`),
`api_trace_test.go`, `explain_test.go`, `internal/provenance/provenance_test.go`,
`promotion_provenance_index_test.go`, `client/dataset_analysis_test.go`,
`client/trace_test.go`, `internal/cli/dataset_analysis_test.go`,
`internal/cli/trace_test.go`, job-compare tests, and promotion plan/apply
tests.

**Gaps and overlaps.**

- The reverse provenance `RevisionProvenance` is the strongest existing
  revision-level spine (producers, source commitments, quality, assessment,
  gaps, connector provenance), but it has no client method, CLI, dashboard,
  or user-guide surface.
- Lineage is per-revision and payload-heavy (node/files/manifest details),
  while the reverse lookup is compact and indexed; neither computes a
  base-versus-head input delta.
- `explainCommit`'s producer/downstream discovery uses a bounded job-directory
  scan (2000 records) rather than the reverse provenance index. A unified
  comparison must derive producer membership from provenance (or a shared
  helper) so it cannot silently miss producers on large states or disagree
  with promotion.
- Connector producers have connector commitments but no job record; input
  comparison must represent connector evidence explicitly rather than treating
  it as a missing job.

### 2.3 Revision assessment and production eligibility

**Authoritative derivation and bounds.**

- [`internal/assessment`](../../internal/assessment/types.go) defines the
  immutable per-producer assessment model (`Assessment`, schema version 1,
  deterministic id/hash/seal), closed classification precedence
  (`unverified` > `quality_rejected` > `execution_failed` > `no_output` >
  `not_published` > `production_ready`), `productionEligible`, structured
  reasons/warnings, policy/publication snapshots, and evidence digests.
  Persisted records live under `<state>/assessments/<jobId>.json`; terminal
  settlement writes them before publication/delivery.
- [`assessment_surface.go`](../../assessment_surface.go) exposes bounded
  `client.AssessmentSummary` views (`available`, `origin`, `persisted`, id/hash,
  rules version, classification, `productionEligible`, reasons, warnings,
  optional disposition). It aggregates multiple producers conservatively
  (most severe classification, union of reasons/warnings), reports
  `external`/`external_unassessed` for no-producer commits, and keeps managed
  commits fail-closed when the producer record was deleted and a disposition
  or persisted assessment remains.
- [`provenance_index.go`](../../provenance_index.go) projects per-producer
  assessments into the reverse provenance entry and aggregates them into
  revision-level `classification`, `productionEligible`, assessment origin,
  ids/hashes, and reasons. Producer dispositions
  (`internal/disposition`, `producer_disposition.go`) seal a commit-keyed
  durable baseline that survives job deletion/retention/GC and is checked
  during promotion.
- `internal/promotion/eligibility.go` projects an assessment into the stable
  promotion vocabulary (`EvaluateAssessment`), and
  `internal/promotion/policy.go` resolves destination environment policy
  (`require`/`advisory` floor, `allowEmpty`, override authorization,
  approval/risk gates). Promotion validation re-verifies quality report
  hashes and protected mirrors against the assessment/quality evidence.

**API/wire.**

- `client.AssessmentSummary` is the stable wire projection used by
  `GET /api/v1/jobs/{id}` (terminal job records), `GET /api/v1/explain/job/{id}`,
  `GET /api/v1/explain/commit/{id}`, and promotion
  `provenance.producerJobs[]` (flat `assessmentOrigin`/`assessmentId`/
  `assessmentHash`/`classification`/`productionEligible` plus existing
  `eligible`/`blockingReasons`/`qualityState`/`qualityContract`).
- The reverse provenance lookup returns aggregate classification/eligibility/
  reasons and per-producer assessment summaries.
- There is no dataset-page assessment field in `GET /api/v1/datasets/overview`
  or `GET /api/v1/datasets/quality`; the dataset page currently shows quality
  state and latest promotion observation instead.
- `GET /api/v1/explain/commit/{id}` aggregates producers from a bounded job
  scan; reverse provenance aggregation is indexed. Parity between those two
  aggregations is not currently asserted by a shared comparison test.

**CLI.**

- `sandman job inspect <id>` includes `assessmentId`, `assessmentHash`, and
  `assessment` (terminal jobs only).
- `sandman explain job|commit` renders `assessmentSummaryText` plus reasons/
  warnings and disposition.
- `sandman promote plan` human output prints per-producer
  `assessmentOrigin`, `assessmentId`, `assessmentHash`, `classification`,
  `productionEligible`, and disposition fields; JSON carries the same fields.
- There is no `sandman assess`/`explain revision` command and no revision
  comparison command that returns the aggregate assessment plus other
  answers.

**UI.**

- PlanDetails provenance table shows `eligible`, `qualityState`, and
  `blockingReasons`, but does not render the additive `classification` /
  `productionEligible` / assessment id/hash or disposition fields present on
  the wire. The dataset header/overview does not show production eligibility;
  [`revision-assessment.md`](../guides/revision-assessment.md) says status and
  revision pages expose aggregate revision assessment, which is not true for
  the current Dataset view or status command.

**Docs.** [`revision-assessment.md`](../guides/revision-assessment.md),
[ADR 0009](../adr/0009-revision-assessment.md),
[`promotion.md`](../guides/promotion.md),
[`correctness-invariants.md`](../architecture/correctness-invariants.md),
[`producer-disposition-design.md`](../architecture/producer-disposition-design.md),
and [`json-contracts.md`](../reference/json-contracts.md).

**Tests.** `internal/assessment/assessment_test.go`,
`internal/assessment/classification_matrix_test.go`,
`revision_assessment_test.go`, `revision_assessment_matrix_test.go`,
`assessment_surfaces_test.go`, `promotion_policy_matrix_test.go`,
`producer_disposition_promotion_test.go`,
`producer_disposition_promotion_gate_test.go`,
`producer_disposition_promotion_invariant_matrix_test.go`,
`promotion_eligibility_evidence_test.go`, `client/assessment_test.go`,
`internal/cli/assessment_test.go`, and explain/promote tests.

**Gaps/overlaps.**

- Assessment is authoritative per producer and already aggregated in reverse
  provenance, but the aggregation is reimplemented in `explainCommitAssessment`
  and promotion producer checks. A unified comparison must select one
  producer-set/aggregation path (prefer provenance index + persisted
  assessment lookups) and prove parity with promotion.
- Production eligibility (`productionEligible`) is revision-level and
  destination-independent; it is not the same as promotion `applyable`
  (which incorporates destination head, destination policy, open/empty
  policy, quality/provenance checks, approvals, delivery action, and explicit
  override). The UI currently collapses promotion information into the plan
  and does not state this separation.
- Deep-check validation of assessment identity/hash/evidence anchors is
  documented as pending in the current assessment guide; that is a residual
  correctness gap, not something a comparison model should paper over.

### 2.4 Promotion plan, apply, and destination eligibility

**Authoritative derivation and bounds.**

- `buildPromotionPlan` in [`api_promote_plan.go`](../../api_promote_plan.go)
  is a strictly read-only computation over source/destination resolution,
  destination environment policy, source view/ancestry evidence,
  destination-head view diff, reverse-provenance producer evidence, quality
  report/mirror checks, producer assessment/disposition checks, validation
  aggregation/override, downstream delivery preview, rollback revision,
  approval/risk-gate evaluation, and a canonical SHA-256 `planHash`.
  `maxDiffFiles` bounds the file list only; counts/byte totals remain exact.
- Apply (`api_promote_apply.go`, `api_promote_rollback.go`) re-plans from live
  state, pins reviewed fields and `expectedPlanHash`, performs an atomic
  branch compare-and-swap, persists an immutable audit manifest with plan
  snapshots, enforces idempotency/request hashes, and uses the durable
  publication/delivery journal for exactly-once downstream delivery.
- Rollback restores a recorded prior revision without replaying downstream
  pipelines; rollback `downstreamOutcome`/consistency records are persisted
  in the plan/audit evidence.
- Destination policy (`internal/promotion/policy.go`) is separate from
  producer assessment; explicit overrides are audited and can be refused by
  destination policy.

**API/wire.**

- `POST /api/v1/promotions/plan` returns `client.PromotionPlan`
  (`schemaVersion: 1`) with `applyable`, `blocking[]`, `warnings[]`, `diff`,
  `provenance`, `validation`, `downstream[]`, `downstreamSummary`,
  `downstreamConsistency[]`, `managedCommits`, `delivery`, rollback fields,
  approval, and `planHash`.
- `POST /api/v1/promotions` returns/records `client.PromotionRecord`;
  `GET /api/v1/promotions/{id}`, `GET /api/v1/promotions/by-key/{key}`, and
  `GET /api/v1/promotions?destination=` expose audit/list/by-key reads.
- Approval routes are under `/api/v1/promotions/approvals*`.

**CLI.**

- `sandman promote plan <source> --to <destination>` (human and JSON) shows
  the full plan, including diff, provenance, validation checks, downstream,
  delivery preview, blocking/warnings, and producer assessment fields.
- `sandman promote apply`, `rollback`, `inspect`, `list`, and
  `promote approval *` implement the guarded action/audit surfaces.

**UI.**

- Dataset Promote/Rollback tabs call `POST /api/v1/promotions/plan` and
  `POST /api/v1/promotions`, using `PlanDetails` to render blocking/warnings,
  diff, validation, provenance, downstream, and delivery preview. Apply is
  gated by explicit confirmation, idempotency key reuse, same-origin/CSRF
  checks, and write capability; the CLI fallback is shown.
- The Promote tab is a separate workflow from a revision review; a user must
  navigate to it and re-enter/confirm destination options. There is no
  revision-native summary of “production-ready vs destination-applyable”.

**Docs.** [`promotion.md`](../guides/promotion.md),
[ADR 0004](../adr/0004-dataset-promotion.md),
[`dataset-exploration.md`](../guides/dataset-exploration.md),
[`dataset-page-api.md`](../reference/dataset-page-api.md), and
[`json-contracts.md`](../reference/json-contracts.md).

**Tests.** `api_promote_test.go`, `api_promote_apply_test.go`,
`api_promote_rollback_test.go`, `api_promote_rollback_downstream_test.go`,
`api_promote_approvals_test.go`, `internal/promotion/*_test.go`,
`promotion_policy_matrix_test.go`, `promotion_eligibility_evidence_test.go`,
`promotion_provenance_index_test.go`, `producer_disposition_*` tests,
`internal/cli/promote_test.go`, `internal/cli/promote_apply_test.go`,
`dataset_page_flow_test.go`, and `web/test/dataset.test.mjs`.

**Gaps/overlaps.**

- Promotion plan already answers destination-scoped suitability and impact,
  but it requires a destination branch that exists and computes a
  destination-base diff, validation policy, delivery preview, and plan hash.
  It is too destination-specific to serve as the only “is this revision
  suitable?” answer for a base/head comparison.
- Validation/provenance/quality checks are recomputed inside promotion and in
  dataset quality; a unified comparison must not create a third independent
  eligibility implementation. It should reuse `AssessmentSummary` for the
  revision verdict and, when a destination is requested, reuse the promotion
  plan builder's compact `applyable`/`blocking`/`validation`/`planHash`
  projection (or the full plan if the caller asks for it).
- `PlanDetails` renders producer eligibility but not all additive assessment
  fields, and it has no “why not production-ready” summary outside a plan.

### 2.5 Cost and usage

**Authoritative derivation and bounds.**

- Terminal jobs persist immutable `client.JobUsage` documents; live
  pipelines persist separate cumulative `PipelineUsage`. Usage attribution
  labels distinguish measured CPU/GPU/allocation/unknown and never fabricate
  values; historical/replay/backfill jobs do not mutate live pipeline usage.
- `GET /api/v1/usage` (`api_usage.go`) builds a deterministic report over
  terminal jobs (sorted by pipeline/start/id), supports `since` (RFC3339 or
  duration) and `pipeline` filters, exposes exact counts/totals, per-pipeline/
  per-job rows, persisted live usage, explicit `missingUsage` entries
  (`no_usage_document`), and truncates row arrays at 1000 while keeping
  totals exact. It scans/loads job records; it is not revision-keyed.
- `GET /api/v1/cost/estimate` and `/api/v1/cost/compare` (`api_cost.go`,
  `client/cost.go`) derive costs from measured usage and recorded assumptions
  for targets `job:<id>` or `backfill:<id>` only. Assumption defaults,
  `configured`/`mixed`/`default` source, sorted `defaulted` fields, formulas,
  availability reasons, and deltas are explicit; missing/incomplete inputs
  make affected lines and totals unavailable rather than zero. Backfill items
  are bounded at 1000 rows; reports include `generatedAt`, redacted free-text
  metadata, and schema version 1.
- `ParseCostTarget` rejects revision targets. There is no revision-level
  aggregation of producer-job usage/cost in the API.

**CLI.**

- `sandman usage [--since] [--pipeline] [--json]` renders the usage report.
- `sandman cost estimate (--job <id> | --backfill <id>) [assumption flags]
  [--json]` and `sandman cost compare <left> <right> [assumption flags]
  [--json]` wrap estimate/compare.
- No `sandman cost revision` or comparison command exists.

**Docs.** [`usage-attribution.md`](../reference/usage-attribution.md),
[`usage-reports.md`](../reference/usage-reports.md), and
[`cost-estimates.md`](../reference/cost-estimates.md).

**Tests.** `usage_test.go`, `api_usage_test.go`, `client/usage_report_test.go`,
`internal/cli/usage_test.go`, `api_cost_test.go`, `client/cost_test.go`,
`internal/cli/cost_test.go`, and `locality_cost_test.go`.

**UI.** No dataset/dashboard view consumes usage or cost reports; the only
browser mutation remains guarded promotion apply.

**Gaps/overlaps.**

- A revision can have multiple producers (and connector producers without job
  records). Revision cost requires mapping producer jobs (from the reverse
  provenance index) to job usage documents, aggregating measured usage and
  estimates with explicit missing-usage/missing-job reasons, and comparing
  base/head under one assumption set. This helper does not exist yet.
- `usage` is pipeline/time filtered and scans historical jobs; it is not a
  revision query and should not be called per comparison request.
- Cost report `generatedAt` is wall-clock; a deterministic comparison section
  should either omit it or carry only per-side/item references/assumptions so
  repeated comparisons over unchanged state stay byte-identical.
- Cost assumptions are request-level and echoed per report; the comparison
  model must echo one shared assumptions object and apply it to both sides so
  deltas are meaningful and reproducible.

### 2.6 Schema, contracts, and quality

**Authoritative derivation and bounds.**

- `GET /api/v1/datasets/profile` (`api_dataset_profile.go`,
  `client/dataset_profile.go`) returns a bounded, deterministic, compute-on-
  read profile of one revision: format distribution from view metadata;
  sorted CSV/TSV tabular profiles (`maxFiles` default 50/max 200, `maxRows`
  500/5000, `maxBytes` 1 MiB/8 MiB); inferred column types/missing/distinct/
  numeric summaries; `schemaChanges[]` against the **parent revision only**
  (`added_file`, `removed_file`, `added_column`, `removed_column`,
  `type_changed`); explicit budget/unreadable/parse/parent gaps and
  `complete`/`truncated`. Non-CSV/TSV formats (including Parquet/JSON) are
  counted in formats but not schema-profiled.
- `GET /api/v1/datasets/quality` (`api_dataset_pages.go`) composes producer
  quality evidence and contract evidence for one revision. It calls
  `promotionProvenance`/`promotionValidationChecks` for producer quality
  checks, loads quality reports/sidecars, derives per-job state
  (`passed`/`failed`/`quarantined`/`quarantine_failed`/`unavailable`/
  `absent_policy`/`absent`), aggregates outcomes with failures/unavailable
  taking precedence, lists effective contract bindings and bounded stored
  contract evaluations, and emits explicit gaps for missing/wrong-revision/
  hash-mismatched evidence, truncation, or unreadable contract evidence.
- Dataset contracts (`internal/contracts`, `api_contracts.go`,
  `client/dataset_contracts.go`) expose immutable versioned contracts,
  selector bindings, evaluation records, compatibility/drift reports,
  expectations, and `sandman contract validate|apply|bind|bindings|check|
  drift|inspect|list|status|unbind`. `contract check <repo@ref>` accepts a
  baseline ref for drift. Contract evaluation reports are bounded and
  explicitly incomplete/unavailable when evidence is missing; required
  evidence is never synthesized as passed.

**API/wire.**

- `GET /api/v1/datasets/profile` → `client.DatasetProfile`.
- `GET /api/v1/datasets/quality` → `client.DatasetQuality`.
- `GET /api/v1/contracts*` and `/api/v1/contracts/evaluations/{id}` →
  contract/evaluation records; `GET /api/v1/jobs/{id}/quality` returns the
  full job quality report.
- `GET /api/v1/datasets/overview` embeds a compact quality summary
  (state, producer count, quality reports, quarantine, contracts, gaps).
- No endpoint returns a base-vs-head schema comparison for arbitrary
  revisions; profile's schema comparison is parent-only.

**CLI.**

- `sandman contract check <repo@ref> [--contract] [--path] [--baseline]
  [--json]`, `sandman contract drift <repo@ref>` (alias for check), and other
  contract subcommands expose contract/drift evidence.
- `sandman job inspect`/`explain`/`promote plan` expose quality summaries and
  checks; `sandman job inspect`/quality report endpoints expose full quality
  reports.
- No CLI wraps `/datasets/profile`, `/datasets/quality`, or schema changes;
  there is no `sandman dataset profile/quality` command.

**UI.**

- Dataset Quality tab renders `/datasets/quality` outcome, producer jobs,
  bound contracts, contract evaluations (links to
  `/api/v1/contracts/evaluations/{id}`), gaps, and a button to load a job's
  full quality report. There is no Profile/Schema tab; the exploration guide
  explicitly says schema version 1 does not add a Profile tab. Thus schema
  changes are not visible in the dashboard or CLI.

**Docs.** [`dataset-profiling.md`](../reference/dataset-profiling.md),
[`dataset-exploration.md`](../guides/dataset-exploration.md),
[`dataset-page-api.md`](../reference/dataset-page-api.md),
[`dataset-contracts.md`](../guides/dataset-contracts.md),
[`quality-gates.md`](../reference/quality-gates.md),
[ADR 0011](../adr/0011-dataset-contracts.md), and
[`json-contracts.md`](../reference/json-contracts.md).

**Tests.** `dataset_profile_test.go`, `dataset_pages_test.go`,
`dataset_exploration_test.go`, `dataset_page_flow_test.go`,
`api_contracts_test.go`, `dataset_contracts_test.go`,
`dataset_contract_fixtures_test.go`, contract evaluation tests and fixtures
(`internal/contracts`, `testdata/contracts`), quality tests (`quality_health_test.go`, `quality_quarantine_test.go`,
`quality_wire_test.go`, `partial_output_quality_test.go`,
`deadline_quality_regression_test.go`, `zero_datum_quality_test.go`),
`client/dataset_exploration_test.go`, `client/dataset_contracts_test.go`,
`internal/cli/contracts_test.go`, and `internal/cli/quality_status_test.go`.

**Gaps/overlaps.**

- Profile schema comparison is parent-only and tabular-CSV/TSV-only; a
  unified schema answer for arbitrary base/head needs a shared profile helper
  that accepts an explicit baseline (while keeping `/datasets/profile`'s
  existing parent contract unchanged) and must state coverage/bounds and not
  imply JSON/Parquet schema diffing.
- Schema comparison (`profile`) and contract drift (`contract check`) are
  different lenses: observed tabular schema vs contract-declared schema/
  compatibility/expectations/drift. The unified comparison should present them
  as related but distinct evidence, not merge their outcomes.
- Dataset quality reuses promotion validation checks and loads reports;
  unified comparison should share that computation per revision rather than
  calling both HTTP surfaces or repeating quality loads.
- Quality outcome `unavailable`/truncated evidence must remain explicit; a
  unified quality answer must not say “unchanged/passed” when either side is
  unavailable or outside the profile/quality bounds.

### 2.7 Downstream impact and consumers

**Authoritative derivation and bounds.**

- `datasetImpact` in [`api_dataset.go`](../../api_dataset.go) derives the
  affected pipeline graph from stored pipeline specifications with the same
  graph/binding model as the fabric DAG. Direct consumers match input leaves
  whose effective `repo` and `branch` equal the resolved revision's repo and
  effective branch (`hop: 0`); transitive propagation follows each affected
  pipeline's output repository (pipeline name) and `outputBranch` (default
  `master`). It includes stopped pipelines, computes `blockedBy` from stopped/
  failed/crashed upstreams, returns sorted bindings/branches/warnings, and
  bounds per-pipeline jobs with `jobsLimit` (default 100/max 1000), exact
  `jobCount`, and `jobsTruncated`. Spout pipelines and incomplete pipeline
  records are skipped with deterministic warnings.
- Revised semantics: impact matching is **repository+branch keyed**, not
  commit keyed. Resolving a commit id as `ref` yields the commit record's
  `branch` as the effective branch, so the same commit addressed as a
  branch-vs-commit can match different watched branches unless the effective
  branch is explicit.
- `datasetConsumers` (`api_dataset_pages.go`) wraps the same derivation as
  `client.DatasetConsumers` (page schema); overview embeds counts only.
- `promotionDownstream` (`api_promote_plan.go`) derives destination-scoped
  entries from destination repo/branch, adds `willTrigger`, `estimatedJobs`,
  `repo`/`branch`/`inputKeys`, delivery gate reason, and rollback
  `inconsistent`/outcome fields. It is the promotion plan's impact preview.
- `explainCommit` scans bounded jobs for downstream jobs whose
  `inputCommits` contain the commit (max 20 listed, scan cap 2000) and reads
  delivery records; rollback plans use recorded downstream consistency.
- `backfill plan` uses affected pipeline/downstream preview APIs; `sandman
  impact` and the DAG/fabric graph reuse pipeline watch/binding data.

**CLI.** `sandman impact <repo@rev> [--jobs-limit] [--json]`,
`sandman promote plan` (downstream section), `sandman explain commit`
(downstream jobs/deliveries), and backfill planning commands.

**UI.** Dataset Consumers tab renders `/datasets/consumers` summary stats,
warnings, affected branches, pipeline table with bindings/branches/jobs
expansion; PlanDetails renders promotion downstream entries/summary and
delivery preview. The dataset header shows overview consumer counts.

**Docs.** [`dataset-analysis.md`](../guides/dataset-analysis.md),
[`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md),
[`promotion.md`](../guides/promotion.md),
[`dataset-exploration.md`](../guides/dataset-exploration.md), and
[`tracing`/pipeline documentation](../guides/pipelines.md).

**Tests.** `api_dataset_test.go`
(`TestDatasetImpactFanOutStoppedAndBranches`),
`dataset_pages_test.go`, `dataset_page_flow_test.go`,
`client/dataset_analysis_test.go`, `internal/cli/dataset_analysis_test.go`,
promotion downstream/rollback tests (`api_promote_test.go`,
`api_promote_rollback_downstream_test.go`,
`promotion_rollback_impact_test.go`, `internal/cli/promote_test.go`),
`explain_test.go`, and web dataset tests.

**Gaps/overlaps.**

- No base-versus-head downstream delta exists; impact answers a single
  revision's consumer set. Comparing consumers by repo+branch can also show
  identical sets for two commits of the same branch while their affected jobs
  (commit-consuming/running) differ.
- Existing impact uses repo+branch equality, whereas promotion downstream is
  destination-branch scoped and adds trigger/estimated-job fields. A unified
  model should present the impact derivation for base/head (with explicit
  effective-branch semantics and a delta of pipeline sets) and link to the
  promotion plan for destination trigger/delivery gating, not duplicate
  `willTrigger` logic.
- `explainCommit` downstream discovery is scan-bounded and job-record based,
  unlike impact's pipeline-watch derivation; it should not be the unified
  source for downstream comparison.
- There is no UI display of base-vs-head consumer-set delta or of the
  repo+branch matching caveat.

### 2.8 Dashboard, client, shared resolution, and UX components

**Web/dashboard.**

- [`web/views/Dataset.js`](../../web/views/Dataset.js) is the routed dataset
  revision page (`#/datasets/<repo>/<ref>/<tab>`). Its tabs are Browse,
  Preview, Compare, Lineage, Quality, History, Consumers, Promote, Rollback;
  the header loads `/api/v1/datasets/overview`. State/query helpers live in
  [`web/dataset.js`](../../web/dataset.js): tab validation/defaulting, hash
  query encode/parse, file/base deep links, promotion plan/apply payload
  builders, idempotency key generation, CLI fallback rendering.
- Reusable components in [`web/eva`](../../web/eva/README.md) include
  `EvaAlert`, `EvaButton`, `EvaCard`, `EvaCountdown`, `EvaHex`, `EvaMeter`,
  `EvaProgress`, `EvaSection`, `EvaStat`, `EvaStatus`, `EvaTable`, and
  `EvaTabs`; Dataset uses most of these. Existing accessibility tests pin
  role/ARIA/roving-tab semantics, table headers, alert live regions, safe
  preview rendering (no `v-html`, SVG excluded, image size cap), and
  labels for controls.
- `web/shared.js` centralizes API fetch and promotion POST restrictions;
  browser mutations are restricted to the guarded promotion endpoints.
  `PlanDetails` is an internal component for promotion plan rendering; there
  is no shared comparison/review component and no separate dataset “review”
  summary.
- Other dashboard views (Flow, DAG, Attention, Jobs, Job, Pipeline, Fleet,
  Datum) render operational/lifecycle data, not revision comparison; no view
  consumes cost/usage, reverse provenance lookup, or assessment
  classification/eligibility.

**Client/API conventions.**

- `client` has typed methods/models for `DatasetDiff`, `DatasetLineage`,
  `DatasetImpact`, `DatasetTrace`, `DatasetOverview`, `DatasetFiles`,
  `DatasetFilePreview`, `DatasetChangedFiles`, `DatasetQuality`,
  `DatasetConsumers`, `DatasetHistory`, `DatasetProfile`, `PromotionPlan`/
  `PromotionRecord`, `CostEstimateReport`/`CostCompareReport`, `UsageReport`,
  `Explain*`, `AssessmentSummary`, and dispositions.
- `provenance.RevisionProvenance` is returned over HTTP but has no typed
  client method/model in `client` and no CLI/UI consumer.
- Shared revision resolution for dataset page/analysis/profile is
  `resolveDatasetRevision` (`api_dataset.go`): commit id > branch head >
  scoped `<repo>@<tag>` > global `<tag>`, with strict tag payload validation.
  Promotion has a separate parser/resolver (`internal/promotion.ParseSourceRef`/
  `DestinationRef` plus `resolvePromotionSource`/`resolvePromotionDestination`)
  with promotion-specific branch/tag/error semantics and cross-repo refusal.
  `explain commit` accepts only a commit id and loads by ID; reverse
  provenance validates repo/commit separately.
- Gap shapes differ slightly across families: `DatasetGap` (`code`,
  `subject`, `message`), `LineageGap`/`TraceGap` (same shape), provenance
  `Gap` (same shape), and `PromotionGap` (`item`, `id`, `pipeline`,
  `reason`). Schema/page/analysis families use version `1` constants
  (`DatasetPageSchemaVersion`, `DatasetAnalysisSchemaVersion`,
  `TraceSchemaVersion`); promotion and assessment have their own constants.

**Docs/tests.** Covered in the sections above, plus
[`observing.md`](../guides/observing.md) for dashboard contracts and
[`web/eva/README.md`](../../web/eva/README.md) /
`web/test/dataset.test.mjs` / `web/test/dataset-accessibility.test.mjs`.

**Gaps/overlaps.**

- The UI has many tabs and separate network calls; no single revision review
  answers the eight questions in one place. Compare is file-only; Lineage is
  provenance-only; Quality is quality-only; Consumers is impact-only; Promote
  is destination-plan-only.
- Existing UI does not show assessment classification/eligibility, schema
  changes, cost/usage, or reverse provenance input summaries; promotion
  producer assessment fields are on the wire but not rendered.
- Multiple revision resolvers and gap shapes must be bridged deliberately;
  evidence links should pin immutable commit ids rather than mutable branch
  refs, but impact matching still needs the caller's effective branch (see
  §2.7).
- No deterministic cross-surface test asserts that API, CLI, and dashboard
  present the same assessment/reasons for a revision.

## 3. Question-by-question coverage and gaps

| Question | Existing evidence that answers it | Answer today? | Primary gaps a unified model must close |
| --- | --- | --- | --- |
| Q1 What changed? | `/datasets/diff`, `/datasets/changed-files`, promotion diff, explain changes, overview summary | Partially, through separate surfaces with different bounds/fields | One base/head summary + evidence links; keep `renameDetection: "none"` and pagination/truncation semantics; do not conflate destination-vs-source diff with base-vs-head diff. |
| Q2 Which inputs changed? | Reverse provenance `RevisionProvenance` (sourceCommitments/inputCommits/producers), lineage, manifests, trace | No pairwise comparison; raw evidence exists | Compare source commitments/input commits across base/head producer sets; include connector commitments, missing-commit gaps, and links to lineage/trace/manifests. |
| Q3 Pipeline definition/version? | Reverse provenance producers (pipeline/version/spec commit/pipeline-version digest/execution plan/image/manifest), job/manifest/explain | Single-revision facts only; transform/worker require manifest/job links | Per-side producer identity comparison with field-level changes (`pipelineVersion`, `specCommit`, `executionPlanHash`, `imageDigest`, manifest/version availability); explicit external/source status. |
| Q4 Schema changes? | Bounded dataset profile + parent `schemaChanges`; contract bindings/evaluations/drift | Only parent comparison; no CLI/UI; tabular CSV/TSV only | Shared profile/schema comparison with explicit base (not only parent), coverage/bounds/gaps, reuse schema-change kinds; keep contract drift separate. |
| Q5 Quality deltas? | `/datasets/quality`, producer assessments/quality reports, contract evaluations, revision assessment | Single-revision quality; no explicit base/head delta | Compare outcomes, producer quality states/check counts, contract findings; never convert unavailable/truncated/absent evidence to passed or unchanged. |
| Q6 Cost differences? | Usage reporting + job/backfill cost estimate/compare | Only job/backfill targets; no revision aggregation or UI | Aggregate producer-job measured usage/estimates per revision, apply one shared assumptions object, emit available/unavailable deltas with reasons and missing-usage gaps. |
| Q7 Promotion suitability? | Assessment `productionEligible`/classification across job/explain/provenance/promotion; promotion plan `applyable` for destination; destination policy/override | Assessment and promotion plan exist separately; no single review answer | Present revision-level assessment separately from optional destination-scoped plan summary; never collapse destination policy/override into production eligibility; fail closed on missing/tampered evidence. |
| Q8 Downstream impact? | `/datasets/impact`, `/datasets/consumers`, promotion downstream, overview summary | Single-revision impact mostly; no base/head delta; semantics split | Present head impact (and base delta where meaningful) using impact derivation with explicit effective-branch semantics; link to promotion plan for destination trigger/delivery gating. |

## 4. Unified comparison model

### 4.1 Design principles

1. **One revision pair, one document, eight answers.** A comparison is a
   read-only document over `(base, head)` resolved revisions with eight
   named answer sections in fixed order. Every section is always present with
   explicit `status`, `reasons`, `evidence`, `gaps`, `truncated`, and
   `complete`.
2. **Reuse authoritative derivations and existing wire vocabulary.** Use
   `DatasetRevisionRef`, `DatasetDiffSummary`/`DatasetDiffChange`,
   `AssessmentSummary`/assessment classification/reason codes,
   `DatasetQuality`/contract summaries, `CostBreakdown`/`CostLine`/`CostDelta`,
   `ImpactPipeline`/`ImpactSummary`, and promotion plan fields. Do not invent
   a second eligibility classifier, a second cost formula, or a second impact
   graph rule.
3. **Reverse provenance is the revision spine.** Use the read-only reverse
   provenance lookup (`lookupProvenanceReadOnly`) for producer membership,
   source commitments/inputs, pipeline/version/plan identity, quality state,
   and aggregate assessment. Load full job/manifest/quality only through
   evidence links or bounded detail needed for a section; never fall back to
   an unbounded historical job scan.
4. **Separate revision eligibility from destination eligibility.** The
   top-level assessment and promotion answer expose `productionEligible`
   (revision-level, destination-independent) separately from optional
   destination `applyable`/`blocking`/`validation`/`planHash` produced by the
   promotion plan builder. Destination policy, `allowEmpty`, and explicit
   overrides remain owned by promotion planning/apply.
5. **Explicitly bounded, deterministic, and fail-closed.** No wall-clock
   `generatedAt` in the comparison document; sorted deterministic arrays;
   pinned immutable commit ids in evidence targets; bounded profile/quality/
   impact/cost work; `gaps[]` and `truncated`/`complete` on every bounded
   derivation; missing/unreadable evidence yields `unknown`/`not_applicable`
   with reasons, never a fabricated pass, zero cost, or unchanged answer.
6. **Read-only compute-on-read.** No new authoritative state root, no cache
   record, no background job, and no mutation of jobs/commits/manifests/
   promotions. The only derived-state interaction is the existing
   provenance-index read/lazy-rebuild contract; comparison uses the read-only
   lookup path.
7. **Stable evidence references.** Every answer carries links/identifiers to
   existing APIs (and therefore CLI/UI drill-downs) rather than duplicating
   full file lists, full lineage trees, full manifests, or full quality
   reports.

### 4.2 Proposed API and wire model

Add a read-only endpoint (name illustrative, to be finalized with the API
surface work):

```text
GET /api/v1/datasets/compare?repo=<head-repo>&ref=<head-ref>
    [&base=<same-repo-ref-or-repo@ref>]
    [&destination=<repo@branch>]
    [&jobsLimit=100]
    [&maxFiles=50&maxRows=500&maxBytes=1048576]
    [&currency=&electricityPerKWh=&cpuHour=&gpuHour=&storageGBMonth=&wattsPerCPU=&wattsPerGPU=&baseWatts=]
```

- `repo`/`ref` (head) are required and use the shared deterministic dataset
  revision resolution. `base` is optional; when omitted it resolves the head
  commit's parent (`baseSource: "parent"`). An explicit `base` is resolved in
  the same repository and must not point to a different repo (consistent with
  `changed-files`; cross-repo comparison remains on `/datasets/diff` unless
  later extended). With no parent and no explicit base, `base` is explicit
  `null`, `baseSource: "none"`, and delta sections report
  `not_applicable` while still exposing head facts.
- `destination`, when present, is a same-repo destination branch
  (`repo@branch` or bare branch) evaluated by the existing promotion plan
  builder with default destination policy and no override. If the destination
  is absent, `promotion.destination` is omitted/null; the revision assessment
  answer is still complete. A requested destination that cannot be resolved
  is a normal `4xx` (or an explicit gap if the plan builder reports an
  evidence availability error, matching promotion semantics).
- Bounds follow existing conventions: `0` selects default, values above max
  clamp, negatives/non-integers are `400`. Defaults/maxes are
  `jobsLimit` 100/1000, `maxFiles` 50/200, `maxRows` 500/5000, `maxBytes`
  1 MiB/8 MiB. Cost assumptions use the existing cost parameter names and
  default/echo semantics; one assumption object applies to both sides.
- `schemaVersion: 1` with a family constant (for example
  `client.RevisionComparisonSchemaVersion = 1`), camelCase fields, arrays
  always arrays (never `null`), optional fields omitted when empty or
  explicitly `null` where documented, and error responses using the standard
  API shape.

Top-level document (`client.RevisionComparison`):

```json
{
  "schemaVersion": 1,
  "base": {
    "repo": "data", "ref": "v1", "kind": "tag",
    "commit": "0123456789abcdef", "branch": "master", "tag": "data@v1"
  },
  "head": {
    "repo": "data", "ref": "master", "kind": "branch",
    "commit": "fedcba9876543210", "branch": "master"
  },
  "baseSource": "explicit",
  "bounds": {
    "jobsLimit": 100, "maxFiles": 50, "maxRows": 500, "maxBytes": 1048576
  },
  "assessment": {
    "base": { "available": true, "origin": "persisted", "persisted": true,
              "classification": "production_ready", "productionEligible": true,
              "reasons": [], "warnings": [] },
    "head": { "available": true, "origin": "persisted", "persisted": true,
              "classification": "production_ready", "productionEligible": true,
              "reasons": [], "warnings": [] }
  },
  "answers": {
    "whatChanged": { "...": "..." },
    "inputs": { "...": "..." },
    "pipeline": { "...": "..." },
    "schema": { "...": "..." },
    "quality": { "...": "..." },
    "cost": { "...": "..." },
    "promotion": { "...": "..." },
    "downstream": { "...": "..." }
  },
  "gaps": [],
  "truncated": false,
  "complete": true
}
```

Common answer envelope (embedded in each answer):

| Field | Meaning |
| --- | --- |
| `status` | Closed status for that question (table below): descriptive questions use `changed`/`unchanged`/`unknown`/`not_applicable`; `promotion` uses `eligible`/`blocked`/`unknown`/`not_applicable`; `downstream` uses `affected`/`none`/`unknown`/`not_applicable`. |
| `reasons[]` | Sorted, deduplicated `{code, message}` entries using existing stable codes where available; explains `unknown`/`not_applicable` and material differences (never free-form prose). |
| `evidence[]` | Sorted `{kind, id, target}` references to existing read-only APIs, with immutable commit/job/evaluation/plan ids and deterministic `target` paths (see below). |
| `gaps[]` | Sorted deduplicated `{code, subject, message}` (`DatasetGap` shape); missing evidence is explicit. |
| `truncated` | True when any list/budget in this answer was cut. |
| `complete` | True only when `gaps` is empty and `truncated` is false for this answer. |

Evidence `kind` values are a closed documented set: `diff`, `changed-files`,
`lineage`, `trace`, `provenance`, `profile`, `quality`, `contract-evaluation`,
`impact`, `consumers`, `promotion-plan`, `job`, `job-quality`, `manifest`,
`usage`, and `cost-estimate`. `target` is a relative API path with pinned
resolved commit ids and deterministic query encoding (for example
`/api/v1/datasets/diff?fromRepo=data&fromRef=<base-commit>&toRepo=data&toRef=<head-commit>`).
For impact/profile evidence, retain the caller's effective branch explicitly
in the query/model metadata when branch matching matters (see §4.4 risks).

Top-level `assessment` carries base/head `AssessmentSummary` values using the
existing assessment vocabulary, derived from the same producer membership as
reverse provenance and subject-bound persisted assessments. It never embeds
full assessment documents or secret evidence. `gaps`/`truncated`/`complete`
at top level aggregate answer-level gaps/status.

#### Q1 `whatChanged`

Reuse the existing diff derivation and summary shape:

- `status`: `changed` if `summary.totalChanges > 0`; `unchanged` if diff is
  complete and zero; `unknown` if a view is unreadable; `not_applicable` when
  `base` is null.
- `renameDetection`: `"none"`.
- `summary`: `DatasetDiffSummary` over the whole diff (counts + byte totals).
- `evidence`: pinned `/api/v1/datasets/diff` (and `/changed-files`) targets.
- Do not embed the full `changes[]` list; the Compare/detail surface keeps
  the paginated list endpoint. If a bounded first page is desired later, it
  must reuse `DatasetDiffChange` and carry `limit/offset/total/hasMore`.

#### Q2 `inputs`

- Per-side `producers[]` projected from reverse provenance (`kind`,
  `jobId` optional, `pipeline`, `pipelineVersion`, `pipelineVersionRef`,
  `specCommit`, `outputCommit`, `manifestId`/availability, `inputBindings[]`
  or `sourceCommitments[]`, `inputCommits[]`), sorted by `(jobId, pipeline,
  kind)` (matching provenance sorting).
- `changes[]`: deterministic comparison aligned by pipeline and input
  binding identity (repo, branch, key/path/name), reporting `kind`
  (`added`/`removed`/`changed`/`unchanged`), base vs head commit values, and
  presence/missing gaps. For connector producers, compare connector
  commitment identity (`connector`, version, spec hash, checkpoints) and mark
  job-based fields not applicable instead of fabricating bindings.
- `changedCommits[]`: sorted added/removed/changed input commit ids and
  missing commit ids.
- `status`: `changed` when any binding/commit set differs; `unchanged` when
  complete and equal; `unknown` when required producer/input evidence is
  missing/corrupt/truncated; `not_applicable` when both sides have no
  producers or `base` is null (head external/source facts still explicit).
- `evidence`: provenance lookup per side, lineage/trace/manifest links as
  needed.
- Reuse gaps (`missing_input_commit`, `missing_input_bindings`,
  `missing_producer_job`, `unreadable_producer_job`, etc.) rather than
  inventing new codes.

#### Q3 `pipeline`

- Per-side producer identity rows: `origin` (`job`/`connector`/`external`),
  `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `specCommit`,
  `pipelineVersionAvailable`/digest, `executionPlanHash`/availability/mode,
  `executionIdentityKey`, `image`, `imageDigest`, `manifestId`/availability/
  digest. `transformHash`/worker identity may be included when available from
  the immutable manifest; if not available, report it as a gap/link rather
  than re-reading unbounded job history.
- `changes[]`: fixed ordered field comparisons (`pipeline`, `pipelineVersion`,
  `specCommit`, `pipelineVersionDigest`, `executionPlanHash`, `image`,
  `imageDigest`, `manifestId`, `transformHash`, worker fields), reporting
  base/head values and `changed` fields; missing producer/version/manifest
  evidence yields gaps/reasons and `unknown`.
- `status`: `changed` when identity fields differ; `unchanged` when both
  sides are complete and equal; `unknown` when identity evidence is
  unavailable/incomplete; `not_applicable` when both sides are external or
  `base` is null.
- `evidence`: provenance lookup, job/manifest/version links.

#### Q4 `schema`

- Per-side bounded profile summary: `summary` (`totalFiles`, `totalBytes`,
  `tabularFiles`, `filesProfiled`, `bytesRead`), `formats[]`, effective
  `limits`, and coverage/gaps from the shared profile derivation.
- `delta`: schema changes computed directly between base and head tabular
  profiles using existing `DatasetProfileSchemaChange` kinds (`added_file`,
  `removed_file`, `added_column`, `removed_column`, `type_changed`) plus
  sorted format/file/byte count deltas. Reuse the profile parser/budget
  logic with an explicit baseline; keep `/api/v1/datasets/profile` parent-only
  behavior unchanged for backward compatibility.
- `status`: `changed` when `schemaChanges` or relevant format/size coverage
  differs; `unchanged` when both profiles are complete and no schema changes;
  `unknown` when profile evidence is truncated/unreadable/parent-or-base
  unavailable; `not_applicable` when neither revision has tabular files or
  `base` is null.
- Explicitly state CSV/TSV-only schema profiling and `maxFiles`/`maxRows`/
  `maxBytes` in gaps/limits. Do not present contract drift as schema changes;
  contract evidence belongs in `quality`.

#### Q5 `quality`

- Per-side compact quality summary reusing `DatasetQuality` fields:
  `outcome`, bounded `producerJobs[]` (quality state, report availability/
  hash, policy hash, contract outcome, quarantine, check counts),
  `contractBindings[]`, `contractEvaluations[]` (outcome, baseline, findings,
  complete/truncated, report hash), `gaps`, `complete`, `truncated`.
- `delta`: outcome transition, sorted producer/check/finding changes, and
  per-contract outcome/finding changes. Missing/unreadable/wrong-revision/
  hash-mismatched evidence remains `unavailable`/`unknown` with explicit
  codes; truncated evaluations are marked `truncated`.
- `status`: `changed` when outcomes/contract findings/check results differ
  with sufficient evidence; `unchanged` when both sides complete and
  equivalent; `unknown` when required evidence is unavailable/truncated;
  `not_applicable` when neither side has pipeline quality policy nor
  applicable contract binding/evaluation.
- `evidence`: `/api/v1/datasets/quality` per side, job quality reports,
  `/api/v1/contracts/evaluations/{id}`.

#### Q6 `cost`

- Shared `assumptions` object (`CostAssumptions`, including `source` and
  sorted `defaulted[]`) echoed once; both sides use the same assumptions.
- Per-side `measuredUsage` (`CostMeasuredUsage`), `estimate`
  (`CostBreakdown` with available flags/reasons), bounded `items[]` (producer
  jobs, sorted by job id/pipeline; cap 1000 with `truncated`), and
  `missingUsageJobs[]` / producer gaps. Producer jobs come from the reverse
  provenance index; connectors without job usage are explicit
  `not_applicable`/missing reasons, never zero.
- `delta`: `CostComparison` (base = left, head = right; right-minus-left
  total/component `CostDelta`s with `available`/`reason`) plus measured
  usage deltas where both sides have known values; unavailable if either
  side is missing/unmeasured. Reuse `estimateUsageCost` and backfill-like
  aggregate availability semantics rather than creating a second formula.
- `status`: `changed` if available deltas differ materially (or availability/
  missing-usage sets differ); `unchanged` if complete and components equal
  with no availability difference; `unknown` if either side lacks required
  usage/estimate evidence; `not_applicable` when there are no producing jobs
  or `base` is null.
- `evidence`: pinned per-job `/api/v1/cost/estimate?target=job:<id>` and
  `/api/v1/usage` references; omit wall-clock report timestamps from this
  section so comparisons are deterministic.
- Note estimates are not invoices; currency is a label only; storage/GPU
  caveats stay attached.

#### Q7 `promotion`

- `assessment`: references/projects top-level base/head `AssessmentSummary`
  (head always; base when present). `assessmentChanges[]` reports sorted
  classification/eligibility/reason changes between base and head.
- `headProductionEligible`: exact assessment `productionEligible` and
  `classification`; external/unverified/absent semantics are explicit.
- `destination` (optional, when `destination` query supplied): compact
  projection of the promotion plan for the head revision against that
  destination: `repo`, `branch`, `destinationPolicySource`,
  `validationPolicy`, `expectedDestinationHead`, `resultRevision`,
  `rollbackRevision`, `planHash`, `applyable`, `blocking[]`, `warnings[]`,
  `validation.outcome`/`checks[]` (bounded/projected as existing plan), and
  delivery action summary. Use the promotion plan builder directly so
  destination policy, approval/risk gates, overrides (none implicitly),
  quality/provenance/disposition checks, and plan hash cannot drift.
- `status`: `eligible` when head assessment classification is
  `production_ready` and `productionEligible` (or destination plan
  `applyable` is true, though keep the separation explicit in fields);
  `blocked` for assessed ineligible classifications; `not_applicable` for
  external/unassessed revisions (destination policy may still allow
  promotion); `unknown` when assessment/evidence is unavailable or
  truncated. Document exactly how destination `applyable` interacts with the
  status; recommended UX shows two labeled verdicts rather than merging them.
- `evidence`: assessment/revision provenance lookup, optional promotion plan
  target, plan hash, and existing promotion audit list for the destination.

#### Q8 `downstream`

- `head`: impact summary and bounded affected pipelines for the head revision
  using the shared impact derivation (`datasetImpact` semantics): `summary`
  (`direct`, `downstream`, `total`, `stopped`, `blocked`, `affectedJobs`),
  `affectedPipelines[]` (bounded jobs, `jobCount`/`jobsTruncated`),
  `affectedBranches[]`, `warnings[]`. Include the explicit effective branch
  used for matching and make it caller-selectable/derived consistently with
  the head revision resolution.
- `base`: optional compact summary/pipeline list for the base revision when
  `base` exists; `delta`: sorted `pipelinesAdded[]`, `pipelinesRemoved[]`,
  `pipelinesRetained[]`, and branch set changes. When both revisions share a
  branch, note that static consumer sets can match while affected jobs differ.
- `destinationImpact` (optional): link/summary only from the promotion plan
  (`downstreamSummary.willTrigger`/`estimatedJobs`/delivery preview) when a
  destination was requested; do not duplicate trigger/delivery computation.
- `status`: `affected` when head has one or more affected pipelines;
  `none` when impact derivation is complete and empty; `unknown` when impact
  evidence is unavailable/truncated or incomplete pipeline records leave the
  answer indeterminate (warnings/gaps recorded); `not_applicable` when no
  consumers are possible? Prefer `none` for complete empty; use
  `not_applicable` only if impact cannot apply by contract (for example no
  repo context). Keep semantics documented and test-pinned.
- `evidence`: pinned `/api/v1/datasets/impact` for base/head with explicit
  effective branch, `/api/v1/datasets/consumers`, optional promotion plan.

### 4.3 CLI and dashboard UX

**CLI.**

- Add `sandman compare <base> <head> [--destination <repo@branch>]
  [cost-assumption flags] [--json]` as the primary two-revision review
  command, and `sandman explain revision <repo@rev> [--destination ...]
  [--json]` for a single revision against its parent (using the same response
  document with `baseSource: "parent"` or `base: null`). Keep `sandman diff`,
  `sandman lineage`, `sandman impact`, `sandman trace`, `sandman promote
  plan`, and `sandman explain commit` as drill-down/raw evidence commands;
  the review output names them as next steps/evidence. Do not change existing
  command contracts.
- Human output renders the eight sections in fixed order with status,
  concise counts/fields, stable reason codes, gaps/truncation warnings, and
  copyable drill-down commands; `--json` emits the exact same
  `client.RevisionComparison` document as the API. Errors use the shared
  JSON envelope and exit codes (usage errors 2, API/not-found 1, success 0).
- Example section flow: `changes` summary → `inputs` binding diff →
  `pipeline` version/plan/image diff → `schema` changes/bounds → `quality`
  outcome/contracts → `cost` assumptions/estimate delta → `promotion`
  assessment + optional destination plan/blocking → `downstream` consumers
  + job/delivery links.

**Dashboard.**

- Add one bounded review surface to the existing Dataset page rather than
  redesigning the console. Recommended: a `review` tab (or an expanded
  Compare tab preserving the existing tab value/query contract) that loads
  the unified endpoint and renders eight Eva cards in fixed order:
  - header/verdict area: base→head revisions, base source, assessment
    classification/productionEligible with reasons/warnings, and (if a
    destination was chosen) a separate destination-applyable badge + blocking
    summary;
  - cards for changes, inputs, pipeline, schema, quality, cost, promotion,
    downstream with `EvaStat`/`EvaStatus`/`EvaTable`/`EvaAlert`;
  - every `unknown`/`not_applicable`, gap, and truncation is visibly
    announced; evidence links open the existing Compare/Lineage/Quality/
    Consumers/Promote tabs with pinned revisions; Promote remains the only
    place that applies, still behind review/confirmation/idempotency/CSRF.
- Preserve all existing tabs, deep links, query state (`prefix`, `sort`,
  `offset`, `limit`, `path`, `rev`, `from`, `to`, `coffset`, `hoffset`), and
  accessibility behavior (tablist roles, labeled controls, live alerts,
  table headers, no unsafe HTML). Extend `web/dataset.js` only for new query
  keys (for example `base`, `destination`) and payload/URL helpers; reuse
  existing Eva components.
- Other views (Job/Pipeline/Flow/etc.) stay unchanged; a future additive
  assessment badge on Dataset overview or Jobs can reuse the same
  `AssessmentSummary` without changing this model.

### 4.4 Incremental implementation boundaries

1. **Backend/API and client — child 16.2.**
   - Add `client/revision_comparison.go`: `RevisionComparisonSchemaVersion`,
     response/query/answer/evidence types, and `Client.RevisionCompare`.
     Reuse existing `client` types for revisions, diffs, assessment, quality,
     cost, impact, and promotion summaries.
   - Add a small read-only assembly layer in the root package (for example
     `revision_compare.go` plus handler wiring in an `api_revision_compare.go`
     or existing dataset page registration): resolve base/head via
     `resolveDatasetRevision`, base via parent/explicit; call
     `lookupProvenanceReadOnly` for both revisions; compute changes from
     `datasetDiff`/changed-files logic; call shared profile schema helper
     with explicit baseline; reuse `datasetQualityForResolved` or a factored
     helper; derive revision cost via a new internal helper reusing
     `estimateUsageCost`/measured-usage aggregation; call `datasetImpact`
     with explicit effective branch; call `buildPromotionPlan` only when a
     destination is supplied; normalize gaps/ordering; register the GET
     route.
   - Factor the per-revision producer/quality/assessment context so one
     comparison request does not repeat promotion provenance/quality checks
     or call its own HTTP endpoints. Preserve all existing endpoints and wire
     contracts exactly.
   - Add focused backend/client tests for representative revisions and
     contract shape; no UI/CLI changes in this step.
2. **CLI — child 16.3.**
   - Add the new revision comparison/explain command(s), rendering, help
     registry entries, and JSON passthrough; keep the existing `diff`/
     `lineage`/`impact`/`promote` commands and examples intact. Update the
     checked-in CLI help baseline only as part of intentional command-surface
     changes.
3. **Dashboard — child 16.4.**
   - Add the review tab/cards and minimal query helpers in
     `web/views/Dataset.js`/`web/dataset.js`; reuse existing Eva components
     and tabs for drill-down; preserve existing behavior/deep links and
     accessibility tests.
4. **Deterministic tests and parity — child 16.5.**
   - Add fixtures for every Q1–Q8 answer, baseline/parent/explicit base,
     external/connector commits, multiple producers, deleted job/retained
     assessment/disposition, missing manifest/quality/usage, truncated
     profile/jobs, cost unavailable, branch-versus-commit impact, and
     destination policy/override separation. Assert byte-for-byte determinism
     of repeated comparisons over unchanged state, ordering of arrays/reasons/
     gaps, no secret leakage, and parity among API JSON, CLI JSON/human, and
     dashboard-consumed values (including assessment classification/reasons).
5. **Documentation — child 16.6.**
   - Add the user/operator workflow guide and link it from `docs/README.md`
     and the existing dataset analysis/exploration/promotion/assessment
     guides; update JSON contract/reference docs. Do this after behavior is
     fixed so examples match observed outputs.

### 4.5 Risks and residuals

| Risk | Impact | Mitigation / boundary |
| --- | --- | --- |
| Duplicate derivation drift | Unified compare and existing surfaces (quality, impact, promotion, assessment) give different answers for the same evidence. | Reuse/extract shared per-revision helpers; parity tests against existing endpoints/assessment/promotion for representative and edge fixtures; no second classifier/formula/graph rule. |
| Non-deterministic ordering/output | Repeated comparisons differ; tests become flaky; UI jumps. | Fixed struct/array order, sorted gaps/reasons/evidence, no wall-clock fields, deterministic query encoding and map-free serialization; byte-compare tests. |
| Heavy or unbounded work | Comparison becomes slower than individual tabs or scans historical jobs. | Use reverse provenance index rather than job scans; one view/provenance/quality/impact computation per request; honor `jobsLimit`/profile budgets/producer caps; never call full promotion plan when destination is absent; surface `truncated`/gaps. |
| Branch-versus-commit impact mismatch | Same commit compared via commit id vs branch matches different consumers; evidence links change meaning. | Keep explicit effective branch metadata in impact comparison/evidence; extend shared impact helper with explicit branch without changing existing endpoint contract; tests for branch/commit resolution. |
| Eligibility confusion (assessment vs promotion) | Operators read `productionEligible` as destination-applyable or turn external/blocked revisions green. | Display two labeled verdicts; destination `applyable` only from promotion plan; fail closed on unavailable/tampered/truncated evidence; preserve `external_unassessed`, disposition, and override semantics. |
| Provenance/assessment parity | Reverse provenance and explain/job/promotion aggregate producers differently (scan bounds, deleted jobs, multi-producer). | Derive comparison assessment from provenance producer membership + persisted/legacy assessment and disposition rules; add parity tests; never use 2000-job scan as authority. |
| Evidence loss shown as zero/pass | Missing usage, quality, contracts, manifests, or schema coverage could look like zero cost/unchanged/passed. | Explicit availability/reasons/gaps on every section; `unknown`/`not_applicable` states; no fabricated zeros; preserve existing reason/gap codes. |
| Schema/cost overclaiming | Tabular CSV/TSV profile or estimates treated as full dataset schema/invoices. | State coverage/bounds and CSV/TSV scope; attach cost caveats/assumptions; keep contract drift separate; link raw evidence. |
| UI/regression complexity | New surface breaks existing tabs, auth, accessibility, or deep links. | Additive bounded tab/cards only; reuse Eva components and existing tabs for drilldown; preserve query state and accessibility tests; no browser writes beyond existing promotion apply. |
| Documentation drift | New model/primary UX diverges from existing docs and policy guards. | Implement docs in 16.6 after behavior stabilizes; update docs/README links and contract references; run link/anchor and lifecycle policy checks. |

**Deliberate non-goals / residuals.**

- No line-level text diff, row-level tabular content diff, semantic rename
  detection, or full pipeline YAML diff reconstruction.
- No cross-repo revision comparison or promotion expansion; `/datasets/diff`
  remains the arbitrary diff surface, and promotion stays same-repo branch
  CAS.
- No new persisted comparison snapshot/history, no new derived index, and no
  cost target API/CLI expansion; revision cost aggregation is internal to the
  comparison model unless a separate cost-target extension is later approved.
- No provider invoice/pricing, currency conversion, multi-month storage
  projection, or GPU kernel-utilization claims.
- No dashboard redesign, new authentication/RBAC semantics, or status/deep-
  check contract changes; deep-check validation of assessments remains the
  documented residual tracked separately.
- The audit checklist itself is not checked into this repository; the eight
  question labels above are the working mapping derived from the epic/child
  task descriptions and are the contract the implementation should satisfy.

## 5. Verification of this report

- Markdown relative links/anchors were checked with
  `scripts/check-markdown-links.sh --root /tmp/sandman-fifth-g161`.
- The static lifecycle/documentation policy gate was checked with
  `scripts/check-lifecycle-docs-policy.sh --static-only`.
- Generated Python cache directories were removed after verification.
