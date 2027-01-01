# Dataset page APIs and views

Status: Stable — current schema version 1 contract, implemented. Read-only endpoints:
`/overview`, `/files`, `/changed-files`, `/quality`, `/consumers`, `/history`
(`api_dataset_pages.go`, `client/dataset_pages.go`) and bounded `/file`
preview/metadata for text, Markdown, CSV/TSV, JSON/JSONL, images, PDF,
Parquet, and manifests (`internal/dataset/preview.go`, `client/dataset_preview.go`).
The routed `web/views/Dataset.js` page implements the Investigation, Browse,
Preview, Compare, Lineage, Quality, History, Consumers, Promote, and Rollback
tabs with hash query state (`web/dataset.js`); the Console's primary `#/investigate`
route and a shared journey report component make the dataset investigation the
first browser experience. Dataset contract
storage is implemented (`internal/contracts`, `api_contracts.go`): `/quality`
and `/overview` expose the revision's effective selector bindings and stored
contract/drift evaluation records, and full drift reports are retrieved from
`GET /api/v1/contracts/evaluations/{evaluationId}`. Bounded dataset profiling is available at
`GET /api/v1/datasets/profile` ([dataset-profiling.md](dataset-profiling.md)).
Unified base/head revision comparison is available at
`GET /api/v1/datasets/compare`
([revision-comparison-contracts.md](revision-comparison-contracts.md)).
Related: [`dataset-exploration.md`](../guides/dataset-exploration.md),
[`dataset-analysis.md`](../guides/dataset-analysis.md),
[`dataset-analysis-contracts.md`](dataset-analysis-contracts.md),
[`revision-comparison-contracts.md`](revision-comparison-contracts.md),
[`promotion.md`](../guides/promotion.md),
[`adr/0004-dataset-promotion.md`](../adr/0004-dataset-promotion.md),
[`adr/0011-dataset-contracts.md`](../adr/0011-dataset-contracts.md),
[`adr/0013-workspace-environments.md`](../adr/0013-workspace-environments.md),
[`json-contracts.md`](json-contracts.md),
[`quality-gates.md`](quality-gates.md), and
[`../web/eva/README.md`](../../web/eva/README.md).

This document defines the read APIs and UI layout needed for a dataset page:
revision overview metadata, files, changed files, quality, and consumers,
plus the tabs Investigation, Browse, Preview, Compare, Lineage, Quality,
History, Consumers, Promote, and Rollback. Existing read-only analysis endpoints (`/datasets/diff`,
`/datasets/lineage`, `/datasets/impact`, `/datasets/trace`), quality reports,
and promotion plan/apply contracts remain authoritative and are reused; the
page APIs below add bounded, composable views over the same durable evidence.

## Principles and shared conventions

