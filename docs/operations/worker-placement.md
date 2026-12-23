# Worker placement scoring and explain

Status: Stable — current deterministic placement scoring and explain contract
(`placement-policy-v1` default, hard constraints, GPU fit); the opt-in
`placement-policy-v2`/`v3` predictive and locality slices are bounded and
explicitly modeled or advisory.

Sandman places a job on a registered worker deterministically under
`placement-policy-v1` (see
[ADR 0006](../adr/0006-worker-placement-scoring.md)). For the comparison with
shared read-only object storage and worker-to-worker transfer, see
[ADR 0014](../adr/0014-transfer-and-locality-decision.md). Hard constraints and
explicit overrides are applied first; eligible workers then receive an
integer score in `[0, 1000]`. Unconstrained jobs (no placement label, no GPU
request, no explicit host pin) keep local execution on the control-plane
daemon.

## Implementation layout

The deterministic scorer is split across focused files in the root `sandman`
package; [`client/placement.go`](../../client/placement.go) remains the sole
persisted/explain wire model, and the daemon aliases those client types so
stored and rendered decisions cannot drift:

| File | Responsibility |
| --- | --- |
| [`placement_model.go`](../../placement_model.go) | Immutable request/host snapshots and history, locality, and object-store input types. |
| [`placement_policy.go`](../../placement_policy.go) | Version constants, weights/defaults, policy builders (`PlacementPolicyForTTL`, `PlacementPolicyForCapacity`), policy normalization, decision codes, and client wire-type aliases. |
| [`placement_math.go`](../../placement_math.go) | Exact arbitrary-width fraction comparison, half-up rounding, lower-is-better points, and duration text. |
| [`placement_normalize.go`](../../placement_normalize.go) | Deterministic label/host/term/input/request normalization and the local-default predicate. |
| [`placement_host.go`](../../placement_host.go) | Pure host analysis, freshness projection, and sorted free-GPU indices. |
| [`placement_eligibility.go`](../../placement_eligibility.go) | Hard constraints and rejected-candidate refusal evidence. |
| [`placement_factors.go`](../../placement_factors.go) | Unknown metrics plus load, cache, transfer, history, queue, health, and affinity factor builders. |
| [`placement_predict.go`](../../placement_predict.go) | Opt-in v2 contiguous history window selection, slope projection, and predicted-headroom factor. |
| [`locality_cost.go`](../../locality_cost.go) | Opt-in v3 locality hint resolution, strict locality refusals, modeled transfer-path plan, exact rational helpers, and the daemon object-store hint adapter. |
| [`placement_tiebreak.go`](../../placement_tiebreak.go) | Fixed tie-break comparison order and explain tie-break value projection. |
| [`placement_explain_refusal.go`](../../placement_explain_refusal.go) | Candidate constraint/explain projection and stable waiting/refusal reason strings. |
| [`placement_score.go`](../../placement_score.go) | `EvaluatePlacement` orchestration (overrides, constraints, scoring, cross-candidate normalization, ranking, explain assembly) plus `hostRegistry` snapshot/decision/pick/lease methods and daemon request/input adapters. |
| [`placement_explain.go`](../../placement_explain.go) | Stored-decision validation and the explain HTTP handler; never re-scores. |

These files remain in module-root `package main`. Extracting the pure scoring
engine into an `internal/placement` package is a deferred boundary decision
(see [package boundaries](../contributing/package-boundaries.md)); registry
and lease methods, daemon adapters, and stored-explain validation stay in the
root. Fleet-scale placement latency is not measured; placement benchmarks are
synthetic whole-function measurements.

Deterministic parity, fail-closed, explain, and tie-break tests live in
`placement_scoring_parity_test.go`, `placement_eligibility_resources_test.go`,
`placement_layout_parity_test.go`, `placement_v2_test.go`,
`locality_cost_test.go`, and `placement_explain_test.go`. Fixed-snapshot
microbenchmarks for v1/v2/v3 evaluation and the registry snapshot live in
`placement_benchmark_test.go`; see
[`benchmarks.md`](../contributing/benchmarks.md) for commands, recorded
synthetic evidence, and the fleet-scale measurement caveat.

## Decision phases

