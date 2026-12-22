# Placement scoring extraction inventory (G2)

- Status: analysis report only — inventory and incremental extraction plan; no
  code, test, generated, index, policy, or other document is changed by this
  report.
- Bead: `sandman-4c0g.8.1` (G2).
- Worktree: `/tmp/sandman-fifth-g2`, detached at `dc4f2fb`.
- Date: 2026-12-22.
- Scope: [`placement_score.go`](../../placement_score.go) (2,744 lines), plus
  its adjacent [`locality_cost.go`](../../locality_cost.go) and
  [`placement_explain.go`](../../placement_explain.go) seams, callers, tests,
  persisted/API contracts, policy compatibility, and performance constraints.
- Deliverable: this report only. Proposed package/file names and batch
  boundaries are recommendations for G8.2–G8.4; none are applied here.

## Executive summary

[`placement_score.go`](../../placement_score.go) is one Go file in `package
main` containing four different kinds of responsibility:

1. **Versioned policy and wire-adjacent contract** (lines 1–335): policy
   constants, policy builders, wire-type aliases to
   [`client/placement.go`](../../client/placement.go), and immutable engine
   input types.
2. **Pure deterministic scoring engine** (lines 336–2398): exact fixed-point
   arithmetic, request normalization, per-host analysis, hard constraints,
   v1 factor builders, v2 predictive headroom, tie-breaking, waiting reasons,
   and `EvaluatePlacement`. This is the bulk of the file and performs no I/O
   and no clock reads.
3. **Host-registry integration** (lines 2399–2622): `placementLease`, the
   locked host snapshot, registry decision helpers, GPU/lease reservation, and
   idempotent release.
4. **Daemon request/input adapters and tiny numeric helpers** (lines
   2623–2744): materialized input digest/size resolution, byte-size parsing,
   pipeline/job-to-request projection, and `maxInt`/`maxInt64`.

The file has **2,744 lines, 62 functions, and 38 top-level types** (24 wire
aliases plus 14 engine/registry/daemon types), grouped into five const blocks
(versions, weights, forecast defaults, duration/rate/history defaults, and
decision codes). The pure policy/engine
surface is already close to a standalone package: its only external
dependencies are `sandman/client`, standard-library packages, and a few
private helpers in [`locality_cost.go`](../../locality_cost.go) and
[`capacity_forecast.go`](../../capacity_forecast.go).

Key compatibility anchors that every extraction batch must preserve:

- `client.PlacementDecision` (and all factor/candidate/tie-break structs) is
  the persisted/API wire model; daemon types are aliases to `client.*`.
- Schema version is `1`; scoring policy versions are
  `placement-policy-v1`, `placement-policy-v2`, and `placement-policy-v3`.
- Persisted job records carry `placementDecision` in `<state>/jobs/<id>/job.json`
  and explain renders the stored snapshot verbatim without re-scoring.
- Qualification metadata names the exact file
  `placement_score_test.go` and test
  `TestPlacementScoreExample1HeterogeneousFleet`; docs link directly to
  `placement_score.go`.
- Two relative Markdown links plus one plain path reference in the federation
  architecture doc resolve to `placement_score.go`; moving or deleting it
  requires an atomic documentation update.

Recommended incremental split:

- **G8.2 — Behavior-preserving file decomposition in `package main`.** Split
  the monolith along the responsibility map in section 2 while keeping all
  names, aliases, behavior, and test paths unchanged.
- **G8.3 — Extract the pure deterministic engine to `internal/placement`.**
  Move policy, model types, arithmetic, normalization, host analysis,
  constraints, factor builders, v2 prediction, v3 locality model, and
  evaluation/tie-breaking into one cohesive package. Keep wire models in
  `client`; keep `hostRegistry` methods and daemon adapters in `package main`.
- **G8.4 — Integration seam and cleanup.** Finish the registry/daemon seam
  split, remove temporary aliases, migrate callers/tests and qualification
  metadata, move shared helpers to their final home, update documentation
  links, and add deterministic performance guards.

Detailed boundaries, ordering, risks, and test gates follow.

## 1. Scope, method, and raw footprint

- Scanned `placement_score.go` at the worktree HEAD plus every production and
  test file that references its types/functions, the adjacent placement
  files, client wire models, capacity config/history/forecast integration,
  explain API/CLI, drain handling, qualification metadata, and documentation.
- Line ranges below refer to `placement_score.go` at `dc4f2fb`; function
  counts are top-level `func` declarations only.
- No code path was modified or executed for this analysis; the only commands
  run were document checks after writing this report.

| File | Lines | Top-level funcs | Placement role |
| --- | ---: | ---: | --- |
| [`placement_score.go`](../../placement_score.go) | 2,744 | 62 | Monolith: policy, pure scoring, registry integration, daemon adapters |
| [`locality_cost.go`](../../locality_cost.go) | 670 | 16 | v3 pure locality/cost model plus daemon object-store hint adapter |
| [`placement_explain.go`](../../placement_explain.go) | 148 | 6 | Explain HTTP handler and stored-decision validation |
| [`client/placement.go`](../../client/placement.go) | 435 | 2 | Wire types, explain response, client method |
| [`placement_score_test.go`](../../placement_score_test.go) | 803 | 13 (7 tests) | v1 scoring, constraints, ties, stale metrics, registry/lease |
| [`placement_v2_test.go`](../../placement_v2_test.go) | 353 | 10 (5 tests) | v2 prediction, strict/advisory, history conversion, explain |
| [`locality_cost_test.go`](../../locality_cost_test.go) | 605 | 9 (5 tests) | v3 cache/shared-store plans, strict refusal, config, explain |
| [`placement_explain_test.go`](../../placement_explain_test.go) | 471 | 8 (6 tests) | Stored decision, API errors/redaction, persistence |

The four dedicated placement test files contain **23 test functions** and
**2,232 lines**. Additional integration tests live in
`worker_drain_lifecycle_test.go`, `api_worker_drain_test.go`,
`conformance/placement_test.go`, `client/placement_test.go`,
`internal/cli/explain_placement_test.go`,
`internal/cli/capacity_adv_test.go`, `capacity_history_test.go`, and
`capacity_forecast_test.go`.

## 2. Responsibility map of `placement_score.go`

Each row is a complete accounting of the file's top-level declarations.