- **Investigation journey.** `GET /api/v1/datasets/journey?repo=<repo>&ref=<ref>`
  is an additive, bounded, read-only aggregation over the fixed nine stages
  (`dataset`, `revision`, `job`, `inputs`, `pipeline`, `quality`,
  `comparison`, `promotion`, `recovery_rollback`, in that order, always all
  nine). Optional query: `base` (same-repo ref), `destination`
  (`<repo>@<branch>` or branch; otherwise the inferred effective branch),
  `job` (producer job or output-commit job for the revision), `pipeline`
  (focus; a pipeline contradicting a focused job's producing pipeline returns
  `400 focus_mismatch`, and a standalone pipeline not tied to the revision's
  producing pipelines returns `400 pipeline_not_related`), `jobsLimit`
  (100/1000), `evaluationsLimit` (20/100), `maxFiles` (50/200), `maxRows`
  (500/5000), `maxBytes` (1048576/8388608). Producer-focus resilience:
  - An existing related producer resolves normally (`focus.available: true`).
  - A deleted producing job whose relationship is proven by durable producer
    disposition, provenance, or managed-output evidence returns `200` with
    the historical investigation and `focus: {stage: "job", jobId, pipeline,
    available: false, historical: true, unavailableReason}`; the job stage
    keeps the explicit `producer_job_unreadable` gap ("durable producer
    disposition evidence remains"), emits `producer-disposition` evidence,
    omits fabricated job/manifest evidence and links, and the findings
    snapshot changes honestly (`snapshotMatch: false` on the old digest).
  - A deleted producer without provable relationship, or an existing
    unrelated producer, returns `400 job_not_related` with an actionable
    message and a revision-only `recoveryLink` (and the same link in the
    message) pointing at `#/investigate/<repo>/<subjectCommit>`. The same
    `recoveryLink` accompanies `focus_mismatch`/`pipeline_not_related`.
  - A deleted focused source revision returns `404` revision-not-found, never
    a misleading focus error. Existing valid focus, contradiction rejection,
    immutable navigation, snapshot checking, and strict promotion safety are
    unchanged. Each stage carries a closed
  `status` with precedence `blocked` → `unknown` → `not_applicable` →
  `attention` → `ok`, `counts`, `reasons[]` (`code`, `blocking`,
  `message`), `gaps[]`, `evidence[]` (`kind`, `id`, `target`), `links[]`
  (`rel`, `label`, `href`, optional `mode` and `commit`), and `truncated`.
  The top-level document carries
  `schemaVersion: 1` (`client.DatasetJourneySchemaVersion`), `requested`
  display metadata (`repo`, `ref`, optional `base`/`destination` and
  requested focus `job`/`pipeline` exactly as requested), resolved `subject`,
  optional `base`/`destination`, `observed`
  mutable branch-head observations, `navigation` identity, `focus`, all nine
  `stages`, normalized `gaps[]`, `truncated`, and `complete` (true only when
  there are no gaps and no truncation across stages). The entrypoint resolves the requested subject
  and comparison base exactly once and pins those immutable commit records;
  every stage (dataset overview/files, producer/inputs, pipeline, comparison,
  quality, promotion, recovery) derives from the same resolved snapshot and
  never re-resolves an ambient branch ref. The optional destination identity
  and promotion plan are resolved once per request and shared by the
  comparison and promotion/recovery stages; a missing or deleted destination
  branch does not fail the historical investigation. It returns `200` with
  the unchanged historical stages/findings snapshot, an explicit
  `promotion_plan_unavailable` promotion gap (status `unknown`), and an
  explicit `recovery_target_unavailable` recovery limitation, while a
  malformed destination ref remains `400` and actual promotion plan/apply
  mutations remain strict (`404 destination_branch_not_found`).
  `observed.subjectHead` and
  `observed.destinationHead` carry `{repo, branch, commit, snapshotCommit,
  available, moved, changedDuringRequest}` and are kept separate from the
  snapshot facts: `subject.commit` and `base.commit` never change when a
  branch advances during the request. Explicit gap codes report observed head
  movement or loss without rewriting stage facts: `current_head_moved` and
  `branch_moved_during_request` (subject branch differs from the resolved
  commit or changed between request boundaries), `current_head_unavailable`
  (subject branch ref no longer resolves), `destination_head_moved`,
  `destination_moved_during_request`, and `destination_head_unavailable`
  (destination plan expected head differs from the observed current head or
  the branch is gone). The dataset stage also keeps the non-blocking
  `branch_moved` reason for console compatibility. Missing or unreadable
  required evidence stays `unknown` with an explicit gap (never fabricated
  `ok`); manual/unmanaged commits expose `not_applicable` for job/quality/
  recovery as applicable. The nine stage identities, order, labels, summary
  selection, and historical snapshot inclusion come from one stage
  definition; promotion and recovery are live observations excluded from the
  findings snapshot. `focus` carries the resolved stage/job/pipeline plus
  `available`, optional `historical`, and `unavailableReason` (a job focus
  derives its pipeline from the producing job) while `requested` preserves
  the caller's requested job/pipeline metadata. Top-level `baseRelationship`
  encodes the revision relationship model: `kind: "parent"` with label
  `Parent revision` when the resolved base is the subject's verified
  immediate parent (implicit or explicitly supplied),
  `kind: "comparison_base"` with label `Comparison base` for any other base
  (newer, older, or other branch), or `kind: "none"` when no base resolved;
  chronology is never inferred from argument order. Summary `dataChanged`
  repeats `baseRelationship`/`baseLabel` beside `baseCommit`.
- **Immutable navigation identity.** The journey separates snapshot navigation
  from live-branch navigation. `navigation` carries `requestedRepo`,
  `requestedRef`, optional `requestedBase`/`requestedDestination`,
  `subjectRef`, `subjectCommit`, `currentBranch`, `currentHead`,
  `currentHeadAvailable`, `comparisonBaseRef`, `comparisonBaseCommit`,
  `promotionDestination`, `promotionDestinationCommit`,
  `promotionDestinationHead`, and `promotionDestinationHeadAvailable`. Snapshot
  actions use immutable commits: revision-specific console links (`browse`,
  `preview`, `history`, `compare`, `lineage`, `quality`, `promote`, `rollback`)
  have `mode: "snapshot"`, `commit: <resolved subject commit>`, an href pinned
  to that commit (`#/datasets/<repo>/<commit>/<tab>`), labels that name the
  commit, and comparison links/evidence pin `base=<resolved base commit>`
  rather than the requested mutable base ref. Revision-specific evidence URLs
  (`/datasets/overview`, `/files`, `/history`, `/compare`, `/lineage`,
  `/quality`) likewise carry `ref=<resolved subject commit>` and, where a
  comparison base applies, `base=<resolved base commit>`; promotion plan
  source is the immutable subject commit while the destination branch head is
  an explicitly observed live value. Live actions use mutable refs only when
  explicitly labelled: `latest-browse` and `branch-history` links carry
  `mode: "live"` and labels such as `Browse latest branch head (live
  <repo>@<branch>)`; the promotion stage emits a `destination-live` link
  labelled `Observe destination head (live <repo>@<branch>)`. The Console
  renders snapshot links and live links with distinct `snapshot`/`live` mode
  labels, prefers the resolved subject commit for snapshot actions in
  `Investigation.js` and the Dataset shell/components, and exposes explicit
  live-branch links for latest-head/history navigation. The CLI
  `sandman investigate` prints the `navigation` identity line and `mode=` on
  every link. Repeated requests over unchanged state are byte-identical.
  Validation errors return `400`, unknown repositories/revisions `404`, and
  the route inherits the daemon's configured authentication middleware
  (`401 unauthorized` / `403 forbidden`). The CLI exposes the same document as
  `sandman investigate <repo@rev>` (text and `--json`), including stage gaps,
  truncation, evidence targets, and console links. The Console's primary
  landing `#/investigate` and each dataset page's Investigation tab render the
  journey with working navigation/evidence links and graceful 404/gap states.
- **Concise investigation summary.** The additive top-level `summary` object
  gives a quick human answer before the detailed stages without replacing
  them: `headline` (outcome plus the first authoritative reason/gap message),
  `outcome` (the same closed vocabulary with precedence `blocked` → `unknown`
  → `attention` → `ok` → `not_applicable`; `unknown` also covers incomplete,
  truncated, or gapped investigations), `whatHappened` (dataset, revision,
  job, quality, and comparison stage summaries joined verbatim),
  `why[]` (`stage`, `code`, `blocking`, `message` collected from stage
  reasons and top-level gaps, capped deterministically), `dataChanged`
  (`available`, `baseCommit`, optional `baseRelationship`/`baseLabel`,
  `changedFiles`, `files`, `bytes`, `message` — for example `N changed
  file(s) vs parent revision <commit>` or `vs comparison base <commit>`;
  unavailable when no base resolved and comparison evidence is missing),
  `trust` (`complete`, `truncated`, `gaps`, `qualityStatus`, optional
  `qualityOutcome`, `message`), and `nextSteps[]` (`rel`, `label`, `href`,
  optional `mode`, `stage`, `kind`). Three additive answers keep execution,
  destination promotion policy, and evidence completeness separate:
  `execution` (`status` closed vocabulary `succeeded`, `failed`,
  `in_progress`, `unknown`, `not_applicable`; `succeeded`; `message`; `stage`;
  `producers`; `succeededJobs`; `failedJobs`; copied `reasons[]`/`gaps[]`)
  comes only from the producing-job stage, so a failed quality finding never
  turns a successful producer execution into failed; `promotion`
  (`status` `eligible`, `blocked`, `unknown`; optional `destination`;
  `message`; `stage`; `blocking`; `warnings`; copied `reasons[]`/`gaps[]`)
  reports promotion eligibility under the current destination policy; and
  `evidence` (`status` `complete`/`incomplete`; `complete`; `truncated`;
  `gaps`; `qualityStatus`; `qualityPolicyConfigured`; `costAvailable`;
  `message`; `items[]` of `{code, label, message, stage}`) lists missing
  optional evidence explicitly, including `quality_policy_not_configured`,
  `cost_estimate_unavailable`, each authoritative journey gap code, and
  `evidence_truncated`. A successful execution with a missing quality policy
  or unavailable cost estimate therefore reads as execution `succeeded` and
  evidence `incomplete`, never as a failure or as complete/trusted evidence.
  Every field is derived only from the
  assembled journey stages and the already-loaded quality assessment; no
  producer, history, or quality derivation is repeated. Next steps are
  emitted only when backed by existing stage evidence: `inspect-quality`
  (failed quality check and its quality link/evidence), `review-quarantined`
  (quarantined count plus producer job link), `compare-changes` (changed
  files plus compare snapshot link), `review-promotion` (blocked promotion
  plus promote link), `review-recovery`/`review-rollback` (retry or rollback
  reasons plus their links), and `follow-latest-branch` (moved subject branch
  plus explicit live link). Unsupported actions are never fabricated. The CLI
  prints the summary block before the detailed stages; `--json` carries it as
  an additive key while preserving the stage document.
- **Copyable incident investigation summary.** Top-level `incidentSummary`
  reuses the authoritative `summary`, pinned `reproducible` identity/route,
  stage facts, and evidence classification without a new endpoint, external
  service, or persistent entity. Structured fields are `dataset`, `execution`,
  `causeKind`, `cause`, `limitations[]`, `output`, `promotion`,
  `baseRelationship`, `baseLabel`, `base`, `evidence`, `investigationLink`
  (absolute dashboard URL when a safe request origin is known, otherwise the
  pinned relative hash route or `unavailable`), optional
  `investigationCommand` (reproducible CLI command fallback when only a
  relative route is emitted), `snapshotAvailable`, `snapshotStatus` (including
  matches/differs from a shared snapshot when verified), optional
  `findingsSnapshot`, and the plain-text `text`. `text` has one labelled line
  per field (`Dataset:`, `Execution:`, `Cause:`, `Limitations:`, `Output:`,
  `Promotion:`, `Parent revision:` or `Comparison base:`, `Evidence:`,
  `Investigation link:`, optional `Investigation command:`, `Snapshot:`) plus
  a read-only note. Cause semantics are explicit: `causeKind` is
  `execution_failed`, `quality_failed`, or `promotion_blocked` when recorded
  blocking reasons demonstrate a failure or block; `unknown` when producer
  execution evidence is unavailable; and `none` with `Cause: no execution
  failure identified` for manual/no-producer or successful executions with no
  blocking cause. Missing optional evidence (for example an inapplicable
  quality policy, unavailable cost estimate, evidence gaps, or truncation) is
  listed in `Limitations:` and `Evidence:` and is never presented as a cause;
  evidence lines never repeat the `evidence incomplete` phrase already carried
  by the status. Blocking causes are copied verbatim from summary reasons,
  live destination movement is reported separately from the pinned snapshot,
  and no remediation actions are inferred. The CLI renders the incident
  summary with `--detail` (the default human output is concise) and
  `sandman investigate --incident` prints only the copyable text: with a safe control-plane/dashboard origin it makes the link
  absolute; without one it keeps the relative route and appends
  `Investigation command:` with the reproducible credential-free command. The
  dashboard keeps the server text unmutated, qualifies the copied link with
  the current origin, and otherwise uses the same command fallback; the
  investigation summary card exposes an accessible **Copy incident summary**
  action and read-only incident text.
- **Reproducible investigation link and command.** Top-level `reproducible`
  identifies the shareable investigation: `repo`, pinned `subjectCommit`,
  optional `comparisonBaseCommit`, `jobId`, `pipeline`, `destination`,
  `destinationCommit` (the destination head pinned when the investigation was
  captured), non-default `limits`, `findingsSnapshot` (SHA-256 hex digest over
  resolved subject/base commits, focus, effective bounds, and stages 1–7
  dataset through comparison), a deterministic hash `route`, and the copyable
  `cliCommand`. The route has the form
  `#/investigate/<repo>/<subjectCommit>?base=<baseCommit>&destination=<dest>&destinationCommit=<destHead>&job=<jobId>&pipeline=<pipeline>&snapshot=<findingsSnapshot>`
  (values omitted when absent, non-default bounds included when used). The
  generated CLI command carries the same pinned subject/base, resolved
  job/pipeline focus, destination/destination-commit, non-default limits, and
  `--snapshot <findingsSnapshot>` verification as the route; the effective
  control-plane address is included as `--addr <host:port>` (including dev
  daemon ports) when supplied by the CLI/browser connection, and credentials
  are never included. Browser and CLI share the server-owned canonical
  arguments and supplement only connection identity, so both request
  equivalent snapshot verification. The
  CLI exposes `--snapshot <digest>` and `--destination-commit <commit>`;
  providing a snapshot reports `snapshotMatch` (true/false) without rejecting
  the request or mutating the pinned snapshot. Opening the route restores the
  pinned subject commit, comparison base, job/pipeline focus, destination,
  and historical dataset/revision/job/inputs/pipeline/quality/comparison
  findings (including `snapshotMatch: true`). Promotion destination and
  recovery rollback observations remain live and separate:
  `reproducible.liveDestination` carries `{repo, branch, commit,
  snapshotCommit, available, moved, changedDuringRequest}`, comparing the
  observed current destination head against the pinned `destinationCommit` so
  a changed destination is explicitly indicated (`moved: true` and
  `status=changed` in the CLI) without altering the findings snapshot. The
  Console shows the copied link, CLI command, findings snapshot, snapshot
  match/mismatch, and live destination status separately; `Copy investigation
  link` copies the current origin plus the server-owned reproducible route.
- **Bound contract field semantics.** Top-level additive `fieldSemantics[]`
  surfaces bound contract field metadata for profiled columns of the resolved
  subject revision. Each entry is `{path, column, contract, semantics}` where
  `contract` is `{name, version, hash}` and `semantics` mirrors the profile
  contract `{aiContext, extendedMetadata}` (`ai_context` shorthand text or
  object instructions/synonyms/examples, and extended metadata display name,
  group labels, hidden, aggregation, time granularity, and desired direction).
  Entries are emitted only for profiled tables whose path matches an active
  repo/branch contract binding and columns whose declared field carries
  `ai_context` or `extended_metadata`; table paths and columns are profiled
  from the pinned immutable subject commit using the journey `maxFiles`,
  `maxRows`, and `maxBytes` bounds. All metadata is untrusted display/agent
  context (never policy or executable instructions), escaped as JSON, and
  never changes stages, statuses, gaps, completeness, evaluation, coverage,
  or the findings snapshot. Absent bindings or matching metadata omit
  `fieldSemantics` entirely; repeated requests are deterministic. The CLI
  renders a `field_semantics:` block with JSON-quoted values in both concise
  and detailed human output and redacts configured credentials; `--json`
  carries the additive field.
- **Read-only page APIs.** Every `GET /api/v1/datasets/...` endpoint listed
  here is read-only and never creates commits, branches, jobs, manifests,
  events, evaluations, or promotions. Compute-on-read derivations are
  deterministic and do not persist side effects; the only mutations on the
  page are the existing guarded promotion/rollback endpoints (`POST
  /api/v1/promotions/plan` is itself read-only; `POST /api/v1/promotions` is
  the guarded apply mutation).
- **Schema and conventions.** Documents carry top-level `schemaVersion: 1`
  (family constant `client.DatasetPageSchemaVersion = 1`), camelCase fields,
  deterministic ordering, arrays always emitted as arrays (never `null`),
  explicit `gaps[]`/`truncated`/`complete` when evidence is bounded or
  missing, and the shared error envelope `{"error": "..."}` with HTTP
  statuses (`400` invalid query/path/ref, `401 unauthorized`, `403 forbidden`,
  `404 not_found`, `409` promotion/conflict codes, `410` cursor expiry where
  applicable, `5xx` server errors). Secret values are never included; file
  previews carry bounded content metadata/samples only.
- **Revision resolution.** Every endpoint taking `repo` and `ref` uses the
  same deterministic precedence as `dataset-analysis.md`: 16-hex commit id,
  then branch head, then `<repo>@<rev>` tag, then global `<rev>` tag. A
  commit-id-shaped ref never falls back to a branch. Plain `repo@master` on
  the CLI means `ref=master`; the page API requires explicit `repo` and
  `ref` query parameters. Resolved revision objects have the exact
  `DatasetRevisionRef` shape (`repo`, `ref`, `kind`, `commit`, optional
  `branch`, optional `tag`).
- **Bounds.** Bounds follow existing conventions: `limit=0` selects the
  server default, values above the maximum are clamped (documented per
  endpoint), negative/non-integer values are HTTP `400`. Offsets are
  non-negative. Page APIs that traverse history/provenance cap work and report
  `truncated: true` plus a gap rather than scanning unboundedly.
- **Authentication and authorization boundary.** All endpoints sit behind the
  daemon's configured authentication mode (`disabled`, `legacy-basic`, or
  `rbac`; cookie sessions under `rbac` require CSRF and same-origin checks on
  unsafe methods). Complete per-resource RBAC permission checks for the
  dataset-page and promotion routes are not yet wired in the bounded route
  inventory ([feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)).
  Workspace/environment records remain ownership and configuration scopes,
  not a tenant isolation boundary; promotion apply still enforces its
  existing promotion preconditions and same-origin browser check.

