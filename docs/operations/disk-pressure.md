# Disk-pressure detection, admission pause, and safe reclaim

Status: Preview — opt-in disk-pressure detection, admission pause, and safe
reclaim, bounded to the single control plane with the explicit test/fault
coverage below.

Disk-pressure handling is opt-in and configured through durable
`diskpressure/config.json` and `diskpressure/state.json` (both included in
backups and declared in the state ownership registry).

## Configuration

```json
{
  "schemaVersion": 1,
  "enabled": true,
  "warningPercent": 85,
  "criticalPercent": 92,
  "resumePercent": 80,
  "minFreeBytes": 0,
  "reclaimMode": "auto",
  "reclaimInterval": "5m"
}
```

- `warningPercent`: safe reclaim is active at/above this used-percent.
- `criticalPercent`: admissions pause and reclaim is due at/above this
  used-percent.
- `resumePercent`: hysteresis threshold; once in warning/critical, usage
  must fall to or below this value before returning to normal.
- `minFreeBytes`: when > 0, free bytes at or below this value trigger
  critical pressure even if used-percent is below `criticalPercent`.
- `reclaimMode`: `auto` (default; safe retention/GC apply at pressure,
  throttled by `reclaimInterval`) or `none`.
- Validation requires `resumePercent < warningPercent < criticalPercent <=
  100`, non-negative `minFreeBytes`, valid reclaim mode, and positive
  interval. Disabled config resets state to `normal` and unpauses admissions.

State machine:

| State | Trigger | Admissions |
|---|---|---|
| `normal` | disabled, below thresholds, or recovered at/below `resumePercent` | accepted |
| `warning` | `used >= warningPercent` (or stays above resume while previously warning) | accepted; safe reclaim active |
| `critical` | `used >= criticalPercent` or `free <= minFreeBytes` (or stays above resume while previously critical) | paused |
| `unknown` | capacity cannot be read | not paused; alert unknown |

## API and CLI

- `GET /api/v1/disk-pressure` and `/status` return the status document
  (`client.DiskPressureStatus`) including config, storage, state, pause
  flag, last evaluation/transition, last reclaim result, reclaim count and
  failure count, and alerts.
- `PUT /api/v1/disk-pressure` validates/saves config (strict JSON) and
  immediately evaluates current capacity.
- `POST /api/v1/disk-pressure/reclaim` triggers a manual safe reclaim and
  returns status.
- `sandman disk-pressure status [--json]`
- `sandman disk-pressure set --file config.json [--json]` (`-` reads stdin)
- `sandman disk-pressure reclaim [--json]`

## Admission pause and recovery

Before quota admission (after the queued job record is durable), the
orchestrator evaluates disk pressure (automatic reclaim included). In
`critical` state new jobs settle as `failure` with reason
`disk_pressure_paused: ...` and a structured `diskPressure` decision on the
job (`paused`, `state`, `reason`, `usedPercent`, `freeBytes`,
`resumePercent`); no execution starts and no quota reservation is taken.
`GET /api/v1/health` exposes `diskPressureState`, `admissionsPaused`, and the
`disk_pressure_admissions_paused` alert. Admissions resume automatically once
storage falls below `resumePercent` (or pressure detection is disabled).

## Safe reclaim and fault behavior

Automatic/manual reclaim runs the retention/GC engine's safe apply
(`applyRetention(true, now)`), which only prunes eligible scratch, logs,
deliveries, and unreferenced blobs while preserving job records, manifests,
lineage/artifact evidence, commits, backups, and other protected state.
Reclaim is throttled by `reclaimInterval`; failures (for example an injected
reclaim fault) increment `reclaimFailures`, record the error in
`lastReclaim.error`, leave pressure/pause state intact, and never delete
protected state. Manual reclaim runs regardless of `reclaimMode`.

Tests (`diskpressure_test.go`) cover config validation/persistence, threshold
and min-free detection, hysteresis, critical admission pause with structured
job evidence, real safe cleanup preserving protected job/repository state,
reclaim fault recording, recovery/admission resume, health fields/alert, and
manual reclaim. `TestTransferQualificationDiskPressureRecovery` in
`transfer_qualification_fault_test.go` extends this over real transfer state:
warning reclaim removes old job scratch and an unreferenced CAS blob while
preserving committed/referenced data, a job record, and active upload
staging; critical pressure pauses admission; an injected reclaim failure is
recorded without deleting protected state; recovery resumes admission and a
fresh streaming store write succeeds. Run it with
`CGO_ENABLED=0 go test -count=1 -run '^TestTransferQualificationDiskPressureRecovery$' .`
or `scripts/benchmarks.sh --transfer-faults`.