### 2.1 Header, policy constants, and wire aliases (1–255)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 1–31 | Package comment, imports | States two-phase placement, deterministic scoring, explain snapshot guarantee; imports `client`, `internal/execution`, stdlib. |
| 35–41 | Policy/schema version constants | `placement-policy-v1/v2/v3` and `PlacementSchemaVersionV1` (must match `client.CapacitySchedulingV1/2/3` values). |
| 42–53 | Weight constants | v1 weights total 1000: load 250, cache 250, transfer 150, queue 150, history 100, health 50, affinity 50; v2 load 200 plus prediction 50. |
| 54–60 | Forecast defaults | 1h window/horizon, minimum 3 samples, 1m interval. |
| 61–71 | Duration/rate/history defaults | Default datum duration 60s, link/source read 100 MiB/s, heartbeat TTL 30s, metrics TTL 60s, history window 30d, max 50/min 3 samples. |
| 72–91 | Decision codes | `decidedBy` strings for override, score, each tie-break step, unplaceable, local-default. Exact wire strings are observable. |
| 92–115 | 24 wire type aliases | Alias `client.Placement*` structs; keeps daemon explain/persisted structs identical to client wire models. |
| 119–146 | `PlacementPolicy` | Complete policy knobs: version, weights, freshness TTLs, defaults, history bounds, prediction settings, v3 locality settings. |
| 147–179 | `PlacementPolicyForTTL` | Builds v1 policy with metrics/cache TTL = 2× heartbeat TTL (fallback 60s) and defaults for all other knobs. |
| 180–184 | `PlacementHistorySample` | Frozen per-time-step host history snapshot for v2; matched by host name only. |
| 185–201 | `PlacementHostSample` | Per-host known flags and utilization ratios in basis points for v2. |
| 202–255 | `PlacementPolicyForCapacity` | Selects v1/v2/v3 from `CapacityConfig.Scheduling`, copies locality map, applies forecast/history numeric config. Does not validate config (validation lives in `capacity_history.go`). |

### 2.2 Engine input types (256–335)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 256–262 | `PlacementInputFile` | Resolved input digest + byte size; digest never appears in explain output. |
| 263–269 | `PlacementDurationSample` | Recent successful datum duration sample with optional host and timestamp. |
| 270–308 | `PlacementRequest` | Job/dispatch request: labels, GPU/CPU/memory/disk requests, inputs, affinity, reference hosts, duration history, explicit overrides (`HostPin`, `RequireLabels`, `AvoidHosts`, `RequireCapacity`), and non-persisted `CapacityHistory` (`json:"-"`), `LocalityHints` (`json:"-"`), `ObjectStore` (`json:"-"`). |
| 309–335 | `PlacementHost` | Immutable per-host snapshot: identity, labels, heartbeat, GPU list, cache state, health, capacity/link metrics, slots/waiting, reservation totals, in-flight count, disabled/drained flags. |

### 2.3 Fixed-point arithmetic and formatting (336–406)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 336–348 | `placementFraction`, `String`, `basisPoints` | Exact integer `num/den` ratio; basis points use half-up rounding. |
| 349–356 | `cmpPlacementFraction` | Cross-multiplies with `big.Int` to compare without overflow. |
| 357–370 | `placementRoundHalfUp` | Exact half-up integer rounding with overflow-safe big ints; non-positive denominators/inputs return 0. |
| 371–394 | `placementLowerBetterFractionPoints` | Normalizes lower-is-better ratios across candidates to weighted points using exact big-int arithmetic. |
| 395–406 | `placementDurationText` | Human-readable duration for rejection details (`ms` below 1s, rounded seconds otherwise). |

### 2.4 Request normalization (407–559)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 407–424 | `placementInput`, `placementNormalizedRequest` | Internal deduplicated input list and normalized request fields (labels, avoid set, hard/soft terms, inputs/total bytes, copied reference hosts). |
| 425–446 | `placementNormalizeLabels`, `placementNormalizeHostList` | Trim, drop empties, deduplicate, sort labels/host lists. |
| 447–467 | `placementCanonicalKind` | Lowercases, turns `-` into `_`, maps affinity-kind aliases to canonical `prefer_host`, `avoid_host`, `prefer_label`, `avoid_label`, `colocate`, `spread`. |
| 468–493 | `placementNormalizeTerms` | Canonicalizes/trims terms, drops empty, deduplicates, sorts by kind then target. |
| 494–525 | `placementBuildInputs` | Deduplicates inputs by digest (or positional synthetic key when digest absent), keeps max size per digest, sorts deterministically, totals bytes. |
| 526–553 | `placementNormalizeRequest` | Combines `RequiredLabels` and `RequireLabels` additively, normalizes avoid hosts/terms/inputs and copies `ReferenceHosts`. |
| 554–559 | `placementIsLocalDefault` | True only when no required labels, no positive GPU request, and no host pin — selects `mode=local_default` before host snapshot scoring. |

### 2.5 Host analysis and freshness (560–772)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 560–590 | `placementHostAnalysis` | Derived per-host state: heartbeat/metrics/health/cache ages and freshness, reported flags, health state/rank/points, cache report state, free GPUs/indices. |
| 591–601 | `placementAge` | Non-negative age relative to frozen evaluation time; zero timestamp returns zero. |
| 602–717 | `analyzePlacementHost` | Applies TTL freshness rules, compatibility fallbacks (metrics timestamp falls back to heartbeat, health to metrics/heartbeat, cache to heartbeat), health ranking (healthy 50, degraded 25, unhealthy 0, unknown 13), cache state (`disabled`/`stale`/`fresh`), sorted free GPU indices. |
| 718–772 | `placementFreshness` | Builds explain `PlacementFreshness` with ages and status strings from the analysis. |

### 2.6 Hard constraints and refusals (773–960)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 773–780 | `placementFailure` | Internal failure record (`Name`, `Detail`, `Observed`, `Requested`, `Source`) mapped to rejected candidates/overrides. |
| 781–789 | `placementHostHasLabel` | Exact label membership check. |
| 790–810 | `placementTermSatisfied` | Evaluates `prefer_host`, `avoid_host`, `prefer_label`, `avoid_label`, `colocate` (reference host equal), `spread` (reference absent or different). Unknown kind fails closed. |
| 811–814 | `placementTermIsAvoid` | Distinguishes anti-affinity failure names. |
| 815–942 | `checkPlacementHard` | Hard rejection checks: stale/missing heartbeat; `unhealthy`; required label mismatch (with job source attribution); insufficient free GPUs; known-fresh capacity fit for CPU/memory/disk (skipped when capacity unknown/stale); `requireCapacity` stale/unknown refusal; required affinity/anti-affinity; `avoidHosts`. Admin disabled/drained is handled before this in `EvaluatePlacement`. |
| 943–960 | `placementRejectedFromFailures` | Converts all failures to `Reasons`, and the first failure to `FailedConstraint`/observed/requested/source/detail. |