## Endpoint summary

| View need | Endpoint | Kind | Existing backing |
| --- | --- | --- | --- |
| Revision overview (metadata/files/changed/quality/consumers summaries) | `GET /api/v1/datasets/overview` | new | Store commit/ref/view; diff; quality/contract; impact; promotions |
| Browse files | `GET /api/v1/datasets/files` | new (paginated view) | `Store.ListFiles` resolved view |
| Preview file | `GET /api/v1/datasets/file` | new (bounded preview) | Resolved view + content-addressed blob reader |
| Profiling | `GET /api/v1/datasets/profile` | new (bounded profile) | Resolved view metadata + bounded CSV/TSV samples and parent schema comparison; see [dataset-profiling.md](dataset-profiling.md) |
| Changed files / compare | `GET /api/v1/datasets/changed-files` | new page facade | Existing `/api/v1/datasets/diff` derivation |
| Unified revision comparison | `GET /api/v1/datasets/compare` | new read-only assembly | Diff, provenance, profile, quality, cost, assessment, promotion, impact; see [revision-comparison-contracts.md](revision-comparison-contracts.md) |
| Investigation journey | `GET /api/v1/datasets/journey` | new read-only aggregation | Overview, diff, lineage, quality, compare, promotion plan/record, producer jobs, recovery/explain; fixed nine stages |
| Compare two arbitrary revisions | `GET /api/v1/datasets/diff` | existing | Unchanged |
| Lineage | `GET /api/v1/datasets/lineage` | existing | Unchanged |
| Trace a file | `GET /api/v1/datasets/trace` | existing | Unchanged |
| Quality | `GET /api/v1/datasets/quality` | new aggregate | Job records/quality reports; ADR 0011 evaluations |
| Full job quality report | `GET /api/v1/jobs/{id}/quality` | existing | `quality.json` / protected evidence |
| Full drift evaluation | `GET /api/v1/contracts/evaluations/{id}` | new (ADR 0011) | Contract evaluation records |
| Consumers | `GET /api/v1/datasets/consumers` | new page facade | Existing `/api/v1/datasets/impact` derivation |
| History | `GET /api/v1/datasets/history` | new paginated view | Commit parent chain; existing promotions list |
| Promote preview/apply | `POST /api/v1/promotions/plan`, `POST /api/v1/promotions` | existing | `PromotionPlan` / `PromotionRecord` |
| Rollback preview/apply | `POST /api/v1/promotions/plan` (`action=rollback`), `POST /api/v1/promotions` (`action=rollback`) | existing | `PromotionPlan` / `PromotionRecord` |