1. **Snapshot and constraints** at one frozen decision time:
   - administrative `disable`/`drain` removes a host before anything else;
   - hard constraints require a live heartbeat, health not `unhealthy`, all
     required placement labels, enough free GPUs (concrete device indices),
     known capacity fit, required affinity/anti-affinity terms, and
     `avoidHosts`;
   - a `host=<name>` pin is a strict filter over the hard-eligible set. A pin
     to an ineligible host is `unplaceable` with the pin rejection reason and
     never falls back to another host.
2. **Scoring** eligible hosts only, in sorted host-name order:

| Factor | Weight | Raw evidence |
|---|---:|---|
| Load / in-flight | 250 | max known utilization ratio after adding the job request, or `inFlight/(inFlight+1)` fallback |
| Cached input bytes | 250 | distinct input bytes advertised by a fresh, cache-enabled report |
| Transfer estimate | 150 | `uncachedBytes / min(host link, source read rate)` |
| Queue delay | 150 | `pendingAhead × estimated duration` |
| Historical duration | 100 | median recent successful datum duration (host → pipeline → 60 s default) |
| Health | 50 | `healthy` 50, `degraded` 25, `unknown`/stale 13 |
| Soft affinity | 50 | satisfied/total declared soft terms |

Lower-is-better factors are normalized across the eligible candidate set.
Ties break in order by cache, exact transfer time, load, queue delay,
history duration, health, affinity, free GPUs for GPU requests, then
lexicographically smaller host name.

Unavailable or stale metrics never become fabricated values: stale heartbeats
are rejected, stale cache reports credit zero cached bytes, stale/unknown
capacity is omitted from load ratios and reported in `unknownMetrics`, stale
link rates fall back to policy defaults marked `source=default`/`stale`, and
missing history uses the documented default duration.

## Persisted dispatch decision

The placement decision used when a job is dispatched is persisted on the job
record (`placementDecision` in `job.json`) and returned verbatim by explain.
It contains:

- the chosen host, total score, rank, `decidedBy`, per-factor raw values and
  points;
- every registered candidate's eligibility, score, factor evidence,
  constraint results, and `metricsFreshness`;
- rejected candidates with failed constraint, reason, observed vs requested
  values, and override source;
- required constraints, applied/rejected overrides, unknown metrics,
  weights, scoring policy version, frozen evaluation time, tie-break
  comparisons, and `waitingReason` for unplaceable decisions.

Explain reads this stored snapshot and never re-scores against a newer
registry state. Local-default decisions record `mode=local_default`;
unplaceable dispatches record `mode=unplaceable` with deterministic waiting
reasons and no scores for rejected hosts.

## Explain surface

### API

```http
GET /api/v1/explain/placement/{job-id}
```

Route registration (daemon API):

```go
d.registerExplainPlacementRoutes(mux) // GET /api/v1/explain/placement/{id}
```

The response is schema version 1:

```json
{
  "schemaVersion": 1,
  "jobId": "job-123",
  "pipeline": "example",
  "jobState": "running",
  "worker": "worker-a",
  "workerKind": "worker",
  "placementDecision": {
    "schemaVersion": 1,
    "scoringPolicyVersion": "placement-policy-v1",
    "evaluatedAt": "2026-12-17T12:00:00Z",
    "mode": "worker",
    "constraints": {},
    "overrides": [],
    "weights": {},
    "chosen": {},
    "candidates": [],
    "rejectedCandidates": [],
    "tieBreak": {}
  }
}
```

`explain job` also carries the persisted `placementDecision` additively when
present (omitted for legacy records).

Structured placement errors use a JSON body `{"error": "...", "code": "...",
"jobId": "..."}`:

| Condition | HTTP status | `code` |
|---|---:|---|
| Job not found | 404 | `placement_job_not_found` |
| Legacy job without a recorded decision | 409 | `placement_legacy_job` |
| Job has not been evaluated yet | 409 | `placement_no_decision` |
| Unknown/malformed or unreadable decision | 500 | `placement_unknown` |

### Client

```go
report, err := c.ExplainJobPlacement(jobID)
```

