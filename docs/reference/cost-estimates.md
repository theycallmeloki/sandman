# Cost estimates and comparisons

`sandman cost estimate` and `sandman cost compare` (and
`GET /api/v1/cost/estimate` / `GET /api/v1/cost/compare`) derive a monetary
estimate for one job or backfill from persisted measured usage and explicit,
recorded assumptions. Reports are read-only: they read terminal job usage
documents and backfill records without mutating either, keep measured usage
strictly separate from estimates, and echo the effective assumptions so an
estimate is reproducible and auditable.

 These are estimates, not provider invoices or quotes. Persisted measured usage
 is observed evidence; each monetary figure is an inferred estimate under the
 echoed assumptions; missing or unmeasured inputs stay unknown/incomplete
 rather than a fabricated zero. Every report records which assumption fields
 were defaulted.

## Query interface

```
sandman cost estimate (--job <id> | --backfill <id>) [flags] [--json]
sandman cost compare [flags] <left-target> <right-target> [--json]

GET /api/v1/cost/estimate?target=job:<id>|backfill:<id>[&assumption=...]
GET /api/v1/cost/compare?left=<target>&right=<target>[&assumption=...]
```

Targets use the exact form `job:<id>` or `backfill:<id>`. `estimate`
requires exactly one of `--job` or `--backfill`; `compare` takes two
positional targets. Invalid target syntax, missing/extra flags, and invalid
assumptions are CLI usage errors (exit code `2`) validated before any HTTP
request. The HTTP endpoints return `400` for invalid targets or assumptions
and `404` for missing jobs/backfills. A corrupt job record referenced by a
backfill estimate is an error, not an empty report.

Assumption flags (API query parameter names in parentheses):

| CLI flag | API parameter | Meaning | Default |
| --- | --- | --- | --- |
| `--currency` (`currency`) | currency label recorded in the report; no conversion is performed | `USD` |
| `--electricity-per-kwh` (`electricityPerKWh`) | price per kWh | `0.15` |
| `--cpu-hour` (`cpuHour`) | price per measured CPU-hour | `0.10` |
| `--gpu-hour` (`gpuHour`) | price per allocated GPU-hour | `0.50` |
| `--storage-gb-month` (`storageGBMonth`) | price per decimal GB-month | `0.02` |
| `--watts-per-cpu` (`wattsPerCPU`) | CPU power draw in watts | `25.0` |
| `--watts-per-gpu` (`wattsPerGPU`) | GPU power draw in watts | `300.0` |
| `--base-watts` (`baseWatts`) | base host power draw while executing, in watts | `50.0` |

Only fields explicitly supplied by the caller are sent; unsupplied fields are
resolved to the documented defaults above. Numeric assumptions must be finite
and `>= 0`; `NaN`, infinities, negatives, an empty currency, or a currency
containing whitespace are rejected. An omitted `--currency` uses `USD`; a
supplied currency is a recording label only (for example `EUR` does not
convert any price).

The reported `assumptions` object echoes all effective values, plus
`source` (`configured`, `mixed`, or `default`) and the sorted `defaulted`
list of JSON field names resolved from defaults. `defaulted` is always an
array (never JSON `null`). `compare` resolves assumptions once and uses the
same recorded assumptions for both sides and the deltas.

## Units and formulas

Durations in JSON are seconds (measured wall/execution/CPU/GPU seconds);
byte counts are exact bytes; monetary amounts are in the report's currency
label. The text CLI prints durations with an `s` suffix and byte counts with
a `B` suffix. Storage uses decimal GB (`1e9` bytes), not GiB.

For one usage document `u` and effective assumptions `a`:

- **CPU compute**: `u.cpu.seconds / 3600 * a.cpuHour`. Available only when
  CPU time was measured (`cpu.measured` true and `cpu.seconds` present);
  otherwise unavailable (`cpu_seconds_unavailable`).