## New page API documents

### 1. Revision overview — `GET /api/v1/datasets/overview`

Query: `repo`, `ref` (required); optional `base` (same-repo ref for changed
files; defaults to the resolved commit's parent), `jobsLimit` (default 100,
max 1000), `evaluationsLimit` (default 20, max 100).

The overview is the single header/landing read for the page. It composes
bounded summaries and never embeds full file lists, full diffs, full lineage,
or full quality reports.

```json
{
  "schemaVersion": 1,
  "revision": {
    "repo": "extract", "ref": "candidate", "kind": "branch",
    "commit": "0123456789abcdef", "branch": "candidate"
  },
  "commit": {
    "id": "0123456789abcdef",
    "repo": "extract",
    "branch": "candidate",
    "description": "extract candidate",
    "createdAt": "2026-12-18T10:00:00Z",
    "finished": true,
    "empty": false,
    "parentId": "fedcba9876543210",
    "provenance": ["1111111111111111"],
    "lifecycle": "finished"
  },
  "files": {
    "count": 120,
    "totalBytes": 48213,
    "truncated": false
  },
  "changedFiles": {
    "hasBase": true,
    "base": {
      "repo": "extract", "ref": "master", "kind": "branch",
      "commit": "fedcba9876543210", "branch": "master"
    },
    "summary": {
      "added": 4, "modified": 2, "deleted": 1, "unchanged": 113,
      "totalChanges": 7, "addedBytes": 2048, "modifiedOldBytes": 900,
      "modifiedNewBytes": 1024, "deletedBytes": 128
    }
  },
  "quality": {
    "state": "passed",
    "producerJobs": 1,
    "qualityReports": 1,
    "quarantined": false,
    "contracts": [
      {
        "contract": {"name": "extract-contract", "version": 2, "hash": "<64-hex>"},
        "outcome": "pass",
        "findings": {"breaking": 0, "warning": 1, "info": 0},
        "baseline": "extract@master"
      }
    ],
    "gaps": []
  },
  "consumers": {
    "direct": 1,
    "downstream": 2,
    "total": 3,
    "stopped": 0,
    "blocked": 0,
    "affectedJobs": 2
  },
  "promotion": {
    "destination": "extract@master",
    "activePromotionId": "",
    "latestRecordId": "promo-abcd...",
    "latestStatus": "completed",
    "rollbackAvailable": true
  },
  "gaps": [],
  "truncated": false
}
```

Field rules:

- `commit` is the bounded commit record metadata (same fields as
  `client.Commit` excluding expensive subvenant scanning); `provenance` is
  the recorded provenance array (always array).
- `files` derives from the resolved view; `count`/`totalBytes` are exact when
  the view is readable, `truncated: true` and `gaps[]` (`view_unreadable`)
  when it is not. No file paths are returned here.
- `changedFiles`: when `base` is supplied it must resolve in the same
  repository; otherwise the parent of the resolved commit is used; when there
  is no parent (root/source commit) `hasBase: false`, `base: null` (explicit
  JSON null), and summary counts are all zero. Summary covers the full diff,
  not a bounded page. Base/parent diff uses the existing diff derivation.
- `quality` is the compact summary defined by `DatasetQuality` below
  (quality reports + contract/drift evaluations), bounded by `evaluationsLimit`;
  missing/unreadable evidence is `unavailable`/absent and listed in gaps, never
  silently `passed`.
- `consumers` is the compact summary from `DatasetConsumers` (existing impact
  derivation) bounded by `jobsLimit`; it never includes jobs arrays here.
- `promotion` reports the latest promotion record for the inferred destination
  branch (`repo@<effectiveBranch>`) when one exists, and whether rollback is
  currently available (latest completed record's resulting head equals the
  branch head and no later rollback). `activePromotionId` is omitted when no
  open/applied record exists; fields are read-only observations. Plan/apply
  still re-evaluate live preconditions.
- `gaps[]` uses `{code, subject, message}`; overview gaps aggregate bounded
  sub-derivation gaps (for example `view_unreadable`,
  `quality_unavailable`, `consumer_scan_truncated`, `promotion_unavailable`).
  `truncated` is true when any bounded sub-derivation hit its cap.

### 2. Files (Browse) — `GET /api/v1/datasets/files`

Query: `repo`, `ref` (required); optional `prefix` (relative literal path
prefix; rejects empty segments, `.`/`..`, backslash, NUL), `sort` (`path`
default or `size`), `limit` (default 200, max 1000), `offset` (default 0).

```json
{
  "schemaVersion": 1,
  "revision": { "repo": "data", "ref": "master", "kind": "branch",
                "commit": "0123456789abcdef", "branch": "master" },
  "prefix": "docs/",
  "sort": "path",
  "files": [
    {"path": "docs/a.pdf", "size": 1200, "hash": "<64-hex>"},
    {"path": "docs/b.pdf", "size": 900, "hash": "<64-hex>"}
  ],
  "total": 2,
  "limit": 200,
  "offset": 0,
  "hasMore": false,
  "gaps": [],
  "complete": true,
  "truncated": false
}
```

Files are sorted deterministically: `path` lexicographic ascending; `size`
ascending with `path` as tie-breaker. Prefix filtering is literal (starts
with `prefix`), not a glob, so it is safe and O(n) over the resolved view;
`total` is the full match count. The response does not read blob content.
Missing/unreadable views return an explicit API error (`view_unavailable`,
409/500 per existing classification) or a report gap where the endpoint is
used through overview; a normal missing repo/revision is 404 `not_found`.
`hash` is the SHA-256 hex of resolved content; `size` is byte count.