`client.ExplainJobPlacement` returns the response above; structured failures
unwrap to `*client.PlacementExplainError` carrying `Status`, `Code`,
`Message`, and `JobID`. The daemon aliases the same placement types from the
client package, so the persisted and wire representations cannot drift.

### CLI

```sh
sandman explain placement <job-id>
sandman explain placement <job-id> --json
```

Subcommand registration in `newExplainCmd`:

```go
cmd.AddCommand(newExplainPlacementCmd())
```

Human output prints the same facts as the JSON decision: mode, chosen host,
total score, `decidedBy`, each factor's points and raw values (load,
cache/transfer estimates, queue/history, health, affinity), overrides,
candidate rankings, rejected hosts with reasons, freshness, tie-break, and
`waitingReason`. The renderer formats stored fields and never recomputes
scores.

## Opt-in predictive placement policy v2

`placement-policy-v1` remains the default with unchanged weights, scoring,
tie-breaks, and persisted goldens. Operators may opt into
`placement-policy-v2` through the capacity config
(`scheduling.policyVersion`, `scheduling.predictionMode`,
`history.enabled: true`); v2 keeps total weight 1000 by splitting current
load 250 into current load 200 plus predicted headroom 50. Predicted headroom
is a conservative deterministic projection of per-host reserved utilization
from fresh contiguous history samples (`current_after_request +
max(0, slope) * effective_horizon`, clamped); negative slopes are reported
but never subtracted. Unknown/stale/insufficient/gapped history receives zero
points with explicit `unknownMetrics` in advisory mode, or deterministic
`prediction_unknown`/`prediction_stale` rejection with no fallback in strict
mode. Hard constraints, drain/disable, labels, GPU fit, known capacity, pins,
quotas, and disk-pressure pauses run first and are unchanged. Stored
placement decisions carry `scoringPolicyVersion: placement-policy-v2` and
additive factor evidence (`status`, `estimateSource: "estimated_linear_trend_v1"`,
`currentSource: "measured"`, per-dimension slopes, samples, freshness,
horizon, predicted ratio/points, unknown metrics); explain renders the
stored snapshot verbatim. Rollback to v1 via config affects future decisions
only and stored decisions remain readable.

## Opt-in locality-aware scheduling and transfer cost model v3

`placement-policy-v3` is an explicit opt-in via the capacity config
(`scheduling.policyVersion: "placement-policy-v3"` with
`scheduling.locality.enabled: true`). Disabled, missing, or v1/v2 configs
keep the exact existing placement behavior, weights, tie-breaks, and stored
decision shape; no locality plan field is emitted and no new state root is
created. v3 keeps the v1 total weight of 1000 and the same factor weights,
but its transfer factor and explain evidence use a deterministic modeled
transfer-path plan instead of the single uncached-bytes estimate.

### Config and hints

```json
{
  "scheduling": {
    "policyVersion": "placement-policy-v3",
    "predictionMode": "advisory",
    "locality": {
      "enabled": true,
      "mode": "advisory",
      "preferredZone": "zone-a",
      "hostZones": {"worker-a": "zone-a", "worker-b": "zone-b"}
    }
  }
}
```

- `locality.enabled` is required for v3 and must be false/absent for v1/v2;
  `locality.mode` is `advisory` (default) or `strict`.
- `preferredZone` and `hostZones` are explicit operator locality hints:
  bounded to 256 host→zone entries, names/zones trimmed and limited to 128
  characters. They live in the existing `capacity/config.json` root; no new
  state root or worker protocol is introduced.
- Deterministic cost inputs also include the frozen host registry snapshot
  (fresh/stale link rate and cache report), measured vs configured labels,
  and an optional object-store hint. The shipped daemon reports a configured
  mirror as unavailable (`worker_direct_read_unsupported`) because no worker
  direct-read transport exists in this tree; the hint is advisory and
  fail-closed, never a claim that a path is implemented.
- Request-level measured hints (`host_zone`/`preferred_zone` with `measured`
  source and timestamp) are fresh only within `metricsTTL` (60 s default);
  configured hints are current. Unknown sources, invalid zones, stale
  measured hints, and malformed inputs are ignored fail-closed.

### Modeled transfer paths and cost reduction

