# Revision comparison and promotion assessment

Status: Stable — operator guide for comparing dataset revisions, reading the
unified review, and using it before promotion.

Revision comparison answers one question in one deterministic, read-only
document: how does a head revision differ from a base revision across file
changes, input causes, pipeline identity, schema, quality/contracts, cost,
promotion suitability, and downstream impact? The same result is available
from `sandman compare <base> <head>`, `sandman explain revision <repo@rev>`,
the dataset page's Compare tab, and `GET /api/v1/datasets/compare`.

Nothing in the comparison path mutates state. It never creates a commit,
branch, job, manifest, evaluation, delivery, or promotion record, and it
never reserves an idempotency key or writes an audit manifest. The contract
is fixed by
[revision-comparison-contracts.md](../reference/revision-comparison-contracts.md);
the promotion, assessment, analysis, and browser surfaces it reuses are in
[promotion.md](promotion.md),
[revision-assessment.md](revision-assessment.md),
[dataset-analysis.md](dataset-analysis.md), and
[dataset-exploration.md](dataset-exploration.md).

## Choose a surface

| Surface | Best for | Notes |
| --- | --- | --- |
| `sandman compare <base> <head>` | Reviewing two explicit revisions in one repository. | Deterministic document; human output and `--json` are the same value. |
| `sandman explain revision <repo@rev>` | Reviewing one revision against its resolved parent. | If the revision has no parent, `base` is explicit `null` and `baseSource` is `"none"`. |
| Dataset page **Compare** tab | Interactive review of a revision or base/head pair. | Renders the same eight answers as review cards and keeps the changed-files table. No bounds or cost-assumption controls. |
| `GET /api/v1/datasets/compare` | Automation and scripting. | Same document; supports explicit bounds and shared cost assumptions. |
| `sandman diff`, `GET /api/v1/datasets/changed-files`, `sandman lineage`, `sandman trace`, `sandman impact`, `sandman explain commit`, `sandman job inspect`, `sandman promote plan` | Drill-down and review of one underlying surface. | Evidence entries in a comparison link to these authoritative read APIs. |

`sandman dashboard` is the node/container terminal dashboard; it is not the
revision comparison view. The comparison UI is the dataset page Compare tab
in the Sandman Console.

## Compare revisions

### CLI

```sh
sandman compare data@v1 data@staging
sandman compare data@v1 data@staging --destination data@prod --json

sandman explain revision data@staging
sandman explain revision data@staging --destination data@prod --json
```

