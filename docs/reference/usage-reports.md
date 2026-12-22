# Usage reports

`sandman usage` and `GET /api/v1/usage` report persisted resource usage
attribution across terminal jobs and pipelines. Reports are read-only: they
read each terminal job's own durable `usage` document and the separately
persisted live pipeline usage file, and never mutate either. Historical
executions (replay, failed-only replay, backfill) stay attributed to their
own job usage and are never folded into live pipeline usage.

## Query semantics

```
sandman usage [--since <RFC3339|duration>] [--pipeline <name>] [--json]
GET /api/v1/usage?since=<RFC3339|duration>&pipeline=<name>
```

- `--since` accepts an RFC3339 timestamp (for example
  `2026-12-19T00:00:00Z`) or a non-negative Go duration relative to the
  daemon's current time (for example `24h` or `90m`). Negative or
  unparseable values are validation errors: the HTTP endpoint returns 400,
  and the CLI exits with a usage error (exit code 2) before issuing a
  request.
- `--pipeline` filters by an exact pipeline name. A non-matching name
  produces an empty report (no jobs or pipeline rows).
- Report membership is terminal jobs only. With `--since`, a terminal job
  is included when its persisted `finished` timestamp parses as RFC3339
  and is at or after the effective window start. Jobs without a parseable
  `finished` timestamp are excluded from a `--since` window; they remain
  visible when no `--since` filter is given.
- An explicitly filtered pipeline with no jobs in the window still gets a
  pipeline row (with zero window totals) when the pipeline exists or has a
  persisted usage file, exposing its `liveUsage`.

The filter echo records the raw `since`, its kind (`none`, `duration`, or
`timestamp`), the resolved `effectiveSince` (UTC RFC3339; empty when no
filter), and the `pipeline` filter.

## Report shape

The JSON document is schema-versioned (`schemaVersion: 1`), deterministic
(arrays are sorted; jobs by pipeline, then started timestamp, then job id;
pipelines by name), and never emits JSON `null` for array fields.

Top-level fields:

| Field | Meaning |
| --- | --- |
| `schemaVersion` | `1`. |
| `generatedAt` | Daemon time the report was built (UTC RFC3339). |
| `filters` | `since`, `sinceKind`, `effectiveSince`, `pipeline`. |
| `jobsCount` | Exact count of matched terminal jobs (with and without usage). |
| `jobsReturned` | Number of rows in `jobs` (bounded). |
| `missingUsageCount` | Exact count of matched jobs without a usage document. |
| `missingUsage` | Explicit gaps (`jobId`, `pipeline`, `state`, `historical`, `reason`). |
| `labels` | Aggregate provenance labels for `totals`. |
| `totals` | Aggregate persisted usage over matched jobs that have usage. |
| `pipelines` | Per-pipeline rows, sorted by name. |
| `jobs` | Per-job rows, sorted deterministically. |
| `truncated` | True when job or missing-usage rows were omitted by the response bound. |

`totals` fields (JSON durations are decimal seconds and byte fields are exact
bytes; the text CLI renders them with explicit `s` and `B` suffixes, not
milliseconds/MiB):

`usageJobs`, `measuredJobs`, `executionSeconds`, `wallSeconds`,
`processSeconds`, `cpuSeconds` (measured CPU seconds only),
`cpuKnownJobs`, `cpuUnknownJobs`, `gpuSeconds` (allocated GPU wall-seconds),
`gpuAllocatedJobs`, `gpuRequestPerDatumMax`, `gpuDevicesMax`,
`failedExecutionOverheadSeconds`, `inputTransferredBytes`,
`cacheAvoidedTransferBytes`, `incrementalStorageBytes`, `rateConfiguredJobs`.

Missing-usage jobs are excluded from `usageJobs` and the numeric sums and are
counted in `missingUsageCount`/`missingUsage`; they are never reported as
zero measured usage. An unknown CPU value increases `cpuUnknownJobs` and
leaves `cpuSeconds` unchanged.

Per-pipeline row fields:

- `pipeline`, `jobsCount`, `usageJobs`, `missingUsageJobs`, `liveJobs`,
  `historicalJobs`.
- `labels` and `totals` for the matched window (all matched jobs, including
  historical executions, which are identified per job and counted in
  `historicalJobs`).