### 2.7 Factor builders (961–1355)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 961–981 | `placementUnknownMetrics` | Lists unknown/stale CPU/memory/disk/slots and missing GPU capacity for the request. |
| 982–997 | `uniquePlacementStrings` | Stable first-seen deduplication. |
| 998–1102 | `buildPlacementLoadFactor` | Uses max non-negative utilization ratio across known CPU/memory/disk/GPU/slots after adding request to reservations; clamps utilization to 1; fallback `inFlight/(inFlight+1)` when no ratios known; computes points from weight. |
| 1103–1148 | `buildPlacementCacheFactor` | Computes cached bytes from fresh cache-enabled digest set, clamps to input bytes, emits status (`no_inputs`/`disabled`/`stale`/`miss`/`partial`/`hit`), percent, points. |
| 1149–1159 | `placementRateSourceRank` | Preference ranking for rate source (`measured` > `configured` > default) for equal rates. |
| 1160–1213 | `buildPlacementTransferFactor` | Chooses effective rate `min(host link, source read)` with source labeling; stale host link falls back to default and marks `Stale`; computes exact `uncached/rate` fraction and seconds. |
| 1214–1226 | `placementMedianMicros` | Sorted median with half-up midpoint for even counts. |
| 1227–1287 | `placementHistoryFor` | Filters samples to window (30d default), rejects negative/zero/after-evaluation timestamps, prefers host history then pipeline history with minimum sample count, sorts newest-first, caps at max samples, falls back to default 60s with source label. |
| 1288–1315 | `buildPlacementQueueFactor` | Computes pending ahead from concurrency when known/fresh (`inFlight + waiting + 1 - maxInFlight`, floored at 0), else uses waiting; queue delay = pending × estimated duration. |
| 1316–1333 | `buildPlacementHealthFactor` | Projects analyzed health state/rank/points/weight/reported timestamp/age into explain factor. |
| 1334–1355 | `buildPlacementAffinityFactor` | Scores soft terms (`satisfied/total × 50`), emits per-term results, returns satisfied/total counts; no terms yields full points and `1/1` ratio. |

### 2.8 v2 predictive headroom (1356–1680)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 1356–1419 | `selectPlacementHistoryWindow` | Bounds history to samples at/before evaluation time, checks latest-sample staleness (`> 2×interval`), window bounds, contiguous suffix (gap `> 2×interval`), and minimum samples; returns reason codes `no_history_samples`, `insufficient_history`, `stale_history`, `non_contiguous_history`. |
| 1420–1445 | `placementHistorySlopeBP` | Exact least-squares slope over time (seconds) and basis-point values using `big.Rat`; fewer than 2 points returns zero. |
| 1446–1462 | `placementHostSampleForDimension` | Extracts known flag/value for `cpu`/`memory`/`disk`/`gpu`/`slots` from a host history row. |
| 1463–1475 | `findPlacementHostSample` | Finds host row by name. |
| 1476–1680 | `buildPlacementPredictionFactor` | Builds v2 prediction factor over dimensions known in current load; caps effective horizon by estimated duration; computes conservative projected utilization (`current + max(0,slope)×horizon`, clamped 0..1); reports per-dimension slopes/samples/estimates, unknown metrics/reasons, strict reject code (`prediction_unknown`/`prediction_stale`), and weighted points. |

### 2.9 Candidate ordering, tie-breaking, and decision helpers (1681–1968)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 1681–1709 | `placementEval` | Internal candidate evaluation state: analysis, factors, freshness, constraints, score components, tie-break raw values, locality carry fields, rank/decision fields. |
| 1710–1752 | `placementCandidateConstraints` | Emits pass/unknown constraint evidence for heartbeat, health, labels, GPU fit, CPU/memory/disk capacity, required affinity. |
| 1753–1781 | `placementCandidateFromEval` | Converts eval to wire candidate; unions load/prediction unknown metrics, sorts them, sets `ConstraintStatus=unknown` when unknown metrics exist. |
| 1782–1801 | `placementEffectiveTransferRat`, `placementEffectiveTransferString` | Uses v3 modeled locality time when present, otherwise exact transfer fraction; keeps tie-break/display values exact. |
| 1802–1853 | `placementCompareOrder` | Fixed tie-break order: total score, cache points, cached bytes, effective transfer, load ratio, queue delay, history duration, health rank, affinity ratio, free GPUs (GPU jobs), prediction presence/lower ratio, locality match, host name. Returns the deciding step string. |
| 1854–1873 | `placementTieBreakValues` | Projection of raw winner/runner-up values for explain. |
| 1874–1894 | `placementWaitingReason` | Deterministic unplaceable reason naming required label and/or GPU request. |
| 1895–1968 | `placementPolicyNormalize` | Fills missing policy defaults by version, clones `LocalityHostZones`, normalizes TTL/default values; must never alter weights for an explicitly versioned policy. |

### 2.10 `EvaluatePlacement` (1969–2398)

`EvaluatePlacement` is the pure, frozen-time two-phase evaluator:

1. Normalize policy/request; emit decision header (`SchemaVersion: 1`,
   `ScoringPolicyVersion`, UTC `RFC3339Nano` `EvaluatedAt`, weights,
   constraints).
2. Short-circuit `local_default` for unconstrained requests.
3. Sort hosts by name; analyze each host and apply admin disable/drain
   rejections and admin override records before hard constraints.
4. Apply `checkPlacementHard`; in v3 strict locality mode apply
   `placementLocalityStrictFailures` (hard/admin first, then locality).
5. Evaluate eligible hosts in fixed order: history, load, v2 prediction
   (with strict rejection), cache, transfer, v3 locality plan/modeled transfer
   override, queue, history factor, health, soft affinity; populate `placementEval`.
6. Normalize lower-is-better factors (transfer, queue, history) across the
   eligible set; v3 may use exact rational transfer; compute total scores.
7. Apply explicit host pin as a strict filter on the evaluated eligible set
   (after hard constraints and strict v2/v3 refusals):
   unregistered/ineligible pin is `unplaceable` with deterministic reason and
   override evidence; eligible pin selects host and marks all others
   overridden; no fallback.
8. Otherwise stable-sort eligible candidates by `placementCompareOrder`;
   select winner, rank candidates, record `decidedBy` and `tieBreak` when
   total scores tie.
9. Build deterministic output: candidates sorted by host name (eligible and
   rejected entries include freshness), rejected candidates sorted by name,
   overrides in stable order, union unknown metrics sorted/deduplicated,
   waiting reason, chosen/mode/freshness.

Contractual details: candidate/rejected arrays are always name-sorted; JSON
fields rely on `client` struct tags and `omitempty`; no map range order
escapes into output; no wall-clock read or I/O occurs inside evaluation.

### 2.11 Host-registry integration (2399–2622)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 2399–2410 | `placementLease` | In-memory lease: id, host, job, pipeline, GPU indices, CPU/memory/disk reservations, acquire timestamp. |
| 2411–2424 | `parsePlacementTimestamp` | Parses RFC3339Nano registry strings; empty/invalid returns zero time. |
| 2425–2484 | `(*hostRegistry).placementHostsLocked` | Caller must hold `r.mu`. Aggregates live lease reservations/in-flight by host, copies host metadata/cache/GPU slices, overlays busy GPU map, applies drain marks (`drains` map), sorts hosts by name. |
| 2485–2495 | `(*hostRegistry).placementLocalDecision` | Records local-default decision without snapshotting fleet; nil registry uses `time.Now()` and default TTL. |
| 2496–2499 | `(*hostRegistry).placementDecision` | Pure current-registry decision for explain/tests; no reservation. |
| 2500–2511 | `(*hostRegistry).placementDecisionWith` | Locks, snapshots hosts, injects optional capacity history, runs `EvaluatePlacement`. |
| 2512–2523 | `(*hostRegistry).placementLocalDecisionWith` | Locks and evaluates local-default with supplied policy/history-free request. |
| 2524–2527 | `(*hostRegistry).pickAndReserveScored` | Convenience wrapper using TTL policy/no history. |
| 2528–2595 | `(*hostRegistry).pickAndReserveScoredWith` | Locks, snapshots hosts + optional history, evaluates; on winner reserves first `wantGPU` sorted free indices, sets busy map, creates lease, returns cloned host/indices/lease/decision; returns false with no reservation for no winner. |
| 2596–2622 | `(*hostRegistry).releasePlacementLease` | Locks, idempotently deletes lease, clears leased busy GPU indices, cleans empty host busy map; repeated release is a no-op. |

