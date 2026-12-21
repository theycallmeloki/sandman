# Capacity planning report

The capacity report projects resource pressure from a point-in-time snapshot
of the daemon, worker fleet, queue, storage, cache, and quotas. It is
available at `GET /api/v1/capacity` (alias `GET /api/v1/capacity/report`) and
through `sandman capacity report [--json]`. The implemented-versus-deferred
M13 capacity boundaries (history, forecast, predictive scheduling,
autoscaling, federation) are in [m13-boundaries.md](m13-boundaries.md#capacity-management).

## Contract

The schema-version-1 JSON document (`client.CapacityReport`) contains:

- `status`: `ok`, `warning`, `critical`, or `unknown` (aggregated from
  forecasts and critical unknown inputs such as storage/queue/worker health).
- `usage`: active job count, fleet usage, project usage, and pipeline usage
  (from quota accounting).
- `queue`: known flag, queued count, running count, oldest queue age seconds,
  and active backlog by pipeline.
- `disk`: storage capacity/usage, inode usage, reclaimable bytes/known flag,
  disk-pressure state, admission-pause flag, and configured thresholds.
- `cache`: known flag, cache-enabled worker count, advertised digest count,
  hits/misses/bytes saved (from worker cache reports).
- `gpu`: known flag, total/busy/free GPU counts across registered workers.
- `workers`: known flag, registered/live/unavailable/drained counts, active
  jobs, and configured max-in-flight sum.
- `quota`: enforcement enabled flag, default admission mode, configured
  fleet/project/pipeline limits, and override count.
- `forecasts`: deterministic threshold projections for storage used percent,
  oldest queue age, quota saturation by dimension/scope, and GPU utilization.
  Every forecast records `horizon` and `trend`; when no historical samples
  exist, `trend` is explicitly `"unknown: no historical samples"`.
- `warnings`: operator-facing warning/critical strings, sorted.
- `missing`: explicit list of unavailable observations (for example
  `storage.capacity`, `storage.reclaimable`, `queue.age`, `cache.stats`,
  `gpu.inventory`, `worker.availability`, `quota.enforcement`, and always
  `trend.history` without history). Missing metrics are never fabricated as
  healthy zeros.

## Determinism and thresholds

`BuildCapacityReport(snapshot, now)` is a pure function: identical snapshots
and timestamp produce byte-identical JSON (`TestBuildCapacityReportDeterministicAndExplicitMissing`).
Threshold rules:

- Storage: warning/critical at the disk-pressure config thresholds (defaults
  85%/92% used), plus warning/critical when disk-pressure state is
  warning/critical.
- Queue age: warning at 5m, critical at 30m (`queue.age` missing when queue
  metrics are unknown).
- Quota saturation: warning at 80% of a configured limit, critical at 95%;
  fleet, project, and pipeline limits/dimensions are evaluated deterministically.
- GPU utilization: warning at 90% of registered GPUs busy.
- Workers: unavailable or drained workers produce warnings.

Missing metrics required for overall confidence (`storage.capacity`,
`queue.age`, `worker.availability`) produce `status: "unknown"` unless a
warning/critical forecast is already present. `sandman capacity report`
prints the same fields in human-readable form and `--json` emits the stable
versioned document.