Each revision argument uses the shared `<repo@rev>` form (a plain `<repo>`
means its `master` branch). Resolution precedence is 16-hex commit id, then
branch head, then scoped `<repo>@<rev>` tag, then global `<rev>` tag; a
commit-id-shaped ref never falls back to a branch. See
[dataset-analysis.md](dataset-analysis.md#revision-references). Both the base
and head of a comparison must be in the same repository. `compare` accepts an
explicit base; `explain revision` omits the base so the head commit's parent
is resolved.

`--destination` accepts a same-repository promotion destination
(`<repo>@<branch>` or a bare branch). A bare branch is canonicalized against
the head repository. For a cross-repository comparison or base, the CLI
refuses the comparison; use `sandman diff` instead.

Shared flags:

| Flag | Meaning |
| --- | --- |
| `--destination <repo@branch\|branch>` | Include the compact destination promotion-plan projection in the `promotion` and `downstream` answers. |
| `--jobs-limit <n>` | Producer-list and impact job bound. `0` uses the server default (`100`); server maximum `1000`. |
| `--max-files <n>` | Per-side tabular profiling file bound. `0` uses the default (`50`); maximum `200`. |
| `--max-rows <n>` | Per-side rows sampled per tabular file. `0` uses the default (`500`); maximum `5000`. |
| `--max-bytes <n>` | Per-side profiling byte bound. `0` uses the default (`1048576`); maximum `8388608`. |
| `--record-path <path>`, `--record-key <column>` | Optional additive bounded keyed CSV record comparison for one explicit file path in both revisions and one exact header column; both are required together. Omitted leaves the JSON document unchanged. |
| `--record-max-rows <n>`, `--record-max-bytes <n>`, `--record-max-changes <n>` | Per-side record comparison bounds; `0` uses server defaults (1000 rows, 1 MiB, 50 listed changes), clamped to 5000, 4 MiB, and 200. Require `--record-path` and `--record-key`. |
| `--currency`, `--electricity-per-kwh`, `--cpu-hour`, `--gpu-hour`, `--storage-gb-month`, `--watts-per-cpu`, `--watts-per-gpu`, `--base-watts` | Shared cost assumptions, applied once to both sides. See [cost-estimates.md](../reference/cost-estimates.md#query-interface). |
| `--json` | Emit the exact `client.RevisionComparison` document (`schemaVersion: 1`). |

Human output prints the base/head, `complete`/`truncated`/gap count, effective
bounds, base/head assessment summaries, the eight answers in fixed order with
statuses, reasons, gaps, evidence targets, and a `next steps` block with
pinned drill-down commands. `--json` emits the same document the API returns,
with no extra human wrapping.

### Dashboard

Open the dataset page Compare tab with hash query state:

```text
http://<daemon-host>:<port>/#/datasets/<repo>/<ref>/compare
http://<daemon-host>:<port>/#/datasets/data/staging/compare?from=v1&to=staging&destination=data%40prod
```

- `from` is the base ref; blank means the resolved parent (for
  `explain revision`-style review). `to` defaults to the page revision's
  resolved commit. `destination` is the optional promotion destination.
  `coffset` preserves changed-files pagination.
- The tab requests the unified comparison and the legacy
  changed-files/diff view in parallel. When the unified endpoint is
  available, the **revision review** header and eight answer cards render the
  fixed-order comparison: changes, provenance/inputs, pipeline identity,
  schema, quality, cost, promotion eligibility, and downstream impact. Each
  card shows status, completeness/truncation, reasons, gaps, and evidence
  links. The changed-files table remains below for path-level browsing and
  opens Preview at the selected path/revision.
- If an older daemon does not serve `/api/v1/datasets/compare`, the page
  shows a warning and falls back to the legacy changed-files/diff view. If
  the legacy view fails but the unified document is available, the review
  cards remain usable and the changed-file list shows an alert.
- The Compare form sends only `repo`, `ref`, optional `base`, and optional
  `destination`. It does not expose comparison bounds or cost-assumption
  overrides; those use the CLI or API.
- The page is read-only. Promotion apply remains on the guarded Promote tab
  and CLI; the destination plan on the Compare tab is a review projection,
  not an apply authorization. Authentication applies as for every dataset
  page read; route-level permission checks for dataset-page routes remain
  partial ([feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)).

![Sandman Console Compare tab showing the revision review, changes, and provenance cards for two dataset revisions](../assets/screenshots/console-compare-revisions.png)

### API and client

```text
GET /api/v1/datasets/compare?repo=<head-repo>&ref=<head-ref>
    [&base=<same-repo-ref-or-repo@ref>]
    [&destination=<same-repo-branch-or-repo@branch>]
    [&jobsLimit=<n>&maxFiles=<n>&maxRows=<n>&maxBytes=<n>]
    [&recordPath=<path>&recordKey=<column>
     &recordMaxRows=<n>&recordMaxBytes=<n>&recordMaxChanges=<n>]
    [&currency=<label>&electricityPerKWh=<n>&cpuHour=<n>&gpuHour=<n>
     &storageGBMonth=<n>&wattsPerCPU=<n>&wattsPerGPU=<n>&baseWatts=<n>]
```

`base` is optional. Omitted, the head commit's parent resolves the base
(`baseSource: "parent"`); with no parent and no explicit base, `base` is
explicit JSON `null` and `baseSource: "none"`. `baseSource` is `"explicit"`
when a base was supplied.

Bounds follow the shared convention: `0` selects the server default, values
above the maximum are clamped, and negative/non-integers are HTTP `400`.
Effective values are echoed in `bounds`. The Go client method
`client.Client.RevisionCompare(client.RevisionComparisonQuery)` issues the
same GET; a zero bound is omitted so server defaults apply. Malformed refs,
cross-repository bases/destinations, invalid cost assumptions, a
`recordPath`/`recordKey` pair missing one half, and invalid record paths are
`400`. Missing repositories or revisions are `404`; an unresolvable
destination returns the promotion builder's structured refusal status/code
(for example `destination_branch_not_found`). Record content/bound
conditions (for example a missing key column or duplicate keys) return `200`
with an explicit incomplete `recordDiff` rather than failing the comparison.

## Read the document

Top-level fields:

| Field | Meaning |
| --- | --- |
| `schemaVersion` | `1`. |
| `base`, `head` | Resolved revision objects (`repo`, `ref`, `kind`, `commit`, optional `branch`/`tag`). `base` is explicit `null` when absent. |
| `baseSource` | `"parent"`, `"explicit"`, or `"none"`. |
| `bounds` | Effective `jobsLimit`, `maxFiles`, `maxRows`, `maxBytes`. |
| `assessment` | Base/head revision-level `AssessmentSummary` objects (`base` may be `null`). |
| `answers` | Eight answers in fixed order: `whatChanged`, `inputs`, `pipeline`, `schema`, `quality`, `cost`, `promotion`, `downstream`. |
| `gaps` | Sorted, deduplicated union of all answer-level `DatasetGap` entries (`{code, subject, message}`). |
| `truncated` | True when any answer was truncated. |
| `complete` | True only when `gaps` is empty and `truncated` is false. |

Arrays are always arrays (never JSON `null`); only explicitly nullable fields
such as `base`, `rollbackRevision`, and optional evidence references are
`null` when absent. No wall-clock timestamp is included, so repeated
comparisons over unchanged state are byte-identical.

Every answer embeds the same envelope:

| Field | Meaning |
| --- | --- |
| `status` | Closed answer status (below). |
| `reasons[]` | Sorted, deduplicated `{code, message}` explanations for material differences and for `unknown`/`not_applicable`. |
| `evidence[]` | Sorted `{kind, id, target}` references to authoritative read APIs with pinned immutable identifiers and deterministic query encoding. |
| `gaps[]` | Missing, unreadable, mismatched, or truncated evidence for this answer. |
| `truncated` | True when a list or budget in this answer was cut. |
| `complete` | True only when this answer's `gaps` is empty and it is not truncated. |

Status vocabulary is closed:

- `changed` / `unchanged` — the question was comparable and differs/does not
  differ.
- `unknown` — required evidence is missing, unreadable, mismatched, or
  truncated. It is never a pass, an unchanged result, or a zero cost.
- `not_applicable` — the question does not apply (for example no base, no
  producers, no tabular files, or no quality/contract evidence). Read the
  `reasons[]` entry for why.
- Promotion uses `eligible`, `blocked`, `unknown`, or `not_applicable`.
- Downstream uses `affected`, `none`, or `unknown`.

`complete: true` means the bounded review had no observed gaps or truncation;
it does not mean the revision is safe to promote. Always read the
`promotion` status, assessment, quality, and destination plan separately.
Conversely, `unknown` or `not_applicable` answers are not failures by
themselves: fix or re-scope the evidence, and never treat them as passing.

Top-level `assessment.base` and `assessment.head` use the existing
`AssessmentSummary` vocabulary: `available`, `origin` (`persisted`,
`legacy_derived`, `absent`, or `external`), `persisted`, optional persisted
`id`/`assessmentHash`, `rulesVersion`, `classification`,
`productionEligible`, `reasons[]`, and `warnings[]`. A missing, unreadable,
tampered, or subject-mismatched persisted record fails closed as
`available: false`, `origin: "absent"`, `classification: "unverified"`, and
`productionEligible: false`; it is never silently replaced by a derived
decision. See [revision-assessment.md](revision-assessment.md).

### Changes — `whatChanged`

- Reuses the diff summary over the full base/head diff: `added`, `modified`,
  `deleted`, `unchanged`, `totalChanges`, and byte totals.
- `renameDetection` is always `"none"`: a rename is a delete plus an add.
- No path-level change list is embedded. Use the `diff` and `changed-files`
  evidence targets (`sandman diff`, `GET /api/v1/datasets/diff`,
  `GET /api/v1/datasets/changed-files`) for paths, sizes, and hashes.
- Optional `recordDiff` is present only when the comparison explicitly
  requested `recordPath` and `recordKey`. It compares one small keyed CSV
  file under row/byte/column bounds and reports added/removed/modified
  records, largest changes (most changed columns, then key), and explicit
  incomplete reasons; incomplete record evidence adds a
  `record_diff_incomplete` gap while the file-level `whatChanged` status is
  unchanged. See
  [dataset analysis](dataset-analysis.md#bounded-keyed-csv-record-comparison-recorddiff)
  for bounds, duplicate/missing-key semantics, and non-goals.
- Status is `changed` or `unchanged`; `unknown` when the diff view is
  unavailable (`view_unavailable`); `not_applicable` with no base.

### Inputs — `inputs`

- Per-side `producers[]` (`origin` `job` or `connector`, optional job id,
  pipeline/version/spec commit, state, manifest id/availability,
  `sourceCommitments[]`, and `inputCommits[]`) plus the side's
  `inputCommits[]`.
- Aligned `changes[]` compare input commitments by pipeline plus commitment
  identity (kind, connector, repo, branch, key, name, path) and occurrence
  ordinal. Each records `added`, `removed`, `changed`, or `unchanged`, with
  `base`/`head` commitments and `changedFields[]`. Producer-presence changes
  appear as `kind: "producer"` rows with no binding payload.
- `changedCommits[]` is the set difference of input commits; `missingCommits[]`
  lists referenced commits absent from the store.
- Status is `changed`/`unchanged`; `unknown` when input evidence is incomplete
  or truncated (`provenance_unavailable`, `missing_producer_job`,
  `job_record_unreadable`, `commit_record_missing`,
  `commit_provenance_incomplete`, `missing_input_commit`,
  `missing_input_bindings`, `producer_jobs_truncated`); `not_applicable` with
  no base or no producers on either side.
- `--jobs-limit` bounds the producer list; truncation adds
  `producer_jobs_truncated` and sets `truncated`.

### Pipeline identity — `pipeline`

- Per-side producer identity rows compare a fixed ordered field set:
  `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `specCommit`,
  `pipelineVersionAvailable`/`pipelineVersionDigest`, `executionPlanHash`/
  `executionPlanAvailable`/`executionPlanMode`, `executionIdentityKey`,
  `image`/`imageDigest`, `manifestId`/`manifestAvailable`/`manifestDigest`,
  `transformHash`, and `worker`/`workerKind`/`workerLabels`.
- `changes[]` aligns producers and reports `added`/`removed`/`changed`/
  `unchanged` with the ordered `fields[]` comparisons and `changedFields[]`.
- Status is `changed`/`unchanged`; `unknown` when producer, pipeline-version,
  manifest, or execution-plan evidence is missing or truncated
  (`provenance_unavailable`, `commit_record_missing`,
  `commit_provenance_incomplete`, `missing_producer_job`,
  `job_record_unreadable`, `pipeline_version_unavailable`, `manifest_missing`,
  `execution_plan_missing`, `producer_output_mismatch`,
  `producer_jobs_truncated`); `not_applicable` with no base or no producers.
- This answer compares revision identity, not job reproducibility. Use
  `sandman job compare` for two jobs' manifests and lineage.

### Schema — `schema`

- `scope` is always `"csv_tsv_only"`. Per side carries bounded profile
  summary (`totalFiles`, `totalBytes`, `tabularFiles`, `filesProfiled`,
  `bytesRead`), sorted format distribution, and the effective limits.
- `delta` compares the explicit base profile with the head profile:
  `schemaChanges[]` (using the profile schema-change kinds `added_file`,
  `removed_file`, `added_column`, `removed_column`, and `type_changed`),
  format file/byte deltas, and total/tabular/file-profiled deltas.
- Non-CSV/TSV formats are counted in `formats` but are not schema-profiled.
  Contract drift is reported in `quality`, never merged into schema changes.
- Status is `changed`/`unchanged`; `unknown` on budget, read, parse, or
  comparison gaps or truncation (`view_unavailable`, `budget_files`,
  `budget_bytes`, `file_unreadable`, `file_parse_error`,
  `schema_comparison_incomplete`); `not_applicable` when there is no base or
  neither revision has CSV/TSV files.
- Bounds apply per side; when a budget stops profiling, read the gaps and
  raise `--max-files`/`--max-rows`/`--max-bytes` within the caps or use
  `GET /api/v1/datasets/profile` directly. See
  [dataset-profiling.md](../reference/dataset-profiling.md).

### Quality — `quality`

- Per-side existing `DatasetQuality` documents (outcome, producer quality
  entries, contract bindings and evaluations, gaps).
- `delta` reports `outcomeChanged`, base/head outcomes, aligned producer
  quality state/check-count changes, aligned contract evaluation
  outcome/finding changes, and net `findingsDelta` counts
  (`breaking`/`warning`/`info`).
- Quality and contract drift are authoritative here. Missing,
  wrong-revision, hash-mismatched, or truncated evidence remains
  `unavailable`/`unknown` with explicit gaps; it is never converted to
  `passed` or `unchanged`.
- Status is `changed`/`unchanged`; `unknown` when either side is unavailable
  or incomplete (`quality_unavailable`, quality-side gaps, truncation);
  `not_applicable` with no base or when neither side has quality policy or
  contract evidence.
- Evidence targets include `/api/v1/datasets/quality`, per-job
  `/api/v1/jobs/{id}/quality`, and full
  `/api/v1/contracts/evaluations/{id}` documents. See
  [dataset-contracts.md](dataset-contracts.md) and
  [quality-gates.md](../reference/quality-gates.md).

### Cost — `cost`

- One shared `assumptions` object echoes the effective values, `source`
  (`configured`, `mixed`, or `default`), and sorted `defaulted` fields;
  `notes[]` carries the fixed estimate caveats. The same assumptions apply to
  both sides. See [cost-estimates.md](../reference/cost-estimates.md).
- Per side carries bounded producer job `items[]` (sorted, capped at 1000 with
  truncation), aggregate `measuredUsage`, aggregate `estimate`, sorted
  `missingUsageJobs[]`, explicit `unavailableProducers[]`, and
  `complete`/`truncated`. Connectors have no job usage and are listed as
  `connector_usage_not_applicable`; they are never fabricated as zero cost.
- `delta` is head minus base using the existing cost comparison: total and
  component deltas each carry `available` and a `reason` when unavailable.
  `delta.measuredUsage` is available only when both sides are complete;
  otherwise it is unavailable with a reason (`no_base`, `left_unavailable`,
  `right_unavailable`, or `both_unavailable`).
- Status is `changed`/`unchanged`; `unknown` when usage or estimates are
  missing or incomplete (`provenance_unavailable`, `job_record_missing`,
  `no_usage_document`, `cost_estimate_unavailable`,
  `connector_usage_not_applicable`, `producer_job_unavailable`,
  `cost_producers_truncated`, `cost_items_truncated`); `not_applicable` with
  no base or no producing jobs.
- Cost is an estimate from measured usage and recorded assumptions, not an
  invoice. No `generatedAt` timestamp is emitted.

### Promotion suitability — `promotion`

- `status` is the **head revision assessment verdict**, independent of any
  destination: `eligible` when the assessment is `production_ready` and
  `productionEligible`; `blocked` when the assessment is ineligible;
  `unknown` when assessment evidence is unavailable or truncated;
  `not_applicable` when the head is external/unassessed.
- `headClassification` and `headProductionEligible` mirror the head
  assessment decision. `assessment` carries base/head summaries, and
  `assessmentChanges[]` lists changed fields (`available`, `classification`,
  `origin`, `productionEligible`, `reasons`) with base/head values when both
  sides have assessment summaries.
- Classification precedence is `unverified → quality_rejected →
  execution_failed → no_output → not_published → production_ready`; an
  external/manual revision has no job assessment and is `external` with
  `productionEligible: false` and reason `external_unassessed`. See
  [revision-assessment.md](revision-assessment.md#classification-precedence).
- An optional `destination` projection is built by the existing promotion
  plan builder using destination policy defaults and no override. It carries
  `ref`, `repo`, `branch`, `destinationPolicySource`, `validationPolicy`,
  `allowEmpty`, `expectedDestinationHead`, `resultRevision`,
  `rollbackRevision` (nullable), `noChanges`, `planHash`, `applyable`,
  `blocking[]`, `warnings[]`, `validation` (policy, outcome, revision,
  `checks[]`, overridden), `delivery` (key, existing, existingState, notify,
  action, reason), and `downstreamSummary`.
- **Revision eligibility and destination applyability are separate.**
  `applyable` reflects destination-specific policy and validation checks
  (for example `source_empty`, under-`require` failed/unavailable validation,
  or producer ineligibility). A `blocked` or `unknown` head can still have an
  applyable plan under an explicit advisory policy or audited override in the
  full promotion flow, but the comparison destination projection itself
  applies no override and accepts no `validationPolicy`/`allowEmpty`/override
  options. Use `sandman promote plan` for those options and for the full plan.
- `promotion` gaps include `assessment_unavailable` when head/base assessment
  evidence cannot be loaded. Missing or tampered evidence is never converted
  into eligibility. Managed output promotion eligibility also requires valid
  durable producer disposition evidence; deleting a producer job, manifest,
  commit, or disposition record never improves eligibility. See
  [promotion.md](promotion.md) and
  [correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention).

### Downstream impact — `downstream`

- The head and optional base sides carry the impact derivation: explicit
  `effectiveBranch` used for repository+branch matching, `summary` (direct,
  downstream, total, stopped, blocked, affected jobs), bounded
  `affectedPipelines[]`, `affectedBranches[]`, `warnings[]`, and
  `truncated`.
- `delta` reports added/removed/retained pipeline and branch sets,
  `affectedJobsDelta`, `sameEffectiveBranch`, and `staticPipelineSetsEqual`.
  When base and head share an effective branch, a deterministic `note` and
  `branch_scoped_consumer_matching` reason explain that identical pipeline
  sets on the same branch can still consume different revision commits.
- An optional `destination` summary references the promotion plan's
  downstream summary and delivery preview (`repo`, `branch`, `summary`,
  `deliveryAction`, `deliveryReason`, `notify`); it is never recomputed here.
- Status is `affected` when the head has affected pipelines, `none` when it
  has none, and `unknown` when impact is unavailable, truncated, or has gaps
  (`impact_unavailable`, `impact_jobs_truncated`,
  `incomplete_pipeline_definition`).
- The impact graph is derived from stored pipeline definitions; a pipeline
  with no stored input definition is skipped with an explicit warning/gap.
  Use `sandman impact` and `GET /api/v1/datasets/consumers` for the full
  side view. See [dataset-analysis.md](dataset-analysis.md#sandman-impact).

## Evidence, gaps, and fail-closed behavior

`evidence[]` entries use a closed `kind` set — `diff`, `changed-files`,
`lineage`, `trace`, `provenance`, `profile`, `quality`,
`contract-evaluation`, `impact`, `consumers`, `promotion-plan`, `job`,
`job-quality`, `manifest`, `usage`, `cost-estimate` — with a pinned
immutable `id` (commit, job, evaluation, or plan hash) and a relative API
`target` with deterministic query encoding. Targets are read-only API paths;
`promotion-plan` targets `/api/v1/promotions/plan`, which is a read-only
preview despite using POST. Configured daemon authentication applies to
these reads.

`gaps[]` entries are `{code, subject, message}` and are sorted/deduplicated
into the top level. Common codes and where they appear:

| Area | Example gap codes |
| --- | --- |
| Changes | `view_unavailable` |
| Inputs / provenance | `provenance_unavailable`, `missing_producer_job`, `job_record_unreadable`, `commit_record_missing`, `commit_record_unreadable`, `commit_provenance_incomplete`, `missing_input_bindings`, `missing_input_commit`, `producer_jobs_truncated` |
| Pipeline | `pipeline_version_unavailable`, `manifest_missing`, `execution_plan_missing`, `producer_output_mismatch`, plus producer/commit gaps above |
| Schema | `budget_files`, `budget_bytes`, `file_unreadable`, `file_parse_error`, `schema_comparison_incomplete` |
| Quality | `quality_unavailable` and the side document's explicit quality/contract gaps |
| Cost | `connector_usage_not_applicable`, `producer_job_unavailable`, `job_record_missing`, `no_usage_document`, `cost_estimate_unavailable`, `cost_producers_truncated`, `cost_items_truncated` |
| Promotion | `assessment_unavailable` |
| Downstream | `impact_unavailable`, `impact_jobs_truncated`, `incomplete_pipeline_definition` |

Fail-closed rules to rely on:

- Missing, unreadable, wrong-revision, hash-mismatched, or truncated
  evidence is reported as `unknown`/unavailable with gaps; it is never
  reported as `unchanged`, `passed`, or zero cost.
- A truncated producer list, profile budget, impact job list, or cost item
  list sets `truncated` and makes the answer incomplete. Increase a bound
  within its cap or drill into the referenced endpoint.
- Assessment evidence is fail-closed. A referenced persisted assessment that
  is unreadable, tampered, or subject-mismatched is `absent`/`unverified`,
  never replaced by a derived decision. External/manual revisions are
  `external` and not production-eligible without explicit promotion policy.
- Promotion's read-only legacy assessment derivation is intentionally narrow
  (it does not invent gaps for archived pipeline versions or execution
  plans), so a legacy producer can appear `production_ready` in promotion
  while the full legacy derivation in `explain` reports `unverified`
  (`pipeline_version_unavailable`). Persisted assessments are authoritative.
  Deep-check validation of assessment hashes/identity remains pending; do not
  treat deep check as assessment verification.
- Deleting a producer job, commit, manifest, or disposition record is not a
  remediation: managed output eligibility remains fail-closed and can only
  gain blocking reasons after deletion. Only a new valid revision (or an
  authorized audited override through the promotion flow) changes the
  outcome.

## Use comparison before promotion

1. **Compare the candidate with its base and the intended destination.**

   ```sh
   sandman compare data@v1 data@staging --destination data@prod --json
   ```

   For a parent-based review, run `sandman explain revision data@staging
   --destination data@prod --json`. The Compare tab in the Sandman Console gives
   the same review interactively.

2. **Check completeness first.** Read top-level `complete`, `truncated`, and
   `gaps[]`. Resolve gaps with the evidence targets or a targeted drill-down
   before relying on a status. A `changed` answer with `unknown` siblings is
   not a complete review.

3. **Read the eight answers in order.** Use `inputs` and `pipeline` to
   explain why the revision differs, `schema` and `quality` to check data and
   contract impact, `cost` for measured-usage and estimate deltas, and
   `downstream` for consumers and delivery impact. Treat `unknown` as
   unresolved rather than clean.

4. **Check revision eligibility.** Confirm
   `answers.promotion.status` is `eligible`,
   `headProductionEligible` is true, and the head assessment has no
   blocking reasons you do not understand. Read `assessmentChanges` to see
   what changed from base. Follow the revision assessment and producer
   disposition links for blocking codes.

5. **Check destination applyability separately.** When `--destination` is
   supplied, read `answers.promotion.destination`: `applyable`, `blocking`,
   `warnings`, `validation` (policy/outcome/checks/overridden), `delivery`
   preview, `downstreamSummary`, `expectedDestinationHead`,
   `resultRevision`, `rollbackRevision`, and `planHash`. If you need
   explicit `require`/`advisory`, `allowEmpty`, an audited override, or the
   full plan diff and provenance, preview with:

   ```sh
   sandman promote plan data@staging --to data@prod --json
   ```

   A fresh plan is authoritative for apply pins; the comparison destination
   projection is a compact review projection.

6. **Resolve blockers before applying.** For failed or unavailable quality,
   contract, provenance, producer, or disposition evidence, produce a new
   revision with the required evidence rather than deleting evidence or
   bypassing checks. An audited override (`{actor, reason}`) is a recovery
   path, not a fix; it requires destination policy authorization and is
   recorded in the plan and audit manifest. Do not use advisory or override
   merely to make a stale or incomplete review appear applyable.

7. **Re-run the comparison after any change.** State advances: a new run,
   rebase, branch head move, or policy change can change the assessment,
   destination head, validation checks, delivery preview, and downstream
   impact. Do not reuse an old comparison or plan hash.

8. **Preview and apply through the guarded promotion flow.** Review the fresh
   `promote plan` output, then apply with the reviewed pins and one
   idempotency key:

   ```sh
   sandman promote apply data@<source-commit> --to data@prod \
     --expect-head <expectedDestinationHead> \
     --expect-source <sourceCommit> \
     --expect-plan <planHash> \
     --idempotency-key <32-hex-key> \
     --json
   ```

   Apply re-plans server-side from live state, verifies the expected
   destination head/source/plan pins, enforces validation and eligibility
   policy, and records the immutable audit manifest. A no-op (`source ==
   destination head`) returns `noop` without moving the branch or triggering
   delivery. Keep the same idempotency key for retries after an ambiguous
   connection failure; never generate a second key automatically. Recover by
   `sandman promote inspect <promotion-id>` or the by-key API.

9. **Verify and roll back safely if needed.** Inspect the result with
   `sandman promote inspect` / `sandman promote list`. If a rollback is
   required, preview it first:

   ```sh
   sandman promote rollback data@prod --dry-run
   ```

   Rollback restores the recorded prior revision and never notifies or
   replays downstream by default; choose a downstream policy
   (`none`/`recompute`/`restore`) only with its tradeoffs in view. See
   [promotion.md](promotion.md) and
   [rollback-runbook.md](../operations/rollback-runbook.md).

## Worked examples

The values below are illustrative; exact commits, job ids, amounts, and
matching evidence depend on live state.

### Example: eligible candidate with an applyable destination plan

```sh
sandman compare data@v1 data@staging --destination data@prod --json \
  | jq '{
      complete,
      truncated,
      gaps,
      promotion: .answers.promotion.status,
      headEligible: .answers.promotion.headProductionEligible,
      applyable: .answers.promotion.destination.applyable,
      blocking: .answers.promotion.destination.blocking,
      schema: .answers.schema.status,
      quality: .answers.quality.delta,
      costDelta: .answers.cost.delta.total
    }'
```

Abridged response:

```json
{
  "complete": true,
  "truncated": false,
  "gaps": [],
  "promotion": "eligible",
  "headEligible": true,
  "applyable": true,
  "blocking": [],
  "schema": "changed",
  "quality": {
    "outcomeChanged": false,
    "baseOutcome": "passed",
    "headOutcome": "passed",
    "producerChanges": [],
    "contractChanges": [],
    "findingsDelta": {
      "breaking": 0,
      "warning": 0,
      "info": 0
    }
  },
  "costDelta": {
    "available": true,
    "amount": 0.42
  }
}
```

Read this as: the bounded review is complete, the head assessment is
production-eligible, the destination policy preview is applyable with no
blocking entries, quality did not regress, and schema/cost changes are
described in their cards. Proceed to a fresh `sandman promote plan` for the
authoritative plan and apply pins. If `schema` is `changed`, inspect the
`delta.schemaChanges` and follow the `profile` evidence target before
accepting the change.

### Example: blocked head with a failed quality gate

```sh
sandman explain revision data@staging --destination data@prod --json \
  | jq '{
      complete,
      gaps,
      promotion: .answers.promotion
        | {status, headClassification, headProductionEligible,
           assessmentChanges,
           applyable: .destination.applyable,
           blocking: .destination.blocking},
      quality: .answers.quality
        | {status, delta: {outcomeChanged: .delta.outcomeChanged,
                           baseOutcome: .delta.baseOutcome,
                           headOutcome: .delta.headOutcome,
                           findingsDelta: .delta.findingsDelta}}
    }'
```

Abridged response (optional fields omitted):

```json
{
  "complete": true,
  "gaps": [],
  "promotion": {
    "status": "blocked",
    "headClassification": "quality_rejected",
    "headProductionEligible": false,
    "assessmentChanges": [
      {
        "field": "classification",
        "base": "production_ready",
        "head": "quality_rejected"
      },
      {
        "field": "productionEligible",
        "base": "true",
        "head": "false"
      }
    ],
    "applyable": false,
    "blocking": [
      {
        "code": "validation_failed",
        "message": "required validation checks failed",
        "checkIds": ["producer:job-head"],
        "producerJobId": "job-head"
      }
    ]
  },
  "quality": {
    "status": "changed",
    "delta": {
      "outcomeChanged": true,
      "baseOutcome": "passed",
      "headOutcome": "failed",
      "findingsDelta": {
        "breaking": 1,
        "warning": 0,
        "info": 0
      }
    }
  }
}
```

This is `complete: true` and still not promotable: the review completed and
the evidence says the revision is blocked. Drill down with
`sandman explain commit <head-commit>`, `sandman job inspect <job-id>`,
`sandman explain job <job-id>`, and the job quality report evidence target.
Produce a new revision with corrected input or transform and passing quality
evidence, then compare again. Do not delete the failed producer or its
evidence to make the check disappear; managed eligibility remains fail-closed
and deletion cannot improve it.

### Example: missing evidence is `unknown`, not a pass

```sh
sandman compare data@master data@staging --destination data@prod --json \
  | jq '{
      complete,
      truncated,
      gaps,
      promotion: .answers.promotion.status,
      applyable: .answers.promotion.destination.applyable
    }'
