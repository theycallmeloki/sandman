# ADR 0006: Deterministic data-aware worker placement scoring

- Status: Proposed (design for `sandman-9j9.3.40`; implementation follow-ups
  `sandman-9j9.3.41`, explain surface `sandman-9j9.3.42`, test matrix
  `sandman-9j9.3.43`)
- Date: 2026-12-17
- Related: [`worker-cache.md`](../reference/worker-cache.md) (cache state, digest
  verification, transfer fallback), [`benchmarks.md`](../contributing/benchmarks.md)
  (benchmark metrics conventions), [`runbook-operations.md`](../operations/runbook-operations.md)
  (explain output), `hosts.go` (`pickAndReserveFor`),
  `cache_affinity_test.go`, `explain.go`, and
  [`ADR 0014`](0014-transfer-and-locality-decision.md) (transfer and
  locality architecture spike decision)

## Context

Today a job is placed on the first eligible registered worker:

- Hard eligibility is: worker is registered, heartbeat is fresh (host
  registry TTL, currently 30 s), it bears the pipeline's required placement
  label (if any), and it has at least the requested number of free GPUs
  (`wantGPU`, allocated as concrete device indices).
- Among eligible workers, current cache affinity (`pickAndReserveFor`)
  compares the number of matching input digests advertised by cache-enabled
  workers, then for GPU work prefers more free GPUs, then breaks ties by
  worker name. Workers that do not advertise caching are never sent digest
  references, and a cache hint never makes an ineligible worker eligible.
- Worker cache reports include digests, counters, occupancy, and limits, but
  no report timestamp shared with placement scoring; the registry has no
  load/resource reservations beyond GPUs, no transfer-rate estimate, no
  queue-delay estimate, no historical duration model, and no health score.
  `explain` evaluates eligibility from label/GPU/liveness only and does not
  show a scoring decision or rejected candidate factors.

As fleets become heterogeneous (different CPU/memory/disk capacity, link
speeds, cache contents, load, and reliability), name order and digest count
alone are neither sufficient nor expressive enough to answer why a worker
was chosen. This ADR defines one deterministic, explainable placement model
that keeps every existing hard constraint and explicit override ahead of
scoring, incorporates data-aware and operational factors, and is testable
without wall-clock or map-order nondeterminism.

## Decision

### 1. Two-phase decision: filter first, score second

Every placement evaluation runs in a fixed order:

1. **Snapshot** the decision inputs once at a frozen decision time `T`
   (injectable clock; never call `time.Now()` per candidate).
2. **Apply explicit overrides and hard constraints** to produce the eligible
   candidate set and per-candidate rejection reasons. Overrides only restrict
   or pin the candidate set; they never relax a hard constraint or make an
   ineligible worker eligible.
3. If no eligible candidate remains, report `unplaceable` with deterministic
   waiting/rejection reasons (existing pipeline outage semantics remain).
4. Otherwise compute a deterministic integer score in `[0, 1000]` for every
   eligible candidate from the factors in section 4.
5. Select the unique winner using the tie-breaking order in section 5.
6. Emit the same decision snapshot to scheduling and explain output, so
   scheduling and explain can never disagree.

An unconstrained job (no required placement label, no requested GPUs, no
explicit worker override) keeps its current behavior: it runs on the
control-plane daemon's local executor, not on a registered worker. Scoring
applies when the existing placement conditions route the job to a worker
(required label or GPU request), or when an explicit override selects worker
placement. A job that cannot be placed continues to wait and surfaces the
pipeline's crashed state with a reason; it is not silently downgraded to
local execution.

All weights, thresholds, and formulas below are versioned as
`placement-policy-v1`. Changing a weight, constant, or formula requires a
new policy version, updated examples, and updated tests; silent weight drift
is not allowed.

### 2. Decision inputs and freshness

The scheduler builds a read-only `placementSnapshot` from the host registry
under one lock (or consistent copy) at `T`:

- **Host identity/state:** name, labels, live heartbeat (`Seen`), health
  state (`healthy`, `degraded`, `unhealthy`; absent/stale = `unknown`),
  advertised capacity (`cpuMillis`, `memoryBytes`, `diskBytes`, GPUs,
  optional `maxInFlight`), and metric report timestamps.
- **Current reservations/load:** active in-flight attempts plus reservations
  held by the registry (CPU, memory, disk scratch, GPU indices, attempt
  slots). This is authoritative in-memory live registry state, not a
  worker-reported estimate.
- **Cache hints:** cache-enabled flag, advertised digest set, cache counters
  and occupancy, and `cacheReportedAt`.
- **Transport:** host link estimate `linkBytesPerSec` and timestamp, if
  advertised; otherwise the policy default.
- **History:** recent successful datum durations for the pipeline (and per
  host if available), bounded window, plus timestamps.
- **Job request:** required labels, requested CPU/memory/disk/GPU, input
  file descriptors (digest and byte size; total input bytes `B`), explicit
  overrides, required/soft affinity and anti-affinity terms, and the degree
  of parallelism/GPU reservation used by the job.

Metric age rules at `T` (defaults; configurable with the policy version):

