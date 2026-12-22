# ADR 0017: Durable publication delivery, recovery ledgers, and derived indexes

- Status: Accepted
- Date: 2026-12-22
- Scope: Revision publication, downstream job fan-out, durable trigger
  accounting, recovery reconciliation, and bounded query/recovery indexing.
- Related: [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (frozen bindings and replay identity), [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (execution plan and side-effect policy), [correctness invariants](../architecture/correctness-invariants.md)
  (publication order, failure propagation, recovery expectations, and
  durability guarantees), [recovery indexes](../operations/recovery-indexes.md),
  [architecture: runJob boundary](../architecture/architecture-runjob.md),
  [state ownership](../operations/state-ownership.md).

## Context

Revisions reach branches through several producers: commit finish, pipeline
output, spout cycles, size-trigger snapshots, git ingestion, cron, and
statistics commits. A downstream pipeline job, a trigger commit, or a repaired
index must survive a crash between any two durable writes. A process that
scans every historical job or delivery on each restart makes recovery and
health queries grow without bound as history grows.

The decision is therefore split into three parts: one durable publication
sequence, durable ledgers for trigger accounting and delivery fan-out, and
derived acceleration state that can always be rebuilt from authoritative
records.

## Decision

### 1. One publication sequence and per-subscriber delivery ledger

Every producer uses one publication primitive and one durable order:

1. Fill the open commit. A write or prepare failure leaves the commit open and
   creates no delivery intent.
2. Persist a delivery intent keyed by `(repo, branch, commit id)` in
   `pending` state.
3. Finish the commit: stamp provenance, save the commit record, and advance the
   branch ref with the expected-head compare-and-swap.
4. Consume the delivery: for each due subscriber, persist that subscriber's
   downstream job record before marking the subscriber `delivered` in the
   delivery's per-subscriber ledger.

The ledger records `pending`, `delivered`, `failed`, and `skipped` outcomes
with attempts, job id, last error, reason, and retry metadata. A failed
subscriber persistence records `failed` and keeps the delivery unresolved;
other subscribers may still complete. A delivery becomes `delivered` only
after every recorded subscriber is resolved. Reconciliation retries only
unresolved or failed subscribers, skips delivered or skipped subscribers, and
merges durable job records carrying the delivery key when a crash landed
between job save and ledger update. Re-finishing an already delivered revision
is refused or reported as already delivered and never replays the wave.

A subscriber that is a stopped or removed pipeline, or a duplicate pairing,
converges to an explicit `skipped` outcome without creating a job.

### 2. Durable trigger accounting

Size-trigger state uses one atomic version-2 ledger per trigger and input,
holding accumulated bytes, pending threshold-unit debits, and processed
publication identities keyed by `(repo, branch, commit)`. A delta and its
replay acknowledgement commit in one atomic transition; a pending trigger
delivery is journaled before the debit. Recovery recognizes an already
published unit without double-debiting or double-publishing. A failed firing
restores its unit and keeps the pending record; a write failure does not debit.
A single oversized source revision fires once per completed threshold unit,
and each snapshot publishes the accumulated source view by reference.

Legacy bare or version-less ledgers and replay-window sidecar files migrate
once to version 2 and are removed.

### 3. Serialized publication locking

Publication acquires locks in one order: the per-commit lock for an open
commit, the per-output-repository lock only when the publication requests it,
the per-`(repo, branch)` lock for every publication, and the store write mutex
inside store calls. The repository and branch locks cover fill, prepare,
delivery intent, and finalization and are released before post-publication
hooks and delivery consumption.

Independent repositories and branches therefore proceed concurrently while a
slow publication is in flight; publications of one branch serialize; two
publications of the same open commit produce one winner and the loser observes
the finished or delivered state. Post-publication hooks may synchronously
re-enter the same branch without deadlock. Managed pipeline outputs may
re-parent onto the current head and retry a stale-head refusal a bounded number
of times; ordinary writers get an explicit stale-head refusal and are never
silently merged.

### 4. Derived indexes, checkpoints, and compaction are not authority

Authoritative delivery state remains one record per key. The unresolved
delivery index, orphan recovery checkpoint, job query index, and reverse
provenance projection are derived acceleration state: missing, corrupt,
wrong-version, or inconsistent derived files rebuild deterministically from
live authoritative records without losing pending work. An index write failure
never fails an authoritative record write.

Terminal delivery compaction writes a minimal acknowledgement tombstone with
the same key and terminal identity before removing the live record minus its
subscriber retry ledger. Compaction selects only terminal records strictly
before a nonzero cutoff; pending, delivering, or retryable records are never
compacted, and trigger compaction retains a recent processed-identity floor
plus every unresolved or pending identity.

Recovery, health, metrics, job listing, and retention operate on the bounded
outstanding set plus indexes rather than scanning all history. Indexes,
checkpoints, and tombstones never replace job records, manifests, input
bindings, delivery recovery records, or retarget/replay identity.

### 5. Transaction staging and journaled rollback

Staging, finish, and abort of a metadata transaction share one per-transaction
lifecycle lock. Operation sequence allocation and the atomic operation write
occur under that lock, so an accepted staging racing a finish is either applied
or refused because the transaction no longer exists.

Finish validates and conflict-checks every operation up front, then applies
under a durable journal. A failed or interrupted apply rolls back in reverse
order and is retried from the same journal; at most one new job or commit per
applied pipeline is scheduled after finish. The transaction manager is
daemon-local metadata coordination, not a general MVCC store or distributed
transaction manager.

## Consequences

- Restart recovery is idempotent for deliveries, subscriber fan-out, triggers,
  retargets, transactions, and managed output publication. Repeated recovery
  produces no duplicate job and no duplicate trigger commit.
- Recovery, health, and listing cost is proportional to outstanding work and
  bounded indexes, not to total historical records.
- Compaction permanently drops the per-subscriber retry ledger for old
  terminal records; operators can adjust delivery retention or disable
  automatic compaction, but cannot compact unresolved work.
- Exactly-once delivery covers the daemon's downstream job and trigger
  acknowledgement. It does not cover external side effects inside a
  transform, and there is no cross-daemon or cross-repository atomic delivery
  transaction.
- Corrupt authoritative records are never repaired by an index rebuild;
  derived indexes self-heal, authoritative state requires an explicit
  recovery procedure.

## Alternatives considered

- **Scan all durable history during reconciliation, health, or listing.**
  Rejected because cost grows with retained history and makes recovery
  dependent on store size rather than outstanding work.
- **Mark a subscriber delivered before persisting its job.** Rejected because a
  crash between the two writes loses the downstream job permanently.
- **Treat the unresolved index, orphan checkpoint, or compacted tombstone as
  authoritative.** Rejected because any lost or torn acceleration file would
  then change delivery identity or recovery outcome.
- **Compact terminal records without a recent floor or unresolved guard.**
  Rejected because a later redelivery or retarget could then bypass
  idempotency or double-apply a trigger debit.
- **Use in-memory locks or best-effort ledger updates as the durability
  mechanism.** Rejected because restart and concurrent publication must
  converge to one outcome.

## Related contracts

- [Correctness invariants](../architecture/correctness-invariants.md): branch expected-head
  conflict, failure propagation, publication and delivery order, recovery
  expectations, durable trigger accounting, scoped publication locking, and
  bounded publication/recovery indexes.
- [Recovery indexes](../operations/recovery-indexes.md): rebuild, self-heal, compaction,
  and retention behavior for derived state.
- [State ownership](../operations/state-ownership.md): authoritative versus rebuildable
  roots, backup/restore roles, and retention owners.
- [Architecture: runJob boundary](../architecture/architecture-runjob.md): settlement and
  publication ownership for one job.