- **GPU compute**: `u.gpu.seconds / 3600 * a.gpuHour`, where
  `u.gpu.seconds` is allocated GPU wall-seconds (persisted GPU request ×
  measured execution window), not hardware kernel utilization. When no GPU
  was requested, GPU compute is available with amount `0` and basis
  `gpu_not_requested`. When a GPU was requested but no measured execution
  window supports an allocation, GPU compute is unavailable
  (`gpu_seconds_unavailable`). Basis for an allocated estimate is
  `allocated_gpu_wall_seconds`.
- **Storage**: `u.incrementalStorageBytes / 1e9 * a.storageGBMonth`. This is
  one month of the measured incremental output bytes (an upper bound on
  incremental store growth; shared pre-existing blobs are not subtracted).
  No retention or multi-month projection is computed.
- **Electricity**:
  `kWh = (a.baseWatts * u.executionSeconds + a.wattsPerCPU * cpuSeconds + a.wattsPerGPU * gpuSeconds) / 3,600,000`,
  then `kWh * a.electricityPerKWh`. In watts × seconds, `3,600,000` is
  `3600 s/h * 1000 W/kW`. Electricity is unavailable when either the CPU or
  GPU input it needs is unknown (`cpu_seconds_unavailable`,
  `gpu_seconds_unavailable`, or `cpu_and_gpu_seconds_unavailable`).
- **Total**: the sum of the four components, available only when every
  component is available (`sum_of_components`); otherwise unavailable with
  reason `incomplete_estimate`.

Measured usage is never derived from assumptions. Usage documents may carry
optional `rate` metadata (`currency`, `cpuSecond`, `gpuSecond`,
`storageByteMonth`, `source`, all currently `null` for new jobs); that
metadata is informational for the usage report and is not used by the cost
estimate. Cost estimates use only the explicit assumptions echoed in the
report.

## Measured usage versus estimate

Each report carries a `measuredUsage` object alongside `estimate`:

- `usageJobs`, `cpuSeconds`, `cpuKnownJobs`, `cpuUnknownJobs`,
  `gpuSeconds`, `gpuAllocatedJobs`, `executionSeconds`, `wallSeconds`,
  `incrementalStorageBytes`.

