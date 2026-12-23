# Capacity management and predictive scheduling

Status: Design — design record for advanced capacity management and predictive
scheduling; a bounded implementation slice (opt-in capacity
history/forecast/diagnosis under `capacity/`, `placement-policy-v2` predictive
headroom, and `placement-policy-v3` modeled locality) is documented in
[capacity-planning.md](../operations/capacity-planning.md) and
[feature-boundaries.md](feature-boundaries.md#capacity-management). This document
does not itself implement runtime, API, schema, state-inventory, migration,
cluster, or qualification-level changes; higher bets remain deferred.

- Date: 2026-12-21
- Scope: Capacity history, forecast, diagnosis, and opt-in predictive
  placement design.
- Evidence baseline: the worktree at `7e45a3d` plus the checked-in design,
  benchmark artifacts, and qualification evidence cited below.
- Owner roles: `platform-on-call` + `storage-on-call`; workload requirements
  reviewed by data owner + pipeline owner. Approval follows the capacity/quota/
  disk-pressure row in [operations.md](../operations/operations.md#owners-and-approvals).
- Related contracts:
  [expansion-priorities.md](expansion-priorities.md),
  [capacity-planning.md](../operations/capacity-planning.md),
  [quotas.md](../operations/quotas.md),
  [disk-pressure.md](../operations/disk-pressure.md),
  [worker-placement.md](../operations/worker-placement.md),
  [worker-draining.md](../operations/worker-draining.md),
  [worker-cache.md](../reference/worker-cache.md),
  [ADR 0006](../adr/0006-worker-placement-scoring.md),
  [ADR 0014](../adr/0014-transfer-and-locality-decision.md),
  [state-ownership.md](../operations/state-ownership.md),
  [migrations.md](../operations/migrations.md),
  [compatibility.md](../reference/compatibility.md),
  [json-contracts.md](../reference/json-contracts.md),
  [metrics.md](../operations/metrics.md),
  [runbook-operations.md](../operations/runbook-operations.md),
  [runbook-alerts.md](../operations/runbook-alerts.md),
  [correctness-invariants.md](correctness-invariants.md), and
  [workspace-model.md](../concepts/workspace-model.md).

## Decision summary

This design implements the bounded bet selected by
[expansion-priorities.md](expansion-priorities.md): **advanced capacity
management plus predictive scheduling in one control plane**, limited to
operator-visible capacity history, deterministic forecast and diagnosis, and
an opt-in predictive placement policy. It builds only on existing
single-control-plane observations: disk pressure and storage health, queue
and active-job registry state, quota configuration/usage/reservations, worker
registry/placement/drain state, GPU inventory, cache and worker-observability
data, and existing usage/diagnosis surfaces.

The design makes these choices:

1. **Keep current capacity reporting deterministic and unchanged in meaning.**
   `BuildCapacityReport(snapshot, now)` remains a pure function. With history
   disabled, absent, or insufficient, existing fields, status aggregation,
   `trend: "unknown: no historical samples"`, and explicit `missing` entries
   keep their current semantics. New information is additive.
2. **Add a bounded, opt-in capacity history store.** A new state-root
   declaration under `<state>/capacity/` stores low-cardinality observations
   sampled from the same snapshots used by the capacity report. Collection is
   disabled by default and has strict cadence, retention, byte, host, and
   scope bounds.
3. **Separate observation, projection, and diagnosis.** Forecasts use only
   valid recent samples plus a known current value, never interpolate missing
   samples, and never derive a trend from one sample. Diagnosis reports
   observed contributors to current pressure or waiting with explicit missing
   evidence instead of guessing.
4. **Do not add a second reservation, quota, or admission system.** Existing
   host/GPU leases, durable quota reservations, quota overrides, disk-pressure
   admission pause, drain marks, and job deadlines remain authoritative.
   Capacity history is never authoritative for admission or placement safety.
5. **Make predictive scheduling opt-in and versioned.**
   `placement-policy-v1` remains the default and keeps its exact scoring,
   fallback, explain, and compatibility behavior. An opt-in
   `placement-policy-v2` adds a bounded predicted-headroom factor derived
   from fresh per-host history. Hard constraints always win; unknown or stale
   prediction receives no optimistic credit and can be made a deterministic
   rejection in strict mode.
6. **Stay inside one control plane and defer the rest.** Autoscaling,
   provisioning, multi-cluster or cross-installation capacity federation,
   external metrics services, federated execution, shared read storage/peer
   transfer, and complete identity/RBAC/tenant authorization remain deferred
   behind the triggers already recorded in
   [expansion-priorities.md](expansion-priorities.md) and
   [ADR 0014](../adr/0014-transfer-and-locality-decision.md).

The bounded slice described here is implemented and documented in
[capacity-planning.md](../operations/capacity-planning.md); this Design
record remains the contract for its scope and does not promote any feature's
qualification level (L6 remains unearned for all features, and an operator
baseline plus release review evidence are still required before any higher
claim).

## Evidence and constraints from the existing tree

| Existing contract / evidence | What it establishes | Design consequence |
| --- | --- | --- |
| [expansion-priorities.md](expansion-priorities.md) | Ranks advanced capacity management first and selects only a bounded single-control-plane history/diagnosis scope; explicitly defers full identity/RBAC, shared read storage, replication, federation, and autoscaling (bounded opt-in slices for these are recorded in [feature-boundaries.md](feature-boundaries.md)). | Keep this design inside the existing daemon, state root, worker fleet, and trust boundary. Do not imply deferred bets. |
| [capacity-planning.md](../operations/capacity-planning.md) and `capacity.go` | Capacity report is a pure point-in-time projection from capacity/health/quota/disk-pressure/host snapshots. It emits threshold forecasts with `trend: "unknown: no historical samples"`, always lists `trend.history` missing without history, and never fabricates missing metrics as zero. | Preserve the pure builder and explicit `unknown`/`missing` contract. Add history as an explicit input, not an implicit daemon global. |
| [benchmarks.md](../contributing/benchmarks.md#operations-benchmarks) | Audited operation fixtures include usage queries over 5,000 jobs (913.5 ms single-sample on `/tmp` tmpfs, 178.83 MB shared peak RSS) and explicitly caveat single-sample tmpfs captures. | Bound report/history work; do not scan all job history during a capacity sample; measure new paths separately and preserve provenance caveats. |
| [benchmark-history.md](../contributing/benchmark-history.md) | Checked-in history stops at `v0.3.25`; no current-release capture. Full large-scale baselines ran on a near-full ext4; operations full captures ran on tmpfs; samples are single observations. | Evaluation must not claim release-over-release capacity trends or forecast accuracy from these artifacts alone. |
| [qualification-levels.md](../contributing/qualification-levels.md), [qualification-matrix.md](../contributing/qualification-matrix.md), [qualification-evidence.md](../contributing/qualification-evidence.md) | 23 features: 5 at L5, 0 at L6. `worker-fleet-placement-draining` is L4 without live-cluster/`worker-1` evidence; `streaming-transfer-service-spout` is L4 with full 50 GiB/8 GiB and 100 GiB/1M-file runs unrun; `quotas-notifications` is L4; `observability-diagnostics` is L5 for bounded workflows with manual/stopwatch limits. | Treat all fleet/multi-host/large-scale behavior as unproven until separately qualified. Capacity diagnosis needs its own baseline before any higher level claim. |
| [operator-experience-metrics.md](../contributing/operator-experience-metrics.md), [qualification-evidence.md](../contributing/qualification-evidence.md) E18 | Clean-environment baseline covers 6 workflows / 15 commands (first run, queue diagnosis, failed datum, stale-head recovery, promotion, restore), 3 samples, process backend, loopback sandbox; no capacity or fleet diagnosis workflow. | Add a capacity-diagnosis operator workflow with its own bounded capture; do not overclaim existing L5 coverage. |
| [quotas.md](../operations/quotas.md) | Hard admission limits at fleet, workspace, environment, project, and pipeline scopes; overrides with priority and specificity; refuse/queue modes; durable reservations under `quotas/`; stale terminal/missing reservations dropped on restart; release on every terminal path. | Reuse this as the only quota/reservation authority. Do not predict around a refusal or reserve capacity in history. |
| [disk-pressure.md](../operations/disk-pressure.md) | Opt-in threshold state machine with hysteresis, `unknown` state, critical admission pause, safe reclaim with fault recording, and existing health/alert/metrics surfaces. | Capacity forecasts read disk-pressure thresholds/config; they never replace the state machine or auto-pause admissions. |
| [worker-placement.md](../operations/worker-placement.md), [ADR 0006](../adr/0006-worker-placement-scoring.md) | `placement-policy-v1` is deterministic, two-phase, versioned, and explainable. Admin drain and hard constraints precede scoring; weights sum to 1000; stale/unknown metrics never fabricate values; missing history uses a marked fallback; decisions are persisted and never re-scored. | Predictive factors must be versioned, deterministic, additive, and subordinate to the same hard constraints and explain snapshot. A new policy version requires updated examples/tests. |
| [worker-draining.md](../operations/worker-draining.md), [shutdown.md](../operations/shutdown.md), [rolling-upgrades.md](../operations/rolling-upgrades.md) | Drain marks are durable and exclude hosts before scoring and pins; in-flight leases finish or cancel per policy and release normally; shutdown and restart release leases/quota through normal settlement. | Predictive scheduling must not alter drain precedence, lease lifetime, cancellation, or release paths. No ghost reservations. |
| [project-definition.md](../guides/project-definition.md) | Resource profiles declare validated CPU/memory/disk/GPU requests and limits; GPU is only a request; malformed quantities are rejected. | Capacity inputs use the same declared resource units and validate without inventing GPU count or capacity. |
| [reference-document-intelligence.md](../guides/reference-document-intelligence.md#5-resource-placement-and-deployment) | Reference workload has CPU, GPU (`requests.gpu: 1`, `gpu` label), and serving roles with explicit resource requests; a missing GPU worker leaves work queued/unplaced with explainable waiting reasons; production does not fall back to CPU. | Use this demand shape for diagnosis/placement evaluation. Do not treat missing GPU workers as schedulable on CPU hosts. |
| [ADR 0014](../adr/0014-transfer-and-locality-decision.md), [worker-cache.md](../reference/worker-cache.md), [benchmarks.md](../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files) | Locality scheduling is chosen first; shared storage/peer transfer are deferred behind evidence gates. Recorded transfer evidence is bounded loopback smoke (64 MiB object 125.7 ms; 1,000 x 256 B files 473.8 ms) plus deterministic fault shims; 100 GiB, 1M-file, 50 GiB/8 GiB cgroup runs are unrun; default cache is disabled with a 1 GiB cap. | Capacity design does not depend on shared storage or peer transfer expensively; cache stats remain advisory; do not imply full-scale transfer or warm-cache fleet behavior. |
| [usage-attribution.md](../reference/usage-attribution.md), [usage-reports.md](../reference/usage-reports.md), [cost-estimates.md](../reference/cost-estimates.md) | Usage separates measured, derived, and unknown values; container CPU can be unknown; GPU seconds are allocated wall time, not kernel utilization; cost estimates use explicit assumptions and mark unavailable components instead of zero. | Do not fabricate utilization, energy, or cost from estimates; diagnosis may cite measured usage and cost only as explicitly labeled evidence. |
| [sustained-workload.md](../contributing/sustained-workload.md) | Bounded one-, two-, and three-cycle process-backend campaigns pass; multi-day campaign, resource growth, containers, and multi-host behavior remain unrun. | Forecast history should not claim multi-day accuracy before a dedicated campaign exists. |
| [state-ownership.md](../operations/state-ownership.md), [migrations.md](../operations/migrations.md), [backup.md](../operations/backup.md), [compatibility.md](../reference/compatibility.md) | Every daemon root must be declared in `internal/stateinventory`; backups/reset/retention/GC consume the registry; ordered migration families refuse newer unknown state; rollback across migration boundaries requires a verified pre-upgrade backup; old/new worker/CLI contracts are additive and explicit about absence. | A history store requires a declared root, backup/restore/reset/retention rules, a migration baseline, strict schema refusal, and compatibility tests. Do not create undeclared state. |
| [workspace-model.md](../concepts/workspace-model.md) | Workspaces/environments are ownership/configuration scopes; complete per-principal authorization and tenant isolation are deferred, while a bounded opt-in `rbac` slice exists with partial route coverage. Quotas consume environment declarations and `workspace`/`workspace/environment` scopes. | Capacity/diagnosis scope filtering is ownership-based, not authorization; capacity routes are not yet in the complete RBAC route inventory, so never present capacity reports as tenant-isolated data. |

## Goals, non-goals, and assumptions

### Goals

- Preserve explicit `known`, `unknown`, `missing`, and unavailable semantics
  across point-in-time reports, historical projections, and diagnosis.
- Capture bounded, deterministic, operator-useful capacity history in the
  existing single control plane without changing admission authority.
- Forecast threshold pressure (storage, queue age, quota saturation, GPU
  utilization, and per-host placement headroom) only when enough contiguous,
  fresh history exists; otherwise say exactly why the trend is unknown.
- Diagnose current capacity/queue pressure from existing evidence: placement
  waiting reasons, quota decisions, disk-pressure state, drain state, worker
  availability, GPU fit, and queue/active-job state.
- Provide an opt-in predictive placement policy that is deterministic,
  explainable, subordinate to all hard constraints, and safe under unknown,
  stale, missing, or corrupted inputs.
- Keep all existing contracts and rollback paths additive and versioned.

### Non-goals and explicit deferrals

- **No autoscaling or provisioning.** The design never starts, stops, drains
  automatically, scales, or provisions workers, nodes, containers, cloud
  resources, or Kubernetes replicas. It does not call external APIs or act as
  an autoscaler policy engine.
- **No automatic admission control from forecasts.** Only existing quota
  admission, disk-pressure critical pause, drain, pipeline gates, and
  deadlines gate work. A forecast warning or critical projection is advisory
  and must not pause admissions, cancel jobs, preempt work, or change quotas.
- **No multi-cluster, multi-installation, or federated capacity.** One daemon
  and its state directory own one history store and one registered worker
  fleet. There is no cross-daemon merging, remote query fanout, or shared
  capacity pool. Deferred triggers and prerequisites from
  [expansion-priorities.md](expansion-priorities.md) apply unchanged.
- **No shared read object storage or worker-to-worker transfer.** The opt-in
  daemon-written filesystem object-store mirror is derived storage and is not
  used as a capacity or placement authority; [ADR 0014](../adr/0014-transfer-and-locality-decision.md)
  remains the decision gate for shared read/peer transports, and capacity
  features do not depend on or reopen those options.
- **No new identity, RBAC, tenant isolation, or per-user quota model added by
  this design.** Workspace/environment scopes remain ownership/accounting
  scopes; the separate bounded opt-in `rbac` slice provides partial route
  authorization. Capacity responses remain redacted and ownership-filtered,
  not authorized per
  principal.
- **No new worker protocol requirement in the first phase.** Inputs are
  derived from existing control-plane observations and existing worker
  registration/heartbeat/cache reports. Worker-reported filesystem usage,
  kernel utilization, or link measurements would require additive capability
  negotiation and separate compatibility work.
- **No cost-, energy-, or kernel-utilization-based scheduling.** Existing
  usage/cost reports remain read-only evidence. GPU seconds remain allocated
  wall time, not hardware kernel utilization; energy remains unknown.
- **No forecast accuracy guarantee or SLA.** Forecasts are deterministic
  bounded-trend projections over recent observations, not a prediction
  service and not a replacement for monitoring.

### Assumptions

- One daemon process writes one `<state>` directory at a time, consistent with
  the single-daemon recovery and locking invariants in
  [correctness-invariants.md](correctness-invariants.md).
- Existing snapshot builders and freshness rules remain authoritative: live
  heartbeats, registry reservations, quota state, disk-pressure state, and
  health readings are read at a frozen time; stale values stay stale/missing.
- History samples describe the daemon's own state filesystem, quotas, queue,
  and registered workers. They do not observe arbitrary external storage or
  external workloads.
- Operators configure capacity history explicitly (proposed default:
  disabled), and any enablement is visible through status/report/metrics.
- Existing evidence is single-host/loopback or bounded multi-process; this
  design is not an assertion of live-cluster or multi-host qualification.

## Capacity concepts and explicit state taxonomy

The design keeps four distinct kinds of data so one can never masquerade as
another:

| Kind | Meaning | Authority | Examples |
| --- | --- | --- | --- |
| **Observation** | A value read from an existing authoritative source at a frozen time. | Existing daemon/registry/quota/disk-pressure/health state. | Active quota reservations, free GPUs, disk used percent, queued count, host drain mark. |
| **History sample** | A bounded, timestamped snapshot of observations stored for trend/diagnosis. | Durable observability evidence, never admission/placement safety authority. | Storage used percent at `collectedAt`, quota usage, host reservation ratios, queue age. |
| **Projection / forecast** | A derived statement about a threshold under a documented trend rule and horizon. | Derived, versioned, explicitly fallible. | `projection: linear_trend_v1`, `horizonSeconds`, `projectedValue`, `etaSeconds`, unknown reason. |
| **Diagnosis** | A deterministic finding explaining current observed pressure/waiting evidence. | Read-only derived report with evidence references. | `queue_quota_waiting`, `workers_unavailable`, `disk_pressure_admissions_paused`. |

### Required state vocabulary

Every observation, history point, projection, and diagnosis finding uses these
stable conditions:

- **known**: the observation was read successfully and is within its existing
  freshness rule.
- **unknown**: the observation could not be read or is not supported; the
  response names it in `missing` or finding `missing[]` and does not include a
  fabricated numeric value. Existing zeros are preserved only when they are
  measured zeros (for example zero queued jobs when the queue is known).
- **stale**: the last observation is older than its allowed freshness or
  history freshness bound; the value is not used as current or as a trend.
- **insufficient**: history exists but is below the policy minimum for a
  projection; no trend is computed.
- **gaps / non-contiguous**: valid samples do not form an acceptable
  contiguous recent window; the affected projection is unknown rather than
  interpolated.
- **disabled**: capacity history collection is disabled by configuration; the
  capacity report remains usable from current snapshots.

Canonical missing/history codes are additive to the existing string list:
existing `storage.capacity`, `storage.reclaimable`, `queue.age`,
`cache.stats`, `gpu.inventory`, `worker.availability`, `quota.enforcement`,
and `trend.history` keep their meaning. New codes that may appear with
history/diagnosis include `trend.history.disabled`, `trend.history.stale`,
`trend.history.insufficient`, `trend.history.gaps`,
`trend.history.current_unknown`, `capacity.history.storage`,
`capacity.history.truncated`, and `quota.scope_unknown`. When history is
absent entirely, the existing `trend.history` entry and
`trend: "unknown: no historical samples"` remain the compatibility output.

## Inputs and history design

### Existing inputs reused without new authority

| Input source | Fields used | Known/missing behavior and use |
| --- | --- | --- |
| Storage health and disk pressure ([capacity-planning.md](../operations/capacity-planning.md), [disk-pressure.md](../operations/disk-pressure.md)) | Filesystem total/free bytes, used percent, inode known/used percent, reclaimable known/bytes, disk-pressure enabled/state/admissionsPaused/thresholds, last reclaim/failure counts. | Missing capacity/inodes/reclaimable stays explicit; disk-pressure state `unknown` is not treated as normal or paused. Storage threshold thresholds come from disk-pressure configuration, not a duplicate capacity config. |
| Queue and active-job registry ([capacity-planning.md](../operations/capacity-planning.md), [runbook-alerts.md](../operations/runbook-alerts.md)) | Queue known/queued/running, oldest queue age, backlog by pipeline, active jobs. | `queue.age` missing when queue metrics are unavailable; queue age is from the active registry, not a historical job scan. |
| Quota configuration, usage, reservations ([quotas.md](../operations/quotas.md)) | Fleet/workspace/environment/project/pipeline effective limits, overrides, usage dimensions (`concurrency`, `cpuMillis`, `memoryBytes`, `diskBytes`, `gpus`), active/waiting jobs, diagnostics, resolved owners. | Unconfigured limits are not fabricated; zero means unlimited as today and is not treated as a saturation threshold. Quota reservations remain the only admission reservation state. |
| Placement/host registry ([worker-placement.md](../operations/worker-placement.md), [ADR 0006](../adr/0006-worker-placement-scoring.md)) | Registered/live/unavailable/drained counts; per-host labels, health, capacity dimensions, GPUs and busy/free state, maxInFlight, in-flight jobs and reserved resources, waitingOnHost, cache enabled/digests/counters, metric timestamps/freshness, stored waiting reasons. | Stale heartbeat excludes host; stale capacity/cache/link/health stay unknown/default per policy; unknown capacity is never treated as free headroom. Host addresses, paths, and digests never enter history or metrics. |
| Drain/lease/shutdown state ([worker-draining.md](../operations/worker-draining.md), [shutdown.md](../operations/shutdown.md)) | Durable drain marks and policy, in-flight leases/reserved resource totals, queued/unplaced waiting on drained hosts, shutdown state and in-flight jobs. | Drain precedence and lease validity stay authoritative; drain marks survive restarts; shutdown state is reported, not forecast as capacity. |
| GPU/resource requests ([project-definition.md](../guides/project-definition.md), [reference-document-intelligence.md](../guides/reference-document-intelligence.md#5-resource-placement-and-deployment)) | Declared requests/limits, GPU count and concrete device indices, allocated GPU wall seconds from usage. | GPU fit is a hard constraint where requested; GPU allocated wall time is not kernel utilization; missing GPU inventory is explicit. |
| Job deadlines/phase durations and usage ([deadlines.md](../reference/deadlines.md), [usage-attribution.md](../reference/usage-attribution.md), [usage-reports.md](../reference/usage-reports.md)) | Measured waiting/placement/preparation/evaluation/publication/total phase seconds; successful datum durations from bounded history; measured/derived/unknown labels; input/cache transfer bytes; incremental storage. | Missing or unmeasured values remain unknown; per-pipeline live usage excludes historical/replay executions by contract; no history scan of all jobs for sampling. |
| Health and alerts ([metrics.md](../operations/metrics.md), [runbook-alerts.md](../operations/runbook-alerts.md)) | Worker unavailable, storage/inode pressure, queue age, quota waiting, disk-pressure pause, drain/shutdown, backup age as contextual findings. | Unknown health stays unknown; alerts are existing signals, not newly invented capacity truth. |
| Workspace/environment ownership and quota declarations ([workspace-model.md](../concepts/workspace-model.md), [quotas.md](../operations/quotas.md)) | Scope keys and ownership; environment quota declarations/overrides; implicit `default/default`. | Filtering is ownership-based, not authorization; unowned resources resolve to `default/default`. |

### Inputs deliberately excluded

- No logs, file contents, commit payloads, secrets, environment values, worker
  addresses, host paths, or cache digest lists.
- No external monitoring/TSDB/cloud provider metrics in this phase.
- No invented job priority or preemption signal. Quota override `priority`
  resolves limit precedence; it is not a scheduler preemption priority.
- No energy or monetary cost as a scheduling objective; cost reports may be
  read separately for diagnosis but assumptions are never treated as measured
  capacity.
- No kernel GPU utilization or real worker filesystem usage; those would
  require new worker telemetry contracts and are deferred.

### History store contract (bounded implementation)

The history store is additive under a new top-level daemon state root
`<state>/capacity/`. Its implementation must be declared in
`internal/stateinventory` before it writes anything, and the generated
[state-ownership.md](../operations/state-ownership.md) must be regenerated by that change
(not by this design document).

Proposed layout and lifecycle:

| Path | Purpose | Lifecycle declaration |
| --- | --- | --- |
| `capacity/config.json` | Strict schema-version-1 collection/forecast/scheduling config (`0600`, dir `0700`). | Authoritative operator config, backup included, restore extract, reset wipe, GC protected, never age-pruned; newer/unknown schema refused. |
| `capacity/history/segments/<sequence>.jsonl` | Append-only owner-only JSONL segment records, one bounded sample per line, schemaVersion 1. | Durable bounded observability history, backup included, restore extract/truncate torn tail, reset wipe, GC protected; pruned only by capacity retention bounds. |
| `capacity/state.json` | Small collector status: last attempt/success, consecutive failures, dropped sample count, last error code (bounded, no secrets). | Durable observability state, backup included, reset wipe, GC protected; corrupt/unknown status resets to empty with an explicit diagnostic, never masks missing samples. |

Sampling contract:

- Collection is **disabled by default** (`history.enabled: false`). When
  disabled, no history root append occurs for scheduled collection and the
  report keeps existing no-history behavior. Enabling requires a valid PUT and
  is audited through the existing mutation audit path without bodies or
  secrets.
- When enabled, one periodic sample is captured on a daemon scheduler loop at
  `sampleInterval` (proposed default `1m`; bounds `10s` to `1h`). The first
  scheduled sample occurs one interval after enablement; restarts do not
  backfill missed intervals and expose gaps explicitly.
- A manual sample (`POST /api/v1/capacity/history/sample` /
  `sandman capacity sample --json`) is allowed only when history is enabled;
  it is serialized with scheduled samples (a concurrent manual request returns
  `409 capacity_history_sample_in_progress`), is bounded by the same caps,
  and records `trigger: "manual"`.
- Sampling captures one frozen snapshot of the same inputs used by
  `BuildCapacityReport` plus bounded per-host and quota-scope rows. It must not
  walk full job history or compile logs; read the active registry, host
  registry under its snapshot lock/copy, quota status, disk-pressure status,
  health report, and bounded pipeline/spec metadata needed for scope keys.
  Sampling must not hold those locks while writing to disk.
- Each sample is schemaVersion 1 and includes `collectedAt`, `trigger`,
  `missing[]`, `truncated`, and structured known flags. Aggregates include
  storage/reclaimable/inodes, queue, GPU inventory, workers/cache, disk
  pressure, fleet quota usage; configured quota scopes (fleet plus configured
  workspace/environment/project/pipeline scopes) are included up to
  `maxScopes` (proposed 256, bounds 1..1000) sorted deterministically, with
  overflow marked `truncated: true` and `capacity.history.truncated`. Per-host
  rows include at most `maxHosts` registered hosts (proposed 256, bounds
  1..1000) sorted by name, with only capacity/usage/health/drain/GPU/queue
  fields needed for diagnosis and prediction; no addresses, paths, or digest
  lists. Pre-drained/registered-but-unavailable host summaries remain
  available through existing host/drain status; absent hosts are not invented.
- A sample never reserves, mutates, or gates jobs, quotas, leases, or
  placement. A sampler read or append failure records a counter/last error and
  a missing/gap diagnostic; it never fails a job or blocks admission or
  placement. Last-known history ages out to `stale`/`unknown` rather than being
  reused indefinitely.
- Retention: prune segments by age and bytes, proposed defaults `maxAge:
  168h` (bounds `1h..720h`), `maxBytes: 67108864` (64 MiB; bounds
  `1MiB..1GiB`), with segment rotation target `1MiB` (bounds
  `64KiB..16MiB`). Prune only history segments, oldest first; always preserve
  `config.json`, `state.json`, and the newest complete segment. Retention runs
  at startup and after writes without blocking the scheduler; the newest
  segment is never deleted to satisfy an undersized byte cap (an explicit
  warning/doctor finding reports that condition).
- Split/rotation writes use temp files or completed lines with fsync as
  practical and atomic renames for segment creation. On load, an incomplete
  torn final line is ignored/truncated with an explicit gap diagnostic; a
  corrupt complete line is not repaired into a value, is excluded, and is
  reported as missing/corrupt history. Newer unknown schema versions are
  refused with the migration framework's explicit newer-version error rather
  than silently skipped.
- Backup/restore/reset follow the declared root: backed up with config and
  segments, restored into a stopped daemon, reset wipes the root, and GC never
  collects it. Backups may capture an in-progress append; restore must accept
  a torn final line as documented. Because a new family version participates
  in the migration registry, downgrade across the migration boundary requires
  restoring the verified pre-upgrade backup per
  [migrations.md](../operations/migrations.md) and [compatibility.md](../reference/compatibility.md).
- Storage accounting includes the root through the existing registry-driven
  summary; retention/memory cost stays bounded by segment caps. No new
  background loop may retain unbounded in-memory sample history.

### History configuration (proposed strict schema)

`GET /api/v1/capacity/config` returns and `PUT /api/v1/capacity/config`
validates/saves this full document; `sandman capacity set --file <file>`
(`-` reads stdin) mirrors it. Unknown fields, trailing data, invalid
durations, out-of-range integers, unsupported schema versions, or invalid
policy/mode combinations are rejected with structured 400 errors and no
partial write. Defaults are explicit in the response.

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
  "forecast": {
    "window": "1h",
    "horizon": "1h",
    "minSamples": 3
  },
  "scheduling": {
    "policyVersion": "placement-policy-v1",
    "predictionMode": "advisory"
  }
}
```

Validation bounds: `sampleInterval` `10s..1h`; `maxAge` `1h..720h`;
`maxBytes` `1MiB..1GiB`; `segmentBytes` `64KiB..16MiB`; `maxScopes` and
`maxHosts` `1..1000`; `forecast.window` and `forecast.horizon` `5m..24h`;
`minSamples` `3..60`; `scheduling.policyVersion` one of
`placement-policy-v1` or `placement-policy-v2`; `predictionMode` one of
`advisory` or `strict`. `placement-policy-v2` requires `history.enabled:
true` at config save time; if collection later fails or becomes stale, v2
degrades explicitly as defined below. Forecast thresholds remain the
documented `capacity-forecast-v1` thresholds (disk-pressure config for
storage; queue 5m/30m; quota 80%/95%; GPU 90%) unless a future forecast policy
version deliberately changes them. Changing thresholds or formulas requires a
new forecast policy version and updated examples/tests, not silent drift.

## Forecast and diagnosis semantics

### Capacity report compatibility and frozen inputs

- `BuildCapacityReport(snapshot, now)` remains pure and continues to produce
  the existing fields, threshold rules, status aggregation, warnings, missing
  list, and deterministic JSON for the same inputs. No-history reports keep
  `trend: "unknown: no historical samples"` and `trend.history` in
  `missing`.
- History-enabled evaluation uses a new pure builder input containing a
  **frozen history slice** (samples selected at one `now` from the store) plus
  the existing capacity snapshot. The daemon reads that slice once; the
  builder never reads files, clocks, or global state. Repeated requests with
  the same snapshot, history slice, and `now` are byte-identical.
- Additive report fields (schemaVersion 1, additive JSON rules from
  [json-contracts.md](../reference/json-contracts.md)) include `forecastPolicyVersion`
  (`capacity-forecast-v1`), a bounded `history` status object (enabled,
  known, samples, window, last sample age, gaps, truncated, missing), additive
  projection details on forecasts, and a bounded `diagnosis` object. Existing
  fields keep their names and meanings; old clients ignore additive fields,
  and new clients against older daemons receive the existing report without
  the new fields.
- Overall `status` keeps existing snapshot-threshold semantics. Projected
  warning/critical status is exposed separately as `projectedStatus` on each
  forecast and as additive forecast summaries; it does not silently change
  the existing overall status or warning list. Any future change to aggregate
  projected severity into admission alerts requires a separate decision.

### Projection rules (`capacity-forecast-v1`)

For every existing forecast resource/metric (storage used percent, queue
oldest age seconds, quota saturation by scope/dimension, GPU utilization),
plus additive inode and quota scope forecasts when observations exist:

1. **Current value must be known.** The live snapshot's current value and its
   known flag are required. If current is unknown/missing, the projection is
   `unknown` with `trend.history.current_unknown`; even good history cannot
   replace an absent current observation.
2. **History must be enabled, fresh, contiguous, and sufficient.** Select the
   contiguous suffix of scheduled/manual samples ending at the most recent
   sample within `forecast.window`, with spacing between consecutive samples
   no greater than `2 x sampleInterval` (a gap splits the window). The latest
   sample age must be at most `2 x sampleInterval` (and never beyond
   `maxAge`). Require at least `forecast.minSamples` (default 3) samples in
   that suffix and a known metric value in every selected sample. Otherwise
   return an explicit unknown trend reason: `"unknown: no historical
   samples"` (exact existing string when none), `"unknown: history
   disabled"`, `"unknown: insufficient historical samples"`, `"unknown:
   stale historical samples"`, `"unknown: non-contiguous historical
   samples"`, or `"unknown: current observation unavailable"`. Never
   interpolate, zero-fill, or reuse an older sample as current.
3. **Deterministic trend.** Compute a bounded least-squares linear slope over
   the selected samples using deterministic fixed-point/rational arithmetic in
   the metric's documented unit (basis points for percentages/ratios, exact
   bytes, seconds, or jobs), with timestamps in seconds relative to the
   window. Round only final display values; repeated inputs produce identical
   output. Direction is `"rising"`, `"falling"`, or `"flat"`; flat applies only
   when the slope's projected change over the window is within the metric's
   documented display precision. The slope and window are recorded in the
   projection so operators can audit it.
4. **Bounded horizon projection.** `projection` records
   `policyVersion`, `windowSeconds`, `samplesUsed`, `firstSampleAt`,
   `lastSampleAt`, `slopePerUnitSeconds`, `horizonSeconds`, `projectedValue`,
   optional `etaSeconds`, `thresholdCrossing`, and `status`. Project from the
   known current value (or, if the live value equals a newer observation than
   the last scheduled sample, still use the live current value as anchor) by
   `current + slope * min(horizon, horizonSeconds)`, clamped to valid metric
   bounds (percent `0..100`, ratios `0..1`, bytes/jobs/seconds `>= 0`).
   Forecast status considers the worst positive-growth value in the horizon:
   falling trends are reported as falling but never clear an already-current
   warning/critical and never assume capacity will be freed. When slope is
   non-positive or no threshold is crossed within the horizon, `etaSeconds` is
   omitted; no threshold is invented.
5. **Thresholds and hysteresis.** Storage uses disk-pressure
   `warningPercent`/`criticalPercent` and reports disk-pressure state
   alongside, without re-implementing resume hysteresis. Queue thresholds stay
   5m/30m; quota saturation stays 80%/95% of the current effective limit;
   GPU stays 90% busy. Quota forecasts evaluate effective limits from the same
   resolution rules as admission (fleet -> workspace -> environment ->
   project -> pipeline, including environment declarations and overrides) and
   record scope/name/dimension/limit/source. Existing `quota.fleet`,
   `quota.project/<name>`, and `quota.pipeline/<name>` entries remain; additive
   workspace/environment entries are included only when configured. If a
   configured scope disappears or its current observation is missing, its
   forecast is unknown/missing rather than dropped as zero. If quota config
   changed within the window, usage history remains usage history, the current
   effective limit is used, and the forecast records
   `limitChangedDuringWindow: true`; it must not mix old limits into the
   denominator.
6. **No false precision.** No statistical confidence percentage, predicted
   monetary cost, or energy claim is emitted. A queue-age projection records
   the limitation that queue age resets if the oldest job starts; GPU
   utilization is inventory reservation utilization, not kernel usage.
   Unsupported metrics (for example no inode data) stay absent from forecasts
   or explicitly unknown, never zero.

### Diagnosis rules

Diagnosis is a bounded, read-only explanation of current observed pressure
and waiting, derived from the same frozen snapshot plus bounded recent history
and existing active/queued records. It does not re-score placement, repeat
quota decisions, mutate jobs, or assert a root cause where evidence is
missing.

`diagnosis` contains `schemaVersion: 1`, `generatedAt`, `status`
(`ok|warning|critical|unknown`), sorted bounded `findings[]`, and `missing[]`.
Each finding has:

- `code`: stable enum mapped to existing evidence, for example
  `queue_quota_waiting`, `queue_placement_unplaceable`,
  `queue_pipeline_slot`, `queue_worker_unavailable`,
  `queue_drained_host`, `queue_gpu_shortage`, `queue_label_mismatch`,
  `disk_pressure_admissions_paused`, `storage_pressure`, `inode_pressure`,
  `quota_saturation`, `worker_metrics_stale`, `worker_health_degraded`,
  `history_disabled`, `history_stale`, `history_insufficient`, and
  `capacity_unknown`.
- `severity`: `info|warning|critical|unknown`.
- `scope`: bounded identifier such as fleet, quota scope/name, pipeline,
  workspace/environment, or worker name where existing explain/host status
  already exposes it. No addresses, paths, or secrets.
- `evidence`: structured observed values from existing contracts (for example
  queued count/oldest age, quota scope/name/dimension/limit/usage/requested/
  admission mode, `waitingReason` from the stored placement decision, disk
  pressure state and thresholds, host drained/lease counts, GPU total/busy/
  free, worker unavailable count). Values that require a missing observation
  are omitted and named in `finding.missing[]`.
- `since` / `ageSeconds` only when derivable from durable timestamps; no
  invented onset time.
- `affectedCount` bounded count and optional bounded names with `truncated`.
- `advisoryActions[]`: stable action codes mapped to existing operator
  controls (`review_quota_limits`, `review_quota_waiting`, `undrain_host`,
  `restore_worker_capacity`, `review_placement_labels`, `resolve_disk_pressure`,
  `review_pipeline_parallelism`, `cancel_stuck_job`) with no automatic
  execution and no secret-bearing text.

Ordering is deterministic (severity then code then scope/name). Findings,
names, and evidence arrays are bounded (proposed max 100 findings per report,
bounded evidence lists); overflow sets `truncated: true` rather than growing
unbounded. If required inputs for a healthy conclusion are missing, diagnosis
`status` is `unknown` and `missing[]` identifies them; it is never `ok` merely
because no known finding exists. Diagnosis uses only existing queue/active-job
metadata, stored placement decisions, quota decisions/diagnostics,
disk-pressure state, drain status, and health/alert evidence; it must not scan
job history or logs.

## Reservations, quotas, limits, and operator controls

### No second reservation authority

Existing state remains authoritative and unchanged:

- **Placement leases/GPU devices/host reservations** live in the live host
  registry for a job's lifetime and are released exactly once on every exit
  path ([architecture-runjob.md](architecture-runjob.md), [deadlines.md](../reference/deadlines.md),
  [shutdown.md](../operations/shutdown.md), [worker-draining.md](../operations/worker-draining.md)).
- **Quota reservations** live durably under `quotas/` and are reconciled on
  restart; stale terminal/missing reservations are dropped; active
  reservations release on every terminal path and waiting accounting clears
  on cancel ([quotas.md](../operations/quotas.md)).
- **Admission order** remains: durable queued job record -> disk-pressure check
  (critical pause settles failed with `diskPressure` evidence and takes no
  quota reservation) -> quota admission (refuse or queue) -> per-pipeline
  gate -> placement. Drain/admin overrides filter placement before scoring
  and pins; deadlines/cancellation settle jobs and release leases/quotas.
- **History and predictions never**: reserve host capacity, create a quota
  reservation, release a lease, change a quota limit/admission mode, cancel
  or preempt a job, pause admissions, change drain marks, or grant more
  capacity. A predicted headroom value is only a scoring hint or strict
  eligibility requirement inside placement; it allocates nothing and cannot
  make an ineligible host eligible.
- **Quota ownership scopes** remain fleet -> workspace -> environment ->
  project -> pipeline with existing override precedence and resolved
  `default/default` ownership. Capacity/diagnosis reporting uses the same
  scopes and ownership filtering; it does not add an authorization boundary.

### Operator controls

| Control | Existing/new | Semantics and limits |
| --- | --- | --- |
| `sandman capacity report [--json]` / `GET /api/v1/capacity` (alias `/report`) | Existing, extended additively | Deterministic current snapshot plus additive history status, bounded projections, and diagnosis. No mutation. |
| `sandman capacity history [--since] [--until] [--scope] [--json]` / `GET /api/v1/capacity/history` | New | Bounded read-only history query over stored samples; default page 500, max 5,000 points, sorted ascending, 400 on invalid time/scope, `truncated`/`gaps[]` explicit. Scope uses ownership keys; filtering is not authorization. |
| `GET/PUT /api/v1/capacity/config`, `sandman capacity set --file <file> [--json]` | New | Strict full-config write for history/forecast/scheduling policy with defaults, bounds, atomic persistence, audit, validation errors (400) and persistence rollback (500). Does not change quotas/disk-pressure thresholds. |
| `POST /api/v1/capacity/history/sample`, `sandman capacity sample [--json]` | New | Manual capture when history is enabled; serialized with the sampler; 409 on concurrent manual capture; result reports stored sample metadata or disabled error. |
| `sandman quotas status` / `quotas set --file` | Existing | Only hard admission/limit control. Use overrides/limits or queue/refuse admission; never bypass via restart. |
| `sandman disk-pressure status` / `set` / `reclaim` | Existing | Only automatic threshold/hysteresis admission-pause/reclaim control. Capacity forecasts read it; do not duplicate or override its thresholds. |
| `sandman host drain/undrain/status` | Existing | Administrative placement exclusion; drained hosts remain excluded before prediction and pins; in-flight leases follow drain policy. |
| `sandman job cancel`, pipeline update (`parallelism`, `maxQueueSize`, placement), `sandman apply` | Existing | Operational relief and workload-shape controls; capacity report/diagnosis suggests review, never performs these automatically. |
| `sandman retention plan/apply`, `gc --dry-run/--yes`, `backup*` | Existing | Bounded state lifecycle and history preservation; capacity retention only prunes its own bounded segments. No new backup/exclusion semantics. |
| `scheduling.policyVersion` / `predictionMode` in capacity config | New | Operator opt-in to `placement-policy-v2` and optional strict prediction; v1 default; rollback by config change (future jobs use v1; stored decisions remain explained). |

Diagnosis findings may recommend actions, but suggestions carry stable action
codes and evidence only; they never execute mutations and never include
credentials, free-form shell text, or automatic remediation. Workspace-scoped
operators see ownership-filtered capacity/diagnosis evidence; complete
per-principal authorization and cross-workspace denial remain deferred behind
the partial route inventory (a bounded opt-in `rbac` slice exists;
[feature-boundaries.md](feature-boundaries.md#identity-and-access)).

## Placement integration and fail-closed behavior

### Implementation layout

The deterministic scorer is split across focused files in the root `sandman`
package while [`client/placement.go`](../../client/placement.go) remains the
single persisted/explain wire contract: `placement_model.go` (frozen
request/host snapshots and hint types), `placement_policy.go` (version
constants, weights, defaults, policy builders and normalization),
`placement_math.go` (exact fraction/rounding arithmetic),
`placement_normalize.go` (deterministic request/label/term/input
normalization), `placement_host.go` (host analysis and freshness),
`placement_eligibility.go` (hard constraints and refusal evidence),
`placement_factors.go` (unknown metrics and load/cache/transfer/history/queue/
health/affinity factors), `placement_predict.go` (opt-in v2 predicted
headroom), `locality_cost.go` (opt-in v3 locality resolution, strict refusals,
and modeled transfer plan), `placement_tiebreak.go` (fixed ordering and
tie-break values), `placement_explain_refusal.go` (candidate explain and
stable refusal strings), and `placement_score.go` (`EvaluatePlacement`
orchestration plus host-registry snapshot/lease and daemon request adapters).
`placement_explain.go` validates and serves stored decisions without
re-scoring. Deterministic parity, fail-closed, explain, and tie-break tests
(`placement_scoring_parity_test.go`,
`placement_eligibility_resources_test.go`, `placement_layout_parity_test.go`,
`placement_v2_test.go`, `locality_cost_test.go`,
`placement_explain_test.go`) and fixed-snapshot microbenchmarks
(`placement_benchmark_test.go`; see
[`benchmarks.md`](../contributing/benchmarks.md)) guard the layout; fleet-scale
placement latency remains unmeasured. See
[`worker-placement.md`](../operations/worker-placement.md) for the user-facing
contract and recorded benchmark caveats.

### Policy versioning

`placement-policy-v1` stays the default and is not edited. All existing hard
constraints, weights (`load 250, cache 250, transfer 150, queue 150, history
100, health 50, affinity 50`), freshness rules, tie-breaks, local-default
behavior, and stored explain snapshots remain byte-for-byte compatible for v1
jobs. `placement-policy-v2` is opt-in through
`capacity.config.scheduling.policyVersion`; changing it is a deliberate
policy-version action with updated examples/tests, not silent weight drift.

The proposed v2 factor set keeps the total weight at 1000 and splits the
existing load family into current and predicted utilization:

| Factor | v1 weight | v2 proposed weight | Evidence |
| --- | ---: | ---: | --- |
| Current load / in-flight | 250 | 200 | Existing registry reservations after adding this job's request; existing dimensions/slot rules. |
| Predicted headroom (new) | 0 | 50 | Bounded per-host recent history of reservation utilization plus `max(0, slope) * horizon`; unknown gets 0 points and `unknownMetrics`. |
| Cached input bytes | 250 | 250 | Unchanged. |
| Transfer estimate | 150 | 150 | Unchanged. |
| Queue delay | 150 | 150 | Unchanged. |
| Historical duration | 100 | 100 | Unchanged. |
| Health | 50 | 50 | Unchanged. |
| Soft affinity | 50 | 50 | Unchanged. |

These v2 weights are an initial design proposal for bounded evaluation, not
measured optimal weights; changing them requires a new policy version after
evaluation. When prediction history is unavailable, v2 still applies all
existing hard constraints and deterministic ordering, records the prediction
as unknown with 0 points, and operators can switch back to v1 immediately.
Strict mode is a separate operator opt-in for workloads that require known
prediction rather than accepting unknown neutral scoring.

### Predictive factor computation

For each eligible candidate host under v2, at the frozen decision time `T`:

1. **Hard eligibility and overrides first.** Administrative drain/disable,
   stale/unavailable heartbeat, unhealthy health, required labels, GPU free
   device fit, known capacity fit, required affinity/anti-affinity,
   `avoidHosts`, strict `host=<name>` pin, and `requireCapacity` behavior run
   exactly as in v1. Predictions run only on candidates that already passed.
2. **Expected duration horizon.** Use the v1 estimated duration
   (`estimatedDurationSeconds(pipeline, host)`, including its marked
   host/pipeline/default history fallback) and cap it at the configured
   `forecast.horizon`; the recorded horizon in explain is the effective one.
3. **Per-host history validity.** Use contiguous fresh per-host samples from
   the same sampling contract, within `forecast.window`, with at least
   `forecast.minSamples`, no gap over `2 x sampleInterval`, and latest sample
   age at most `2 x sampleInterval`. The host's capacity dimensions and
   reservation ratios must be known for the dimensions considered; stale
   capacity/heartbeat remains per existing rules. Missing/stale/insufficient
   host history results in `predictionStatus: "unknown"` and explicit
   `unknownMetrics`/`metricsFreshness`. Never substitute default zero
   utilization or last-known stale history.
4. **Conservative projection.** For known dimensions (CPU, memory, disk
   scratch, GPU for GPU requests, slot/maxInFlight when advertised), compute
   the deterministic least-squares slope of the historical reserved
   utilization ratio. Let `u_now_after_request` be the v1 current load ratio
   including this job's request. Predict
   `u_pred = clamp(u_now_after_request + max(0, slope) * effectiveHorizon, 0, 1)`.
   Negative slopes are reported in evidence but never subtracted: the policy
   never assumes running work will finish or that capacity will appear.
   Take the maximum over known dimensions (clamped to 1). If no dimension is
   known, the factor is unknown.
5. **Points and tie-break.** Known prediction gets
   `roundHalfUp(50 * (1 - u_pred))`; unknown gets 0 points. Explain records
   per-dimension slopes, sample count/window, horizon, predicted ratios,
   status, and points. For v2 tie-breaking, after existing health/affinity and
   free-GPU tie-breaks, compare lower predicted utilization before the final
   host-name tie-break; exact raw values are compared and recorded. No
   hidden wall-clock or map-order input is allowed.
6. **Strict prediction mode.** When `predictionMode: "strict"` (or a future
   explicit job/policy requirement), an eligible host with unknown/stale
   prediction is hard-ineligible with deterministic reasons
   `prediction_unknown` or `prediction_stale`; if all hosts are rejected the
   decision is `unplaceable` with `waitingReason` naming the missing
   prediction evidence and no fallback. In default `advisory` mode, unknown
   simply scores 0 and remains eligible, preserving availability like v1's
   unknown-capacity compatibility path.

Predictive factor decisions are stored on the job's `placementDecision`
snapshot (schemaVersion 1 additive fields; `scoringPolicyVersion:
placement-policy-v2`) and rendered by `explain placement` without re-scoring.
Old v1 decisions and legacy job records remain readable; explain for a legacy
job without a decision still returns the existing structured 409/500 errors.
No worker protocol change is required: history is built from control-plane
registry/reservation observations already visible to the daemon. Workers that
advertise no capacity dimensions remain eligible in advisory mode under the
existing unknown-capacity compatibility rules and receive no invented
prediction credit.

### Fail-closed invariants

The following invariants are mandatory for implementation and tests:

1. **Hard controls dominate predictions.** Drain/disable, labels, GPU fit,
   health, known capacity fit, hard affinity/avoidHosts, pins, quota
   refuse/queue, disk-pressure critical pause, deadlines, and cancellation
   never depend on forecasts or predictions. A prediction can never make an
   ineligible host eligible or bypass a pin/drain/quota refusal.
2. **Unknown is not optimistic.** Missing, stale, insufficient, gapped,
   disabled, current-unknown, or unreadable history produces explicit unknown
   status and zero predictive points (or a deterministic strict rejection); it
   is never zero utilization, free capacity, zero queue, or a healthy trend.
   Unknown required capacity still follows existing `capacity_unknown` /
   `capacity_stale` rejection rules.
3. **No positive-capacity assumptions.** The formula never subtracts negative
   slopes, never assumes reservations will be released before a job finishes,
   never invents capacity dimensions the host did not advertise, and clamps
   to known capacities. Quota forecasts use current effective limits and
   never extrapolate unlimited capacity.
4. **No side effects from prediction.** Building history, diagnosis,
   forecasts, or placement predictions performs no reservations, lease
   acquisition, cache hint emission, quota mutation, disk reclaim, drain, or
   job cancellation. A placement that ultimately fails or is cancelled still
   releases resources through the existing paths exactly as before.
5. **Observability failure is not a scheduling outage.** A history append,
   read, or retention failure leaves jobs, admission, and placement
   functioning with explicit missing/stale history; it never silently reuses
   stale data indefinitely and never turns into fabricated safe values.
   Corrupt/unknown config or state schema is refused explicitly (400/500 or
   startup refusal per migration rules), not treated as defaults.
6. **Determinism and stored explain.** v2 decisions use one frozen decision
   time, sorted host/sample order, exact arithmetic, and versioned policy
   constants. Scheduling and explain share the same snapshot and stored
   decision; explain never re-scores against newer history.
7. **Strict mode fails closed without fallback.** When an operator or future
   policy explicitly requires prediction, unknown/stale prediction is an
   explicit deterministic unplaceable reason; it never silently downgrades to
   another host or ignores the requirement.

## Single-control-plane scope versus deferred bets

| Area | Disposition in this design | Scope / boundary | Activation prerequisites if later |
| --- | --- | --- | --- |
| Capacity history, forecast, diagnosis, and opt-in predictive placement in one control plane | **In scope (selected bounded expansion step)** | One daemon, one state directory, registered workers, existing trust boundary; local bounded history; advisory predictions. | Implementation tests, bounded measurements, operator baseline; no change to trust boundary or auth. |
| Autoscaling / provisioning / node or worker lifecycle automation | **Deferred** | No launch/terminate/scale/scale-to-zero/provisioning or external API calls; forecasts are advisory input only. | Separate design/ADR and safety case for an external controller, idempotent provisioning, credentials/trust boundary, rollback/outage behavior, quota interaction, and measured benefit; never fold into admission. |
| Multi-cluster, multi-installation, or federated capacity | **Deferred** | One history plane and fleet; no cross-daemon queries, merges, shared reservations, or remote worker placement. | Identity/RBAC and authenticated transport first, per-installation identity, clock/order/conflict/ownership semantics, partition/outage tests, state inventory/migrations/backups, operator runbooks; threat-model multi-cluster trigger. |
| Federated execution | **Deferred** | No cross-daemon schedule/lease/authority; loopback/stub evidence is not federation evidence. | Same prerequisites as the deferred federation expansion bet plus worker auth/TLS and multi-host/live-cluster qualification. |
| Shared distributed object storage / worker-to-worker transfer | **Deferred** | Not needed by capacity design; locality scheduling remains the transport-unchanged path. | ADR 0014 decision gates: measured multi-host bottleneck, qualified full-scale transfer, operational/security review, read-lease/fallback/identity work. |
| External metrics/TSDB or cloud cost/energy optimizer | **Deferred** | No external source of truth, no cost/energy scheduling, no provider API. | Separate design with auth/data-sharing review, query cost/failure semantics, and measured need; local history remains bounded. |
| Automatic forecast-driven admission pause/preemption/reclaim changes | **Deferred** | Existing disk-pressure critical pause and safe reclaim remain; forecasts do not trigger mutations. | Separate safety decision with false-positive analysis, hysteresis, rollback, and operator approval; never silently change admission. |
| Identity/RBAC/per-tenant capacity authorization | **Deferred (full scope)** | Capacity/diagnosis routes are ownership-filtered only; the separate bounded opt-in `rbac` slice provides scoped tokens and 401/403 authorization on wired routes, but capacity routes are not yet in that complete inventory and there is no tenant isolation. | Complete ADR 0013/0015/0016 route inventory and capacity authorization parity, audit attribution, security review, and threat-model triggers. |
| Worker-reported real disk/kernel/link telemetry | **Deferred** | Phase 1 uses existing registry/reservation/health/cache inputs only; no new worker protocol requirement. | Additive capability negotiation, mixed-version compatibility tests, redaction/security review, and measurement showing need. |

Single-control-plane wording is explicit: workers may be separate processes or
hosts on the existing trusted LAN, but all capacity observations are owned and
served by one daemon state root. A backup/restore restores that installation's
history as of the archive; two installations never merge, replicate, or
federate capacity data. Missing evidence from another daemon is never guessed.

## Compatibility and migration

### API, CLI, and JSON compatibility

- Existing capacity report endpoints and CLI keep their names, schemaVersion
  1, error envelope, exit codes, redaction, and deterministic behavior for
  no-history inputs. New fields are additive; existing fields are not renamed
  or removed. Forecast formula/metadata carries `capacity-forecast-v1`;
  changes require a version bump and updated tests/examples.
- New endpoints/CLI surfaces are additive. Old clients ignore extra JSON
  fields; new CLI against an old daemon returns the standard explicit
  endpoint-not-found error rather than pretending history exists. HTTP route
  wiring and client structs must remain alias-compatible with existing daemon
  types, following the placement/capacity conventions.
- New capacity config is strict full-document JSON (schemaVersion 1; unknown
  fields/trailing data/invalid ranges rejected). Persisted unknown/newer
  schema versions are refused explicitly. PUT persistence is atomic and rolls
  back on failure; successful mutations use the existing audit path without
  bodies/secrets.
- Workspace/environment quota scope additions preserve existing
  fleet/project/pipeline fields; ownership filtering remains explicit and
  `default/default` resolves legacy resources. No auth semantics are added.
- `placement-policy-v1` jobs, goldens, weights, tie-breaks, and explain
  outputs remain unchanged. `placement-policy-v2` is opt-in via capacity
  config; stored decisions carry their policy version and additive factor
  evidence. Rollback to v1 affects future placements only; stored decisions
  remain explainable as snapshots and are never re-scored.

### State, migration, and rollback

- The capacity root must be added to `internal/stateinventory` with every
  lifecycle field (authoritative config, included backup, restore behavior,
  bounded retention, reset wipe, GC protection, required checks, diagnostics,
  schema/upgrade contract) and the generated state-ownership document updated
  in the implementing change. The registry guard and backup/retention/reset/
  storage tests must be updated and pass; this design does not edit them.
- A `capacity` metadata migration family baseline `v1` must be registered in
  `internal/migrations`; existing state without the root initializes/migrates
  lazily without rewriting other families. Transitions are idempotent and
  atomic; interrupted migration recovery follows the documented framework.
  State written by a newer binary is refused (`ErrNewerVersion`) rather than
  partially served.
- Rollback procedure: disable history and/ or switch
  `scheduling.policyVersion` back to `placement-policy-v1` for runtime
  behavior; if a migration-family version boundary was crossed, restore the
  verified pre-upgrade backup with the previous binary per
  [migrations.md](../operations/migrations.md) and [compatibility.md](../reference/compatibility.md).
  Backup-before-upgrade is mandatory. Current-release backup verifier
  compatibility only covers the documented superset contract; do not assume
  older binaries understand a newer family version or newer placement policy
  decisions.
- Worker compatibility: no worker request/response schema or capability is
  required in phase 1; legacy, current, and mixed workers retain existing
  eligibility/compatibility warnings. New host telemetry, if later added,
  must be additive capability-negotiated, default-off, and backward
  compatible.
- Existing job/placement/explain contracts: legacy job records without
  `placementDecision` keep their documented errors; v1 decisions keep their
  fields; v2 adds fields without changing storage/delivery/lease semantics.
  Backfill/replay historical isolation is untouched: capacity history is a
  control-plane observation, never a pipeline output or usage mutation.

## Observability

### JSON, CLI, and operator surfaces

- `GET /api/v1/capacity` (alias `/api/v1/capacity/report`) and
  `sandman capacity report [--json]`: existing deterministic report plus
  additive config/history status, `forecastPolicyVersion`, forecast
  `projection` details, projected status, and bounded `diagnosis` findings.
  Existing `missing`/`warnings` remain explicit and sorted; new findings never
  fabricate healthy values.
- `GET /api/v1/capacity/history` and `sandman capacity history [--json]`:
  bounded ascending sample query with filter echo (`since` RFC3339 or Go
  duration, `until`, scope), interval, `points[]`, `missing[]`, `gaps[]`, and
  `truncated`. Invalid filters return 400/CLI usage/API error per existing
  conventions; JSON array fields are never `null`.
- `GET/PUT /api/v1/capacity/config` and
  `sandman capacity set --file <file> [--json]`: config read/write, defaults,
  strict validation, and state persistence errors with structured codes
  (`capacity_config_invalid`, `capacity_config_persistence_failed`,
  `capacity_history_disabled`, `capacity_history_sample_in_progress`).
- `POST /api/v1/capacity/history/sample` and
  `sandman capacity sample [--json]`: serialized manual sample result with
  stored timestamp/trigger/size/missing codes.
- `sandman explain placement` and stored `placementDecision`: v1 unchanged;
  v2 adds factor evidence, freshness, horizon, history sample/window, status,
  and deterministic reasons without storing host paths, addresses, digests,
  or secret values.
- `sandman doctor` / health: additive capacity-history diagnostics (enabled,
  last sample age, sample/drop counters, truncated state, last error code)
  and capacity diagnosis summary; existing health fields and alerts remain
  unchanged. If implementation adds a new alert (for example
  `capacity_history_stale` owned by `platform-on-call`), it must add the
  matching alert state and runbook section in [runbook-alerts.md](../operations/runbook-alerts.md);
  this design does not require new automatic critical alerts.

### Metrics

New Prometheus series follow [metrics.md](../operations/metrics.md): stable names, fixed
labels only, explicit `*_known` gauges where useful, no job/pipeline/scope/
worker names or free-form error text as labels. Proposed bounded series:

| Metric | Type | Meaning |
| --- | --- | --- |
| `sandman_capacity_history_enabled` | gauge | `1` when history collection is configured enabled, else `0`. |
| `sandman_capacity_history_known` | gauge | `1` when at least one valid sample exists within freshness, else `0`. |
| `sandman_capacity_history_last_success_timestamp_seconds` | gauge | Unix timestamp of last successful sample, `0` when none/unknown. |
| `sandman_capacity_history_age_seconds` | gauge | Age of last successful sample, `0` when none or `capacity_history_known 0` (never claims fresh when unknown). |
| `sandman_capacity_history_samples_total` | counter | Successfully appended samples. |
| `sandman_capacity_history_dropped_total` | counter | Failed/rejected/dropped sample attempts. |
| `sandman_capacity_history_bytes` | gauge | Bytes occupied by bounded history segments. |
| `sandman_capacity_forecast_unknown` | gauge | Number of forecasts currently unknown in the latest deterministic report. |
| `sandman_capacity_diagnosis_findings` | gauge | Count of current bounded diagnosis findings (no names/labels; severity/code detail stays in JSON/doctor). |

Existing alerts (`queue_age`, `worker_lease_stale`, `storage_pressure`,
`inode_pressure`, `disk_pressure_admissions_paused`, `quota_waiting`,
`failed_chain`, `daemon_shutdown`, and others in [runbook-alerts.md](../operations/runbook-alerts.md))
remain the alerting path. No metric label contains host names, addresses,
paths, workspace/project/pipeline names, job IDs, digests, or secret values.

### Redaction and operator workflow

- Capacity/history/diagnosis/explain output redacts configured daemon
  credentials and credential-shaped free-text metadata to `[REDACTED]` on
  rendering, consistent with [usage-reports.md](../reference/usage-reports.md) and
  [cost-estimates.md](../reference/cost-estimates.md), without mutating stored samples.
  Reports contain no logs, payloads, file contents, environment values, host
  paths, addresses, digest lists, or secret values.
- Human output mirrors JSON facts and explicitly prints unknown/missing,
  staleness, truncation, policy version, and projection status; it never
  computes a different forecast from the JSON.
- Operator procedure (also in
  [runbook-operations.md](../operations/runbook-operations.md#capacity-report-history-and-diagnosis)):
  inspect `sandman capacity report --json`, inspect
  `sandman capacity history --json` for the affected scope/window, inspect
  `sandman explain pipeline/job` and `sandman quotas status` /
  `disk-pressure status` / `host status`, then act through existing controls.
  Add a capacity-diagnosis workflow metric to
  [operator-experience-metrics.md](../contributing/operator-experience-metrics.md)
  and a checked-in clean-environment baseline before claiming L5; manual
  stopwatch steps remain explicit.
- Read-only requests and diagnosis do not mutate state. Capacity config and
  manual sample mutations appear in the audit trail as value-free events; no
  secret, body, or path is recorded.

## Evaluation plan and limitations

### Deterministic test plan (bounded implementation)

1. **Pure report and forecast tests.** Fixed clock and explicit snapshots:
   determinism/byte-identical repeated JSON; no-history compatibility
   (`trend` and `missing` unchanged); storage/queue/quota/GPU/inode threshold
   boundaries; missing/unknown inputs never become zero; history disabled,
   missing, one/two samples, insufficient `minSamples`, stale, gaps, current
   unknown, non-monotonic/torn samples; falling/rising/flat direction; slope
   clamping; quota scope/override/environment limit resolution and config
   change; overflow-safe arithmetic; projection status never clears current
   pressure; unknown never contributes fabricated ETA.
2. **History store lifecycle tests.** Strict config validation/defaults and
   bounds; atomic persistence failure rollback; cadence and manual sample
   serialization; gap/restart behavior (no backfill); segment rotation,
   `maxAge`/`maxBytes`/`maxScopes`/`maxHosts` caps and deterministic
   truncation; torn tail/corrupt record handling; newer schema refusal;
   backup/restore/reset/GC/storage accounting; concurrent sampler/query/backup
   race tests; write/read failure does not block jobs/admission/placement and
   ages out to stale/unknown.
3. **Diagnosis tests.** Each finding code maps to its evidence source and
   missing behavior; healthy conclusion requires all required inputs known;
   deterministic ordering/bounds/truncation; ownership-scope filtering and
   legacy `default/default`; redaction; no full-history/log scans; stored
   placement waiting reasons are read, not re-scored.
4. **Placement v1/v2 tests.** Preserve all existing v1/conformance goldens and
   policies. For v2: hard constraints/admin/drain/pin/GPU/capacity fit and
   quota/disk-pressure behavior dominate; stale/unknown/insufficient history
   gets zero points and `unknownMetrics`; strict mode produces deterministic
   unplaceable waiting reasons with no fallback; negative slope never
   subtracts load; shuffled host/sample order and fixed `T` produce identical
   decisions/explain; stored decision matches scheduling; resize/release/
   cancel/timeout/drain leave no ghost reservations; unconstrained jobs stay
   local; legacy workers remain eligible in advisory mode.
5. **Contracts and compatibility tests.** API/CLI JSON shapes, error envelopes,
   exit codes, pagination/filter validation, CLI-vs-JSON rendering parity,
   old-client/new-daemon additive decoding, new-client/old-daemon explicit
   missing endpoint behavior; worker mixed-version compatibility; workspace/
   environment quota scope and ownership filters; state-family migration
   interruption/downgrade refusal and backup-before-upgrade.

### Bounded evidence and evaluation runs (bounded slice; full-scale qualification pending)

- **Reference workload scenarios:** use the document-intelligence shape
  (CPU/GPU/serve roles, explicit requests, missing GPU worker queue, drain/
  undrain, quota queue/refusal, disk-pressure warning/critical/recovery) to
  exercise report, diagnosis, history capture, and v1-versus-v2 placement.
  Record commands/provenance and keep the process-backend/no-real-GPU
  limitations explicit.
- **Forecast scenarios:** deterministic synthetic series with known ground
  truth (steady fill to warning/critical, plateau, step, sawtooth, missing
  gaps, restart, stale daemon) for correctness of lead time at warning/
  critical, unknown-rate, and false-positive behavior; plus bounded captured
  runs on a clean host. Do not convert synthetic or single-sample results into
  production accuracy claims. Multi-day/multi-host accuracy remains unrun
  until a dedicated campaign exists.
- **Cost/performance measurements:** sample write size/day and query/report
  latency at default cadence/retention and at capped scope/host counts;
  compare report overhead against existing bounded operations benchmark fixtures
  without extrapolating from tmpfs/single-sample captures. Verify no history
  scan of all jobs, bounded memory, and scheduler activity under load.
- **Placement comparison:** compare v1 and v2 on deterministic heterogeneous
  fixtures (labels, GPUs, cache, load, queue, history, health, affinity,
  drain/unavailable) and report decision changes, queue delay/transfer
  evidence, and any regressions. Tune weights only through a new policy
  version with rerun evidence. No default switch to v2 without measured
  benefit and an operator baseline.
- **Clean-environment operator baseline:** add and record a capacity
  diagnosis workflow with commands/time/verified outcome and explicit
  manual/stopwatch limits before any L5 claim. L6 still requires a feature-
  level release review/signoff not yet recorded for any feature.

### Limitations and non-claims

- Evidence today is single-host, loopback, process-backend, or bounded
  multi-process/stub-cluster; live Kubernetes/second physical host and
  `worker-1` qualification remain unqualified. Full 100 GiB/1M-file and 50 GiB/8 GiB
  cgroup transfer runs are unrun; multi-day soak is unrun; operations and large-scale captures are
  single-sample tmpfs or near-full ext4 with caveats.
- The reference workflow's bounded run does not enforce container resource
  requests or execute GPU work; GPU forecast/placement behavior is not backed
  by real GPU CI evidence here.
- Forecasts are bounded linear projections over a short recent window, not a
  model of seasonality, external load, burst arrivals, multi-tenant
  contention, or future worker provisioning. Queue ages reset when the oldest
  job starts; quota limits can change; worker counts/GPU capacity can change;
  history gaps/restarts cause explicit unknown values.
- GPU utilization is derived from inventory/reservation state or allocated
  wall time, never hardware kernel utilization. Energy and cost remain
  unknown/assumption-based per existing usage/cost contracts. Worker cache
  counters are operational indicators from live workers, not durable billing
  evidence.
- Capacity history is advisory observability state; loss, truncation, or a
  restore gap affects forecasts/diagnosis only and never changes job,
  commit, quota, lease, or promotion correctness.
- This document cannot establish implementation performance, clean-runner
  trend, forecast accuracy, multi-host behavior, or qualification level.

## Risks and mitigations

| Risk | Impact | Mitigation |
| --- | --- | --- |
| Overclaiming from tiny, single-host, tmpfs, or missing samples | Operators trust a misleading forecast or projection. | Never trend from one sample; require contiguous fresh samples and known current; explicit unknown reasons; provenance/labels; limitations in report/docs; no accuracy claims before dedicated evidence. |
| State growth or write amplification | Capacity history competes with daemon state/backup space. | Disabled by default; bounded cadence, age, bytes, segment size, scopes, hosts; prune only history segments; account via state registry; measure bytes/day. |
| Lock contention or hot-path overhead | Sampling slows scheduling, quota, or storage reads. | Capture bounded frozen snapshots/copies; do not hold locks during IO; no full job-history/log scans; single serialized sampler; benchmark and budget measurement. |
| Prediction feedback/hotspot shifts | Predictive scoring sends work toward hosts and reinforces itself, mis-ranking noisy history. | Opt-in v2; only positive slope; hard constraints unchanged; keep current load/cache/queue factors; compare v1/v2; version weights and require measured evidence before default change. |
| False confidence or accidental automation | Forecast warning pauses work or causes unsafe scale decisions. | Predictions never gate admission/cancel/preempt/scale; overall status remains snapshot semantics; strict mode only explicit opt-in; operator controls remain existing reviewed paths. |
| Stale/corrupt state or clock gaps | Old data treated as current; wrong trend. | Freshness/gap rules; torn-tail truncation and corrupt-record exclusion; strict schema refusal; doctor/report missing codes; no indefinite last-known reuse. |
| Scope creep into federation/autoscaling/identity | New trust boundaries and unqualified distributed semantics. | Explicit non-goals, activation gates, owners, and the re-evaluation rule in expansion-priorities.md; one daemon/state root/fleet only. |
| Privacy/redaction leakage | Host details, secrets, or tenant data enter reports/metrics. | No payloads/paths/addresses/digests/secrets in samples or metrics; fixed metric labels; credential redaction at render; ownership filtering not authorization; threat model unchanged. |
| Compatibility or downgrade surprise | Existing clients/jobs behave differently or rollback is unsafe. | v1/default unchanged; additive JSON fields/schema versioning; strict config/migration family; backup-before-upgrade and restore rollback; mixed-version tests; no worker protocol break. |
| Backup/restore size or verification mismatch | History increases archive size or old verifier refuses. | Bounded history; root lifecycle declared/tested; restore torn-tail behavior; pre-upgrade backup requirement; explicit verifier compatibility tests. |
| Diagnosis overreach/noise | Findings imply causality or overwhelm operators. | Evidence-linked stable codes, missing explicit, bounded/deduplicated findings, advisory action codes only, runbook/operator baseline, no automatic critical alerts by default. |

## Open questions

1. Should capacity history remain opt-in permanently or become default-enabled
   after measured overhead/benefit? What default `sampleInterval`, `maxAge`,
   `maxBytes`, and forecast `window`/`horizon` are appropriate?
2. Is aggregate plus per-host reservation history sufficient for predictive
   placement, or is worker-reported real disk/link/GPU telemetry needed? The
   latter requires additive worker capabilities, compatibility tests, and
   security review.
3. What v2 factor weight and strict-mode policy are justified by fleet
   evidence? Should prediction stay a weighted factor, a tie-break, or an
   explicit requirement for selected workloads?
4. Should future forecast policies support multiple windows/seasonality or
   remain a single bounded linear window to avoid false precision?
5. How should quota config changes, workspace renames, or history retention
   boundaries affect forecast windows and historical scope rows?
6. Which forecast accuracy metrics and thresholds (lead time, false-alarm
   rate, unknown rate) are meaningful enough for release gates, and what
   multi-day/multi-host experiments are required to establish them?
7. Should new capacity-history stale/forecast alerts be added to the health
   alert catalog, or are report/doctor warnings and existing alerts sufficient?
8. What backup retention/size guidance is needed when capacity history is
   included in backups for long-running installations?
9. Now that a bounded opt-in `rbac` slice exists, when should capacity
   history/diagnosis get principal-scoped access and complete route
   authorization rather than ownership filtering only?
10. If autoscaling or federation is ever proposed, which separate ADR and
    safety gates govern it, and how will capacity forecasts be consumed
    without becoming an implicit admission/control authority?

## Consequences and next actions

- No runtime, schema, state, migration, API, qualification-registry, or
  milestone change is made by this document. It records the bounded design
  and keeps all deferred bets deferred.
- If the bounded implementation is scheduled, its first change must add the
  state-inventory root and migration family, strict config validation,
  bounded history sampling/retention, additive report/history/diagnosis APIs
  and CLI, deterministic tests for missing/unknown cases, and updates to the
  affected contracts ([capacity-planning.md](../operations/capacity-planning.md),
  [state-ownership.md](../operations/state-ownership.md), [json-contracts.md](../reference/json-contracts.md),
  [metrics.md](../operations/metrics.md), [runbook-operations.md](../operations/runbook-operations.md),
  [runbook-alerts.md](../operations/runbook-alerts.md), and any new operator baseline).
  Those files are not edited here.
- `placement-policy-v2` should be evaluated behind the opt-in config with
  v1 goldens unchanged, explicit explain evidence, and no admission/lease
  behavior changes; defaulting or weight changes require a new policy version
  and measured evidence.
- Keep the deferred boundaries intact (no autoscaling, federation, shared
  storage, identity/RBAC, or external metrics service) until their recorded
  triggers and prerequisites exist.