### 2.12 Daemon adapters and numeric helpers (2623–2744)

| Lines | Declaration(s) | Responsibility / contract |
| --- | --- | --- |
| 2623–2659 | `(*daemon).placementInputFiles` | Materializes pipeline inputs via `internal/execution`, hashes/sizes each view entry, keeps max size per digest, sorts by digest; any resolution/hash failure yields no scoring inputs (real error reported later). |
| 2660–2704 | `parsePlacementByteSize` | Parses human byte sizes (`k/m/g/t`, optional `i`/`b` suffixes) to int64; clamps at `MaxInt64`; invalid/non-positive returns 0. Shared with `quotas.go` (lines 486–495). |
| 2705–2731 | `placementRequestForJob` | Projects pipeline placement label, transform CPU/memory/disk requests, job ID/pipeline, and GPU ceiling into `PlacementRequest`; callers layer explicit job overrides. |
| 2732–2744 | `maxInt`, `maxInt64` | Generic helpers used by placement and also `worker_drain.go`/`quotas.go`. |

## 3. Adjacent files and shared helpers

### 3.1 `locality_cost.go` (v3 seam)

`locality_cost.go` is 670 lines in `package main` with 16 top-level
functions. Its pure model is tightly coupled to internal placement types:
`PlacementPolicy`, `PlacementRequest`, `placementHostAnalysis`,
`placementNormalizedRequest`, `placementFailure`, and placement defaults.
Key declarations:

- Lines 25–90: locality cost-model constants, `PlacementLocalityHint`,
  `PlacementObjectStoreHint`, internal resolution structs.
- Lines 91–296: source rank/freshness, zone validation, hint collection/sort,
  hint choice, locality resolution, object-store resolution.
- Lines 297–346: `placementLocalityStrictFailures` (called by
  `EvaluatePlacement` before scoring).
- Lines 347–430: exact `big.Rat` helpers (`placementRatString`,
  `placementRatFloat`, `placementRatReductionBP`, `placementLowerBetterRatPoints`,
  `placementCmpRat`), also used by `placement_score.go` tie-breaking/evaluation.
- Lines 431–640: `buildPlacementLocalityPlan` (called by `EvaluatePlacement`
  for v3; produces bounded `worker_cache`/`shared_object_store`/
  `control_plane_stream` paths and modeled bytes/time).
- Lines 641–651: `placementReductionBP`.
- Lines 652–670: `(*daemon).placementObjectStoreHint` — the only
  daemon-dependent adapter in this file; should stay in `package main` while
  the pure model moves with the engine.

### 3.2 Other shared helpers outside `placement_score.go`

- [`capacity_forecast.go`](../../capacity_forecast.go):
  `capacitySeriesPoint` (lines 464–467) and `capacityRatRoundHalfUp`
  (lines 891–?) are used by `placementHistorySlopeBP` and
  `buildPlacementPredictionFactor`. A new `internal/placement` package cannot
  import `package main`; the extraction must either define placement-local
  `historyPoint`/exact rational rounding with parity tests or introduce a
  tiny shared internal math package. Recommendation: keep the capacity
  package untouched and define local engine types/rounding with exact parity
  coverage (the clamped prediction inputs are non-negative; `v2` tests must
  lock the values).
- [`hosts.go`](../../hosts.go): `hostRegistry` owns `hosts`, `busy`, `leases`,
  `drains`, `now`, `ttl` and `execHost` placement metadata (lines 34–110,
  138–183); `anyCachedHost` (lines 425–434) is used by orchestration before
  resolving input files. `hostRegistry` methods must remain in the package
  that defines `hostRegistry` (`package main`).
- [`worker_drain.go`](../../worker_drain.go): administrative drain/disable
  state and exclusion ordering; `placementHostsLocked` reads `r.drains`.
- [`capacity_history.go`](../../capacity_history.go): config validation
  (lines 192–274), `placementPolicyContext` (lines 1336–1360), capacity
  sample-to-`PlacementHistorySample` conversion (from line 1374), and
  `placementHostsLocked` snapshot for capacity samples (line 586).
- [`client/placement.go`](../../client/placement.go): owns all wire structs,
  stable explain error codes, `ExplainJobPlacement`, and the client request
  method. Do not duplicate these types in an engine package.

## 4. Caller and integration inventory