### 3. File preview (Preview tab) — `GET /api/v1/datasets/file`

Query: `repo`, `ref`, `path` (required); optional `maxBytes` (default
262144, max 1048576), `maxRows` (default 200, max 1000). `path` uses the
existing trace path normalization (strip one leading `/`, reject empty
segments, `.`/`..`, backslash, NUL).

```json
{
  "schemaVersion": 1,
  "revision": { "repo": "data", "ref": "master", "kind": "branch",
                "commit": "0123456789abcdef", "branch": "master" },
  "path": "orders.csv",
  "size": 48213,
  "hash": "<64-hex>",
  "contentType": "text/csv",
  "rawPath": "/api/v1/commits/0123456789abcdef/files/orders.csv",
  "previewAvailable": true,
  "preview": {
    "kind": "table",
    "encoding": "utf-8",
    "columns": ["id", "amount"],
    "rows": [["1", "12.50"], ["2", "7.00"]],
    "rowCount": 2,
    "byteCount": 48213,
    "truncated": true,
    "truncation": "rows"
  },
  "gaps": []
}
```

Preview kinds and rules:

- `kind` is `text`, `table`, `json`, `image`, or `binary`. Selection is
  content-sniffing with bounded reads; known structured formats
  (csv/tsv/json/jsonl/parquet metadata not decoded in v1 unless already
  supported by the server; parquet/arrow return `binary` with metadata
  reason `format_preview_unsupported` or text if decoded by the preview
  implementation) fall back deterministically. Never trust extensions alone.
- `text`: bounded UTF-8 sample in `preview.text` (up to `maxBytes`), with
  `truncated`/`truncation: "bytes"`. Invalid UTF-8/binary returns `binary`
  metadata rather than replacement-heavy text.
- `table`: CSV/TSV parsed within `maxRows`/`maxBytes`; `columns` from the
  header when valid, `rows` are string cells (no formulas/HTML execution);
  truncation reports `"rows"` or `"bytes"`.
- `json`: bounded JSON document/value; output is data fields, never inserted
  as HTML; oversized/invalid JSON falls back to `text` with explicit reason.
- `image`: returns metadata (`contentType`, optional `width`/`height` if cheaply
  parsed) and `rawPath` when `size <= 2 MiB`; the UI may fetch raw bytes via
  `rawPath` only for safe image types with `Content-Disposition: inline` or
  displays metadata/size only. SVG is treated as untrusted text/image and is
  never rendered as active markup.
- `binary`: returns metadata/size/hash and `rawPath` for download; no preview
  content.
- `previewAvailable: false` with a `reason` (for example `too_large`,
  `binary`, `unreadable`, `preview_unsupported`) and `preview` omitted.
- `rawPath` points to the existing raw file endpoint
  `GET /api/v1/commits/{commit}/files/{path}` (same auth); download uses
  `?download=true`. The preview endpoint itself never streams unbounded bytes.
- Missing path is 404 `not_found`; unreadable blob is an explicit
  `unreadable` gap/state, never empty content presented as a valid file.
- Content is returned as JSON strings/values, not rendered HTML; the UI must
  escape output and must not execute file-derived markup/scripts.

### 4. Changed files — `GET /api/v1/datasets/changed-files`

Query: `repo`, `ref` (required); optional `base` (same-repo ref; when omitted
uses the resolved commit's parent, when a parent exists), `limit` (default 200,
max 1000), `offset` (default 0).

This is the page-facing changed-files facade over the existing
`DatasetDiff` derivation. Response fields:

| Field | Presence | Meaning |
| --- | --- | --- |
| `schemaVersion` | always | `1`. |
| `revision` | always | Resolved `to` revision (`DatasetRevisionRef`). |
| `hasBase` | always | False when no explicit base and the resolved commit has no parent. |
| `base` | always | Resolved `from` revision object, or explicit JSON `null` when `hasBase=false`. |
| `baseSource` | always | `explicit` or `parent`. |
| `renameDetection` | always | `"none"` (same as diff). |
| `summary` | always | `DatasetDiffSummary` over the whole diff; zeroed when `hasBase=false`. |
| `changes[]` | always | Page of `DatasetDiffChange` sorted by path. |
| `total`, `limit`, `offset`, `hasMore`, `nextOffset?` | always / when hasMore | Same pagination contract as `/api/v1/datasets/diff`. |

The Compare tab requests the unified `GET /api/v1/datasets/compare` review in
parallel with the legacy `changed-files` or `diff` table. The unified request
uses `repo`, `ref`, optional `base`, and optional `destination`; the legacy
table calls `changed-files` when no explicit base is supplied (base = parent)
and `diff` with `fromRepo`/`fromRef`/`toRepo`/`toRef` for an explicit
base/target comparison. An explicit `base` with a different repo is rejected
with 400 `invalid_base_ref`. When an older daemon does not serve
`/datasets/compare`, the page warns and falls back to the legacy view.

### 5. Quality — `GET /api/v1/datasets/quality`

Query: `repo`, `ref` (required); optional `jobsLimit` (default 50, max 200),
`evaluationsLimit` (default 20, max 100).

```json
{
  "schemaVersion": 1,
  "revision": { "repo": "extract", "ref": "candidate", "kind": "branch",
                "commit": "0123456789abcdef", "branch": "candidate" },
  "outcome": "passed",
  "producerJobs": [
    {
      "jobId": "j-123",
      "pipeline": "extract",
      "pipelineVersion": 3,
      "state": "success",
      "outputCommit": "0123456789abcdef",
      "quality": {
        "state": "passed",
        "reportAvailable": true,
        "reportHash": "<64-hex>",
        "policyHash": "<64-hex>",
        "contractOutcome": "passed",
        "quarantined": false,
        "checks": {"passed": 4, "failed": 0, "skipped": 0}
      }
    }
  ],
  "contractBindings": [
    {
      "contract": {"name": "extract-contract", "version": 2, "hash": "<64-hex>"},
      "pathGlob": "/*.json",
      "enforcement": "enforce",
      "bindingSource": "pipeline",
      "baseline": "extract@master"
    }
  ],
  "contractEvaluations": [
    {
      "evaluationId": "eval-...",
      "contract": {"name": "extract-contract", "version": 2, "hash": "<64-hex>"},
      "pathGlob": "/*.json",
      "outcome": "pass",
      "baseline": {
        "kind": "revision",
        "revision": {"repo": "extract", "ref": "master", "kind": "branch",
                     "commit": "fedcba9876543210", "branch": "master"}
      },
      "evaluatedAt": "2026-12-18T10:01:00Z",
      "findings": {"breaking": 0, "warning": 1, "info": 0},
      "complete": true,
      "truncated": false,
      "reportHash": "<64-hex>"
    }
  ],
  "gaps": [],
  "complete": true,
  "truncated": false
}
```

Semantics:

- `producerJobs` are jobs whose `outputCommit` equals the resolved commit,
  ordered deterministically (same ordering as promotion provenance: jobId then
  pipeline), bounded by `jobsLimit` with `jobsTruncated` (additive) and a gap
  when cut. A revision with no producing job has `producerJobs: []` and no
  automatic gap (manual/connector revisions are valid); quality `outcome` is
  then driven by contract evaluations and/or `absent`.