| Input | Freshness rule | When stale or missing |
|---|---|---|
| Heartbeat (`Seen`) | age < host TTL (30 s default) | Hard ineligible (`stale_heartbeat`) |
| Health state | reported within `metricsTTL` (2 × host TTL = 60 s default) | Treated as `unknown`; not ineligible, but health score is unknown rank |
| Capacity / link estimate | reported within `metricsTTL` | Dimension marked `unknown`, ignored in load ratio; link uses default rate marked `source=default` |
| Cache report | reported within `cacheTTL` (2 × host TTL = 60 s default) | `cacheStatus=stale`, cached bytes treated as 0, no cache points, no `cacheRef` sent |
| Historical durations | samples within last 30 days, at most last 50 | Host fallback → pipeline fallback → `defaultDatumDurationSeconds` (60 s), all marked `source` |
| Load/in-flight reservations | live registry state | Always fresh; unknown `maxInFlight` is flagged and handled as below |

Unavailable/stale metrics are never replaced with fabricated optimistic
values and never silently satisfy a hard required constraint (see section
8).

### 3. Explicit override precedence and hard constraints

Overrides and constraints are evaluated in this precedence order (highest
first):

1. **Administrative host overrides** — disable/drain/cordon a host. A
   disabled/drained host is removed before anything else; an explicit pin to
   it is rejected, not honored.
2. **Hard pipeline/job constraints** — all must pass:
   - registered host exists;
   - heartbeat fresh (live);
   - health not `unhealthy` (explicit unhealthy state is hard ineligible;
     `degraded`/`unknown` remain eligible and are scored);
   - required placement label(s) present (the existing `Pipeline.Placement`
     label and any additive required labels);
   - free GPUs ≥ `wantGPU` (GPU capacity is always authoritative from the
     advertised GPU list; allocation still hands out concrete device
     indices, never "all GPUs");
   - capacity fit for known advertised dimensions: remaining CPU, memory,
     and disk scratch ≥ the job's requested/reserved amounts;
   - required affinity/anti-affinity constraints (`required` terms) hold.
3. **Per-execution explicit overrides** (job/dispatch/CLI override, highest
   to lowest within this layer):
   - `host=<name>` — strict pin: the candidate set is exactly `{host}`.
     The pinned host must still satisfy layer 1 and layer 2. If it does not,
     placement fails deterministically with the rejected pin reason; there
     is no automatic fallback. A user who wants a preference rather than a
     hard pin uses the soft affinity term in scoring.
   - `requireLabels=[...]` — additive required labels; cannot remove a
     pipeline-required label. A conflicting pin that lacks the labels is
     rejected.
   - `avoidHosts=[...]` — hard exclusion; can only shrink the candidate set.
4. **Soft preferences** — preferred affinity/anti-affinity terms enter the
   affinity factor score; they never filter candidates.

An override record carries `source` (`admin`, `pipeline`, `job`), `type`,
`value`, `applied`, and `reason`. An override that does not change the
outcome is still reported. Overrides cannot relax hard constraints; if an
operator asks to pin a host that is stale, missing a required label, short
of GPUs, or drained, the result is an explicit unplaceable reason, never a
silent bypass.

**Resource-unknown policy (compatibility).** Existing worker heartbeats do
not advertise CPU/memory/disk capacity, and existing `ResourceRequests` for
CPU/memory/disk are container settings. To preserve legacy placement:

- GPU is always a hard placement constraint.
- For CPU, memory, and disk, if the host advertises a capacity dimension and
  remaining capacity is insufficient, the host is hard ineligible
  (`insufficient_cpu`, `insufficient_memory`, or `insufficient_disk`).
- If the host does not advertise a dimension (or the metric is stale), the
  dimension is `unknown`: it does not satisfy a required hard constraint,
  it is omitted from the load ratio, and it is listed in
  `unknownMetrics`. By default a legacy execution request remains eligible
  with `constraintStatus=unknown`; when the job or policy explicitly marks
  capacity as required (`requireCapacity` override or policy strict mode),
  `unknown`/stale capacity is hard ineligible (`capacity_unknown` /
  `capacity_stale`).

### 4. Scoring factors and weights

Only eligible candidates are scored. Scores are non-negative integers in
`[0, 1000]`, higher is better. The weights sum to 1000:

| # | Factor | Weight | Direction | Summary |
|---|---|---:|---|---|
| 1 | Current load / in-flight | 250 | lower utilization better | Max of CPU, memory, disk, GPU, and attempt-slot utilization after adding this job's request; fallback uses in-flight count when capacity is unknown |
| 2 | Cached input bytes / percentage | 250 | more cached bytes better | `cachedBytes / inputBytes` weighted by input byte size |
| 3 | Estimated transfer time | 150 | shorter better | `uncachedBytes / min(host link rate, source read rate)` |
| 4 | Queue delay | 150 | shorter better | `pendingAhead × estimated datum duration` |
| 5 | Historical duration | 100 | shorter better | Median of recent successful datum durations for this pipeline (host, then pipeline fallback, then default) |
| 6 | Availability / health | 50 | healthier better | `healthy` > `degraded` > `unknown`; hard exclusions already applied |
| 7 | Affinity / anti-affinity (soft) | 50 | more terms satisfied better | Fraction of declared soft terms satisfied |