| Caller / surface | Location | What it depends on | Compatibility concern |
| --- | --- | --- | --- |
| Dispatch placement loop | `runjob_orchestration.go:1370-1478` (`daemonJobPlacer.Place`) | `placementRequestForJob`, `placementPolicyContext`, `placementInputFiles`, `placementObjectStoreHint`, `pickAndReserveScoredWith`, `releasePlacementLease`, `recordPlacementDecision` | Holds request inputs; calls scoring repeatedly while unplaceable; must preserve no-reservation on failure and release-on-settle. |
| Decision persistence | `runjob_orchestration.go:1482-1513` (`recordPlacementDecision`, `recordPlacementDecisionChanged`) | `jobRec.PlacementDecision`, `saveJob` | Persists on mode/reason/candidate/override shape change; never persists non-serializable capacity/locality hints. |
| Job record | `jobs.go:212-218`, `saveJob` at 494–583, load in `logs.go:347` | `client.PlacementDecision` via `PlacementDecision` alias | `placementDecision,omitempty` additive field in `<state>/jobs/<id>/job.json`; atomic temp+rename write; legacy records omitted. |
| Explain job | `explain.go:857` | `jobRec.PlacementDecision` into `client.ExplainJob` | Additive `placementDecision` in explain job JSON; stored snapshot not re-scored. |
| Explain placement HTTP | `placement_explain.go:21-148`; route wired at `api.go:179` | `PlacementSchemaVersionV1`, policy version constants, `validatePlacementExplainDecision` | `GET /api/v1/explain/placement/{id}`, schema 1, verbatim decision; 404/409/500 codes; no fleet snapshot or clock read. |
| Explain validation | `placement_explain.go:113-148` | Policy/schema constants and mode/chosen invariants | Accepts v1/v2/v3; rejects empty/unknown policy version, wrong schema, malformed mode/chosen; leaves additive fields permissive for forward compatibility. |
| CLI | `internal/cli/explain_placement.go`, registered `internal/cli/explain.go:112` | `client.ExplainJobPlacement`, factor/freshness/locality renderers | Renderer never recomputes scores; human output deterministic sorted map-driven dimensions. |
| Worker drain | `worker_drain.go:939,990-1044`; `worker_drain_lifecycle_test.go`; `api_worker_drain_test.go` | Stored decision mode/reason/constraints, `pickAndReserveScored`, `releasePlacementLease` | Drain/disable precedes placement; unplaced/queued jobs use stored reason and constraints; restart persistence. |
| Capacity history/forecast | `capacity_history.go:192-274,586,1336-1418`; `capacity_forecast.go:977` | `PlacementPolicyForCapacity`, history types, `placementHostsLocked`, `placementPolicyContext` | Capacity config strict schema 1 validation; v2 reads bounded history; `placementHostsLocked` is also reused for capacity snapshots. |
| Quotas | `quotas.go:486-495` | `parsePlacementByteSize` | Shared parser must keep exact parsing/clamping behavior. |
| Client API | `client/placement.go`; `client/explain.go:122` | wire types and explain errors | Client decodes stored decision; compatibility matrix stubs expect additive fields. |
| Compatibility harness | `scripts/compat-matrix-test.sh:690-710` | `explain/placement` endpoint shape | Stub old daemon returns minimal `placementDecision`; client must stay tolerant of absent additive fields and old daemons. |
| Docs/comments | `worker_cache.go:9`; `docs/architecture/federated-execution-and-remote-trust.md:124,830,1017`; `docs/adr/0014-transfer-and-locality-decision.md:139`; `docs/operations/worker-placement.md:275`; `docs/architecture/shared-object-storage-and-transfer.md:183` | Exact file names | Relative Markdown links must be updated if `placement_score.go`/test files move; historical `docs/audits/**` is exempt from terminology but still checked for relative links. |
| Qualification metadata | `docs/qualification-registry.json:573` and `docs/qualification-matrix.json:2218-2221` | Exact path `placement_score_test.go`, test `TestPlacementScoreExample1HeterogeneousFleet`, command `go test ... .` | Moving/renaming that test requires registry update plus regenerated matrix (`scripts/qualification-matrix.sh --write`) and registry/matrix checks. |

## 5. Tests and coverage inventory

| Test file | Tests | Behavior covered | Extraction impact |
| --- | --- | --- | --- |
| [`placement_score_test.go`](../../placement_score_test.go) | 7 | Heterogeneous fleet example totals/points; cached host wins; hard constraints/overrides/pin/drain/GPU/lease; deterministic tie order + JSON order; missing/stale metrics degradation; queue/history/affinity; registry cache/lease/in-flight | Uses unexported decision-code constants and package-main helpers; if moved to `internal/placement`, keep package-internal tests or update assertions and qualification path. |
| [`placement_v2_test.go`](../../placement_v2_test.go) | 5 | v2 weights/evidence/JSON; negative slope not subtracted; unknown/stale/strict/deterministic; capacity sample history conversion; explain accepts stored v2 decision | Mix of pure engine and root explain/persistence; split pure tests from root explain tests at the package boundary. |
| [`locality_cost_test.go`](../../locality_cost_test.go) | 5 | v3 cache plan/reduction, shared store hint and locality tie-break, fail-closed/strict refusals, config validation/runtime hint, explain v3 plan/refusal | Pure tests use root `placementTest*` helpers; moving requires shared fixtures or moving helper setup. |
| [`placement_explain_test.go`](../../placement_explain_test.go) | 6 | Stored decision never re-scored; cache/tie-break explain; modes/stale freshness; API structured errors/redaction/determinism; direct validation errors; placer persists decision | Must remain root integration tests (needs daemon/job storage). |
| `worker_drain_lifecycle_test.go` | 7 tests total | Drain excludes placement before cache/constraints; drain persistence; queue/undrain; cancel policies; validation/persistence failure | Root integration; exercises `pickAndReserveScored`/`releasePlacementLease`. |
| `api_worker_drain_test.go` | — | Drain API status/actions and placement behavior | Root integration. |
| `conformance/placement_test.go` | 2 | End-to-end placement labels and unplaceable recovery with worker process | Keep unchanged; do not run full conformance as part of extraction checks. |
| `client/placement_test.go` | — | Client decode/JSON shape of `ExplainJobPlacement` | Wire contract guard. |
| `internal/cli/explain_placement_test.go`, `internal/cli/capacity_adv_test.go` | — | CLI human/JSON rendering, v2 evidence, structured errors | Protects stored snapshot rendering. |
| `capacity_history_test.go`, `capacity_forecast_test.go` | — | Config validation, history sampling/conversion, capacity snapshots | Protects policy/history boundary. |
| Other integration references | `runjob_orchestration_test.go`, `phase_timeout_test.go`, `trigger_durability_test.go`, `shutdown_test.go`, `hosts_test.go`, `explain_test.go`, `deadlines_test.go`, `usage_test.go`, `internal/federation/lease_test.go`, etc. | Orchestration, timeout, lease, explain, federation sibling surfaces | Smoke/regression callers; extraction must not change observable decisions or error text. |

Test coverage gaps worth locking during extraction:

- No dedicated benchmark measures `EvaluatePlacement`; see section 6.
- No single test directly pins every `placementFraction`/rational rounding edge
  (large products, negative inputs, zero denominators); add table tests when
  helpers are moved (or preserve existing coverage via golden decisions).
- No direct test that `placement_policy` constant strings match
  `client.CapacitySchedulingV1/2/3`; a small parity test is cheap insurance.

## 6. On-disk, API, and policy compatibility inventory

### 6.1 On-disk state

- **Job decision:** `jobRec.PlacementDecision *PlacementDecision` is serialized
  as `placementDecision` (`omitempty`) in
  `<state>/jobs/<id>/job.json`. `saveJob` writes through
  `job.json.tmp` then atomic rename (`jobs.go:494-583`). The stored value is
  the exact decision struct, including candidates' factors, constraints,
  freshness, tie-break values, waiting reason, weights, schema version, and
  scoring policy version. Legacy records lack the field and explain returns
  `placement_legacy_job`; queued/unscored records return
  `placement_no_decision`.
- **Capacity config:** `<state>/capacity/config.json` uses strict schema 1
  (`CapacityConfig`): `scheduling.policyVersion` (`placement-policy-v1/v2/v3`),
  `scheduling.predictionMode` (`advisory`/`strict`), and optional
  `scheduling.locality` (`enabled`, `mode`, `preferredZone`, bounded
  `hostZones`). Validation is in `capacity_history.go::normalizeCapacityConfig`
  with `DisallowUnknownFields`; rules include: strict prediction only for v2;
  v2 requires `history.enabled=true`; v3 requires locality enabled; locality
  enabled requires v3; v3 requires enabled locality; hint bounds enforced.
