# Job and pipeline usage attribution

Terminal jobs carry an immutable `usage` document (`client.JobUsage`,
`schemaVersion: 1`) and live pipelines carry a cumulative `usage` projection
(`client.PipelineUsage`) in pipeline info/status APIs. The goal is auditable
resource attribution without fabricated measurements: every numeric field is
either measured from durable evidence or explicitly derived from measured
values, and unavailable data stays explicit.

## Per-job document

```json
{
  "schemaVersion": 1,
  "provenance": {
    "measured": true,
    "sources": ["datum_file_refs", "datum_process_time", "durable_job_record", "job_timestamps", "runner_cpu_time"],
    "notes": ["incremental storage reports unique output blob bytes referenced by the job; shared pre-existing blobs are not subtracted", "rate metadata is not configured; usage records physical quantities only"]
  },
  "cpu": {
    "seconds": 0.012,
    "processSeconds": 0.034,
    "measured": true,
    "source": "runner_process_cpu_time"
  },
  "gpu": {
    "gpuRequestPerDatum": 0,
    "devices": 0,
    "seconds": 0,
    "measured": false,
    "source": "allocated_gpu_wall_from_placement_request"
  },
  "executionSeconds": 0.05,
  "wallSeconds": 0.052,
  "processSeconds": 0.034,
  "failedExecutionOverheadSeconds": 0,
  "inputTransferredBytes": 1048576,
  "cacheAvoidedTransferBytes": 0,
  "incrementalStorageBytes": 524288,
  "hardware": {
    "worker": "worker-a",
    "workerKind": "worker",
    "workerLabels": ["gpu"],
    "image": "python:3.12-slim",
    "imageDigest": "sha256:...",
    "pipelineVersion": 2
  },
  "rate": null
}
```

### Fields and provenance

| Field | Meaning / provenance |
| --- | --- |
| `executionSeconds` | Measured `executionStarted` → `finished` window (0 when no execution started). |
| `wallSeconds` | Measured queue entry `started` → `finished`. |
| `cpu.seconds` | Measured runner user+system CPU time when the backend reports it (`*float64`); `null` with `measured: false` and `source: "unavailable"` when the backend cannot observe it. |
| `cpu.processSeconds` / `processSeconds` | Sum of durable per-datum `processTime` (measured wall execution time of each executed datum). |
| `gpu.gpuRequestPerDatum` / `gpu.devices` | Persisted placement GPU request (or declared transform request when no placement decision exists). |
| `gpu.seconds` | Allocated GPU wall-seconds = `executionSeconds × gpuRequestPerDatum`; derived from the measured execution window and persisted request. This is **allocation time**, not hardware kernel utilization; the provenance note states this. `measured` is true only when a GPU was requested and execution had a positive measured window. |
| `failedExecutionOverheadSeconds` | Sum of measured `processTime` for datums whose final outcome is `failed`. |
| `inputTransferredBytes` | Sum of input file bytes referenced by **executed** (non-skipped) datums; skips are attributed to cache avoidance instead. |
| `cacheAvoidedTransferBytes` | Sum of input file bytes of datums classified `skipped` by this job (`datumStates[id] == skipped`); those datums did not execute and their prior output/process/CPU evidence is not attributed to this job. |
| `incrementalStorageBytes` | Sum of unique output blob sizes referenced by executed datums of this job. It is an upper bound on incremental store growth: shared pre-existing blobs are not subtracted (documented in provenance notes). |
| `hardware` | Execution participant identity (worker/kind/sorted labels), declared image, observed immutable image digest (null when unknown), and pipeline version. No addresses or secrets. |
| `rate` | Optional monetary rate metadata (`currency`, `cpuSecond`, `gpuSecond`, `storageByteMonth`, `source`); `null` until rates are explicitly configured. Usage never invents prices or currency. |

`provenance.sources` is sorted and records the durable sources used (for
example `job_timestamps`, `datum_process_time`, `datum_file_refs`,
`runner_cpu_time`, `placement_gpu_request`, `durable_job_record`).
`provenance.notes` records measurement caveats, including unavailable CPU
accounting, the incremental-storage upper-bound definition, the GPU
allocation-time definition, and unconfigured rate metadata.

## CPU measurement boundary

- The process backend measures `ProcessState.UserTime()+SystemTime()` per
  command attempt and reports it through `RunResult.CPUSeconds` / worker
  `execResult.cpuSeconds`; primary and error-handler attempt CPU are summed.
- The Docker container backend does not currently expose per-container CPU
  time through this interface; those jobs report `cpu.seconds: null`,
  `cpu.measured: false`, and a provenance note. No wall-time approximation is
  substituted for CPU time.

## Per-pipeline attribution

`PipelineInfo.usage` (`client.PipelineUsage`, `schemaVersion: 1`) accumulates
terminal **live** job usage:

- `jobs` — number of terminal live jobs accumulated.
- Totals: `executionSeconds`, `wallSeconds`, `processSeconds`,
  `failedExecutionOverheadSeconds`, `inputTransferredBytes`,
  `cacheAvoidedTransferBytes`, `incrementalStorageBytes`, `gpuSeconds`.
- `cpuSeconds` plus `cpuKnownJobs` — sum over jobs with measured CPU and
  count of those jobs, so unknown-CPU jobs remain distinguishable.
- `gpuRequestPerDatum` / `gpuDevices` — maximum observed request/device count.
- `lastUsage` — clone of the most recent terminal live job's usage document.

Historical, replay, and backfill executions never mutate live pipeline usage
(same isolation rule as pipeline quality state); their per-job usage is still
recorded on the job itself. Pipeline usage is persisted with the pipeline
record and survives restart.

## Storage and immutability

- Job usage is computed once when the terminal job record is first persisted
  and stored inline on `jobs/<id>/job.json`; subsequent saves preserve it.
- Pipeline usage is stored separately at `pipelines/usage/<pipeline>.json`
  (fsync + atomic unique-temp rename) so terminal job settlement never
  rewrites or races the pipeline head record; updates and restarts preserve
  the cumulative file, and pipeline deletion removes it.
- Usage documents contain IDs, counts, byte sizes, durations, labels, and
  digests only; no file contents, environment values, secrets, or host
  addresses. Usage/cost report rendering additionally redacts configured
  daemon credentials and credential-shaped free-text metadata to
  `[REDACTED]` without mutating stored documents; see
  [usage-reports.md](usage-reports.md#redaction) and
  [cost-estimates.md](cost-estimates.md#redaction).

## Tests

`usage_test.go` covers persisted job/pipeline attribution, measured CPU on the
process backend, skipped-datum cache-avoided vs input-transferred accounting,
incremental storage, pipeline cumulative totals and `lastUsage`, explicit
unknown CPU on backends without measurement, failed-job overhead attribution,
GPU allocated-time derivation, hardware metadata, and the unconfigured-rate
null contract.