Required resources/constraints are gates (section 3), not weighted points.
Load and cached bytes carry the largest weights because placement latency is
dominated by waiting and transferring input; transfer time and queue delay
each contribute 150; history 100; health and soft affinity 50 each. The
model intentionally counts cache locality in both factor 2 (fraction cached)
and factor 3 (zero bytes/transfer time when fully cached); this rewards full
locality while still letting a much faster link or much lower load compete
with a partial cache.

**Deterministic arithmetic rules.**

- Use integer/fixed-point arithmetic throughout; no floating-point weights
  or comparisons in selection. Ratios are represented in basis points
  (1/10,000) or exact integer fractions; comparisons of fractions use
  overflow-safe cross-multiplication (checked 64-bit arithmetic with 128-bit
  or arbitrary-width fallback where needed). Round only final factor points
  to an integer with round-half-up: `floor((num + den/2) / den)` for
  non-negative integers; never round intermediate ratios for tie-breaking.
- Compute all ages against the single frozen decision time `T`.
- Build candidate lists in sorted host-name order before scoring so map
  iteration order never affects output.
- Normalization across eligible candidates for lower-is-better factors:
  for values `x_i` with `min` and `max` among eligible candidates,
  `points_i = W` when `max == min` (neutral full weight), otherwise
  `points_i = roundHalfUp(W × (max - x_i), (max - min))`. Direct factors
  use their ratio directly. If the eligible set changes, scores change
  deterministically; explain records raw values and the normalization
  bounds used.

#### Factor 1: current load / in-flight (250 points)

Let the job's requested resources be `reqCPU`, `reqMem`, `reqDisk` (after
existing defaults), `wantGPU`, and one attempt slot. For each candidate,
using current live reservations `used*` and `inFlight`:

- For each known capacity dimension compute
  `ratio = (used + request) / capacity`:
  - CPU: `(reservedCPU + reqCPU) / cpuCapacity`;
  - memory: `(reservedMemory + reqMem) / memoryCapacity`;
  - disk scratch: `(reservedDisk + reqDisk) / diskCapacity`;
  - GPU: `(busyGPUs + wantGPU) / totalGPUs` when `totalGPUs > 0` (if
    `wantGPU == 0` and no GPUs advertised, omit GPU);
  - slots: `(inFlight + 1) / maxInFlight` when `maxInFlight > 0` is
    advertised.
- Unknown dimensions are omitted and listed in `unknownMetrics`.
- `u_i = min(1, max(known ratios))` if at least one ratio is known;
  otherwise `u_i = inFlight / (inFlight + 1)` (0 when idle, 0.5 with one
  attempt, 2/3 with two, …), so an idle legacy worker is preferred without
  inventing a capacity.
- `loadPoints_i = roundHalfUp(250 × (1 - u_i))` using exact rational
  arithmetic (for the example values below this is exact or half-up).
- Hard capacity checks in section 3 already reject known-dimension
  overcommit, so eligible known ratios are ≤1; slot ratio can exceed 1 and
  is clamped to 1 for this factor, with excess reflected in queue delay.

#### Factor 2: cached input bytes / percentage (250 points)

Input bytes `B = sum(size(file))` over the job's resolved input files,
deduplicated by digest for cache accounting. Let `cachedBytes` be the sum of
sizes of distinct input files whose digest is advertised in the candidate's
fresh, cache-enabled report. Unknown digest sizes cannot be assumed cached;
if sizes are unavailable the file is not counted.

- If `B == 0` (no input bytes): `cachePercent = 0`, `cachePoints = 0`,
  `cacheStatus = no_inputs` (all candidates tie; no division by zero).
- Otherwise `cachePoints_i = roundHalfUp(250 × cachedBytes_i, B)`.
- Report `inputBytes`, `cachedBytes`, `cachedPercent` (display value, e.g.
  two decimal places), `cacheStatus` (`hit` when `cachedBytes == B > 0`,
  `partial` when `0 < cachedBytes < B`, `miss` when 0 and cache enabled,
  `disabled`, `stale`, or `no_inputs`).
- A stale cache report (older than `cacheTTL`) yields `cachedBytes = 0`,
  `cacheStatus = stale`, and no cache points. Cache contents remain hints
  only: the worker still verifies every cached/shipped digest and falls back
  on a miss/corruption; scoring never changes that correctness rule.

#### Factor 3: estimated transfer time (150 points)

For each candidate:

- `uncachedBytes = B - cachedBytes` (0 when fully cached).
- `rate = min(hostLinkBytesPerSec, sourceReadBytesPerSec)`.
  `hostLinkBytesPerSec` is the fresh advertised/measured host link estimate;
  `sourceReadBytesPerSec` is the configured control-plane read estimate.
  Missing/stale values use policy defaults (`100 MiB/s` each in
  `placement-policy-v1`) and are labeled `estimateSource=default` (plus
  `stale=true` when a stale reported value was replaced); configured values
  are labeled `configured`, reported fresh values `measured`.
- `transferSeconds_i = uncachedBytes_i / rate_i` (exact rational; 0 when
  `uncachedBytes == 0`). Report seconds and the source of each rate.
- Normalize lower-is-better across eligible candidates:
  `transferPoints_i = lowerBetter(transferSeconds_i, 150)` using the
  cross-candidate min/max rules above; if all candidates have equal transfer
  time (including all 0), every candidate receives 150 points.

