# Revision comparison contracts

`GET /api/v1/datasets/compare` returns one deterministic, read-only
`client.RevisionComparison` document (`schemaVersion: 1`,
`client.RevisionComparisonSchemaVersion`) over a resolved `(base, head)`
revision pair. It answers eight questions in fixed order — what changed,
which inputs caused it, which pipeline definition/version produced each
revision, what schema changed, quality deltas, cost differences, promotion
suitability, and downstream impact — using existing authoritative
derivations: diff, reverse provenance, bounded profiling, quality/contract
evidence, measured usage and cost estimation, revision assessment, promotion
planning, and impact. See
[dataset analysis](dataset-analysis-contracts.md),
[dataset page API](dataset-page-api.md),
[dataset profiling](dataset-profiling.md),
[cost estimates](cost-estimates.md),
[revision assessment](../guides/revision-assessment.md), and
[promotion](../guides/promotion.md).

## Query and bounds

| Parameter | Meaning |
| --- | --- |
| `repo`, `ref` | Required head revision using the shared dataset-analysis resolution precedence. |
| `base` | Optional same-repo base (`ref` or `<repo>@ref`). Omitted resolves the head commit's parent. With no parent and no explicit base, `base` is explicit JSON `null` and `baseSource` is `"none"`. `baseSource` is `"parent"` or `"explicit"` otherwise. |
| `destination` | Optional same-repo promotion destination (`<repo>@branch` or bare branch). When supplied, the compact destination plan projection is built by the existing promotion plan builder with destination policy defaults and no override. |
| `jobsLimit` | Producer-list and impact job bound (default 100, max 1000). |
| `maxFiles` / `maxRows` / `maxBytes` | Bounded per-side tabular profiling limits (defaults 50 / 500 / 1 MiB; maxes 200 / 5000 / 8 MiB). |
| `currency`, `electricityPerKWh`, `cpuHour`, `gpuHour`, `storageGBMonth`, `wattsPerCPU`, `wattsPerGPU`, `baseWatts` | Shared cost assumption overrides echoed once and applied to both sides. Omitted fields use documented reference defaults. |