- Per-job quality `state` is derived from the durable quality report and its
  embedded quality contract: `passed`, `failed`, `quarantined`,
  `quarantine_failed`, `unavailable` (expected report missing/unreadable or
  contract evidence missing/wrong revision/hash mismatch), `absent` (no
  quality block on the producer pipeline), or `absent_policy` as existing
  promotion classification defines. Full report via
  `GET /api/v1/jobs/{id}/quality` (never embedded here); `reportAvailable:
  false` with reason/gap when missing; corrupt reports are explicitly
  unavailable/error, never passed. `details`/gaps use stable reason codes
  aligned with promotion (`quality_evidence_unavailable`,
  `quality_evidence_wrong_revision`, `quality_evidence_mismatched_hash`).
- `contractBindings` list effective bindings (pipeline-declared contract
  first, then matching selector bindings; deterministic sorted) with
  resolved contract identity and enforcement.
- `contractEvaluations` list bounded latest evaluation records per binding
  (or explicit request evaluations) sorted by contract name/version/pathGlob/
  evaluatedAt; missing required evaluation is listed as `state: "unavailable"`
  with gap, never omitted as pass. Full drift report is fetched from
  `GET /api/v1/contracts/evaluations/{evaluationId}` (ADR 0011).
- `outcome` aggregation: `unavailable` if required evidence missing/corrupt/
  truncated; else `failed` if any required quality/contract check failed/
  broke; else `warned` if only advisory warnings; else `passed` if any
  applicable evidence passed; else `absent` when there is neither producer
  quality policy nor contract binding. `complete` is false whenever `gaps`
  is non-empty or `truncated` is true.

### 6. Consumers — `GET /api/v1/datasets/consumers`

Query: `repo`, `ref` (required); optional `jobsLimit` (default 100, max 1000).

`DatasetConsumers` uses the existing impact derivation and field shapes
(`DatasetImpact`) so downstream semantics stay identical:

```json
{
  "schemaVersion": 1,
  "revision": { "repo": "extract", "ref": "master", "kind": "branch",
                "commit": "0123456789abcdef", "branch": "master" },
  "affectedPipelines": [
    {
      "pipeline": "chunk",
      "role": "direct",
      "hop": 0,
      "branches": ["master"],
      "via": ["extract"],
      "bindings": [
        {"path": [], "key": "documents", "repo": "extract", "branch": "master",
         "head": "0123456789abcdef"}
      ],
      "stopped": false,
      "state": "running",
      "version": 2,
      "outputBranch": "candidate",
      "blockedBy": [],
      "jobs": [],
      "jobCount": 0,
      "jobsTruncated": false
    }
  ],
  "affectedBranches": ["master"],
  "summary": {
    "direct": 1, "downstream": 0, "total": 1,
    "stopped": 0, "blocked": 0, "affectedJobs": 0
  },
  "warnings": []
}
```

`affectedPipelines`, `affectedBranches`, `summary`, and `warnings` have the
exact field semantics and deterministic ordering documented in
[`dataset-analysis-contracts.md`](dataset-analysis-contracts.md) (`impact`):
direct consumers at hop 0, transitive downstream propagation, stopped/
blocked tracking, sorted bindings/branches/warnings, and bounded `jobs` with
`jobCount`/`jobsTruncated`. The page-facing endpoint exists so the dataset
page has one stable contract path for consumers; it must share the impact
derivation implementation rather than fork semantics.

### 7. History — `GET /api/v1/datasets/history`

Query: `repo`, `ref` (required; branch, commit, or tag); optional `limit`
(default 50, max 200), `offset` (default 0).

```json
{
  "schemaVersion": 1,
  "repo": "extract",
  "branch": "master",
  "head": "0123456789abcdef",
  "commits": [
    {
      "id": "0123456789abcdef",
      "repo": "extract",
      "branch": "master",
      "parentId": "fedcba9876543210",
      "description": "promote extract",
      "createdAt": "2026-12-18T10:00:00Z",
      "finished": true,
      "empty": false,
      "lifecycle": "finished",
      "provenance": ["1111111111111111"]
    }
  ],
  "total": 12,
  "limit": 50,
  "offset": 0,
  "hasMore": false,
  "truncated": false
}
```

- `branch` is the effective branch (named branch or commit record branch
  defaulting to `master`); `head` is the resolved commit id.
- `commits[]` walks the commit parent chain from resolved commit, newest
  first, cycle-guarded (same protocol as existing commit history walking),
  with a hard traversal cap (for example 10000 ancestors); reaching the cap
  sets `truncated: true` and an additive `gaps[]` entry
  `history_truncated`. `offset` skips ancestors; `limit` bounds the page;
  `total` is the exact chain length when known, or `null` (explicit) when it
  could not be counted within bounds (page displays "at least N"). Fields
  mirror commit record metadata (`lifecycle`, `lifecycleReason`,
  `managedJobId`, `managedPipeline` included when present).
- Promotion history is not embedded: the History tab fetches existing
  `GET /api/v1/promotions?destination=<repo>@<branch>&limit=<n>` (newest-first
  records, `truncated`) and merges it with the commit timeline client-side,
  showing promotion records, statuses, source/rollback revisions, and links
  to `GET /api/v1/promotions/{id}`.
- Per-file history uses existing `GET /api/v1/commits/{id}/files/{path}?history=1`
  (file history listing) or `trace` earlier versions from the Preview tab.

## Promotion and rollback tabs

Promote and Rollback are guarded workflows, not separate mutation APIs. They
must use the existing contracts in [`promotion.md`](../guides/promotion.md) and
[`adr/0004-dataset-promotion.md`](../adr/0004-dataset-promotion.md):

### Promote tab

