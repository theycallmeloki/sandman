# ADR 0018: Crash-consistent metadata, migrations, backups, and resumable operations

- Status: Accepted
- Date: 2026-12-22
- Scope: On-disk metadata durability, schema migrations, transaction journals,
  backup verification and restore, and idempotent completion of resumable
  writes after failure.
- Related: [`0004-dataset-promotion.md`](0004-dataset-promotion.md)
  (durable promotion records and idempotent apply), [correctness invariants](../architecture/correctness-invariants.md)
  (transactions, backup completeness, recovery expectations), [migrations](../operations/migrations.md),
  [backup](../operations/backup.md), [upgrade and recovery](../operations/upgrade-recovery.md),
  [state ownership](../operations/state-ownership.md),
  [streaming transfer](../contributing/streaming-transfer.md),
  [compatibility](../reference/compatibility.md).

## Context

The control plane stores authoritative state as plain records and a
content-addressed object store under the state directory. A daemon can crash
or lose a response between any two writes; operators upgrade, back up, and
restore state independently of running jobs; and resumable uploads can fail
after bytes have moved but before the commit or acknowledgement is durable.
Treating any of those boundaries as best-effort produces partial records,
duplicate jobs, dangling references, or backups that verify yet restore a
broken graph.

The decisions below make each durability boundary explicit and require
recovery to reconcile from durable records rather than guess.

## Decision

### 1. Records are written atomically and mutations are journaled

- Records are rewritten atomically: same-directory temporary file, `fsync`,
  rename, and directory sync. No partially written record is ever
  authoritative.
- Metadata transactions stage, finish, and abort under one per-transaction
  lifecycle lock. Finish validates and conflict-checks all operations up
  front, applies under a durable journal, rolls back in reverse order on
  failure, and retries from the same journal after restart. At most one new
  job or commit per applied pipeline is scheduled after finish.
- A server-owned deployment/apply operation persists a durable transaction
  outcome discoverable by transaction id or idempotency key. A retry with the
  same key returns the recorded outcome and never repeats the mutation; a
  definite rejection rolls back created resources; reuse of a key for a
  different request is refused.

### 2. Schema migration is an ordered, resumable, refusal-safe runner

- `<state>/metadata/versions.json` is the schema-version registry for each
  persisted metadata family. `<state>/metadata/migration.json` is only a
  crash-recovery hint, never authority.
- A family migration step executes as: write the in-progress journal, rewrite
  each affected record atomically and idempotently, commit the new family
  version to the registry, then remove the journal. A crash before the
  registry commit replays the idempotent step; a crash after the registry
  commit leaves only a stale journal that startup clears; a corrupt journal is
  cleared and cannot skip a planned step.
- A failed migration aborts startup with the error and leaves the journal and
  last committed registry version for diagnosis. The daemon does not serve
  partially migrated state.
- A newer registry format, unknown family with a positive version, family
  version above this binary's supported version, missing contiguous migration
  path, or corrupt registry is refused explicitly without writing state.
- Migrations preserve unknown raw fields where documented and never rewrite
  secret values. Record-level `schemaVersion` checks apply in addition to the
  family registry.
- Historical backfills of newly introduced evidence are not startup work.
  They are bounded, resumable, cursor-driven operator passes; repeating a
  completed pass is a no-op, and insufficient evidence records explicit
  uncertainty rather than fabricated completeness.

### 3. Backups capture a consistent inventory and verify before publishing

- A backup contains the complete authoritative state inventory declared by the
  central state registry, a versioned manifest listing every regular file's
  path, size, and SHA-256, and the captured state and excluded-root metadata.
  Secrets and temporary scratch are excluded.
- Capture uses an ordered snapshot barrier: metadata roots are captured first,
  then the store-locked repositories and tags tree once under the store write
  lock. A finished job record therefore references output commits, input
  commits, refs, parent chain, and content-addressed blobs present in the same
  archive; commits landing after the metadata barrier appear only as benign
  extra or open revisions.