Zero bounds select defaults; values above max clamp; negatives, non-integers,
invalid cost assumptions, malformed refs, and cross-repo bases return HTTP
400. Missing repo/revision or an unresolvable destination returns HTTP 404
(or the promotion builder's normal refusal status/code).

## Top-level document

```json
{
  "schemaVersion": 1,
  "base": {"repo": "data", "ref": "master", "kind": "branch", "commit": "fedcba9876543210", "branch": "master"},
  "head": {"repo": "data", "ref": "staging", "kind": "branch", "commit": "0123456789abcdef", "branch": "staging"},
  "baseSource": "parent",
  "bounds": {"jobsLimit": 100, "maxFiles": 50, "maxRows": 500, "maxBytes": 1048576},
  "assessment": {"base": {"...": "AssessmentSummary"}, "head": {"...": "AssessmentSummary"}},
  "answers": {
    "whatChanged": {},
    "inputs": {},
    "pipeline": {},
    "schema": {},
    "quality": {},
    "cost": {},
    "promotion": {},
    "downstream": {}
  },
  "gaps": [],
  "truncated": false,
  "complete": true
}
```

- Arrays are always arrays (never `null`); `base` and `destination` are
  explicit JSON `null` when absent.
- No wall-clock timestamp is emitted, so repeated comparisons over unchanged
  state are byte-identical.
- `gaps[]` is the sorted, deduplicated union of answer-level `DatasetGap`
  items; `truncated` is true when any answer was truncated; `complete` is true
  only when `gaps` is empty and `truncated` is false.
- `assessment.base`/`head` use the existing `client.AssessmentSummary`
  vocabulary, derived from reverse-provenance producer membership plus
  subject-bound persisted/legacy assessments and durable dispositions.
  Missing, mismatched, or deleted referenced evidence fails closed as
  unavailable rather than external/manual.

## Common answer envelope

Every answer embeds:

| Field | Meaning |
| --- | --- |
| `status` | Closed status for that question (below). |
| `reasons[]` | Sorted, deduplicated `{code, message}` entries explaining `unknown`/`not_applicable` and material differences. |
| `evidence[]` | Sorted `{kind, id, target}` references to existing read-only APIs with pinned immutable identifiers and deterministic query encoding. |
| `gaps[]` | Sorted, deduplicated `{code, subject, message}` missing/unreadable/truncated evidence. |
| `truncated` | True when any list or budget in this answer was cut. |
| `complete` | True only when `gaps` is empty and `truncated` is false. |

Closed evidence `kind` values: `diff`, `changed-files`, `lineage`, `trace`,
`provenance`, `profile`, `quality`, `contract-evaluation`, `impact`,
`consumers`, `promotion-plan`, `job`, `job-quality`, `manifest`, `usage`,
`cost-estimate`.

## Answers

- **`whatChanged`** — `renameDetection` is always `"none"`; `summary` is the
  existing `DatasetDiffSummary` over the full diff (no change list is
  embedded; use `/datasets/diff` or `/datasets/changed-files`). Status:
  `changed`, `unchanged`, `unknown` (view unavailable with a
  `view_unavailable` gap), or `not_applicable` (no base).
- **`inputs`** — per-side `producers[]` (`origin` `job`/`connector`, job,
  pipeline/version/spec, manifest, `sourceCommitments[]`, `inputCommits[]`)
  and `inputCommits[]`; aligned `changes[]` by pipeline + commitment identity
  (plus occurrence ordinal) reporting `added`/`removed`/`changed`/`unchanged`
  with base/head commitments and `changedFields[]`; `changedCommits[]` set
  differences; `missingCommits[]` and `missing_input_commit` gaps for input
  commits absent from the store. Producer-list truncation emits a
  `producer_jobs_truncated` gap. Status: `changed`, `unchanged`, `unknown`,
  or `not_applicable` (no base or no producers).
- **`pipeline`** — per-side producer identity rows and fixed ordered field
  comparisons (`pipeline`, `pipelineVersion`, `pipelineVersionRef`,
  `specCommit`, version availability/digest, execution plan hash/availability/
  mode, execution identity key, image/digest, manifest id/availability/digest,
  transform hash, worker identity/kind/labels). Status: `changed`,
  `unchanged`, `unknown` (missing producer/pipeline-version/manifest/execution
  plan evidence or truncation), or `not_applicable` (no base or no producers).
- **`schema`** — `scope` is always `"csv_tsv_only"`. Per-side bounded summary
  (`totalFiles`, `totalBytes`, `tabularFiles`, `filesProfiled`, `bytesRead`),
  format distribution, and effective limits; `delta.schemaChanges[]` uses the
  existing `DatasetProfileSchemaChange` kinds against the explicit base (not
  only the parent), plus sorted format/file/byte/tabular-profile deltas.
  Non-CSV/TSV formats are counted in formats but not schema-profiled. Status:
  `changed`, `unchanged`, `unknown` (budget/read/parse/truncation gaps), or
  `not_applicable` (no base or no tabular files). Contract drift remains in
  `quality`, never merged into schema changes.
- **`quality`** — per-side existing `DatasetQuality` documents; `delta`
  carries the outcome transition, aligned producer quality state/check-count
  changes, per-contract evaluation outcome/finding changes, and net finding
  counts. Missing, wrong-revision, hash-mismatched, or truncated evidence
  remains `unavailable`/`unknown` with explicit gaps; it is never converted
  to passed or unchanged. Status: `changed`, `unchanged`, `unknown`, or
  `not_applicable` (no base or neither side has quality/contract evidence).
- **`cost`** — one shared `assumptions` object (`source`, sorted `defaulted`)
  and fixed estimate notes; per-side bounded producer-job `items[]` (sorted,
  cap 1000 with truncation), aggregate `measuredUsage`, aggregate
  `estimate`, `missingUsageJobs[]`, and explicit `unavailableProducers[]`
  (connectors have no job usage and are never fabricated as zero). `delta`
  is the existing `CostComparison` (head minus base per component/total with
  `available`/`reason`) plus measured-usage deltas available only when both
  sides are complete. Status: `changed`, `unchanged`, `unknown` (missing or
  incomplete usage/estimate), or `not_applicable` (no base or no producing
  jobs). No `generatedAt` timestamp is included.
- **`promotion`** — projects the base/head assessment, sorted changed
  assessment fields (`available`, `classification`, `origin`,
  `productionEligible`, `reasons`), `headClassification`, and
  `headProductionEligible`. Revision-level production eligibility is
  destination-independent; an optional `destination` projection carries the
  promotion builder's `destinationPolicySource`, `validationPolicy`,
  expected destination head, result/rollback revision, `planHash`,
  `applyable`, `blocking[]`, `warnings[]`, `validation`, delivery preview,
  and downstream summary. Status is the head revision assessment verdict:
  `eligible` (production-ready and production-eligible), `blocked` (assessed
  ineligible), `unknown` (assessment unavailable/truncated), or
  `not_applicable` (external/unassessed). Destination `applyable` is reported
  separately and never collapsed into production eligibility.
- **`downstream`** — head and optional base impact sides with explicit
  `effectiveBranch` used for repository+branch matching, `summary`, bounded
  `affectedPipelines[]`, `affectedBranches[]`, `warnings[]`, and truncation;
  `delta` carries added/removed/retained pipeline and branch sets, affected
  jobs delta, `sameEffectiveBranch`, and `staticPipelineSetsEqual` with a
  deterministic note when both revisions share a branch. An optional
  `destination` summary references the promotion plan's downstream summary
  and delivery preview. Status: `affected`, `none`, or `unknown` (impact
  unavailable, truncated, or incomplete pipeline definitions).

## Client method

`client.Client.RevisionCompare(client.RevisionComparisonQuery)` issues
`GET /api/v1/datasets/compare`. A zero bound is omitted so server defaults
apply; supplied cost assumption overrides use the same query parameter names
as cost estimate/compare. The method decodes
`client.RevisionComparison` and returns the standard `client.Error` for
API refusals.
