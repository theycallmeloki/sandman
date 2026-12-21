# Worker placement scoring and explain

Sandman places a job on a registered worker deterministically under
`placement-policy-v1` (see
[ADR 0006](adr/0006-worker-placement-scoring.md)). For the comparison with
shared read-only object storage and worker-to-worker transfer, see
[ADR 0014](adr/0014-transfer-and-locality-decision.md). Hard constraints and
explicit overrides are applied first; eligible workers then receive an
integer score in `[0, 1000]`. Unconstrained jobs (no placement label, no GPU
request, no explicit host pin) keep local execution on the control-plane
daemon.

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