Only persisted usage documents contribute. Missing usage is counted in
`missingUsageItems` (or the item's `usageKnown: false` + `missingReason`) and
never treated as zero measured usage or a zero complete cost. An unknown CPU
value increments `cpuUnknownJobs` and leaves `cpuSeconds` unchanged; an
unmeasured GPU allocation does not increment `gpuAllocatedJobs`. For a
single job target, the summary equals its single item. For a backfill, the
summary sums `measuredUsage` across items (including unavailable/missing
items as explicit counts, with zero contribution to measured sums).

Item and summary estimates distinguish components that are available from
those that are unavailable:

- Individual unavailable lines have `available: false`, `amount: 0`, and a
  stable `reason` such as `no_usage_document`, `job_record_missing`,
  `item_not_executed`, `cpu_seconds_unavailable`, `gpu_seconds_unavailable`,
  `cpu_and_gpu_seconds_unavailable`, or `incomplete_estimate`.
- Aggregate estimate lines for a backfill with mixed availability keep the
  partial subtotal visible with `basis: "partial_sum_of_available_items"`,
  `available: false`, and `reason: "incomplete_items"`; an unavailable line is
  never presented as a complete cost. An empty backfill reports
  `available: false` with reason `no_items` and `complete: false`.
- `complete` in the summary is true only when there is at least one item and
  every item's total estimate is available.

Backfill items come from the backfill record's item list. Item states,
pipeline/revision/branch metadata, and job record lookups fill each
`CostEstimateItem`: a pending item without a job is `item_not_executed`; a
referenced job record that is absent is `job_record_missing`; a job without a
usage document is `no_usage_document`.

## Comparison deltas

`cost compare` embeds the full `left` and `right` estimate reports and adds
`comparison` with right-minus-left deltas for `total`, `cpuCompute`,
`gpuCompute`, `electricity`, and `storage`. A delta is available only when
both sides' corresponding component is available; otherwise
`available: false` with reason `left_unavailable`, `right_unavailable`, or
`both_unavailable`, and `amount: 0` (never a fabricated cost difference).
`comparison.currency` is the shared currency label.

## Report shape and determinism

Both report types are schema-versioned (`schemaVersion: 1`) and deterministic
for the same state and inputs. Arrays (`items`, `defaulted`, `notes`) are
always present and never JSON `null`. Key fields:

- `CostEstimateReport`: `schemaVersion`, `generatedAt` (UTC RFC3339),
  `target`, `assumptions`, `itemsCount`, `itemsReturned`, `summary`
  (`measuredItems`, `estimatedItems`, `missingUsageItems`,
  `notExecutedItems`, `complete`, `measuredUsage`, `estimate`), `items`,
  `truncated`, and `notes` (including the formula/assumption caveats).
- `CostEstimateItem`: target/item identities (`kind`, `id`, `jobId`,
  `pipeline`, `state`, `revision`, `branch`), `usageKnown`,
  `missingReason`, `measuredUsage`, and `estimate` (breakdown with per-line
  `available`, `amount`, `basis`, `reason`, and `total`).
- `CostCompareReport`: `schemaVersion`, `generatedAt`, `assumptions`,
  `left`, `right`, and `comparison`.

Estimate lines carry a `basis` naming the formula/input for available lines
(for example `measured_cpu_seconds`, `allocated_gpu_wall_seconds`,
`gpu_not_requested`, `measured_execution_cpu_gpu_seconds`,
`measured_incremental_storage_bytes`, `sum_of_components`). Text output
mirrors the JSON values, prints explicit units, marks availability/reasons,
and is deterministic.

## Limits and non-goals

- Backfill per-item rows are capped at 1000 (`costReportMaxItems`);
  `itemsCount`, summary counts, and summary measured usage still cover every
  item, `itemsReturned` is the number of rows returned, and `truncated` is
  `true` when rows were omitted. A job estimate has one item.
- Estimates cover only the four components above. They do not include
  provider invoices, discounts/taxes, network or input/output transfer
  charges, orchestration overhead, failed-execution overhead beyond its
  contribution to measured execution wall time, or multi-month storage
  retention. `inputTransferredBytes` and `cacheAvoidedTransferBytes` are
  reported in the usage report but are not priced here.
- Electricity is a simple power × time estimate using the recorded watts and
  measured execution/CPU/GPU seconds; it is not a metered power measurement.
  GPU seconds are allocated wall time, not hardware kernel utilization.
- The currency field is a label only; no exchange-rate conversion is
  performed.
- Reports read persisted records; they never create, recompute, or rewrite
  job usage documents, pipeline usage, or backfill records.

## Redaction

Report rendering redacts free-text metadata before it is returned by the API
or printed by the CLI. Values matching configured daemon credentials (the
HTTP Basic Auth password and encoded Basic Auth token, and the worker token)
or credential-shaped content (`token=`, `password=`, `secret=`, `api_key=`,
`Authorization`, `Bearer`/`Basic` tokens, and URL `user:pass@` userinfo) are
replaced with `[REDACTED]`. This applies to target/item/job IDs, pipeline,
state, revision, and branch metadata, echoed assumption text (`currency`,
`source`, `defaulted`), notes, and line `basis`/`reason` strings. Numeric
fields, measured usage, estimates, and deltas are never changed by
redaction; redaction is display-only and leaves stored job/backfill records
untouched. CLI human output additionally redacts configured CLI credentials
and credential-shaped assignments; CLI JSON output redacts configured CLI
credentials. The reports contain no logs, datum payloads, file contents,
environment values, or secret-store values.