For every eligible candidate, v3 plans at most three bounded paths in fixed
order:

| Path | Use | Cost/rate evidence |
|---|---|---|
| `worker_cache` | Input digests present in a fresh cache-enabled report (the implemented `cacheRef` path). | `TransferBytes=0`, local read, reason `fresh_cache_report`. Stale/disabled reports never count. |
| `shared_object_store` | Modeled only when an explicit object-store hint is enabled, available, fresh, coverage-known, covers the digest, and its rate is no slower than the control-plane baseline. | Rate/source from the hint (`measured`/`configured`); unavailable otherwise (`disabled`, `worker_direct_read_unsupported`, `coverage_unknown`, `rate_unknown`, `hint_stale`, `slower_than_baseline`, `no_covered_inputs`). |
| `control_plane_stream` | Authoritative streaming fallback and default transport; always available. | `min(host link, source read)` baseline rate; measured/configured/default labeled; stale host link falls back to the `100 MiB/s` default with `baselineRateStale=true`. |

The plan reports input bytes, baseline bytes/seconds, modeled bytes/seconds,
modeled bytes saved (network bytes avoided by cache hits), modeled
control-plane bytes/saved (also includes shared-store reads), exact rational
seconds, and basis-point reductions. Cache hits reduce both transferred bytes
and modeled seconds; a shared-store hint reduces control-plane relay bytes and
modeled time while the worker still reads those bytes from the shared store.
The plan is advisory scheduling/planning evidence only: it never changes the
actual data transport, object authority, verification, cache fallback, or
lease behavior.

### Failed/stale semantics and refusal output

- Advisory mode never fabricates locality: stale cache reports route bytes
  over the control-plane stream, stale/unknown object-store hints are
  unavailable, unknown/stale/absent locality hints yield no match, and
  default/stale rates are explicitly labeled.
- Strict mode (`locality.mode: "strict"`) fails closed before scoring when a
  candidate lacks required known locality/cost inputs: missing link rate
  (`locality_unknown`), stale link/cache/locality/object-store hint
  (`locality_stale`), unknown locality zone or object-store coverage/rate
  (`locality_unknown`). Rejections include observed/requested/detail fields
  and a deterministic `waitingReason`; admin drain/disable, hard constraints,
  labels, GPU fit, known capacity, and explicit pins still run first, and a
  pin cannot bypass a strict locality refusal.
- A fresh locality zone match (configured or measured, equal to the fresh
  preferred zone) is a deterministic tie-break step
  (`tie_break_locality`) after the existing score/tie-break factors and
  before host name. It never relaxes a hard constraint.

### Explain and caveats

Stored v3 decisions add `factors.locality` (and additive transfer modeled
fields) containing `measurement: "modeled"`, `observed: false`, an explicit
caveat that numbers are **not** observed transfer measurements, input
statuses/sources (`workerHint`, `cacheHint`, `objectStoreHint`,
`localityHint`, baseline rate/source/stale), bounded `paths[]`, byte/time
baselines and modeled savings, reduction basis points, and `localityMatch`.
Explain renders the stored snapshot verbatim without re-scoring; digests,
worker addresses, and host paths are never emitted. Tests prove modeled
cache/shared-store reduction (`locality_cost_test.go`); no fleet-scale
observed hit rate or WAN transfer measurement is claimed.

## Administrative drain

Operators can stop new placement on a host without interrupting in-flight
work with `sandman host drain <name>` (`POST /api/v1/hosts/{name}/drain`) and
restore it with `sandman host undrain <name>`. Drained hosts are rejected
before scoring/cache/affinity and before explicit pins (`admin_drained`), and
in-flight leases finish and release normally unless a timeout/cancel policy
is selected. Drain marks are durable across restarts; `sandman host status`
shows drain, in-flight lease, and queue state. See
[worker-draining.md](worker-draining.md) for the full contract.

## Redaction and determinism

Placement explain output contains host names, labels, counts, byte sizes,
rates, ratios, and reasons only. It never emits worker addresses, host paths,
input file contents, or cache digest lists. Candidate and rejected arrays
are sorted by host name, and the decision uses a frozen evaluation time, so
repeated reads of the same job return byte-identical JSON.
