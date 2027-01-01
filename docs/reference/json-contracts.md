# JSON output and scripting contracts

Status: Stable — current JSON envelope, schema-version, error, exit-code,
redaction, and per-command document contract.

Sandman's product commands expose stable, machine-readable JSON alongside
their human output. This page is the shared contract for `explain`, `doctor`,
`check`, `storage` and `retention`, `job reproduce` and `job replay`,
`artifacts` and `fetch`, the declarative project commands (`validate`,
`plan`, `apply`, `status`), `backfill`, promotion (`promote plan|apply|rollback|inspect|list`),
dataset analysis (`investigate`, `diff`, `lineage`, `impact`), file-level provenance (`trace`),
and versioned dataset contracts (`contract`).

Additional bounded capability commands use the same envelope, schema-version,
redaction, and exit-code rules with contracts in their linked documents:
identity/sessions/OIDC (`access`, `user`, `service-account`, `token`,
`session`, `invite`, `provider`) in
[authentication.md](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional);
approval/risk-gate requests (`promote approval`) in
[promotion.md](../guides/promotion.md#bounded-approval-stages-and-risk-gates);
selected replication (`replication`) in
[dataset-replication.md](../guides/dataset-replication.md);
filesystem object-store mirror (`object-store`) in
[shared-object-storage.md](../operations/shared-object-storage.md);
federation status (`federation status`) in
[federated-execution-prototype.md](../architecture/federated-execution-prototype.md);
and capacity (`capacity report|history|config|set|sample`) in
[capacity-planning.md](../operations/capacity-planning.md). Their presence
is bounded/opt-in and does not upgrade qualification levels
([feature-boundaries.md](../architecture/feature-boundaries.md),
[qualification-matrix.md](../contributing/qualification-matrix.md)).

## Shared rules

- **Same data for humans and JSON.** Human rendering and `--json` are two
  views of one report value returned by the client or project package. A
  field is not computed specially for JSON.
- **One document per success.** Successful `--json` output is a single
  indented JSON object on stdout followed by a newline. Nothing else is
  written to stdout in JSON mode.
- **Errors go to stderr.** Failures emit a single JSON error envelope on
  stderr (see below) and exit nonzero. If a domain report was already written
  to stdout (for example an invalid `validate` report, a failed replay
  result, or a failed backfill record), it stays intact on stdout and the
  envelope is written to stderr.
- **Schema versions.** Every product JSON document carries a camelCase
  `schemaVersion` integer. Version `1` is the current contract for each
  command family. Existing versioned documents keep their existing fields
  and constants. New commands add `schemaVersion` without renaming or
  removing existing fields. If an older daemon response omits the field, the
  CLI injects the current version for that document; a server-provided
  nonzero version is preserved, including nested manifest versions.
- **Stable field names and deterministic output.** Field names are fixed and
  camelCase. Struct fields have stable ordering and Go's encoder sorts map
  keys, so identical inputs produce byte-identical output. Arrays are
  rendered in the order returned by the command's documented sort order.
  Fields marked `omitempty` in the table notes are present only when they
  carry a value; all other listed fields are always present.
- **Incremental execution explanation.** `ExplainJob` additively carries
  `incremental` (`client.JobIncremental`, `schemaVersion: 1`) computed
  read-only at `GET /api/v1/explain/job/{id}` from durable job evidence:
  `available`, `cachePolicy` (`mode`: `live|isolated-historical|none`,
  `namespace`), `executionIdentity` (`pipelineVersion`, `specCommit`,
  `transformHash`, `imageDigest`, `execConfigHash`, `complete`), `counts`
  (`total`, `processed`, `recovered`, `failed`, `skipped`, `remaining`,
  `byReason[]` of `{code,count}`), bounded `datums[]` (default/max 200,
  explicit `datumsTruncated`; each datum has `datumId`, `outcome`,
  `reasonCode`, `source`, `provenance`, `inputHash`, `previousJobId`,
  prior outcome/output evidence, carried-replay provenance, fixed-order
  `mismatchFields[]` over `pipelineVersion, specCommit, transformHash,
  imageDigest, execConfigHash`, and stable `evidence[]` targets, plus
  additive `observedDecision` (recorded decision metadata: `recorded`,
  `reason`, `source`, `priorJobId`, `previousOutcome`,
  `previousOutputCommit`, `mismatchFields[]`, present only when the durable
  datum result carries a recorded decision) and optional `relatedHistory`
  (supplementary inferred predecessor evidence: always `provenance:
  "inferred"`, `jobId`, `outcome`, `outputCommit`)),
  `historyScanTruncated`, `historyScanUsed`, `historyScanNotNeeded`,
  `historyScanRecordsRead`, `transferCache` (explicit `available:false` +
  `worker_cache_evidence_unavailable` gap when no per-job worker-cache
  evidence exists; fleet counters are never attributed to one job),
  `gaps[]`, and `complete`. Counts invariants: `total =
  processed+recovered+failed+skipped+remaining`; `byReason` counts sum to
  `total`; zero-count reasons are omitted; `skipped` equals the sum of
  skipped-outcome reasons; executed counts equal the sum of execution
  reasons; `remaining` equals not-dispatched.
  **Decision-first precedence and provenance.** Each new datum result
  records the execution-time cache decision (`cacheDecision`: reason,
  source, prior outcome/output commit, `priorJobId` and identity mismatch
  fields). Cache-table entries record their `producerJobId`; the planner
  stamps the actual predecessor `priorJobId` when that identity is
  available and keeps the field absent for legacy entries. The recorded
  decision is processed before any predecessor derivation. When present,
  that recorded evidence wins and `provenance` is `observed`; reasons
  derived from the current job's own recorded state or policy are also
  `observed`. Observed primary fields (`reasonCode`, `source`, `provenance`,
  `previousJobId`, `previousOutcome`, `previousOutputCommit`, `evidence`)
  are populated only from the recorded decision or the current job's own
  state — reconstructed history never fills them. An intentionally absent
  predecessor (for example recorded `new_datum`) stays absent even when
  unrelated earlier jobs exist, and deleting unrelated history leaves
  recorded decision fields byte-identical. Reasons reconstructed from a
  bounded scan of eligible earlier job records are marked `inferred`;
  supplementary inferred predecessor evidence is exposed only in the
  separate `relatedHistory` field (and primary previous fields only when
  the primary reason itself is inferred from that history). Missing,
  pruned, truncated, untimed or ambiguous history yields `provenance:
  "unknown"` — never `new_datum` from absence.
  **Domain ownership.** These decision-first precedence, history
  eligibility/ordering, cache namespace, reason selection, gap and count
  rules live in `internal/execution/incremental.go`; the root API adapter
  supplies durable record/blob access, the bounded scan and navigation links.
  **Scan avoidance and legacy gaps.** When every dispatched datum carries
  complete recorded decision evidence, the bounded job-history scan is not
  consulted: `historyScanNotNeeded: true`, `historyScanUsed: false`,
  `historyScanRecordsRead: 0`, and any caller-supplied truncation flag is
  ignored. A recorded decision is complete when reason and source are
  present and every predecessor-dependent reason carries `priorJobId`;
  `new_datum` is complete with an intentionally absent predecessor. Missing
  legacy decisions consult the bounded scan and add
  `cache_decision_reconstructed` (reason and predecessor fields inferred);
  recorded decisions missing required predecessor identity add
  `cache_decision_incomplete` while keeping observed fields unchanged and
  placing any reconstructed predecessor only in `relatedHistory`.
  `historyScanUsed: true` reports that the scan was consulted and
  `historyScanRecordsRead` counts eligible earlier job records considered
  (bounded by the scanner cap; 0 when skipped).
  A predecessor is eligible only when it is the same pipeline and cache
  namespace, has the same live-versus-historical class (replay and backfill
  namespaces are isolated from live history and from each other), and its
  recorded finish time is strictly before this job's execution start.
  Current, future, concurrent and equal-boundary jobs are excluded; ties
  among eligible predecessors resolve deterministically by finish time,
  start time, then id (latest wins). One primary reason per datum,
  deterministic precedence: recorded decision; `not_dispatched`; skipped →
  `carried_replay_result`, `live_dedup_hit`, `historical_dedup_hit`, else
  `unknown` (paired with `cache_reason_unavailable`, never inferred from
  `skipped` alone); executed → `failed_only_selected`,
  `replay_force_execute`, `reprocess_requested`, then predecessor-based
  `new_datum` (observed only when recorded at execution time),
  `cache_miss_input_changed`, `cache_miss_previous_failure`; absent
  eligible predecessor evidence without a recorded decision →
  `insufficient_history` with a `cache_reason_unavailable` gap; historical
  identity/entry checks → `cache_miss_identity_unavailable`,
  `cache_miss_identity_mismatch`, `cache_entry_unavailable`;
  `cache_policy_none`; else `unknown` with a gap. A truncated job scan
  sets `historyScanTruncated: true` and adds a `history_scan_truncated`
  gap whenever reconstruction is used; untimed/ambiguous same-scope jobs
  add `history_ordering_ambiguous`. Historical jobs never read the mutable
  live dedup table. `DatumInfo` additively carries the matching
  `incremental` object (`client.IncrementalDatum`) on
  `GET /api/v1/jobs/{id}/datums` and `/datums/{datumID}`. Legacy terminal
  records without per-datum evidence return `available:false`,
  `datum_evidence_unavailable` gap, and no guessed reason codes. Repeated
  requests over unchanged state are byte-identical; explaining an earlier
  job is immutable when later jobs are recorded. No host paths, worker
  addresses, or secrets are included. `sandman explain job` and
  `sandman datum inspect` render the same values in human output
  (including provenance, history scan status and truncation) with explicit
  `decision=observed(...)`, `decision=not_recorded` and
  `relatedHistory=inferred(...)` labels, and expose the full
  server-returned JSON with `--json`; human datum/gap lists are bounded to
  20 entries with explicit truncation notes. The Sandman Console job and
  datum views render the same explanation with counts, reason codes,
  provenance, observed decision and inferred related history separately,
  evidence links, explicit unavailable/truncated/ambiguous history states,
  and gaps.
- **No secrets.** JSON documents, human output, and error envelopes never
  include secret values. Reproducibility manifests and artifact metadata
  record secret names only. The CLI redacts the configured auth password,
  its Basic Auth token, and common `password=...`, `secret: ...`, `token=...`
  assignment shapes from JSON output and error messages. Tests use a
  sentinel credential value to prove it never appears in stdout or stderr.

## Error envelope

All product commands emit the same envelope on stderr for failures in JSON
mode, including Cobra positional-argument and flag validation errors. In
human mode, errors keep the existing human wording and are not replaced by
JSON.

```json
{
  "schemaVersion": 1,
  "error": {
    "code": "not_found",
    "message": "storage: job \"j1\" not found (404)",
    "exitCode": 1,
    "status": 404
  }
}
```

| Field | Meaning |
|---|---|
| `schemaVersion` | Error envelope schema version, currently `1` (`JSONErrorSchemaVersion`). |
| `error.code` | Stable machine-detectable category (table below). |
| `error.message` | Human-readable, redacted error text. |
| `error.exitCode` | Process exit code the command returns for this failure. |
| `error.status` | Optional HTTP status for daemon API failures; omitted for local/usage errors. |

Daemon API errors may additionally carry a stable `recoveryLink` field (for
example a revision-only `#/investigate/<repo>/<subjectCommit>` route for
focus rejections); the CLI includes it in the redacted `error.message`.

Stable error codes:

| Code | Meaning | Exit code |
|---|---|---|
| `usage_error` | Invalid flags, missing/extra positional arguments, or invalid command options. | `2` |
| `validation_failed` | Local project definition/plan validation failed, including `validate --json` reports with `valid:false`. | `1` |
| `api_error` | Control plane returned a non-2xx response other than 401/403/404. | `1` |
| `not_found` | Control plane returned 404 or a referenced object was not found. | `1` |
| `unauthorized` | Control plane returned 401 or 403. | `1` |
| `daemon_unreachable` | Control plane connection failed (refused, reset, timeout, DNS, EOF). | `1` |
| `operation_failed` | A command-level failure such as a failed replay, failed backfill, failed retention apply, or artifact verification failure. | `1` |
| `cursor_expired` | Durable event cursor precedes retained history (HTTP 410); additive error fields `oldestAvailableSeq` and `oldestAvailableCursor` identify the retained floor. | `1` |
| `invalid_cursor` | Durable event cursor is malformed, from another log, or bound to a different filter (HTTP 400). | `1` |
| `cursor_epoch_mismatch` | Durable event cursor came from a different log epoch after reset/restore (HTTP 409). | `1` |
| `idempotency_conflict` | Same idempotency key reused with a different request body (HTTP 409). | `1` |
| `critical` | `doctor --fail-on-critical` found a critical health report. | `2` |

Exit code summary: `0` success, `1` runtime/API/validation failure, `2`
usage or argument validation failure (and `doctor --fail-on-critical` when
the report is critical). Command output on stdout is still emitted before a
`critical` envelope.

## Per-command modes

| Command | JSON flag | Document and `schemaVersion` |
|---|---|---|
| `explain pipeline\|job\|commit\|worker <ref>` | `--json` | `ExplainPipeline`, `ExplainJob`, `ExplainCommit`, `ExplainWorker` plus `schemaVersion: 1` (`ExplainSchemaVersion`). `ExplainJob` and `ExplainCommit` additively include the revision-assessment summary (`assessment`) for terminal/produced revisions and omit it for non-terminal jobs; commit assessments aggregate producer decisions conservatively or report `external`/`external_unassessed`. `ExplainJob` and `ExplainCommit` also expose the additive read-only producer-disposition summary (`disposition`) when applicable; see [Producer-disposition summary fields](#producer-disposition-summary-fields). Fields are documented in [runbook-operations.md](../operations/runbook-operations.md) and [revision-assessment.md](../guides/revision-assessment.md). |
| `doctor` | `--json` | `client.HealthReport` (`schemaVersion: 1`, `client.HealthSchemaVersion`) including the additive `producerDispositions` coverage block (`known`, `managed`, `manual`, `valid`, `complete`, `partial`, `failed`, `abandoned`, `unknown`, `missing`, `unverified`, `unreadable`, `unsupported`, `conflict`, `mismatch`, `lifecycleMismatch`, `dangling`, `truncated`, bounded `samples[]`, and `remediations[]`). `--fail-on-critical` prints the report then emits the `critical` envelope on stderr and exits `2`. |
| `check` | `--json` | The same `HealthReport` as `doctor --json`. Additive managed-commit lifecycle counts (`managedCommits`, `openManagedCommits`, `abandonedCommits`, `retainedCommits`, `discardedCommits`) and the `abandoned_commits` warning surface rejected outputs; `producerDispositions` warns on missing/unknown/unreadable/unsupported/conflicting/mismatched managed evidence while counting manual revisions separately. `check --deep [--repo|--job] [--verify-blobs] --json` emits `client.DeepCheckReport` (`schemaVersion: 1`) documented in [deep-check.md](../operations/deep-check.md); logical findings use the `consistency_failed` envelope and exit `1`. |
| `storage` | `--json` | `client.StorageReport` plus `schemaVersion: 1` (`StorageSchemaVersion`). The additive `dispositions` block reports `{root, commits, records, bytes}` for the disposition root (no paths/contents). Other fields in [storage-retention.md](../operations/storage-retention.md). |
| `retention plan` | `--json` | `client.RetentionPlan` plus `schemaVersion: 1` (`RetentionPlanSchemaVersion`). |
| `retention apply` | `--yes --json` | `client.RetentionApplyResult` plus `schemaVersion: 1` (`RetentionApplySchemaVersion`). Missing `--yes` is a `usage_error` with exit `2`. A completed apply with errors prints the result on stdout then emits `operation_failed` on stderr and exits `1`. |
| `job reproduce <job-id>` | deliberate exception, no `--json` | Its default stdout is already the `client.ReproduceManifest` JSON document (`schemaVersion: 1`, `client.ReproduceSchemaVersion`). With `--export <path>` stdout is the human confirmation `wrote <path> (schemaVersion 1)` and the file contains the same JSON document. Errors on stderr always use the JSON envelope because this command's stdout contract is JSON. See [reproduce-replay.md](../guides/reproduce-replay.md). |
| `job replay <job-id>` | `--json` | `client.ReplayResult` plus `schemaVersion: 1` (`ReplayResultSchemaVersion`). Additive provenance fields include `pipelineVersion`, `specCommit`, `cachePolicy`, `cacheReason`, `executed`, `carried`, `identity`, `carriedOutputs`, `sideEffects`, `executionPlan`, `executionPlanHash`, and `planComparison` (see [reproduce-replay.md](../guides/reproduce-replay.md)). A failed or unreplayable replay prints the result on stdout, emits `operation_failed` on stderr, and exits `1`. |
| `artifacts <job-id>` | `--json` | `client.JobArtifactsPage`, which embeds the manifest fields (`schemaVersion: 1`, `client.ArtifactSchemaVersion`) plus `total`, `offset`, `limit`, `hasMore`, and optional `nextOffset`. See [artifacts-cli.md](../guides/artifacts-cli.md). |
| `fetch <ref>:/path --output <path>` | `--json` | `FetchMetadata` (`schemaVersion: 1`, `FetchMetadataSchemaVersion`). Human mode keeps `wrote <path> (<size>)`. See below. |
| `validate <file>` | `--json` | `project.Report` plus `schemaVersion: 1` (`ProjectReportSchemaVersion`). Always prints the report on stdout, even when `valid:false`; invalid reports also emit `validation_failed` on stderr and exit `1`. See [project-definition.md](../guides/project-definition.md). |
| `plan <file>` | `--json` | `project.Plan` plus `schemaVersion: 1` (`ProjectPlanSchemaVersion`). An invalid local file emits only the `validation_failed` envelope on stderr before contacting the daemon. |
| `apply <file>` | `--json` | `project.ApplyResult` plus `schemaVersion: 1` (`ProjectApplySchemaVersion`). Uses `--idempotency-key <key>` for retry/discovery after a lost response; additive optional fields `idempotencyKey` and `replayed` may be present. A definite 4xx rejection is `api_error` (or `not_found`/`unauthorized` by status) with exit `1`; an ambiguous connection loss/EOF is `daemon_unreachable`, and a duplicated rejected deployment outcome is `operation_failed`, both exit `1`, with the retry key named in the message. See [project-definition.md](../guides/project-definition.md) and the recovery procedure in [runbook-operations.md](../operations/runbook-operations.md). |
| `status <project>` | `--json` | `project.StatusReport` plus `schemaVersion: 1` (`ProjectStatusSchemaVersion`), including additive `operational` configuration/data fields (definition sync, workers, inputs, last run, output, quality, promotion eligibility) with explicit known flags; an invalid local file emits the `validation_failed` envelope on stderr. See [project-definition.md](../guides/project-definition.md#operational-status-operational). |
| `backfill plan [repo]` | `--json` | `backfill.Plan` (`schemaVersion: 2`, `backfill.SchemaVersion`). See [backfill.md](../guides/backfill.md). The SDK uses the same document from `POST /api/v1/backfills/plan`. |
| `backfill execute\|status\|cancel` | `--json` | `client.BackfillRecord` (`schemaVersion: 2`, `client.BackfillSchemaVersion`; legacy v1 records migrate on load). Additive `sideEffects` and `frozenPipelines` record the historical execution policy and frozen pipeline snapshots. A failed execute prints the record on stdout, emits `operation_failed` on stderr, and exits `1`. |
| `promote plan <source> --to <destination>` | `--json` | `client.PromotionPlan` (`schemaVersion: 1`): action, `planHash`, revisions, destination/expected head, diff/size deltas, provenance, validation/quality evidence, downstream impact (rollback plans include `downstreamPolicy` and per-entry `downstreamOutcome`), optional `downstreamConsistency[]` per-promotion evidence, delivery preview, rollback revision, blocking/warnings, and destination-scoped `managedCommits` lifecycle diagnostics (when present). See [promotion.md](../guides/promotion.md). |
| `promote apply <source> --to <destination> --expected-head <commit>` | `--json` | `client.PromotionRecord` audit manifest (`schemaVersion: 1`): id, status, idempotency key, request/plan hashes, source/destination heads, rollback revision, diff/provenance/validation/downstream/`downstreamConsistency`/delivery, result, and error. A rejection/conflict prints the record on stdout and emits the typed envelope on stderr with exit `1`. |
| `promote rollback <destination> --downstream none\|recompute\|restore` | `--json` | `client.PromotionRecord` (`schemaVersion: 1`) with `action: "rollback"`, rollback `downstreamPolicy`, per-downstream `downstreamOutcome` (`none`/`recompute`/`restore`), audit chain, and downstream `recomputeJobId`/`restoreTargetRevision` evidence as applicable. Default `none` preserves no downstream mutation/notification; `restore` refuses missing targets/evidence with `rollback_restore_unavailable`. |
| `promote inspect <id>` / `promote list` | `--json` | `client.PromotionRecord` / `client.PromotionList` (`schemaVersion: 1`, bounded `promotions[]` and `truncated`). See [promotion.md](../guides/promotion.md). |
| `host status` / `host drain <name>` / `host undrain <name>` | `--json` | `client.WorkerDrainStatus` / `client.WorkerDrainResult` (`schemaVersion: 1`, `client.WorkerDrainSchemaVersion`): draining/active state, in-flight leases, resource reservations, cancel policy/timeout/deadline, and queued/unplaced jobs waiting on drained hosts. Structured errors preserve the shared envelope and map 404 to `not_found`, 400/500 to `api_error`; human output redacts configured credentials and secret assignments. See [worker-draining.md](../operations/worker-draining.md). |
| `backup restore-drill <archive>` | `--json` | `backup.DrillResult` (`schemaVersion: 1`): archive basename, status, manifest metadata, file/byte counts, restored file count, checked record count, invalid record paths, state-inventory status, target/kept, duration, semantic fields, and with `--deep` additive `deepRequested`/`deepCheck`; failures use the shared structured error envelope (`consistency_failed` for deep findings). See [backup.md](../operations/backup.md) and [deep-check.md](../operations/deep-check.md). |
| `capabilities` | `--json` | `client.DaemonCapabilities` (`schemaVersion: 1`): daemon version, protocol range, supported worker protocols, daemon capabilities, and known worker capabilities. See [capabilities.md](capabilities.md). |
| `quotas status` / `quotas set --file` | `--json` | `client.QuotaStatus` (`schemaVersion: 1`, `client.QuotaSchemaVersion`): config, enabled/default admission, fleet/project/pipeline usage, active and waiting jobs, and diagnostics. See [quotas.md](../operations/quotas.md). |
| `notifications status` / `set` / `test` | `--json` | `client.NotificationStatus` (`schemaVersion: 1`, `client.NotificationSchemaVersion`): config (secret references only), pending/delivered/dead counts, and redacted delivery records (attempts, max attempts, next attempt, last status/error). See [notifications.md](notifications.md). |
| `connector validate` / `create` / `update` / `list` / `inspect` / `status` / `run` / `runs` / `pause` / `resume` / `reset-checkpoint` / `delete` | `--json` | `client.ConnectorReport` / `client.ConnectorInfo` / `client.ConnectorList` / `client.ConnectorStatus` / `client.ConnectorRun` / `client.ConnectorRunList` (all `schemaVersion: 1`, `client.ConnectorSchemaVersion`) with secret references only and redacted secret resolution outcomes; see [ADR 0008](../adr/0008-source-connectors.md). |
| `disk-pressure status` / `set` / `reclaim` | `--json` | `client.DiskPressureStatus` (`schemaVersion: 1`, `client.DiskPressureSchemaVersion`): config, storage, state/pause flag, last reclaim/failures, alerts. See [disk-pressure.md](../operations/disk-pressure.md). |
| `usage` | `--json` | `client.UsageReport` (`schemaVersion: 1`, `client.UsageReportSchemaVersion`): filter echo, provenance labels, totals, per-pipeline/per-job rows, persisted live usage, explicit missing-usage gaps, and bounded rows (`truncated`). Free-text metadata is redacted. See [usage-reports.md](usage-reports.md). |
| `cost estimate` / `cost compare` | `--json` | `client.CostEstimateReport` / `client.CostCompareReport` (`schemaVersion: 1`, `client.CostSchemaVersion`): echoed assumptions with `defaulted`, measured usage separate from estimates, per-item/aggregate availability with reasons, bounded backfill items (`truncated`), and right-minus-left deltas. Invalid targets/assumptions are `usage_error` exit `2` before any request; server validation/not-found map to `api_error`/`not_found`. Free-text metadata is redacted. See [cost-estimates.md](cost-estimates.md). |
| `contract validate` / `apply` (alias `create`) / `list` / `inspect` / `status` / `bind` / `bindings` / `unbind` / `check` (alias `drift`) | `--json` | `client.ContractValidationReport` / `client.ContractRecord` / `client.ContractList` / `client.ContractStatus` / `client.ContractBinding` / `client.ContractBindingList` / `client.ContractReport` (all `schemaVersion: 1`, `client.ContractSchemaVersion`). Strict local validation never contacts the daemon; apply assigns immutable versions idempotently by canonical hash; contracts may carry optional field `ai_context`/`extended_metadata` semantic metadata (human inspect output renders it quoted; metadata is included in the canonical hash and never changes evaluation semantics); status includes versions, selector bindings, pipeline `quality.contract` associations, and recent evaluation records; check returns the deterministic drift report. See [dataset-contracts.md](../guides/dataset-contracts.md), [ADR 0011](../adr/0011-dataset-contracts.md), [dataset-contract.schema.json](../dataset-contract.schema.json), and [dataset-drift.schema.json](../dataset-drift.schema.json). |
| `capacity report` | `--json` | `client.CapacityReport` (`schemaVersion: 1`, `client.CapacitySchemaVersion`): deterministic usage/queue/disk/cache/GPU/workers/quota snapshot, forecasts with explicit unknown trends and additive `projection`/`currentSource`/`projectedStatus`, `forecastPolicyVersion`, bounded `history` status, sorted warnings, explicit missing metrics, and bounded `diagnosis` findings. See [capacity-planning.md](../operations/capacity-planning.md). |
| `capacity history` / `capacity config` / `capacity set` / `capacity sample` | `--json` | `client.CapacityHistoryResponse`, `client.CapacityConfig`, `client.CapacitySampleResult` (`schemaVersion: 1`): bounded ascending history points/gaps/missing/truncated with filter echo, strict full history/forecast/scheduling config (defaults explicit, invalid bounds/unknown fields/trailing data rejected), and serialized manual sample metadata; structured server codes include `capacity_config_invalid`, `capacity_config_persistence_failed`, `capacity_history_disabled`, `capacity_history_sample_in_progress`, `capacity_history_invalid_filter`, and `capacity_history_incompatible`. History samples are labeled `measurement: "measured"`; projections are `estimate: "estimated"` or `"unknown"`. See [capacity-planning.md](../operations/capacity-planning.md). |
| `shutdown-status` | `--json` | `client.ShutdownStatus` (`schemaVersion: 1`, `client.ShutdownSchemaVersion`): running/draining/stopped state, policy/timeout, accepting-work flag, in-flight jobs, timestamps. See [shutdown.md](../operations/shutdown.md). |
| Job records (`job inspect`, explain, manifests) | `--json` | `job inspect --json` emits the `client.Job` record. Additive `timedOut`/`timeout` (structured deadline evidence), `quota` (admission decision), and `diskPressure` (paused admission decision) fields; manifests carry `timeout` when expired. See [deadlines.md](deadlines.md). Terminal job inspection adds `assessmentId`, `assessmentHash`, and the bounded `assessment` summary (`available`, `origin`, `persisted`, optional `id`/`assessmentHash`, `rulesVersion`, `classification`, `productionEligible`, `reasons[]`, `warnings[]`); non-terminal jobs omit `assessment`. Terminal job inspection also adds `dispositionId`, `dispositionHash`, and the bounded read-only `disposition` summary for jobs with an output revision; non-terminal and zero-output jobs omit `disposition`. `commit inspect`/`GET /api/v1/commits/{id}` add the same `disposition` object for full inspection (`?brief=1` omits it along with the subvenant scan). See [revision-assessment.md](../guides/revision-assessment.md) and [Producer-disposition summary fields](#producer-disposition-summary-fields).  Terminal failed/killed job inspection and `explain job` also add the bounded read-only `recovery` summary (`client.RecoverySummary`, `schemaVersion: 1`); see [failed-job-recovery-summary.md](../architecture/failed-job-recovery-summary.md). |
| Health report lifecycle fields | `--json` | `HealthReport` additively includes `diskPressureState`, `admissionsPaused`, `quotaEnabled`, `quotaActiveJobs`, `quotaWaitingJobs`, `notificationsEnabled`, `notificationPending`, `notificationDelivered`, `notificationDead`, `backupScheduleEnabled`, `backupScheduleFailures`, `backupScheduleArtifacts`, `drainedHosts` (when non-zero), `shutdownState`, and managed-commit lifecycle counts (`managedCommits`, `openManagedCommits`, `abandonedCommits`, `retainedCommits`, `discardedCommits`); alerts include `disk_pressure_admissions_paused`, `quota_waiting`, `notification_delivery_failing`, `backup_schedule_failing`, `daemon_shutdown`, and `abandoned_commits`. GC plans include the same managed-commit counts plus a non-destructive retention note when abandoned commits exist. See [metrics.md](../operations/metrics.md), [runbook-alerts.md](../operations/runbook-alerts.md), and [quality-gates.md](quality-gates.md). |
 | `diff <repo@v1> <repo@v2>` | `--json` | `client.DatasetDiff` plus `schemaVersion: 1` (`client.DatasetAnalysisSchemaVersion`): resolved revisions, `renameDetection: "none"` (renames are delete+add), summary counts/bytes, and a bounded page of changes (`total`, `limit`, `offset`, `hasMore`, optional `nextOffset`), plus additive `recordDiff` only when `--record-path`/`--record-key` are supplied (explicit path/key, small bounds, duplicate/missing-key/truncation reasons). See [dataset-analysis.md](../guides/dataset-analysis.md) and [dataset-analysis-contracts.md](dataset-analysis-contracts.md). |
| `compare <base> <head>` / `explain revision <repo@rev>` | `--json` | `client.RevisionComparison` plus `schemaVersion: 1` (`client.RevisionComparisonSchemaVersion`): resolved base/head (or explicit JSON `null` base with `baseSource: "none"`), effective bounds, base/head assessment summaries, and the eight fixed-order answers (`whatChanged`, `inputs`, `pipeline`, `schema`, `quality`, `cost`, `promotion`, `downstream`) with status, reasons, evidence targets, gaps, and truncation/completeness; optional destination promotion-plan projection and additive `whatChanged.recordDiff` only when `--record-path`/`--record-key` are supplied. `--destination`, bounds, and shared cost assumptions match the API; invalid flags or cross-repository inputs exit `2` before any request. See [revision-comparison-contracts.md](revision-comparison-contracts.md) and [revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md). |
| `lineage <repo@rev>` | `--json` | `client.DatasetLineage` plus `schemaVersion: 1` (`client.DatasetAnalysisSchemaVersion`): root-first commit nodes with files/hashes, producing job/pipeline version/worker, input bindings, immutable manifest and datum results, plus explicit `gaps[]`, `complete`, and `truncated`. See [dataset-analysis.md](../guides/dataset-analysis.md) and [dataset-analysis-contracts.md](dataset-analysis-contracts.md). |
| `impact <repo@rev>` | `--json` | `client.DatasetImpact` plus `schemaVersion: 1` (`client.DatasetAnalysisSchemaVersion`): affected pipelines with role/hop, branches, via, matched bindings, stopped/blocked state, bounded affected jobs, `affectedBranches`, `summary`, and `warnings`. See [dataset-analysis.md](../guides/dataset-analysis.md) and [dataset-analysis-contracts.md](dataset-analysis-contracts.md). |
| `trace <repo>@<rev>:<path>` | `--json` | `client.DatasetTrace` plus `schemaVersion: 1` (`client.TraceSchemaVersion`): resolved revision and artifact, selected datum plus `datumCandidates`, producing job/manifest, inputs, redacted pipeline transform, worker, bounded logs with state (`available`/`expired`/`pending`/`none`), earlier versions, explicit `gaps[]`, `complete`, and `truncated`. See [trace.md](../guides/trace.md) and [dataset-analysis-contracts.md](dataset-analysis-contracts.md). |

Other existing JSON command families follow the same versioned convention:
`job compare --json` emits `schemaVersion: 1` (`JobCompareSchemaVersion`) and
is documented in [job-compare.md](../guides/job-compare.md); health and alert JSON is
documented in [metrics.md](../operations/metrics.md) and [runbook-alerts.md](../operations/runbook-alerts.md).

### Promotion contracts

Promotion commands emit schema-version-1 documents (`client.PromotionSchemaVersion`)
with camelCase fields documented in [promotion.md](../guides/promotion.md). Promotion errors
keep the shared error envelope shape on stderr and additionally include stable
promotion fields when present: `code` (`invalid_request`, `invalid_source_ref`,
`invalid_destination_ref`, `invalid_validation_policy`, `invalid_downstream_policy`,
`invalid_idempotency_key`,
`promotion_not_found`, `destination_repo_not_found`, `destination_branch_not_found`,
`source_not_found`, `source_unfinished`, `destination_head_changed`,
`source_revision_changed`, `plan_stale`, `idempotency_conflict`,
`promotion_in_progress`, `promotion_aborted`, `rollback_unavailable`,
`rollback_stale`, `rollback_restore_unavailable`, `source_evidence_unavailable`,
`promotion_cross_repo_unsupported`,
`source_empty`, `validation_failed`, `validation_unavailable`,
`persistence_failed`, `internal_error`), `reason`, `promotionId`,
`idempotencyKey`, `expectedDestinationHead`, `currentDestinationHead`,
`replayed`, `blocking[]`, and `details[]` (provenance gaps). Status mapping:
invalid request/refs/policy/key → 400 (`api_error`); missing resources or
promotion id → 404 (`not_found`); stale head/pin/idempotency/rollback/in-progress
→ 409; validation failure/unavailable/cross-repo/empty source → 422
(`operation_failed` for failed validation gates); persistence/internal → 500
(`api_error`). CLI exit codes are `0` success, `1` runtime/API/validation
failure, and `2` usage/argument errors. `promote plan` and `promote plan
--action rollback` are read-only previews and do not append mutation audit
records; apply/rollback/idempotent retries are audited and return the persisted
record (with additive `replayed: true` on an idempotent replay). Credentials in
promotion errors/human output are redacted.

### Dataset analysis and trace contracts

`diff`, `lineage`, `impact`, and `trace` share the revision resolver,
camelCase field names, array-vs-omitted/nullable semantics, deterministic
sorting, bounds, missing-evidence gap codes, and API error status mapping
locked in [dataset-analysis-contracts.md](dataset-analysis-contracts.md).
Invalid command references/paths and negative bounds are `usage_error` exit
`2` (HTTP `400` if sent to the API); malformed API query parameters are
`api_error` with status `400`; missing repositories, revisions, or trace
paths are `not_found` with status `404`; all runtime failures exit `1`.
Lineage, impact, and trace expose only redacted evidence (environment and
secret names, never values; worker names/labels only), and the CLI redacts
configured credentials from JSON, human output, and error envelopes.

### `fetch --json` metadata

`fetch --json` writes the same verified file as human mode and replaces the
one-line confirmation on stdout with:

| Field | Meaning |
|---|---|
| `schemaVersion` | Fetch metadata schema version, `1`. |
| `requestedRef` | The reference exactly as supplied on the command line. |
| `ref` | The resolved job id or output commit used for the artifact request. |
| `path` | Normalized artifact-relative path. |
| `output` | Local target path written atomically. |
| `size` | Verified artifact size in bytes. |
| `digest` | Verified SHA-256 hex digest. |
| `contentType` | Artifact content type when the manifest records one (optional). |
| `verified` | Always `true` on success; verification happens before publication. |
| `jobId` | Manifest job id when present. |
| `pipeline` | Manifest pipeline name when present (optional). |
| `outputCommit` | Manifest output commit when present (optional). |
| `manifestSchemaVersion` | The artifact manifest schema version read from the daemon. |

`fetch` validation errors (bad reference, traversal path, missing `--output`)
are `usage_error` with exit `2`; missing/unavailable artifacts, digest or
size mismatches, and write failures are `operation_failed` or the classified
API code with exit `1`, and no partial target file is left behind.

### Revision-assessment summary fields

`client.Job` (job inspection), `client.ExplainJob`, and `client.ExplainCommit`
expose the additive `assessment` object (`client.AssessmentSummary`) and
promotion `provenance.producerJobs[]` exposes flat `assessmentOrigin`,
`assessmentId`, `assessmentHash`, `classification`, and `productionEligible`
fields. The summary is bounded and never embeds the full assessment document
or secret/environment values:

| Field | Meaning |
| --- | --- |
| `available` | Whether an assessment decision was loaded or derived (`false` for explicit unavailable/external views). |
| `origin` | `persisted`, `legacy_derived`, `absent`, or `external`. |
| `persisted` | True only when the immutable persisted assessment record was loaded and matched the producer job. |
| `id`, `assessmentHash` | Persisted record identity; omitted for derived, absent, external, and multi-producer aggregate views. |
| `rulesVersion` | Assessment rule-set version. |
| `classification` | Closed classification (`production_ready`, `quality_rejected`, `execution_failed`, `not_published`, `unverified`, `no_output`, or `external`). |
| `productionEligible` | Whether the revision is production eligible under assessment rules. |
| `reasons[]` | Arrays of `{code, blocking, message}`; always an array (`[]`), never `null`. |
| `warnings[]` | Arrays of `{code, message}`; always an array (`[]`), never `null`. |

Missing/unreadable/tampered/subject-mismatched persisted assessments surface
`available:false`, `origin:"absent"`, `classification:"unverified"`, and an
explicit `assessment_unavailable` or `assessment_subject_mismatch` reason.
Non-terminal jobs omit `assessment`. The CLI renders the same values in
`sandman job inspect`, `sandman explain job|commit`, and `sandman promote
plan` human output and `--json`; summary JSON passes through the shared
configured-credential redaction.

### Producer-disposition summary fields

`client.Job` (job inspection), `client.Commit` (full commit inspection),
`client.ExplainJob`, `client.ExplainCommit`, and `client.AssessmentSummary`
expose the additive read-only `disposition` object (`client.DispositionSummary`).
It is also attached as `assessment.disposition` on job/explain assessment views.
The summary is bounded and never embeds disposition file contents, logs, or
secret/environment values; inspection never writes, normalizes, or deletes a
disposition record.

| Field | Meaning |
| --- | --- |
| `available` | True only when valid sealed disposition record(s) were loaded without scanner issues. |
| `origin` | `persisted` (valid sealed record), `missing` (managed output revision has no required record), `unavailable` (records unreadable/unsupported/subject-mismatched/conflicting), or `manual` (revision has no managed producer and no disposition is required). |
| `persisted` | True when the summary origin is `persisted`; false for missing, unavailable, and manual views. |
| `required` | True for managed output revisions; false for manual/external revisions. |
| `id`, `dispositionHash` | Sealed record identity; omitted for missing/unavailable/manual views and multi-producer aggregates. |
| `repo`, `outputCommit` | Subject revision binding. |
| `ownership` | `managed` or `manual`. |
| `completeness` | `complete`, `partial`, `failed`, `abandoned`, or `unknown` (fail-closed for missing/unreadable records and the default for manual revisions). |
| `state`, `outcome` | Bounded execution state/outcome copied from the sealed record (`unknown`/`missing` for absent or unreadable evidence). |
| `source` | `settlement`, `backfill`, `deletion_guard`, `manual`, or `missing` (synthetic inspection value). |
| `producerKind`, `producerJobId`, `pipeline`, `pipelineVersion`, `manualRun` | Bounded producer subject; omitted for manual views and ambiguous multi-producer aggregates. |
| `reason` | Primary bounded `{code, message}` reason. Missing managed evidence reports `producer_disposition_missing`; manual revisions report `manual_commit`; unreadable/unsupported/conflicting records report the scanner code. |
| `blockingReasons[]` | Sorted, deduplicated blocking codes; always an array (`[]`), never `null`. |
| `publicationOutcome`, `outputCommitLifecycle`, `qualityEvidenceState` | Bounded publication/quality classification from the sealed record (omitted for missing/unavailable/manual views). |
| `digests` | `{present, scheme, commit, job, manifest, qualityReport, protectedMirror, assessment, pipelineVersion, artifactManifest, bindings}` presence booleans; never digest contents. |
| `recordedAt`, `producerCount`, `issues[]` | Deterministic record timestamp (when durable evidence supplied one), loaded producer count, and bounded `{producerJobId, code, message}` issue sample (capped at 16). |

### Failed-job recovery summary fields

`client.Job` (job inspection) and `client.ExplainJob` expose the additive,
optional `recovery` object (`client.RecoverySummary`, `schemaVersion: 1`)
only for terminal jobs whose state is `failure` or `killed`; non-terminal,
successful, skipped, and legacy-daemon responses omit it. The summary is
recomputed read-only from durable job, outcome, quality, commit, assessment,
disposition, manifest, and log-availability evidence. It never performs an
action, triggers a replay or promotion, or replaces durable disposition and
assessment authority. The dashboard job view renders the same object from
`GET /api/v1/jobs/{id}` and displays its actions as copyable commands. See
[failed-job-recovery-summary.md](../architecture/failed-job-recovery-summary.md)
for the complete derivation and edge cases.

| Field | Meaning |
| --- | --- |
| `schemaVersion` | `1`; readers that require version 1 treat an unsupported version as unavailable. |
| `jobId`, `pipeline`, `pipelineVersion`, `state` | Job identity and copied terminal state (`failure` or `killed`). |
| `failure` | `{category, reason, categorySource}`. `category` is closed (`datum_failure`, `quality_rejected`, `timeout`, `cancelled`, `worker_lost`, `daemon_restart`, `upstream_failure`, `publication`, `input_or_environment`, `internal`, `unknown`); `categorySource` is `settlement`, `derived`, or `unknown`. |
| `counts` | `{total, processed, recovered, failed, skipped, remaining}`; conserved non-negative datum counts with `remaining` naming unfinished datums only. |
| `output` | `{state, commit?, branch?, lifecycle?, publication?, partial, empty, reason?}`. `state` is `complete`, `partial`, `abandoned`, `none`, or `unknown`; lifecycle/publication copy the exact durable commit/outcome evidence. |
| `promotion` | `{status, classification, productionEligible, policy, destinationEvaluated, reasons[], warnings[]}`. `status` is `allowed`, `blocked`, `unknown`, or `not_applicable`; `policy` is `require`; `destinationEvaluated` is always `false`. Reasons are sorted, deduplicated `{code, blocking, message}` arrays. |
| `preserved` | `{datumResults, successfulDatums, outputCommit?, outputLifecycle?, quarantine?, manifestId?, logsAvailable}`. Quarantine carries `{repository, branch, pathPrefix, commit, error?}` only when durable evidence exists; `logsAvailable` never embeds log content. |
| `suggestedActions[]` | Ordered `{kind, label, command, safetyNote?}` advisory hints using validated job/commit identifiers. Safe identifiers appear unquoted and other valid identifiers are POSIX shell-quoted; invalid identifiers omit the affected actions. Kinds: `inspect_inputs`, `inspect_logs`, `inspect_failed_datums`, `inspect_partial_output`, `retry_failed` (failed-only replay, emitted only with a durable failed datum selectable for failed-only replay and never for `upstream_failure`, with a fixed bounded `safetyNote` that preflight may refuse). Arrays are always arrays (`[]`), never `null`. |

`sandman job inspect` and `sandman explain job` render the same summary values
in human output in the order failure, counts, output, promotion, preserved
work, and suggested actions, with the replay warning attached to the
failed-only replay suggestion. `--json` values remain authoritative and pass
through the shared configured-credential redaction; human failures, reasons,
and messages are redacted with the same rules as other inspection output.

### Producer-disposition diagnostics fields

`client.HealthReport.producerDispositions` (`GET /api/v1/health`,
`sandman check|doctor [--json]`, `sandman status` human output, and
`GET /api/v1/provenance/status`) is an additive bounded, redacted summary.
Fields: `known`, `managed`, `manual`, `valid`, `complete`, `partial`,
`failed`, `abandoned`, `unknown`, `missing`, `unverified`, `unreadable`,
`unsupported`, `conflict`, `mismatch`, `lifecycleMismatch`, `dangling`,
`truncated`, `samples[]` (`{repo, outputCommit, jobId, code, severity, path,
message, remediation}`, capped and sorted deterministically), and
`remediations[]` (`{code, hint}`). `manual` counts unmanaged/manual revisions
requiring no disposition and is never an issue. Samples contain only stable
codes, bounded reason text, and safe state-relative paths under
`dispositions/`; file contents, log bodies, secrets, and host-private paths
are never included. Health/doctor surface these as warnings (order:
`missing_producer_disposition`, `producer_disposition_unreadable`,
`producer_disposition_schema_unsupported`, `producer_disposition_unknown`,
`producer_disposition_mismatch`, `producer_disposition_unavailable`) and
deep check remains the violation gate.

Missing/rejected evidence stays fail-closed in inspection: a managed output
commit with no disposition reports `origin:"missing"`, `completeness:"unknown"`,
`required:true`, and a blocking `producer_disposition_missing` reason; deleted
producer jobs retain the sealed disposition and report the same classification
through commit/explain inspection. A direct manual revision with no record
reports `origin:"manual"`, `ownership:"manual"`, `required:false`, and
`reason.code:"manual_commit"` rather than a managed-missing error. Multiple
valid producers aggregate conservatively (most severe `completeness`, unioned
blocking codes/digest presence, `producerCount`), omitting single-record
`id`/`dispositionHash`/producer identity.

### Optional fields and versioning notes

- `client.ReplayResult` uses `omitempty` for `jobId`, `pipeline`, `state`,
  `reason`, `outputCommit`, `outputBranch`, `attempt`, and
  `unreplayableReasons`; those fields are absent when empty and are never
  removed or renamed. Additive `carriedOutputs[].files[]` entries include
  `{path, hash, size}`.
- Per-datum output evidence is additive and stable at the current schema
  versions: `client.ReproducibilityManifest` (and reproduce exports)
  exposes `datumResults[]`, `ExplainJob` exposes `datumResults[]`, and each
  `job compare --json` side exposes `datumResults[]` with per-datum
  compared fields (`datumResults.count`, `datumResults[i].datumId`,
  `.outcome`, `.inputHash`, `.inputFiles`, `.outputFiles`, `.outputCommit`,
  `.carriedFromJob`, `.carriedFromOutputCommit`, `.executionIdentity`,
  `.tries`, `.started`, `.finished`, `.reason`). Each result carries
  `datumId`, `outcome`, `inputFiles[]`, `outputFiles[]` (`path`, `hash`,
  `size`), `outputCommit`, optional `carriedFromJob` /
  `carriedFromOutputCommit`, and `executionIdentity`; see
  [reproduce-replay.md](../guides/reproduce-replay.md#per-datum-output-evidence-datumresults).
  Arrays are always arrays (never `null`); legacy manifests without the
  field remain valid.
- `client.StorageReport`, `RetentionPlan`, `RetentionApplyResult`,
  `project.Plan`, `project.ApplyResult`, `project.StatusReport`, and artifact
  manifests retain their existing optional fields. `project.ApplyResult` adds
  `idempotencyKey` (the persistent deployment key used, omitted for no-op)
  and `replayed` (`true` when reported from an existing durable deployment
  outcome). Adding fields at the current `schemaVersion` is allowed only when
  additive; removing, renaming, or changing a field's type requires
  incrementing that document's schema version.
- Non-JSON human output is not a scripting interface. Script consumers
  should pass `--json` and read the documented fields.