#### Factor 4: queue delay (150 points)

Queue delay estimates how long the job waits for host capacity:

- `concurrency_i`: advertised `maxInFlight` if known. If unknown, host
  `waitingOnHost` jobs are the only known queue; use
  `pendingAhead_i = waitingOnHost_i` and mark `concurrency=unknown`.
- If concurrency is known:
  `pendingAhead_i = max(0, inFlight_i + waitingOnHost_i + 1 - concurrency_i)`.
  `waitingOnHost` counts jobs/attempts already assigned to that host but not
  started (including explicitly pinned/queued work); `inFlight` counts
  active/reserved attempts. This job counts as the `+1`.
- `queueDelaySeconds_i = pendingAhead_i × estimatedDurationSeconds(pipeline, host_i)`.
- `queuePoints_i = lowerBetter(queueDelaySeconds_i, 150)`. If all eligible
  candidates have equal delay (including 0), every candidate receives 150
  points.

#### Factor 5: historical duration (100 points)

For each candidate compute `estimatedDurationSeconds(pipeline, host)`:

1. Take successful datum attempt durations for `(pipeline, host)` in the last
   30 days, bounded to the most recent 50 samples. With **≥ 3** samples, use
   their median; `historySource=host`, `samples=n`.
2. Otherwise take the pipeline-wide successful datum durations in the same
   window (most recent 50). With **≥ 3** samples, use their median;
   `historySource=pipeline`, `samples=n`.
3. Otherwise use `defaultDatumDurationSeconds = 60` (policy constant);
   `historySource=default`, `samples=0`.

Old samples outside the window are ignored; missing history is not treated
as zero duration. The median is the middle value sorted ascending (or the
average of the two middle values for an even count, using integer
microseconds with round-half-up). `historyPoints_i = lowerBetter(duration_i, 100)`.
The same estimated duration feeds queue delay so queue and history stay
consistent; explain reports whether the value was a fallback.

#### Factor 6: availability / health (50 points)

Health state is reported by the worker and is meaningful only within
`metricsTTL`:

| Health state | Score fraction | Points (round-half-up) |
|---|---:|---:|
| `healthy` (fresh) | 1.00 | 50 |
| `degraded` (fresh) | 0.50 | 25 |
| `unknown` (absent or stale) | 0.25 | 13 (12.5 rounded half up) |
| `unhealthy` | hard ineligible | — (rejected in section 3) |

Stale heartbeat is hard ineligible regardless of health. Health never
overrides a hard constraint; it only breaks ties among eligible candidates.

#### Factor 7: soft affinity / anti-affinity (50 points)

Soft terms are declared preferences (never filters):

- preferred host / preferred label terms (satisfied when candidate matches);
- soft anti-affinity / avoid host or label terms (satisfied when candidate
  does **not** match);