1. **Selection:** source is the page's resolved revision (display
   `repo@ref` canonicalized with resolved commit); destination is a branch in
   the same repo (default `repo@<effectiveBranch>`; page shows the
   destination's current head and open commits after plan). `validationPolicy`
   (`require` default, `advisory` if environment policy permits/requested) and
   `allowEmpty` are explicit options; a recovery override `{actor, reason}` is
   offered only if the environment policy allows overrides and the caller has
   permission (never prefilled).
2. **Preview:** `POST /api/v1/promotions/plan` with `{action:"promote",
   source, destination, validationPolicy, allowEmpty, maxDiffFiles}`. Render
   the returned `PromotionPlan`: action/planHash, source/destination revisions,
   expected destination head, diff counts/files/size deltas, provenance and
   producer eligibility, validation checks (quality, contract/drift,
   provenance, producer), downstream impact, delivery preview, rollback
   revision, blocking entries, warnings, `applyable`, no-op state. The tab
   must surface blocking/warnings and missing evidence; it must never hide a
   non-applyable plan.
3. **Apply:** only when the caller is authorized and confirmed. Generate a
   cryptographically random 32-hex `idempotencyKey` once per confirmed action
   and keep it for retries; submit `POST /api/v1/promotions` with
   `expectedDestinationHead` from the reviewed plan, `expectedSourceCommit`,
   `expectedPlanHash`, policy/options/override exactly as reviewed, and the
   key. Confirmation modal shows source/destination/heads and change summary.
   Display the returned `PromotionRecord` (status, result, delivery, audit id,
   replayed flag). Handle refusals using the structured promotion error codes
   (409 stale head → re-plan; 422 validation → show checks; ambiguous
   connection loss → query `GET /api/v1/promotions/by-key/{key}` or retry the
   same request/key, never generate a second key automatically). A no-op
   returns status `noop` and does not move the branch.
4. **Read-only fallback:** if the page runs in the existing read-only
   Sandman Console mode or the caller lacks write permission, the plan remains
   visible and the apply action is disabled with an explanation and the
   equivalent `sandman promote apply ... --idempotency-key ...` command for
   CLI use. A page GET must never trigger apply.

### Rollback tab

1. **Selection:** destination branch defaults to the current
   `repo@<effectiveBranch>`; show latest completed promotion record for the
   destination and whether rollback is currently available. The authoritative
   rollback plan is `POST /api/v1/promotions/plan` with `{action:"rollback",
   destination, promotionId?}`; render `rollbackRevision`, resulting diff
   back (base = current head, head = rollback revision), validation/policy
   evidence, downstream impact including `inconsistent` downstream entries
   that rollback does not recompute, and blocking/warnings. Rollback never
   notifies/replays downstream pipelines; the UI must state that.
2. **Apply:** `POST /api/v1/promotions` with `{action:"rollback",
   destination, promotionId?, expectedDestinationHead,
   expectedPlanHash, idempotencyKey}` (same confirmation/idempotency/lost-
   response handling as promote). Show `PromotionRecord` with `action:
   "rollback"`, `rollbackOf`, audit chain, and `downstreamTriggered: false`.

### Sandman Console write-mode boundary

The Sandman Console keeps all ordinary writes in the CLI, but enables the
guarded Promote/Rollback browser actions on the dataset page. Browser
mutations are limited to the existing `POST /api/v1/promotions` endpoint with
JSON bodies: `web/shared.js` exposes only the narrow `promotionPost` helper
(path must start with `/promotions`), the page requires explicit confirmation
and reuses one 32-hex idempotency key per reviewed plan, and
`api_promote_apply.go` rejects cross-origin browser applies (`Origin` host
mismatch or `Sec-Fetch-Site` other than `same-origin`/`none`) with 403
`forbidden` while leaving non-browser CLI/SDK requests allowed. Daemon
authentication gates the Sandman Console, API, and promotion mutations: HTTP Basic
Auth or the opt-in `rbac` slice (session/cookie Bearer authentication, with
CSRF/same-origin enforcement for cookie sessions); when auth is disabled the
trusted-LAN compatibility mode applies. Route-level permission checks are not
yet wired for these promotion routes, so do not present this as multi-user
authorization ([authentication.md](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)).
Apply controls disable themselves on 401 and always show the equivalent
copyable CLI command. The
promotion plan endpoint is read-only despite using POST and may be called from
the page for preview; no other mutation is triggered by navigation or polling.

## Data sources and derivation

| Displayed data | Durable source | Derivation notes |
| --- | --- | --- |
| Revision resolution | Repository refs, tags, commit records (`store`) | Shared deterministic resolver; commit-id-shaped refs never branch-fallback. |
| Commit metadata / lifecycle | Commit record, refs, provenance | Include finished/empty/parent/branch/description/timestamps/lifecycle/managed owner; no blob content. |
| File list / metadata | Resolved view (`ResolveViewByID`/`ListFiles`) + commit content hashes/sizes | Paginated/sorted in server; no blob reads for Browse; `total`/bytes exact or gap. |
| File preview/raw | Resolved view + content-addressed blob reader | Bounded reads up to maxBytes; raw download via existing file endpoint; no HTML/script execution. |
| Changed files / diff | Two resolved views or commit ancestry | Existing diff derivation; rename detection `"none"`; full-diff summary exact; bounded change page. |
| Quality evidence | Producer job records (output-commit index), durable `quality.json`/protected evidence, quality contracts, contract bindings/evaluations/drift reports (ADR 0011) | Missing/corrupt/unverified evidence explicitly unavailable; never synthesize pass; full reports fetched by reference. |
| Consumers | Pipeline records/inputs, delivery/trigger evidence, job records | Existing impact derivation shared (direct/downstream, stopped/blocked, bounded jobs). |
| Lineage / trace | Existing `/datasets/lineage`, `/datasets/trace` services | Unchanged field contracts; node/file/datum/log bounds apply. |
| History | Commit parent chain (cycle-guarded) | Bounded pagination; promotions fetched from durable promotion records (`promotions/`). |
| Promote/rollback | Promotion plan/apply services, delivery journal, validation/evidence, impact | Re-plans server-side at apply; expected heads/pins/idempotency; audit persisted under `promotions/`. |
| Authorization/scope | Workspace ownership index; daemon auth modes (Basic or opt-in `rbac` authentication/sessions) | Workspace/environment metadata and ownership are reported as scope data; complete per-resource RBAC permission checks are not yet wired on these routes, so filtering is not an authorization or tenant boundary. |

## UI layout and view needs

The Sandman Console is a no-build Vue 3 app using the presentational
`web/eva` components (see [`../web/eva/README.md`](../../web/eva/README.md)).
The dataset page is a new routed view following existing hash-router
patterns (`web/app.js`):

- Routes: `#/datasets/{repo}/{ref}` for the page (ref URL-encoded; supports
  branch/tag/commit); the active tab is encoded in the hash path or query
  (`#/datasets/{repo}/{ref}/{tab}` with `tab` one of `investigation`,
  `browse`, `preview`, `compare`, `lineage`, `quality`, `history`, `consumers`,
  `promote`, `rollback`), and the selected file/base/compare revision are query state so
  reload/deep links preserve context. Unknown routes keep the existing
  "unknown route" behavior.
- **Header:** breadcrumb/back link, repository + revision selector with
  resolved kind badge (`branch`/`tag`/`commit`), short commit id, branch,
  createdAt, description, and key chips: file count/bytes, quality outcome
  badge, contract/drift outcome badge, consumer summary, latest promotion
  state. Copyable `repo@ref`/commit id; previous/next revision affordances
  from history. Revision selector switches resolve through the same overview
  endpoint; errors show an `EvaAlert` without losing the current selection.
- **Tabs** (`EvaTabs` with badges where useful):
  1. **Browse** — file table (`EvaTable`) with path, size, short hash;
     prefix filter, sort path/size, pagination controls; click opens Preview;
     total/truncation notice; empty state; gap alerts (e.g. unreadable view).
     No client-side full-view fetch: always use the paginated files API.
  2. **Preview** — selected path from Browse/URL; metadata (size/hash/type/
     raw download link); preview panel by kind: text preformatted block,
     table (`EvaTable` or scrollable grid with sticky header), JSON formatted
     text/tree, image preview with size guard, binary metadata-only; explicit
     truncation/`previewAvailable:false` states; missing/unreadable/404
     errors; never inject file content as HTML.
  3. **Compare** — base/target/destination selectors (defaults: parent for
     changed-files; explicit `destination` optional); unified revision-review
     header and eight fixed-order answer cards (changes, inputs, pipeline,
     schema, quality, cost, promotion, downstream) with statuses, reasons,
     gaps, and evidence links from `/datasets/compare`; legacy summary stat
     cards (`EvaStat`) and changed-files table (status added/modified/deleted,
     sizes/delta, short hashes) with pagination from `/datasets/changed-files`
     or `/datasets/diff`; clicking a row opens preview at that revision/base;
     explicit base-unavailable/empty state and a warning plus legacy fallback
     when `/datasets/compare` is unavailable. No comparison bounds or
     cost-assumption controls are exposed in the form.
  4. **Lineage** — graph/ordered tree from `/datasets/lineage`: root-first
     nodes with producer pipeline/version/job/worker, input bindings/commits,
     file counts, manifest availability; node panel details; `complete:false`
     and `gaps[]` shown prominently (`EvaAlert`), truncated file/datum lists
     flagged; links to job/pipeline pages and trace; node limits and files
     bounding shown.
  5. **Quality** — outcome summary card (passed/failed/warned/unavailable/
     absent), producer jobs list with quality state and links to existing job
     quality reports, checks/evidence table, contract bindings and drift
     evaluations with findings counts/severity, baseline info, gaps and
     `complete`/`truncated`; explicit "no quality evidence" vs "evidence
     unavailable/corrupt" messaging; full report fetch on demand; link to
     contract/drift report and promotion preview validation.
  6. **History** — commit timeline table/list from `/datasets/history` with
     pagination, description/time/parent/short id/finished/lifecycle; merged
     promotion history table from `/promotions?destination=...` showing
     action/status/source/result/rollback/audit id with links; selecting a
     commit updates the page revision; per-file history available from
     Preview.
  7. **Consumers** — summary cards (direct/downstream/total/stopped/blocked/
     affected jobs), affected pipelines table with role/hop/pipeline/state/
     branches/via/bindings/blockedBy/job count, expandable bounded jobs with
     links to job views; warnings and truncated/gaps banners; direct link to
     pipeline page; shared impact semantics.
  8. **Promote** — source summary, destination branch selector with current
     head/open-commit warning, policy/allow-empty/override inputs, "Preview
     plan" button; plan sections: blocking `EvaAlert` list, warnings, diff
     table/summary, provenance/producer eligibility, validation checks
     (quality/contract/drift/provenance), downstream impact, delivery
     preview, rollback revision, plan hash; Apply button only when applyable
     + authorized + write mode, with confirmation modal; result/refusal
     panel with audit id/status/replayed and by-key recovery affordance;
     read-only fallback with copyable CLI command.
  9. **Rollback** — destination/latest promotion summary, rollback
     availability, preview plan (rollback revision, reverse diff summary,
     downstream/`inconsistent` warnings, policy checks), apply with same
     confirmation/idempotency/lost-response flow; explicit "does not notify
     or replay downstream" notice; read-only fallback command.
- **States:** loading, empty, partial/truncated, unavailable/gap, unauthorized/
  forbidden, not found, and action-error states are distinct; no silent
  empty tables on errors; all gap/truncation flags from APIs are rendered.
  Polling is bounded and paused when the page is hidden; plan/apply actions
  never auto-retry with a new idempotency key.
- **Data/layout needs:** the page needs only bounded, indexed API responses;
  no direct filesystem or blob access; server-side authorization/ownership;
  fixed/tabular numeric formatting; responsive tables with horizontal scroll
  for wide evidence; accessible tab semantics/keyboard navigation provided
  by `EvaTabs`, status plates by `EvaStatus`/`EvaAlert`, and no custom
  fetch/state library required beyond the existing `shared.js` helper (plus a
  narrowly scoped POST helper for promotion plan/apply when write mode is
  enabled).

## Bounds and error summary

| Endpoint | Bounds / default / cap | Errors and signals |
| --- | --- | --- |
| `/datasets/overview` | `jobsLimit` 100/1000; `evaluationsLimit` 20/100; changed summary full; no file paths | 400 bad query/ref/base; 404 repo/ref; `gaps[]`, `truncated`; quality/contract missing explicit. |
| `/datasets/files` | `limit` 200/1000; `offset` >= 0; prefix literal | 400 invalid prefix/sort/limits; 404 missing; `hasMore`, `nextOffset?`, `truncated`, gaps. |
| `/datasets/file` | `maxBytes` 262144/1048576; `maxRows` 200/1000 | 400 invalid path/limits; 404 path; `previewAvailable:false` reason; `truncated`/`truncation`. |
| `/datasets/changed-files` | `limit` 200/1000; offset; base same-repo | 400 invalid base/limits; 404 missing; `hasBase`, `baseSource`, pagination, summary full. |
| `/datasets/compare` | `jobsLimit` 100/1000; `maxFiles` 50/200; `maxRows` 500/5000; `maxBytes` 1048576/8388608; optional same-repo `base`/`destination` | 400 invalid ref/base/bounds/assumptions; 404 missing repo/revision or unresolvable destination; deterministic document with explicit statuses, gaps, truncation, and evidence targets. |
| `/datasets/journey` | `jobsLimit` 100/1000; `evaluationsLimit` 20/100; `maxFiles` 50/200; `maxRows` 500/5000; `maxBytes` 1048576/8388608; optional `base`/`destination`/`job`/`pipeline`/`snapshot`/`destinationCommit` | 400 invalid query/ref/base/bounds or `job_not_related`/`focus_mismatch`/`pipeline_not_related`/invalid destination (focus rejections carry `recoveryLink`); 404 missing repo/revision/base (deleted source revision stays 404); deleted verified producer returns 200 historical findings with explicit unavailable focus; deleted/moved destination returns 200 historical findings with explicit promotion/recovery unavailability or movement gaps; fixed nine stages with closed statuses, reasons, gaps, evidence, links; additive concise `summary`, `baseRelationship`, `reproducible`, and `incidentSummary` (cause vs limitations, parent/comparison-base labels, absolute link or command fallback); subject/base/destination resolved once with separate `requested`, `navigation` identity, and `observed` head metadata; snapshot links/evidence pinned to resolved subject/base commits (`mode: "snapshot"`, `commit`, pinned `ref`/`base`) while explicitly labelled `mode: "live"` links follow mutable branch refs (`latest-browse`, `branch-history`, `destination-live`); promotion source pinned to subject commit with live destination observation separate from `findingsSnapshot`; snapshot mismatch reported via `snapshotMatch` rather than error; explicit `current_head_moved`/`branch_moved_during_request`/`current_head_unavailable`/`destination_head_moved`/`destination_moved_during_request`/`destination_head_unavailable` gaps; deterministic aggregation, `complete` false on any gap/truncation. |
| `/datasets/quality` | `jobsLimit` 50/200; `evaluationsLimit` 20/100 | 404 missing repo/ref; unavailable/missing/truncated gaps; never pass on missing required evidence. |
| `/datasets/consumers` | `jobsLimit` 100/1000 | 404 missing; warnings sorted; jobs bounded with count/truncated. |
| `/datasets/history` | `limit` 50/200; cap 10000 ancestors | 404 missing; `truncated`/`gaps`; `total` may be explicit null when not counted within bounds. |
| `/datasets/diff`, `/lineage`, `/impact`, `/trace` | Existing contracts | Unchanged. |
| `/promotions/plan`, `/promotions` | Existing promotion contracts (maxDiffFiles 1000/10000, limits, idempotency) | Existing structured promotion errors and status mapping; apply 409/422 etc. |

## Acceptance test sketch

- Contract tests for each new document's exact field keys, omitted vs explicit
  `null` (`base`, `total`, `activePromotionId`, `nextOffset`), array presence,
  deterministic ordering, defaults/caps/400 validation, 404/401/403 errors,
  gap/truncation semantics, and secret-redaction sentinels (file preview
  content, logs/trace links).
- Derivation parity tests: `changed-files` equals diff derivation for parent/
  explicit base; `consumers` equals impact derivation; overview summaries
  match full endpoint totals; history matches commit parent walk and cycles;
  quality aggregation never converts missing/corrupt/mismatched evidence into
  pass.
- Preview safety/bounds: text/table/json/image/binary classification, byte/row
  truncation, invalid UTF-8/binary fallback, SVG/HTML not rendered as active
  content, unreadable blob gap, raw download path.
- Promotion/rollback page flows exercise plan-only reads, confirmation/pins/
  idempotency key reuse, lost-response by-key recovery, stale-head re-plan,
  read-only fallback, authentication/CSRF/write-mode behavior consistent with
  the documented partial route authorization, and no mutation from GET.
- UI view tests (conformance/web) for routes, tab switching/deep links,
  loading/empty/gap/error states, keyboard tab behavior, and that plan data
  renders blocking/warnings/truncation without hiding evidence.