```

With a head assessment record that cannot be loaded, an abridged result is:

```json
{
  "complete": false,
  "truncated": false,
  "gaps": [
    {
      "code": "assessment_unavailable",
      "subject": "0123456789abcdef",
      "message": "head revision assessment evidence is unavailable"
    }
  ],
  "promotion": "unknown",
  "applyable": false
}
```

Under the default `require` policy the destination plan is not applyable
(`validation_unavailable`); if the destination environment policy is
`advisory`, `applyable` may report true with `validation.overridden: true`.
Either way the revision verdict stays `unknown`, and the gap must be resolved
before treating the review as clean. Use the evidence target and
`GET /api/v1/datasets/quality`, `sandman explain commit`, or `sandman doctor`
to find the missing evidence; do not assume the revision is eligible because
the comparison returned a document.

### Example: Sandman Console Compare tab

Open:

```text
http://<daemon-host>:<port>/#/datasets/data/staging/compare?from=v1&to=staging&destination=data%40prod
```

The header shows `base`, `head`, base source, head assessment summary,
destination applyable state, bounds, and alerts for incomplete/truncated
reviews or gaps. Below it, the eight cards appear in fixed order (`changes`,
`provenance / inputs`, `pipeline identity`, `schema`, `quality`, `cost`,
`promotion eligibility`, `downstream impact`) with status chips, reasons,
gaps, and evidence links. The changed-files table below the cards uses the
legacy diff/changed-files view for path-level browsing and opens Preview at
the selected path and revision. For custom bounds, cost assumptions, or
machine-readable output, use the CLI or API.

## Limitations and non-goals

- **Read-only review, not a promotion record.** Comparison never applies,
  reserves an audit manifest, or issues an idempotency key. It does not
  accept a promotion override, `validationPolicy`, or `allowEmpty` option;
  use `sandman promote plan` and `sandman promote apply` for the guarded
  mutation and full plan document.
- **Same repository only.** Cross-repository bases and destinations are
  refused; v1 promotion is a same-repository branch compare-and-swap. Use
  `sandman diff` for cross-repository file comparisons.
- **No rename detection.** Renames are deterministically a delete plus an
  add. `whatChanged` embeds only the summary, not the change list.
- **Schema scope is CSV/TSV only.** Other formats are counted in the format
  distribution but not schema-profiled. Contract drift is a quality result.
- **Bounded evidence.** Producer lists, impact job lists, profiling files/
  rows/bytes, and cost items are bounded. Truncation is explicit; a truncated
  answer is not a complete answer. Raise bounds within their caps or drill
  into the evidence endpoint.
- **Cost is an estimate.** It uses measured usage and echoed assumptions,
  not provider invoices. Missing usage and connectors are explicit
  unavailable entries, not zero. See
  [cost-estimates.md](../reference/cost-estimates.md#limits-and-non-goals).
- **Assessment limitations.** Persisted assessments are authoritative;
  missing/tampered evidence fails closed. The promotion legacy derivation is
  intentionally narrower than the full legacy derivation used by
  `explain`/inspect, and deep-check validation of assessment hashes is
  pending. See [revision-assessment.md](revision-assessment.md).
- **Downstream impact is static and branch-scoped.** It derives from stored
  pipeline definitions and repository+branch matching, not runtime traffic or
  cross-repository promotion. Incomplete pipeline definitions and job-list
  truncation produce `unknown` with warnings/gaps.
- **Destination projection is compact.** The comparison destination object
  omits the full promotion plan diff, provenance producers, and detailed
  checks; those remain on `sandman promote plan`. Apply re-plans server-side
  from live state and enforces full policy, pins, audit, and delivery rules.
- **Dashboard route authorization remains partial.** Authentication applies,
  but complete per-resource permission checks for dataset-page and promotion
  routes are not yet wired ([feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)).

## Troubleshooting and related contracts

| Symptom | What to check |
| --- | --- |
| CLI exits `2` with `usage_error` | Malformed `repo@rev`, cross-repository base/destination, negative bound, or invalid cost assumption; correct the invocation before retrying. |
| `400` from `/datasets/compare` | Invalid/negative/non-integer bound, invalid cost assumption, malformed ref, or cross-repo base/destination. |
| `404` or promotion refusal | Missing repo/revision or unresolvable destination; check the resolved destination branch and finished head. |
| `unknown` answer | Read `gaps[]` and `reasons[]`, follow the evidence target, or raise a bound within its cap. Do not treat it as unchanged/passed. |
| `complete: false` | At least one gap or truncation exists; the review is incomplete even if some answers look clean. |
| Destination `applyable: false` | Read `destination.blocking[]`, `validation.checks[]`, and `warnings[]`; preview a fresh plan with explicit policy/options, or remediate the source revision. |

Related documents:

- [revision-comparison-contracts.md](../reference/revision-comparison-contracts.md) — normative wire contract and query bounds.
- [promotion.md](promotion.md) — plan, apply, rollback, validation, overrides, and audit manifest.
- [revision-assessment.md](revision-assessment.md) — assessment model, classifications, origins, and summary fields.
- [dataset-analysis.md](dataset-analysis.md) — diff, lineage, impact, and revision resolution.
- [dataset-exploration.md](dataset-exploration.md) — dataset page tabs, Promote/Rollback, and page bounds.
- [dataset-page-api.md](../reference/dataset-page-api.md) — page APIs and view layout.
- [cost-estimates.md](../reference/cost-estimates.md) — cost formulas, assumptions, and limits.
- [dataset-contracts.md](dataset-contracts.md) and [dataset-profiling.md](../reference/dataset-profiling.md) — contract drift and bounded schema profiling.
- [json-contracts.md](../reference/json-contracts.md) — JSON envelopes, exit codes, and redaction.
- [rollback-runbook.md](../operations/rollback-runbook.md) — rollback policies and failure handling.
- [ADR 0004](../adr/0004-dataset-promotion.md) and [ADR 0009](../adr/0009-revision-assessment.md) — promoted-revision and assessment contracts.
