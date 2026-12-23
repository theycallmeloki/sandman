# Capacity planning report

Status: Preview — bounded, opt-in capacity observability (history, deterministic
forecast and diagnosis) plus placement-policy-v2/v3 hints; advisory only, not
an admission authority, with single-host/loopback evidence limits.

The capacity report projects resource pressure from a point-in-time snapshot
of the daemon, worker fleet, queue, storage, cache, and quotas. It is
available at `GET /api/v1/capacity` (alias `GET /api/v1/capacity/report`) and
through `sandman capacity report [--json]`. The implemented-versus-deferred
capacity boundaries (history, forecast, predictive scheduling,
autoscaling, federation) are in [feature-boundaries.md](../architecture/feature-boundaries.md#capacity-management).

The bounded, opt-in capacity management slice lives in one control plane
under the declared `<state>/capacity/` state root (see
[state-ownership.md](state-ownership.md)): strict schema-version-1 config
(`capacity/config.json`), bounded append-only history segments
(`capacity/history/segments/<sequence>.jsonl`), and collector status
(`capacity/state.json`). History is observability evidence only; it never
reserves capacity, gates admission, changes quotas, or alters placement
safety.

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
  healthy zeros. Additive history codes include `trend.history.disabled`,
  `trend.history.stale`, `trend.history.insufficient`, `trend.history.gaps`,
  `trend.history.current_unknown`, `capacity.history.storage`,
  `capacity.history.truncated`, and `quota.scope_unknown`.
- `forecastPolicyVersion`: `capacity-forecast-v1`.
- `projectedStatus`: additive worst projected warning/critical summary; it
  never changes overall snapshot `status` or `warnings`.
- `history`: additive bounded status (`configured`, `enabled`, `status` =
  `disabled|unknown|stale|insufficient|gaps|known`, `known`, `samples`,
  `totalSamples`, `window`, `sampleInterval`, `gaps`, `truncated`, `missing`,
  `lastSampleAt`/`lastSampleAgeSeconds`, optional `retentionWarning`).
- forecast `currentSource` (`measured|unknown`) and `projection`: deterministic
  bounded linear projection (`policyVersion`, `status`, `estimate` =
  `estimated|unknown`, `source`, `samplesUsed`, `windowSeconds`,
  `horizonSeconds`, `slopePerUnitSeconds`, `direction` =
  `rising|falling|flat`, `projectedValue`, optional `etaSeconds`,
  `thresholdCrossing`, `limitChangedDuringWindow`, `limitations`). Unknown
  projection reasons map to the explicit trend strings `unknown: history
  disabled`, `unknown: no historical samples`, `unknown: insufficient
  historical samples`, `unknown: stale historical samples`, `unknown:
  non-contiguous historical samples`, and `unknown: current observation
  unavailable`. Projections never interpolate, zero-fill, reuse stale data,
  or subtract negative slopes to assume capacity will be freed; falling trends
  never clear an existing current warning/critical.
- `diagnosis`: bounded read-only `findings[]` (stable `code`, `severity`,
  `scope`, measured `evidence`, explicit `missing[]`, optional age/affected
  names/truncation, stable `advisoryActions[]`, `source: "measured"`),
  sorted and capped at 100 with explicit `truncated`. Healthy status requires
  required current inputs (storage, queue, worker availability); missing
  inputs make diagnosis `unknown`, never `ok`.

## History collection and config

`sandman capacity config [--json]`, `GET/PUT /api/v1/capacity/config`, and
`sandman capacity set --file <file> [--json]` expose a strict full document
(unknown fields, trailing data, invalid durations/ranges, and invalid
policy/mode combinations are rejected with no partial write):

```json
{
  "schemaVersion": 1,
  "history": {
    "enabled": false,
    "sampleInterval": "1m",
    "maxAge": "168h",
    "maxBytes": 67108864,
    "segmentBytes": 1048576,
    "maxScopes": 256,
    "maxHosts": 256
  },
  "forecast": {"window": "1h", "horizon": "1h", "minSamples": 3},
  "scheduling": {
    "policyVersion": "placement-policy-v1",
    "predictionMode": "advisory",
    "locality": {
      "enabled": false,
      "mode": "advisory",
      "preferredZone": "",
      "hostZones": {}
    }
  }
}
```

History is disabled by default. Bounds: `sampleInterval` 10s..1h, `maxAge`
1h..720h, `maxBytes` 1 MiB..1 GiB, `segmentBytes` 64 KiB..16 MiB,
`maxScopes`/`maxHosts` 1..1000, forecast `window`/`horizon` 5m..24h,
`minSamples` 3..60. `placement-policy-v2` requires `history.enabled: true`;
`placement-policy-v3` requires `locality.enabled: true` with `locality.mode`
`advisory` (default) or `strict`; `locality.enabled` is refused for v1/v2.
`locality.hostZones` is bounded to 256 entries and `preferredZone`/host/zone
names to 128 characters (trimmed). `predictionMode: "strict"` requires v2. History segments are schemaVersion-1
JSONL samples with `measurement: "measured"`, `collectedAt`, `trigger`
(`scheduled|manual`), missing/truncated flags, bounded aggregate observations,
per-host rows up to `maxHosts`, and configured quota-scope rows up to
`maxScopes` (overflow sets `truncated`). Samples never contain worker
addresses, host paths, digest lists, logs, payloads, or secrets.

- When enabled, the scheduled sampler captures one frozen snapshot per
  `sampleInterval`; the first sample is one interval after enablement and
  restarts do not backfill missed intervals (gaps stay explicit).
- `POST /api/v1/capacity/history/sample` / `sandman capacity sample [--json]`
  captures a serialized manual sample only when enabled; a concurrent manual
  request returns 409 `capacity_history_sample_in_progress`, and a disabled
  config returns `capacity_history_disabled`.
- `GET /api/v1/capacity/history` / `sandman capacity history --since --
  --until --scope --limit --json` returns bounded ascending points (default
  500, max 5000, `truncated` explicit), `gaps[]`, `missing[]`, and filter
  echo. `since`/`until` accept RFC3339 or a non-negative Go duration relative
  to now; `scope` accepts `fleet`, `workspace/<name>`,
  `environment/<ws>/<env>`, `project/<name>`, `pipeline/<name>`, or
  `host/<name>`. Filtering is ownership-based, not authorization.
- Segments rotate at `segmentBytes`, prune oldest-first by `maxAge`/`maxBytes`,
  and always preserve config, state, and the newest segment. A torn final
  line is ignored/truncated with an explicit gap diagnostic and corrupt
  complete lines are excluded; newer unknown schema versions are refused.
- Config/state/segments follow the declared state lifecycle: included in
  backups, extracted on restore (accepting a torn final line), wiped by reset,
  never collected by GC, and storage-accounted by the registry root.

## Predictive placement policy v2

`placement-policy-v1` remains the default and unchanged. Opt in with
`scheduling.policyVersion: "placement-policy-v2"` (and `history.enabled:
true`). v2 keeps total weight 1000 and splits current load 250 into current
load 200 plus a new predicted-headroom factor 50 derived from fresh
contiguous per-host reservation history over `forecast.window` with at least
`forecast.minSamples`. The projected ratio is
`clamp(current_ratio_after_request + max(0, slope) * effective_horizon, 0, 1)`;
negative slopes are reported but never subtracted, and unknown/stale/
insufficient/gapped history gets zero points and explicit `unknownMetrics`
(advisory) or a deterministic `prediction_unknown`/`prediction_stale`
rejection with no fallback (strict mode). Hard constraints, drain/admin
rejection, labels, GPU fit, known capacity, pins, quotas, and disk-pressure
pauses always dominate. Stored `placementDecision` snapshots carry
`scoringPolicyVersion: placement-policy-v2` and additive prediction evidence
(`status`, `estimateSource`, `currentSource`, slopes, samples, freshness,
effective horizon, points, unknown metrics); `sandman explain placement`
renders the stored snapshot without re-scoring. See
[worker-placement.md](worker-placement.md).

## Locality cost model policy v3

`placement-policy-v3` is an additive opt-in that keeps total weight 1000 and
the v1 weights while replacing the transfer factor's single uncached estimate
with a bounded modeled path plan (`worker_cache`, optional
`shared_object_store`, authoritative `control_plane_stream`). It consumes
frozen host/link/cache evidence, configured operator locality hints, and
optional fail-closed object-store hints; it labels everything `modeled` /
`observed: false` with an explicit non-observation caveat. Advisory mode
degrades stale/unknown inputs conservatively; strict mode refuses with
`locality_unknown`/`locality_stale`. Configuration lives in the existing
`capacity/config.json` root (no new state root). See
[worker-placement.md](worker-placement.md#opt-in-locality-aware-scheduling-and-transfer-cost-model-v3).

## Small-team reference deployment expectations

The lab/small-team reference shape (one daemon plus one or two workers, see
[recommended deployments](recommended-deployments.md#small-team-reference-deployment-lab-shape)
and [`deploy/small-team/lab-fleet.env`](../../deploy/small-team/lab-fleet.env))
uses the default capacity behavior; it does not require capacity history or
placement v2/v3. Expectations for that shape:

- Adding capacity is a declaration change validated and rendered offline by
  `scripts/small-team-lab.sh --check` / `--render` (the three-worker example
  is [`deploy/small-team/lab-fleet-add-capacity.env`](../../deploy/small-team/lab-fleet-add-capacity.env)),
  then a new worker start. The live loopback exercise
  (`scripts/small-team-recovery-exercise.sh`) observes
  `workers.registered` and `workers.live` rise from 1 to 2 when a worker
  joins and fall when it deregisters; it never mutates a live fleet.
- Worker capacity is advertised by heartbeat and is only as current as the
  30s host TTL. Treat a worker missing or unavailable from
  `sandman host status --json` as lost capacity, not as a scheduling bug.
- `sandman capacity report --json` is advisory. Storage warnings follow the
  disk-pressure thresholds, queue age warns at 5m and is critical at 30m,
  and unavailable/drained workers produce warnings; the report never reserves
  capacity or admits work.
- Unlabelled work stays on the daemon local runner. Remote placement requires
  a matching worker label and enough declared CPU/memory/disk/GPU headroom;
  GPU requests are unplaceable without a free advertised device index.
- A lost worker fails the attempt in flight and releases its lease; queued
  capacity re-places on a live compatible worker. The daemon is the single
  authority with no HA failover, so size the control-plane host for the full
  state/backup working set and keep an off-host backup copy.
- With history disabled (the default), capacity trend fields are explicitly
  `unknown: no historical samples` rather than fabricated projections. If
  you enable history or the `Preview` forecast/diagnosis surfaces, keep
  `scheduling.predictionMode` on the advisory default until you have
  observed stable samples in this shape.

## Determinism and thresholds

`BuildCapacityReport(snapshot, now)` is a pure function: identical snapshots
and timestamp produce byte-identical JSON (`TestBuildCapacityReportDeterministicAndExplicitMissing`).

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
warning/critical forecast is already present. An additive inode forecast
(`storage/usedInodePercent`) is emitted when inode observations exist, and
configured workspace/environment quota forecasts are additive to fleet/
project/pipeline entries. `sandman capacity report` prints the same fields
in human-readable form (history status, measured-vs-estimated labels,
projection policy/status/direction/limitations, diagnosis findings/evidence/
missing/truncation) and `--json` emits the stable versioned document.
