# ADR 0020: Historical execution isolation and managed side-effect boundaries

- Status: Accepted
- Date: 2026-12-22
- Scope: Replay, failed-only replay, historical backfill, immutable execution
  plans, frozen per-leaf bindings, and the boundary between Sandman-managed
  side effects and external effects of user transforms.
- Related: [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (bindings, retarget identity, exact replay, manifests), [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (immutable plan and mode defaults), [correctness invariants](../architecture/correctness-invariants.md),
  [reproduce and replay](../guides/reproduce-replay.md), [backfill](../guides/backfill.md),
  [workflow invariants](../contributing/workflow-invariants.md),
  [state ownership](../operations/state-ownership.md).

## Context

Historical execution is not a live pipeline run. A replay reproduces a
terminal job, failed-only replay reproduces only selected failures while
carrying prior successful datum outputs, and a backfill processes an old or
explicit input set. If any of these modes re-read a current branch head, use
the live pipeline version or image tag, share live egress or dedup state, or
propagate downstream, it silently changes the historical result and can mutate
live pipeline state at the same time. Conversely, Sandman cannot control
external systems written by a transform command; claiming otherwise would make
history isolation a false safety promise.

## Decision

### 1. Historical modes have an explicit, immutable side-effect policy

Every execution plan records its mode, pipeline version and spec commit, image
identity, complete input bindings, cache policy, output branch, side-effect
policy, resources, and redacted transform intent. The plan is fixed before
dispatch and shared by dispatch, restart recovery, and settlement.

`replay`, `failed-only`, and `backfill` are historical modes:

- Every Sandman-managed live side effect is disabled by default: live egress,
  statistics updates, downstream propagation, shared dedup mutation, and live
  pipeline state/health mutation.
- The mode uses an isolated cache namespace and an isolated output branch:
  replay publishes to the linked `replay-<original-job-id>` branch, manual
  replay outputs do not propagate, and backfill publishes only to its required
  isolated destination branch distinct from the normal output branch.
- Side-effect policy is persisted on requests, jobs, and manifests, and
  dispatch/settlement validate it; a mismatch is an explicit error rather than
  a silent fallback to live behavior.
- A historical execution never reads, clears, or writes live egress, stats,
  shared dedup state, or live pipeline state.

### 2. Inputs and execution identity are frozen, not rediscovered

- Input bindings are fixed once at durable job-request creation for every
  repo-scoped input leaf, including nested cross, join, group, and union
  leaves. Dispatch, queue wait, restart, retry, and replay load bound commit
  ids and never re-resolve branch heads. An initially empty side stays empty
  and contributes no datums.
- Backfill freezes the complete execution plan at acceptance, including
  pipeline version, spec commit, image digest, bindings, side-effect policy,
  and resources. A pipeline update or daemon restart after acceptance does not
  change a queued or running backfill's plan.
- Replay uses the original job's recorded bindings, recorded pipeline version
  (archived immutable version authoritative), recorded transform snapshot, and
  pinned image digest. A missing archived version, missing or invalid digest,
  or unreconstructable binding fails explicitly; there is no fallback to
  current definitions, current heads, or the latest tag digest.
- Failed-only replay carries the original job's immutable per-datum output
  references after validating execution identity. Legacy records without
  durable per-datum evidence report carried datums as unreplayable instead of
  reading current dedup state or guessing.
- Backfill input policy is limited to `original` and `explicit`; reserved
  policy names that are not implemented are rejected rather than approximated.
- Branch retarget identity is the watched repository/branch plus immutable
  commit id, never the commit record's origin branch. Replay reconstructs a
  retargeted input from recorded watched bindings; a current-pipeline rerun
  maps explicit commits into the current declaration and rejects a retarget
  that falls outside it.

### 3. Managed side effects are isolated; transform external effects are not

- Sandman isolates only the side effects it manages: output branches, egress
  records, statistics, dedup, downstream propagation, pipeline state and
  health, and publication delivery.
- User transform commands are not sandboxed for external writes. A transform
  can write to an external service or mutate shared external state outside
  Sandman's view. Historical execution therefore requires operator review of
  transform safety and idempotence before relying on replay or backfill for
  side-effecting transforms.
- A timeout or cancellation makes Sandman's own settlement and publication
  deterministic, but cannot retroactively stop an external side effect already
  started by a transform.

## Consequences

- Replaying or backfilling cannot silently change a live branch, live egress,
  live dedup state, or downstream pipeline state.
- A historical execution either uses the exact recorded plan and evidence or
  fails explicitly; callers cannot accidentally obtain a "close enough" result
  by falling back to current state.
- Operators must keep immutable pipeline versions and reachable bound
  revisions if they intend to replay historical jobs; retention protects
  referenced evidence, but deleted evidence remains explicit unavailability.
- Backfills with unresolved multi-input pairing are rejected at plan or
  acceptance rather than succeeding with zero datums.
- External transform side effects remain outside the guarantee in all modes;
  historical isolation is a control-plane invariant, not a general side-effect
  sandbox.

## Alternatives considered

- **Resolve branch heads at dispatch or first execution.** Rejected because a
  queued job would drift with branch movement and replay could not reproduce
  what actually ran.
- **Use live dedup, egress, stats, and propagation for historical runs.**
  Rejected because it mutates live state and makes failed-only replay depend on
  mutable current outputs.
- **Fall back to the current pipeline definition or latest image digest when
  historical evidence is missing.** Rejected because the resulting execution
  is not the recorded one; explicit failure is required.
- **Treat unresolved inputs as a zero-datum success.** Rejected because an
  unresolved cross/join/union pairing is an incomplete request, not legitimate
  empty data.
- **Claim transform external writes are sandboxed or intercepted.** Rejected
  because Sandman has no control over external systems reached by container
  commands; the limitation is part of the public contract.

## Related contracts

- [Correctness invariants](../architecture/correctness-invariants.md): exact input-set
  semantics, failure propagation, historical execution isolation, frozen plans,
  and managed output commit behavior.
- [Reproduce and replay](../guides/reproduce-replay.md): replay modes, failed-only
  evidence, and transform external-write warning.
- [Backfill](../guides/backfill.md): accepted input policies, frozen plans, progress,
  and cancellation.
- [Workflow invariants](../contributing/workflow-invariants.md): cross-feature invariants
  for replay, backfill, cache, watch, and promotion.
- [ADR 0001](0001-input-binding-late-binding-replay.md) and
  [ADR 0002](0002-immutable-execution-plan.md): binding and plan contracts.