- Backup verification checks format, version, complete inventory, entry
  checksums, missing/duplicate/unexpected/truncated content, and then semantic
  references. Semantic verification refuses dangling job, repository,
  pipeline, delivery, transaction, backfill, promotion, assessment, quality,
  disposition, or quarantine references and names archive-relative paths and
  references without exposing contents.
- A scheduled backup verifies the landed temporary archive before atomic
  rename and publishes no artifact on verification failure.
- Restore is an offline operator procedure: stop the daemon, verify the
  archive, extract into the state directory, and start the current binary so
  startup migrations and recovery run. Restore is not a live hot restore and
  the archive is not a single atomic snapshot of unrelated directories.
- Backups include the migration registry, so restoring a current backup into
  an older framework binary is refused by the version guard. The supported
  rollback uses a verified pre-upgrade backup.

### 4. Resumable upload completion is driven by a durable operation id

- Each resumable upload session carries a durable completion operation id.
  Completion persists a prepared intent before moving staged bytes into the
  content-addressed store or appending a commit record, and the commit
  operation records the same id.
- The commit operation is the authority for whether completion applied;
  session metadata is the acknowledgement copied from it.
- Reconciliation classifies completion as `never-applied`, `prepared`,
  `applied`, or `unacknowledged` and retries or reports idempotently across
  restart, lost response, crash after content move and before commit save, and
  crash after commit save and before session acknowledgement. Repeated
  complete never appends a second commit operation or duplicate bytes.
- Verification mismatch fails the request, removes staged files, and commits
  nothing. Temporary upload session metadata and parts are not backup state.

## Consequences

- Every durability boundary has a named recovery path: atomic record rewrite,
  journaled transaction replay or rollback, deterministic migration replay,
  verified backup/restore, and durable completion-operation reconciliation.
- Operators cannot skip verification on the scheduled backup path, and a
  backup that verifies structurally still fails semantic reference
  verification when it would restore a dangling graph.
- Startup can require migration before serving and refuses newer or
  unimplemented state instead of downgrading or best-effort decoding.
- Restore remains offline and point-in-time; workers, containers, external
  storage, and in-flight external transform effects are not recovered by a
  backup.
- Backfill and repair are explicit operator actions with bounded work per
  call, not automatic startup scans.

## Alternatives considered

- **Best-effort record writes or migration on read.** Rejected because a torn
  file can become authoritative and read paths cannot safely rewrite state.
- **Hot restore or verifying only termination/checksum, not references.**
  Rejected because an archive can be internally intact while restoring a job
  whose output commit or blobs are missing.
- **Rewrite the registry to recover from a downgrade refusal.** Rejected
  because the older binary does not understand newer records; restore a
  pre-upgrade backup instead.
- **Create a new upload session after a persistence 500.** Rejected because
  the original completion may already have appended a commit operation; the
  completion operation id is the idempotency authority.
- **Run legacy backfills synchronously at startup.** Rejected because startup
  time and memory then depend on total repository history and an interrupted
  pass has no bounded resume point.

## Related contracts

- [Correctness invariants](../architecture/correctness-invariants.md): transaction parity
  and serialization, backup/restore completeness, recovery expectations,
  resumable upload completion, and publication reconciliation.
- [Migrations](../operations/migrations.md): registry format, family table, runner
  semantics, refusal rules, and upgrade procedure.
- [Backup](../operations/backup.md): scheduled backups, verification, retention, and
  alerts.
- [Upgrade and recovery](../operations/upgrade-recovery.md): operator cutover, interrupted
  migration handling, and rollback constraints.
- [Streaming transfer](../contributing/streaming-transfer.md): resumable upload recovery
  and integrity rules.
- [State ownership](../operations/state-ownership.md): authoritative inventory and
  backup/restore classification for every root.