- **Capacity history:** v2 prediction consumes frozen per-host capacity
  samples converted into `PlacementHistorySample`; `CapacityHistory` is
  `json:"-"` on requests and never persisted on the job decision.
- **No placement schema migration:** no new state root is introduced for v1,
  v2, or v3; job/capacity schemas are additive and version-gated. Migration
  docs record the capacity root, not placement scoring files.
- **Redaction:** digests, worker addresses, and host paths never enter the
  persisted/explained decision; `CacheDigests`, `CoveredDigests`,
  `CapacityHistory`, `LocalityHints`, and `ObjectStore` are internal only or
  excluded from JSON.

### 6.2 API and CLI contract

- **Route:** `GET /api/v1/explain/placement/{id}` registered in
  `placement_explain.go:21-24`, called from `api.go:179`; handler
  instrumented as `explain.placement`.
- **Response:** `client.ExplainJobPlacement` schemaVersion 1 with
  `placementDecision` returned verbatim from the job record (not re-scored).
  `explain job` includes the same pointer additively (`client/explain.go:122`).
- **Errors:** stable codes `placement_job_not_found` (404),
  `placement_legacy_job` (409), `placement_no_decision` (409),
  `placement_unknown` (500, including unreadable or invalid stored decision).
- **Validation:** `validatePlacementExplainDecision` accepts schema 1 and
  policy versions v1/v2/v3; checks `local_default` has no chosen host,
  `worker` has a named chosen host, `unplaceable` has no chosen host; rejects
  unknown mode/version. Additive factor fields are intentionally not
  exhaustively validated.
- **Client/CLI:** `client.ExplainJobPlacement` returns the response or
  `*client.PlacementExplainError`; CLI `sandman explain placement <job-id>
  [--json]` renders stored fields. Human rendering sorts load dimension names
  by fixed order for determinism.
- **Worker drain/explain interaction:** drain/unplaced status reads stored
  decision mode, waiting reason, required label/GPU/pin from
  `PlacementDecision.Constraints`/`Overrides`, never re-scores.

### 6.3 Policy contract and exactness

- **Versions:** v1 is default and must remain byte-compatible; v2 is opt-in
  and splits load weight 250 into current load 200 + predicted headroom 50
  (total 1000); v3 is opt-in with locality/cost modeling, keeps v1 total
  weight 1000, and uses modeled transfer-plan evidence for the transfer factor.
  Changing a weight, constant, formula, or fallback requires a new policy
  version plus updated examples/tests.
- **Decision semantics:** admin disable/drain > hard constraints > strict
  v2/v3 refusals > scoring > explicit pin strict filter > deterministic score
  and tie-break order > host name. Explicit pins never relax hard constraints
  and never fall back to ineligible hosts.
- **Exact arithmetic and formatting:** cross-multiplication/rounding use exact
  big-int/big-rat arithmetic; `RFC3339Nano` UTC evaluation timestamps; exact
  rational strings (`secondsExact`, slope exact) and float display values
  are observable JSON fields. Do not replace with naive float math.
- **Determinism:** sorted hosts, candidates, rejected candidates, labels,
  terms, inputs, unknown metrics; copied reference maps and locality maps;
  no map iteration escaping into decisions; frozen `at` passed through all
  time comparisons.
- **Compatibility with old stored decisions:** `placement_explain` must
  continue reading v1/v2/v3 snapshots; adding new fields must use
  `omitempty` and not break old clients; existing `client` JSON tags are the
  source of truth.

## 7. Performance and benchmark constraints

- **No placement-specific benchmark or budget exists today.**
  `scripts/benchmark-budgets/{smoke,full,qualification}.yaml` has no
  placement benchmark entry, `Makefile` benchmark targets do not invoke
  placement scoring, and `operations_bench_test.go` does not benchmark
  `EvaluatePlacement`. Existing evidence is deterministic unit/explain tests
  and bounded conformance placement tests; ADR 0014 explicitly records that
  fleet-scale placement performance is not measured.
- **Evaluation cost shape:** per request, host sorting is `O(H log H)`;
  per-host analysis is linear in labels/metrics/GPUs plus a free-GPU index
  sort; factor builders allocate per-host maps/slices; load/transfer/history
  use big integers or rationals; v2 prediction loops over bounded history
  samples × known dimensions × hosts; cross-candidate normalization is `O(H)`;
  final sorting is `O(H log H)`. Host snapshot copies labels/cache digests/GPU
  slices and aggregates leases under the registry lock.
- **Hot paths and sync constraints:** `daemonJobPlacer.Place` evaluates in a
  loop while a job is unplaceable (500ms backoff in the orchestration loop);
  `pickAndReserveScoredWith`, `placementDecisionWith`, and
  `placementHostsLocked` currently hold `hostRegistry.mu` across snapshot,
  evaluation, and reservation. Extraction must not add registry callbacks,
  extra lock acquisitions, or expose a lock-free lease mutation path. Do not
  move scoring outside the lock without redesigning lease atomicity (that is
  a separate behavior change, out of scope for G8.2–G8.4).
- **Memory/redaction constraints:** decisions can contain full factor
  evidence for every candidate; avoid extra deep copies of request inputs,
  host GPU slices, or decision candidates on every poll. Preserve
  `json:"-"` exclusion for capacity/locality/object-store digest inputs.
- **Recommended guards for G8.4:** add deterministic microbenchmarks with
  fixed snapshots for v1, v2, and v3 (including host analysis and
  cross-candidate normalization) reporting `ns/op` and `allocs/op`; avoid
  changing checked-in budget YAMLs unless intentionally registering a new
  budget and updating `scripts/benchmarkbudgets/budget_test.go` and
  [`benchmarks.md`](../contributing/benchmarks.md). Use existing targeted tests
  for correctness; do not run full conformance or the full benchmark matrix
  as part of extraction batches.

## 8. Proposed incremental extraction boundaries and G8.2–G8.4 batches

### 8.1 Target package/file boundaries (final state)