- soft co-location terms (host currently runs/matches the referenced
  job/group) and soft spread terms (host differs from the referenced
  job/group's current host); references to jobs with no current host resolve
  against active reservations/job records in the decision snapshot.

Deduplicate terms by canonical `(kind, target)` key; order does not affect
the result. Let `K` be the number of declared soft terms and `s` the number
satisfied. If `K == 0`, every candidate receives the full 50 points
(neutral). Otherwise `affinityRatio = s / K` and
`affinityPoints = roundHalfUp(50 × s, K)`. Report matched/violated terms and
the ratio. Hard affinity/anti-affinity terms are handled in section 3 and
are not included in `K`.

### 5. Total score and deterministic tie-breaking

`totalScore = loadPoints + cachePoints + transferPoints + queuePoints +
historyPoints + healthPoints + affinityPoints`, an integer in `[0, 1000]`.

When multiple eligible candidates have the same `totalScore`, select by this
fixed sequence (each comparison uses exact raw integer/rational values, not
display-rounded numbers):

1. higher `cachePoints` (equivalently higher `cachedBytes` for the same job
   input, then exact cached bytes);
2. lower exact `transferSeconds` (without rate/candidate renormalization
   rounding);
3. lower exact load utilization `u`;
4. lower exact `queueDelaySeconds`;
5. lower exact `estimatedDurationSeconds`;
6. higher health rank (`healthy` > `degraded` > `unknown`);
7. higher exact affinity ratio (`s/K`);
8. for GPU requests (`wantGPU > 0`), more free GPU devices (preserving the
   legacy spread behavior);
9. lexicographically smaller host name (bytewise ascending, e.g.
   `worker-a` < `worker-b`).

The selected decision records `decidedBy` as one of `explicit_host_override`,
`score`, `tie_break_cache`, `tie_break_transfer_time`,
`tie_break_load`, `tie_break_queue_delay`,
`tie_break_history_duration`, `tie_break_health`,
`tie_break_affinity`, `tie_break_free_gpus`, `tie_break_host_name`, or
`unplaceable` (plus `local_default` for unconstrained local execution).
Step 9 makes a complete tie impossible because host names are unique in the
registry.

### 6. Worked examples (illustrative, not measurements)

Numbers below are constructed to verify the formulas; they are not measured
fleet data. Weights: load 250, cache 250, transfer 150, queue 150, history
100, health 50, affinity 50.

#### Example 1 — scoring three eligible hosts

Job: required label `batch`; GPU 0; requests CPU 2 cores, memory 2 GiB
(2,048 MiB), disk 10 GiB (10,240 MiB); no explicit overrides; no soft
affinity terms; input has two files of 600 MiB and 400 MiB, total
`B = 1,000 MiB` (1,048,576,000 bytes). Source read estimate is 200 MiB/s.
All hosts are live, healthy, bear `batch`, and have fresh cache reports.

| Metric | `alpha` | `beta` | `gamma` |
|---|---:|---:|---:|
| Capacity CPU / memory / disk / maxInFlight | 8 / 16 GiB / 100 GiB / 4 | 4 / 8 GiB / 50 GiB / 4 | 8 / 16 GiB / 100 GiB / 4 |
| Reserved CPU / memory / disk / inFlight | 2 / 4 GiB / 20 GiB / 1 | 1 / 1 GiB / 5 GiB / 0 | 0 / 0 / 0 / 0 |
| Advertised cache content | both files (1,000 MiB) | 600 MiB file only | none / cache disabled |
| Host link estimate | 200 MiB/s | 100 MiB/s | 100 MiB/s |
| waitingOnHost | 0 | 0 | 0 |
| Historical median duration | 30 s | 20 s | 60 s |

Factor calculations:

- **Load (include this job's request):**
  - `alpha`: CPU (2+2)/8 = 0.5; memory (4096+2048)/16384 = 0.375; disk
    (20480+10240)/102400 = 0.3; slots (1+1)/4 = 0.5 → `u = 0.5` →
    `250 × 0.5 = 125` points.
  - `beta`: CPU (1+2)/4 = 0.75; memory (1024+2048)/8192 = 0.375; disk
    (5120+10240)/51200 = 0.3; slots (0+1)/4 = 0.25 → `u = 0.75` →
    `250 × 0.25 = 62.5 → 63` points.
  - `gamma`: CPU 2/8 = 0.25; memory 2048/16384 = 0.125; disk
    10240/102400 = 0.1; slots 1/4 = 0.25 → `u = 0.25` →
    `250 × 0.75 = 187.5 → 188` points.
- **Cache:** `alpha` 1000/1000 → 250; `beta` 600/1000 = 0.6 → 150;
  `gamma` 0 → 0.
- **Transfer estimate:** `alpha` uncached 0 → 0 s; `beta` 400 MiB /
  min(100, 200) = 4 s; `gamma` 1,000 MiB / 100 = 10 s. Min 0, max 10:
  `alpha` 150; `beta` `round(150 × 6/10) = 90`; `gamma` 0.
- **Queue delay:** `pendingAhead = max(0, inFlight + waiting + 1 - 4) = 0`
  on all three → delay 0 on all → all ties for min=max=0, so each receives
  full 150 points.
- **Historical duration:** min 20 s (`beta`), max 60 s (`gamma`):
  `alpha` `round(100 × (60-30)/(60-20)) = 75`; `beta` 100; `gamma` 0.
- **Health:** all fresh `healthy` → 50 each.
- **Affinity:** no soft terms (`K=0`) → 50 each.

| Host | Load | Cache | Transfer | Queue | History | Health | Affinity | Total |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| `alpha` | 125 | 250 | 150 | 150 | 75 | 50 | 50 | **850** |
| `beta` | 63 | 150 | 90 | 150 | 100 | 50 | 50 | **653** |
| `gamma` | 188 | 0 | 0 | 150 | 0 | 50 | 50 | **438** |

Selected: `alpha`, `decidedBy: "score"`. Note that `gamma` has the best load
score but no cached data; `alpha` wins on cache + transfer despite higher
load.

#### Example 2 — overrides, constraints, and stale metrics

Same job and fleet as Example 1, with these changes:

1. `alpha` heartbeat is 31 s old (TTL 30 s) → rejected
   `stale_heartbeat`; it is not scored.
2. `gamma` has a fresh healthy heartbeat and no cache. `beta` is eligible
   with its 600 MiB cache.
3. Job carries an explicit override `host=gamma`.

Both `beta` and `gamma` pass hard constraints, and `beta` would score higher
(653 vs 438 before stale-cache/overrides), but the strict host pin restricts
the candidate set to `gamma`. Result: `gamma` selected,
`decidedBy: "explicit_host_override"`; explain still lists `beta` as
eligible but not selected, with its computed factors and
`overriddenBy: "explicit_host_override:host=gamma"`, and lists `alpha` as
rejected with `reason: "stale_heartbeat"`.

If the override instead pins `alpha`, there is no eligible candidate after
the pin: the result is `unplaceable` with
`waitingReason: "explicit host override \"alpha\" rejected: stale_heartbeat (heartbeat age 31s > ttl 30s)"`.
There is **no fallback** to `beta` or `gamma`.

If `beta`'s cache report is 61 s old (cache TTL 60 s), its cache becomes
`cacheStatus: "stale"` with `cachedBytes: 0`: cache points 0, transfer
estimate based on 1,000 MiB uncached bytes, and `cacheReportedAt`/age shown
under `metricsFreshness`. Its cache is still verified by the worker as
always, but it is not credited in scoring and the control plane will not
send a digest reference. If an administrator drains `gamma` while the job
pins `gamma`, the administrative removal wins and the placement is
unplaceable (`rejected: admin disable/drain gamma`), never re-routed.

#### Example 3 — total-score tie broken deterministically

Eligible workers `worker-a` and `worker-b` have identical constraints,
cache bytes, transfer rates, load, queue delay, health, affinity, and free
GPU counts. Their raw historical medians differ: `worker-a` is 10.0 s and
`worker-b` is 10.4 s. Suppose both round to the same history points (90)
and their totals both compute to 700. The tie-break sequence compares:

1. total score: equal (700);
2. cache points and exact cached bytes: equal;
3. exact transfer time: equal;
4. exact load ratio: equal;
5. exact queue delay: equal;
6. exact historical duration: `10.0 s < 10.4 s` → `worker-a` selected,
   `decidedBy: "tie_break_history_duration"`.

If the historical durations were also equal, the comparison continues
through health rank, affinity ratio, free GPUs (for GPU requests), and
finally host name (`worker-a` < `worker-b`). If two workers have identical
metrics across all factors, `decidedBy: "tie_break_host_name"` selects the
lexicographically smaller name. This preserves deterministic ordering from
the old name-order fallback while giving measured differences priority.

### 7. Explain output fields

`explain pipeline` and `explain job` gain an additive `placementDecision`
document (schema version 1; existing fields remain stable, and JSON
documents continue to use the additive schema rules in
[`json-contracts.md`](../reference/json-contracts.md)). Human and JSON output are
rendered from the **same** decision snapshot; explain never re-runs scoring
against newer registry state. Candidate and rejected arrays are sorted by
host name (eligible candidates may also carry `rank`); no host paths,
addresses, or input file contents are emitted; cache information is reported
as counts/bytes/percentages, not digest lists.

| Field | Meaning |
|---|---|
| `schemaVersion` | `1` |
| `scoringPolicyVersion` | `placement-policy-v1` |
| `evaluatedAt` | Frozen decision time `T` (RFC3339Nano) |
| `mode` | `local_default`, `worker`, or `unplaceable` |
| `jobId` / `pipeline` | Subject of the decision (when available) |
| `constraints` | Required label(s), GPU request, CPU/memory/disk request, required affinity/anti-affinity, and resolved `unknownMetrics` |
| `overrides` | Applied/rejected admin/pipeline/job overrides with `source`, `type`, `value`, `applied`, `reason` |
| `weights` | Policy weights and thresholds used (`load:250`, `cache:250`, `transfer:150`, `queue:150`, `history:100`, `health:50`, `affinity:50`) |
| `chosen` | Selected host, `totalScore`, `rank:1`, `decidedBy`, each factor's raw values and `points`, constraint/override status, and `tieBreak` details |
| `chosen.factors.load` | `utilization` (basis points/exact display), per-dimension ratios and known/unknown, `inFlight`, `slots`, `points` |
| `chosen.factors.cache` | `inputBytes`, `cachedBytes`, `cachedPercent`, `cacheStatus`, `points` |
| `chosen.factors.transfer` | `uncachedBytes`, `sourceRateBytesPerSec`, `hostRateBytesPerSec`, `rateSource` (`measured`/`configured`/`default`), `seconds`, `estimateSource`, `stale`, `points` |
| `chosen.factors.queue` | `inFlight`, `waitingOnHost`, `maxInFlight` (and whether known), `pendingAhead`, `estimatedDurationSeconds`/source, `queueDelaySeconds`, `points` |
| `chosen.factors.history` | `samples`, `source` (`host`/`pipeline`/`default`), `medianSeconds`, `points` |
| `chosen.factors.health` | `state`, `reportedAt`, `ageSeconds`, `stale`, `rank`, `points` |
| `chosen.factors.affinity` | `terms` (kind/target/satisfied), `satisfied`, `total`, `ratio`, `points` |
| `candidates[]` | Every registered host considered, with `name`, `eligible`, `selected`, `totalScore`, `rank`, factor details, constraint results (`pass`/`fail`/`unknown` with observed vs requested and reason), and `overriddenBy` when applicable |
| `rejectedCandidates[]` | Hosts failing hard constraints/admin/overrides with `name`, `reasons[]`, `failedConstraint`, observed/requested values, and any override source; deterministic order |
| `waitingReason` | Human-readable deterministic explanation when `mode=unplaceable` or a pin was rejected |
| `metricsFreshness` | Ages/status for heartbeat, capacity, cache, health, and link estimates, and whether each was used or treated as stale/unknown |
| `tieBreak` | Ordered exact comparison values used after total score, and the deciding step |

Example JSON shape (values from Example 1 for `alpha`; abbreviated):

```json
{
  "schemaVersion": 1,
  "scoringPolicyVersion": "placement-policy-v1",
  "evaluatedAt": "2026-12-17T12:00:00Z",
  "mode": "worker",
  "constraints": { "requiredLabels": ["batch"], "gpuRequest": 0 },
  "overrides": [],
  "weights": { "load": 250, "cache": 250, "transfer": 150, "queue": 150, "history": 100, "health": 50, "affinity": 50 },
  "chosen": {
    "host": "alpha",
    "totalScore": 850,
    "rank": 1,
    "decidedBy": "score",
    "factors": {
      "load": { "utilizationBasisPoints": 5000, "points": 125, "weight": 250 },
      "cache": { "inputBytes": 1048576000, "cachedBytes": 1048576000, "cachedPercent": 100.0, "cacheStatus": "hit", "points": 250, "weight": 250 },
      "transfer": { "uncachedBytes": 0, "seconds": 0, "estimateSource": "measured", "stale": false, "points": 150, "weight": 150 },
      "queue": { "pendingAhead": 0, "queueDelaySeconds": 0, "points": 150, "weight": 150 },
      "history": { "samples": 12, "source": "host", "medianSeconds": 30, "points": 75, "weight": 100 },
      "health": { "state": "healthy", "stale": false, "points": 50, "weight": 50 },
      "affinity": { "satisfied": 0, "total": 0, "points": 50, "weight": 50 }
    }
  },
  "candidates": [
    { "name": "alpha", "eligible": true, "selected": true, "totalScore": 850, "rank": 1 },
    { "name": "beta", "eligible": true, "selected": false, "totalScore": 653, "rank": 2 },
    { "name": "gamma", "eligible": true, "selected": false, "totalScore": 438, "rank": 3 }
  ],
  "rejectedCandidates": [],
  "waitingReason": "",
  "metricsFreshness": { "heartbeatAgeSeconds": 2, "cacheAgeSeconds": 5, "healthAgeSeconds": 2, "capacityAgeSeconds": 5 },
  "tieBreak": { "applied": false }
}
```

Human output prints the same chosen host, total score, per-factor points,
override sources, and rejected candidates with reasons; it must not invent
or recompute values that are absent from the JSON decision. Existing
`ExplainWorkerEval` fields (`eligible`, `available`, `reason`) remain for
compatibility and are derived from the same decision snapshot.

### 8. Interaction with constraints and unavailable/stale metrics

- **Hard constraints always dominate.** No score can make a stale-heartbeat,
  unhealthy, label-mismatched, GPU-short, capacity-short, or required
  affinity/anti-affinity-violating host eligible. Explicit host pins and
  additive overrides are filters applied after administrative/hard checks;
  they can never relax them.
- **Stale heartbeat** removes the host from the eligible set before scoring;
  it appears only in rejected candidates with `failedConstraint:
  stale_heartbeat`.
- **Stale/missing cache** is indistinguishable from no cache for scoring and
  shipment (`cachedBytes=0`, no `cacheRef`); it is not an error and never
  makes a worker ineligible. A worker cache miss/corruption still returns
  the existing one-time full-byte retry path and does not alter placement.
- **Unknown capacity** is reported explicitly and omitted from load
  normalization; it neither satisfies a hard requirement nor receives
  invented headroom. If a job or policy marks that capacity dimension hard
  required, unknown/stale capacity rejects the candidate
  (`capacity_unknown`/`capacity_stale`) rather than guessing.
- **Unknown/stale link rate or source read rate** falls back to the
  documented policy default and is labeled `default`/`stale` in explain;
  when all candidates use the same fallback, transfer score is neutral
  relative to its raw value and ties are resolved later.
- **Unknown concurrency/history/health** use the explicit fallback rules in
  sections 2 and 4, marked as fallback/unknown; they are never reported as
  measured values. Missing history does not fabricate a 0 s duration.
- **Overrides and constraints in output.** Explain includes both applied and
  non-applied overrides, rejected candidates with observed vs requested
  values, and the exact `waitingReason`; an override that pins an ineligible
  host yields a deterministic rejection, not a silent fallback.

### 9. Test cases for .3.41–.3.43

All tests must inject a fixed decision clock and build snapshots explicitly
(no wall-clock sleeps), sort/compare JSON deterministically, and keep
existing placement/conformance tests passing. They should use tiny synthetic
metrics rather than containers.

#### `sandman-9j9.3.41` — scheduler implementation

| ID | Scenario | Expected |
|---|---|---|
| S1 | Host missing required label; host with lower label eligibility but huge cache advantage | Label-mismatched host rejected (`label_mismatch`); cached host only eligible if it has the label; constraints never relaxed |
| S2 | GPU request with cached host short of free GPUs and uncached host with enough | Cached short host rejected/ineligible; uncached eligible host selected; concrete GPU indices reserved |
| S3 | Stale heartbeat on highest-scoring cached host | Host rejected `stale_heartbeat`; next eligible wins; no cache hint bypass |
| S4 | Heterogeneous fleet (Example 1 fixture) | `alpha` selected with exact total 850 (`beta` 653, `gamma` 438), factor points match formulas |
| S5 | Partial vs full cache, same other metrics | Full cached host beats partial beats none; cache points equal weighted byte percentage; `B=0` gives 0 cache points without divide-by-zero |
| S6 | Explicit `host` pin to lower-scored eligible host | Pinned host selected (`explicit_host_override`); other candidates marked overridden, not rejected by constraint |
| S7 | Explicit pin to ineligible host (stale/label/GPU), plus eligible other host | Unplaceable with deterministic pin-rejection reason; **no fallback**; no reservation granted |
| S8 | Admin drain on pinned host | Admin precedence removes host; unplaceable with admin reason; pin cannot override drain |
| S9 | Override adds required label or avoidHosts conflicting with pin/pipeline | Overrides only shrink candidate set; conflict rejected deterministically; never weakens pipeline constraints |
| S10 | Lower load vs higher cache with tuned fixture | Factors/weights applied exactly; including this job's request in utilization; slot ratio >1 clamps to 1 for load and is reflected in queue |
| S11 | Unknown `maxInFlight`/capacity | Load falls back to `inFlight/(inFlight+1)`; unknown dimensions listed; eligible by default; strict `requireCapacity` rejects with `capacity_unknown`/`capacity_stale` |
| S12 | Faster link with same cached bytes; fully cached zero-uncached case | Faster link gets higher transfer points; fully cached host has 0 s transfer; default rates labeled `default` when missing/stale |
| S13 | Queue delay with known concurrency, waitingOnHost, host/pipeline/default history | Formula `max(0, inFlight+waiting+1-concurrency) × duration`; lower delay scores higher; fallback source reported; all-zero delay gives full 150 each |
| S14 | History window: fresh host samples <3, pipeline samples ≥3, no samples, old samples | Host→pipeline→60 s default selection and source labels; samples older than 30 days ignored |
| S15 | Health states healthy/degraded/unknown/stale/unhealthy | Scores 50/25/13/unknown-stale 13/hard reject respectively; stale health never full points |
| S16 | Soft affinity/anti-affinity terms vs hard terms | Soft ratio changes points (`50 × satisfied/K`); hard term filters before scoring; K=0 gets full 50 |
| S17 | Determinism: shuffled host insertion/map order, repeated evaluation at fixed `T` | Identical scores, winner, tie-break step, and byte-identical explain JSON |
| S18 | Cancellation/release and failed placement | Reservations made for a selected job are released exactly once on settle/cancel; no ghost load in later decisions |
| S19 | Legacy compatibility: unconstrained job, and label/GPU-only fleet with equal metrics | Unconstrained job remains `local_default`; equal metrics fall back to existing free-GPU/name ordering; existing cache/hard-constraint behavior preserved |

#### `sandman-9j9.3.42` — explain human/JSON output

| ID | Scenario | Expected |
|---|---|---|
| E1 | `explain pipeline` and `explain job` for a placed job | `placementDecision` matches the scheduler snapshot: chosen host, totalScore, factor points, approved overrides, constraints, freshness |
| E2 | Explain JSON vs human renderer | Same chosen/rejected facts; schemaVersion 1 additive; deterministic candidate ordering; no host paths, addresses, file contents, or digest lists |
| E3 | Contract tests for chosen and rejected hosts (S1/S3/S4/S6/S7) | Golden/contract assertions cover `eligible`, `selected`, `totalScore`, `decidedBy`, rejected `failedConstraint`/reason, and `overriddenBy` |
| E4 | Unconstrained/local job and unplaceable job | `mode=local_default` / `unplaceable` with waiting reasons and no fabricated scores for ineligible hosts |
| E5 | Stale/unknown metrics (cache, capacity, link, health) | `metricsFreshness` and `unknownMetrics` expose stale/unknown status; no fabricated measured values |

#### `sandman-9j9.3.43` — multi-worker heterogeneous tests and stability

| ID | Scenario | Expected |
|---|---|---|
| C1 | Multi-worker heterogeneous fleet (varied cache, load, queue, history, health, labels/GPUs) | Deterministic expected choice from policy; repeated concurrent evaluations agree |
| C2 | Cache reports changing: enabled/disabled, partial/full, stale, eviction/corruption counters, miss fallback | Score and chosen host update as specified; stale cache not credited and no `cacheRef`; miss fallback still ships bytes and preserves correctness |
| C3 | Concurrent reservations/releases while evaluations run | Race-free snapshots; load reflects active reservations; release restores prior choices deterministically; no partial mutations |
| C4 | Override precedence matrix (admin drain, pipeline label/GPU, job pin, require/avoid, soft preferences) | Admin and constraints always win; strict pin rejection no fallback; all matrix cases documented in explain |
| C5 | Existing placement/conformance suites (labels, GPU allocation/exclusivity, stale heartbeat, cache affinity, unplaceable recovery) | No regression; legacy deterministic no-scoring inputs still match free-GPU then name order |
| C6 | JSON/explain stability and deterministic goldens | Repeated runs produce byte-identical explain output; new scenario results documented alongside this ADR's policy version |

## Consequences

- Scheduling and explain share one snapshot and one integer scoring engine;
  there is no duplicate ad-hoc ordering logic in `hosts.go` or `explain.go`.
- Existing hard placement constraints, GPU allocation exclusivity, cache
  verification/fallback, and local-execution default remain intact; the
  new behavior is additive ordering among eligible workers plus explicit
  override reporting.
- The worker protocol must carry optional capacity, health, link-rate, and
  metric timestamps (and maintain live load/reservation counters) for the
  full model; hosts that advertise none remain eligible under the
  compatibility rules with clearly marked unknown/default factors.
- Scores are relative within the current eligible candidate set for
  lower-is-better factors; adding/removing a candidate can change normalized
  points deterministically. Explain records raw values and normalization
  bounds so decisions remain auditable, and tests fix the candidate set
  explicitly.
- A policy/weight/capacity-schema change is a deliberate versioned decision
  with updated examples and tests, not an incidental edit.