- `liveUsage`: the separately persisted `client.PipelineUsage` cumulative
  over live pipeline jobs only (or `null` when absent). It is read without
  mutation and is independent of `--since`/historical job window filters.

Per-job row fields:

- `id`, `pipeline`, `state`, `started`, `executionStarted`, `finished`,
  `version`.
- `historical` (replay/backfill/historical side-effect policy) and `manual`.
- `usageKnown`, `missingReason` (stable code `no_usage_document` when no
  usage document exists), `labels`, and `usage` (the durable
  `client.JobUsage` document, or `null` when missing).

## Measured vs derived vs unknown labels

Labels describe how numbers were obtained and never invent values:

- `cpu`: `measured` when the job has measured runner CPU seconds;
  `unknown` otherwise (for example container backends that cannot report
  per-container CPU time). Aggregate rows may use `mixed` when some usage
  jobs have measured CPU and others do not. Process wall seconds remain
  reported separately.
- `gpu`: `allocated_wall` when GPU wall-seconds are derived from the
  persisted placement GPU request and measured execution window (this is
  allocation time, not hardware kernel utilization); `not_requested` when
  no GPU was requested; `unknown` when a request exists but no measured
  execution window supports a value.
- `energy`: always `unknown` — energy measurement/estimation is out of
  scope for this report.
- `rate`: `configured` when usage documents carry explicit rate metadata,
  otherwise `unconfigured`. No currency, rate, or cost is fabricated; rate
  and cost estimation are out of scope here.

## Text output

The CLI prints the same data deterministically:

- Header with job/usage/missing counts and truncation state.
- Filter echo (`since`, `sinceKind`, `effectiveSince`, `pipeline`).
- Aggregate labels and totals, with explicit units (`s` for seconds, `B`
  for bytes).
- One block per pipeline: counts, labels, window totals, and persisted
  `liveUsage` (marked `persisted live jobs only`).
- One block per job: labels, units, measured values, or explicit
  `usage=missing` with `reason=no_usage_document`.
- A `missing usage` section listing each gap, and a `truncated` note when
  row limits apply.

CPU displays as `unknown` when unmeasured rather than `0s`; GPU displays as
`gpuAllocated=0.000000s` only when labelled `not_requested` and as `unknown`
when the allocation cannot be derived.

## Redaction

Report rendering redacts free-text metadata fields before returning or
printing them: job/pipeline IDs, pipeline names, states, timestamps, missing
reasons, hardware identity/labels/image/image digest, provenance notes/rate
metadata, and the filter echo. Values matching configured daemon credentials
(HTTP Basic Auth password and encoded Basic Auth token, worker token) or
credential-shaped content (`token=`, `password=`, `secret=`, `api_key=`,
`Authorization`, `Bearer`/`Basic` tokens, and URL `user:pass@` userinfo) are
replaced with `[REDACTED]`. Numeric totals/labels and measured usage values
are never altered by redaction; filtering and aggregation are computed on
the stored values before redaction. Redaction is display-only and never
rewrites the durable job or pipeline usage documents. CLI human output also
redacts configured CLI credentials and credential-shaped assignments; CLI
JSON redacts configured CLI credentials. Reports never contain logs, datum
payloads, file contents, environment values, or secret-store values.

## Limits and out of scope

- The report carries no logs, datum payloads, or file contents; only bounded
  usage summaries and small metadata rows. Per-response job and
  missing-usage arrays are capped at 1000 rows (`truncated: true` when hit);
  counts and totals still cover every matched job.
- Build is a scan over daemon job records via the job index; it does not
  mutate live pipeline usage or compute new usage documents.
- Energy measurement, hardware kernel GPU utilization, monetary rates, and
  cost estimation are out of scope for this report. `rate` metadata is
  reported only when already configured on a usage document. Use
  `sandman cost estimate` / `sandman cost compare` (and
  `GET /api/v1/cost/estimate` / `GET /api/v1/cost/compare`) for cost
  estimates that combine measured usage with recorded, configurable
  electricity/hardware assumptions; those reports keep measured usage
  separate from estimates and echo the effective assumptions. See
  [cost-estimates.md](cost-estimates.md) for their formulas, units,
  defaults, limits, and redaction.