Keep the wire contract in [`client/placement.go`](../../client/placement.go)
unchanged. Create one cohesive pure package `internal/placement` (matching the
repository's `internal/` convention) containing the versioned policy and
deterministic engine:

| Target file | Contents (from `placement_score.go`/`locality_cost.go`) |
| --- | --- |
| `internal/placement/policy.go` | Version/weight/default/decision-code constants, `Policy`, `PolicyForTTL`, `PolicyForCapacity`, `NormalizePolicy`, policy version constants used by explain/capacity. |
| `internal/placement/model.go` | `Request`, `Host`, `InputFile`, `DurationSample`, `HistorySample`, `HostSample`, current input/normalized request types; engine-local history point type. |
| `internal/placement/fraction.go` | `fraction`, compare/round/lower-better helpers, duration text, exact rational helpers (`RatString`, reduction/points/compare) with exact parity behavior. |
| `internal/placement/normalize.go` | Label/host/term canonicalization, input dedupe, request normalization, local-default predicate. |
| `internal/placement/host.go` | Host analysis struct, age, `AnalyzeHost`, freshness projection. |
| `internal/placement/constraints.go` | Failure/refusal model, label/term satisfaction, hard constraints, rejected-candidate conversion. |
| `internal/placement/factors.go` | Unknown metrics, load/cache/transfer/history/queue/health/affinity factor builders. |
| `internal/placement/predict.go` | v2 history window selection, slope, sample lookup, prediction factor. |
| `internal/placement/locality.go` | v3 hints/resolution, strict locality failures, locality plan and modeled path/cost computation (pure portion of `locality_cost.go`; exclude `(*daemon).placementObjectStoreHint`). |
| `internal/placement/evaluate.go` | Eval state, candidate constraint projection, candidate conversion, ordering/tie-break, waiting reason, `Evaluate` (returns `client.PlacementDecision`). |
| `internal/placement/*_test.go` | Pure engine tests moved/split from placement/v2/locality test files; retain existing test names where practical, including `TestPlacementScoreExample1HeterogeneousFleet`. |
| Root `placement_registry.go` | `placementLease`, timestamp parsing, `hostRegistry` snapshot/decision/pick/reserve/release methods (must stay in `package main`). |
| Root `placement_daemon.go` | `(*daemon).placementInputFiles`, `placementRequestForJob`, and the `(*daemon).placementObjectStoreHint` adapter returning the engine hint type. |
| Root `placement_explain.go` | HTTP explain route/handler and stored-decision validation; imports engine policy/schema constants and uses `client.PlacementDecision`. |
| Root shared utility file | `parsePlacementByteSize` (shared with quotas) and `maxInt`/`maxInt64` in an existing utility home; no duplicate helpers. |

Final state has **no root placement type aliases** and no engine types in
`package main`; root callers use `placement.*` and `client.*` directly.

### 8.2 G8.2 — Behavior-preserving file decomposition in `package main`

**Goal:** make the monolith navigable and isolate seams before changing
packages, with zero behavior/API/state change.

Tasks:

1. Split `placement_score.go` into cohesive files (names may keep
   `placement_score.go` for the evaluation core to avoid doc-link churn):
   policy, math, normalize, host, constraints, factors, predict, evaluate,
   registry, daemon. Preserve function names and comments during this batch.
2. Move only clearly generic helpers (`maxInt`, `maxInt64`) if needed to the
   existing utility location; leave `parsePlacementByteSize` in the placement
   daemon file until quota caller import cleanup in G8.4.
3. Keep `locality_cost.go` untouched in this batch; document the v3 coupling
   for G8.3.
4. Add no behavior changes, no new policy constants, no test renames, no
   qualification edits, and no doc link changes (if the filename
   `placement_score.go` is retained for the evaluation file, all existing
   links remain valid).

Tests / exit criteria:

- Targeted root placement tests pass (existing 23 placement tests plus
  explain/drain callers), and `client/placement_test.go` passes.
- Byte-for-byte comparison of serialized decisions for the deterministic
  fixtures remains identical (existing JSON assertions are the guard).
- `scripts/check-lifecycle-docs-policy.sh --static-only` passes.
- No full conformance, no full suite, no unrelated files changed.

### 8.3 G8.3 — Extract pure deterministic engine to `internal/placement`

**Goal:** move the pure model/evaluator (v1, v2, v3) into a package with a
one-direction dependency graph: `package main` → `internal/placement` →
`sandman/client` + standard library.

Tasks:

1. Create `internal/placement` with the files in 8.1; move policy, model
   types, fixed-point/rational helpers, normalization, host analysis,
   constraints, factors, v2 prediction, v3 pure locality model, and
   `Evaluate` into it. Export the engine surface needed by root callers and
   `placement_explain.go` (policy version/schema constants, `Policy`,
   `Request`, `Host`, history/input types, `Evaluate`).
2. Keep `client.PlacementDecision` and all wire factor/candidate structs as
   the only persistence/API types; `Evaluate` returns
   `client.PlacementDecision`. Keep `placement_explain.go` validation in root
   (or move it only if a later batch owns client validation) and import engine
   constants for accepted policy versions.
3. Move pure pieces of `locality_cost.go` into
   `internal/placement/locality.go`; leave `(*daemon).placementObjectStoreHint`
   in root as an adapter returning the engine `ObjectStoreHint`. Keep all
   fail-closed/strict behavior and exact rational helper semantics.
4. Resolve the `capacity_forecast.go` private dependency by defining engine
   `historyPoint` and exact rational rounding with parity tests, or by
   extracting a tiny shared internal math package if reviewers prefer one
   implementation. Do not make `internal/placement` import `package main`.
5. Split the pure test cases from `placement_score_test.go`,
   `placement_v2_test.go`, and `locality_cost_test.go` into
   `internal/placement/*_test.go` (internal package tests where unexported
   decision codes/fixtures are needed). Keep daemon/registry/explain/API tests
   in `package main`: the registry/lease subtest in
   `TestPlacementScoreHardConstraintsAndOverridesWin`,
   `TestPlacementScoreRegistryCacheAndLease`,
   `TestPlacementExplainAcceptsStoredV2Decision`,
   `TestExplainPlacementV3LocalityPlanAndRefusal`, and the runtime/config
   hint tests use root host/job/HTTP helpers. Retain existing test names and
   behavior; preserve `TestPlacementScoreExample1HeterogeneousFleet`.
6. Update root production callers and tests:
   `capacity_history.go` (policy/history types and conversion),
   `capacity_forecast.go` (host snapshot still root), `placement_explain.go`
   (version constants), `runjob_orchestration.go`, `jobs.go`, `explain.go`,
   `worker_drain.go`, `quotas.go`, and integration tests. Keep `hostRegistry`
   methods in root and preserve lock scope, reservation atomicity, and
   idempotent release.
7. Qualification metadata: if `placement_score_test.go` moves, update its
   `path` and command (`./internal/placement`) in
   [`docs/qualification-registry.json`](../qualification-registry.json) and
   regenerate [`docs/qualification-matrix.json`](../qualification-matrix.json)
   and [`docs/contributing/qualification-matrix.md`](../contributing/qualification-matrix.md)
   with the repository generator; run registry/matrix checks. Keep the test
   function name unchanged when possible.

Tests / exit criteria:

- `go test` targeted at `./internal/placement`, root placement/explain/drain
  tests, `./client`, `./internal/cli` placement explain tests, and capacity
  history/forecast tests pass (use targeted `-run` selectors; do not run full
  conformance).
- No import cycle: `internal/placement` imports only `client` and stdlib;
  root imports both.
- Serialized v1/v2/v3 decisions and explain documents remain byte-identical
  for the existing deterministic fixtures; v1 shape has no locality field.
- `placement_score.go` no longer contains scoring/engine logic (if removed,
  update the three relative doc links and `worker_cache.go` comment in this
  batch).
- `scripts/check-lifecycle-docs-policy.sh --static-only` passes.

### 8.4 G8.4 — Integration seam cleanup, callers, tests, docs, and performance guards

**Goal:** land the final seam and remove any transitional aliases, then harden
compatibility and performance.

Tasks:

1. Finalize root file ownership: `placement_registry.go` for `hostRegistry`
   methods/leases, `placement_daemon.go` for daemon input/request/object-store
   adapters, `placement_explain.go` for HTTP/explain validation. Move
   `parsePlacementByteSize` to a shared utility used by quotas and placement;
   move `maxInt`/`maxInt64` to the utility home; remove transitional aliases
   and update every caller/test to use `placement.*`/`client.*`.
2. Update documentation and comments referencing moved files:
   [`docs/architecture/federated-execution-and-remote-trust.md`](../architecture/federated-execution-and-remote-trust.md)
   (two relative links plus one plain path reference to `placement_score.go`),
   [`worker_cache.go`](../../worker_cache.go) comment,
   [`docs/adr/0014-transfer-and-locality-decision.md`](../adr/0014-transfer-and-locality-decision.md),
   [`docs/operations/worker-placement.md`](../operations/worker-placement.md),
   [`docs/architecture/shared-object-storage-and-transfer.md`](../architecture/shared-object-storage-and-transfer.md),
   and qualification docs if test paths changed. Do not rewrite historical
   audit/archive content; only fix relative links that would fail the link
   checker.
3. Verify explain compatibility: stored v1/v2/v3 decisions accepted, legacy
   records return `placement_legacy_job`, unknown/malformed decisions return
   `placement_unknown`, redaction/determinism/API error codes unchanged, and
   client/CLI rendering unchanged. Ensure validation uses the single source of
   policy version constants.
4. Add deterministic microbenchmarks in `internal/placement` for v1/v2/v3
   evaluation with fixed host snapshots and known dimensions, reporting
   allocations; optionally benchmark registry snapshot under lock. Do not add
   a benchmark budget artifact unless it is intentionally wired into
   `scripts/benchmark-budgets/*`, `scripts/benchmarkbudgets/budget_test.go`,
   and benchmark documentation.
5. Run final targeted checks and record risks/residuals (fleet-scale
   performance still unmeasured; no new placement schema migration).

Tests / exit criteria:

- Targeted placement, explain, drain, capacity, client, and CLI tests pass;
  pure engine package tests pass; `go test -race` on the targeted root/package
  selectors if available.
- `scripts/check-lifecycle-docs-policy.sh --static-only` passes.
- `scripts/check-qualification-registry.sh` and qualification matrix check pass
  if metadata paths changed.
- No relative Markdown link in `docs/` or root docs is broken.
- Worktree contains only the intended refactor files; no generated cache or
  `__pycache__` residue.

## 9. Risks, ordering, and mitigation summary

| Risk | Affected batches | Mitigation |
| --- | --- | --- |
| Arithmetic/rounding drift (big-int half-up, rational comparisons, float display strings) | G8.2–G8.4 | Keep exact helpers unchanged; add table/parity tests; rely on v1/v2/v3 fixture JSON assertions and exact-value checks. |
| Determinism regression (map order, unsorted terms/inputs/unknown metrics, wall clock or lock-dependent time) | G8.2–G8.4 | Preserve explicit sorts/copies and frozen `at`; inspect every map-to-output path; compare serialized decisions under reversed host/input order. |
| Locking/reservation behavior change (lease ghost load, double release, reservation on rejected pin, race) | G8.3–G8.4 | Keep `hostRegistry.mu` scope and snapshot→evaluate→reserve atomicity; retain idempotent `releasePlacementLease`; run targeted drain/lease tests. |
| Import cycle / accidental dependency on `package main` | G8.3 | Keep `internal/placement` dependent only on `client` + stdlib; keep registry/daemon adapters in root; review `go list` imports. |
| Hidden helper coupling (`capacitySeriesPoint`, `capacityRatRoundHalfUp`, locality rational helpers) | G8.2–G8.3 | Inventory and move/define local equivalents; parity tests; do not import `package main` from internal package. |
| Persisted/API shape change (field names, omitempty, schema/policy versions, validation strictness) | G8.3–G8.4 | Keep `client/placement.go` as sole wire owner; do not add required fields; preserve accepted v1/v2/v3 and legacy/error behavior; run client/explain/API tests. |
| Qualification metadata mismatch | G8.3–G8.4 | Update `docs/qualification-registry.json` and regenerate matrix atomically when test paths move; retain test name. |
| Broken doc links / terminology guard | G8.3–G8.4 | Update the two `placement_score.go` links, the plain path reference, and moved test-file references; keep audit/archive exemptions intact; run `check-markdown-links.sh` and lifecycle docs policy. |
| Performance regression (extra copies/allocations, lock hold time, v2 history scan) | G8.3–G8.4 | Avoid extra per-poll copies; keep pure engine allocation-light; add fixed-snapshot microbenchmarks; do not move scoring outside registry lock in this refactor. |
| Scope creep into capacity forecasting, federation, or transport | G8.2–G8.4 | Keep `internal/federation` placement separate (`federation-placement-v1`); do not change capacity math or transport; only the two private shared helpers need explicit boundary treatment. |

Proposed order is **G8.2 → G8.3 → G8.4**. G8.2 is a low-risk readability
batch that makes G8.3's package extraction mechanical. G8.3 is the single
behavior-sensitive move and must include the v3 locality model because
`EvaluatePlacement` invokes it directly and `locality_cost.go` depends on
placement-internal analysis/types; deferring v3 would force temporary exported
bridges and a second risky seam change. G8.4 is cleanup/hardening once the
package boundary is proven by tests.

## 10. Residuals and open decisions for G8.2–G8.4 owners

- Decide whether `internal/placement` rounding parity is achieved by
  engine-local helpers or a tiny shared internal rational package; either way
  `capacity_forecast.go` behavior must not change and both paths need parity
  tests.
- Decide whether `validatePlacementExplainDecision` stays in root
  `placement_explain.go` (recommended, since it validates persisted/API
  records) or moves to `client`/`internal/placement`; if it moves, preserve
  exact error strings, accepted versions, and permissive additive-field
  behavior.
- Decide whether registry integration should later become a separate
  scheduler type instead of methods on `hostRegistry`; this report keeps it in
  `package main` to avoid changing lease/lock semantics in G8.2–G8.4.
- Placement performance remains unmeasured at fleet scale after this refactor
  unless G8.4 explicitly adds and runs microbenchmarks; results should be
  recorded as synthetic/whole-function measurements, never as fleet-scale
  latency evidence.

## 11. Verification performed for this report

- Inspected the target file, adjacent placement files, wire models, callers,
  tests, qualification metadata, scripts, and documentation references listed
  above.
- Ran `scripts/check-lifecycle-docs-policy.sh --static-only` and the internal
  Markdown link/anchor guard after writing this report; checked that no
  `__pycache__` residue was produced. No code, tests, or other documents were
  modified.
