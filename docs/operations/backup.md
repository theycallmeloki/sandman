# Scheduled backups, retention, and verification

Status: Stable — current scheduled backup, verification, retention, and restore contract.

Sandman can schedule the existing control-plane backup subsystem to run
inside the daemon, verify each archive before publishing it, retain a
bounded number of local archives, and report failures/status through the API,
CLI, durable run state, and the mutation audit trail. The backup format and
secrets exclusion contract are unchanged: see
[state-ownership.md](state-ownership.md) and
[runbook-operations.md](runbook-operations.md) for the archive manifest and
manual restore procedure. Backup-before-upgrade and restore rollback
boundaries are in [upgrade-recovery.md](upgrade-recovery.md); the supported
release window and backup/upgrade recovery compatibility are in
[upgrade-compatibility.md](upgrade-compatibility.md).

The opt-in shared mirror configuration and resumable migration journal under
the `objectstore` root are backed up as small operator state; external mirror
contents are never included in a backup and never imported on restore. The
local CAS remains the authority, and an interrupted mirror migration resumes
from the restored journal (see [shared-object-storage.md](shared-object-storage.md)).

## Configuration

Schedule state lives under `<state>/backups/` (declared as the `backups`
state-ownership root):

- `config.json` — validated schedule configuration (`0600` file, `0700` dir).
- `state.json` — durable next-run/last-run/verification/failure state and a
  bounded history of the 20 most recent runs. Corrupt or unknown-version
  observation state is logged and safely reset; a corrupt config disables
  scheduling and returns an explicit error until repaired by a valid PUT.
- `sandman-backup-<timestamp>.tar.gz` — retained local scheduled archives
  (`0600`). These archives are excluded from backup captures so a scheduled
  archive never recursively embeds previous archives; `config.json` and
  `state.json` are included.

Configuration fields (JSON):

| Field | Meaning | Validation |
|---|---|---|
| `enabled` | run backups on schedule | boolean |
| `interval` | time between scheduled runs (Go duration) | positive, at least `1ms` |
| `retentionCount` | maximum scheduled archives to keep | `1..1000` |
| `retentionAge` | maximum age of scheduled archives (Go duration) | positive |
| `maxTotalBytes` | retained scheduled-artifact byte cap; `0` disables the cap | `0..1099511627776` |
| `verify` | run the archive verifier before publishing | boolean (default `true`) |

Defaults: `interval=24h`, `retentionCount=7`, `retentionAge=720h`,
`maxTotalBytes=10737418240` (10 GiB), `verify=true`, `enabled=false`.
Validation is strict and rejects invalid values instead of clamping them;
the API rejects unknown JSON fields and trailing data.

## API

Route registration lives in `api_backup_schedule.go`; parent wiring calls
`d.registerBackupScheduleRoutes(mux)` from `daemon.apiHandler()`.

- `GET /api/v1/backup/schedule` and `GET /api/v1/backup/schedule/status` —
  return `schemaVersion`, config, `running`, `nextRunAt`, last run/success/
  failure/verification fields, `consecutiveFailures`, recent `runs`, retained
  `artifacts`, and the current `alert`. Artifact entries carry basenames and
  sizes only; host-private paths and secret values never appear.
- `PUT /api/v1/backup/schedule` — strict-decode and validate the full config,
  persist atomically, update `nextRunAt` idempotently, and wake/start the
  scheduler when enabled. Repeating the same enabled config does not postpone
  an existing future `nextRunAt`.
- `POST /api/v1/backup/schedule/run` — run a backup immediately and wait for
  the result (HTTP 200 with `status: success|failed`, verification result,
  artifact basename/bytes, pruned count, failure code/reason). A concurrent
  run is rejected with HTTP 409 `backup already in progress`; only one backup
  run executes at a time (manual or scheduled).

Both mutating routes pass through `d.instrument` and the standard value-free
audit trail (`audit/mutations.jsonl`); scheduled runs append the same kind of
audit record (`backup.schedule.run`) with a scheduler source and no bodies,
paths, or secrets.

## CLI

Command registration lives in `internal/cli/backup_schedule.go`; parent wiring
adds `newBackupScheduleCmd()` to `dataPlaneCommands()` in
`internal/cli/cli.go`.

```sh
sandman backup-schedule status [--json]
sandman backup-schedule set --enabled --interval 24h \
  --retention-count 7 --retention-age 720h \
  --max-total-bytes 10737418240 --verify=true [--json]
sandman backup-schedule set --disabled
sandman backup-schedule run-now [--json]
```

Unspecified `set` options preserve the daemon's current configuration while
changed flags are applied; invalid flags fail locally before contacting the
daemon. Failed `run-now` results are rendered (JSON or human) and exit
nonzero. JSON output follows the shared versioned document/error-envelope
contracts with secret redaction.

## Scheduling, restart, and concurrency

The scheduler starts idempotently from the daemon's startup path: parent
wiring adds `d.startBackupScheduler()` in `daemon.go` (`cmdDaemon`) right
after `d.startJobRetention()`. API updates wake the existing loop rather
than creating a second timer. `nextRunAt` is persisted:

- A configured enabled schedule with no previous run starts one interval
  after configuration (or after startup initialization).
- A successful/failed run sets `nextRunAt` to finish time + interval.
- A restart uses the persisted future `nextRunAt` and does not duplicate a
  run; a restart after the due time resumes with exactly one run and then
  schedules the next interval.
- A manual `run-now` also advances `nextRunAt`, so a scheduled tick does not
  immediately repeat the backup.

A per-daemon single-run guard serializes manual and scheduled runs. A
concurrent manual call gets 409; a scheduled tick that finds a manual run in
progress waits for completion/wake and never overlaps. The guard is in-memory
per daemon; archives are written to an excluded `.tmp-backup-*` file and
atomically renamed only after verification.

## Verification and failure reporting

With `verify=true` (default), the scheduled run writes the complete backup
stream (same registry-driven roots/exclusions/manifest as `GET
/api/v1/backup`), closes the gzip trailer, runs `internal/backup.Verify` on
the landed temp file, and only then atomically renames it to
`backups/sandman-backup-<timestamp>.tar.gz`, prunes old artifacts, and records
the health last-successful-backup timestamp. A verification failure removes
the temp archive, publishes no artifact, does not advance the health
last-success timestamp, increments `consecutiveFailures`, and records
`failureCode=verification_failed` with a sanitized verifier diagnostic (no
state-directory paths or secret values). With `verify=false` the run reports
`verification=disabled` explicitly.

Failure state is durable across restarts and exposed in status:

- `lastRunStatus`, `lastFailureAt`, `lastFailureCode`, `lastFailureReason`,
  `lastVerification`, `consecutiveFailures`;
- an embedded alert (`code=backup_schedule`, `owner=data-on-call`,
  `runbook=docs/operations/backup.md#alerts`) with status `healthy`, `unknown` (enabled
  but no run yet), `warning` (one consecutive failure), or `critical`
  (two or more consecutive failures). A successful run resets the alert while
  retaining the most recent failure history in `runs[]`.

### Alerts

**Alert code:** `backup_schedule` (owned by `data-on-call`)

**Symptom.** The most recent scheduled/manual backup run failed, or the
schedule has not yet completed a run while enabled. Reasons/codes are fixed
or verified archive diagnostics only — no secret values or host paths.

**Check.**
1. `GET /api/v1/backup/schedule/status` or `sandman backup-schedule status`
   for `lastRunStatus`, `lastFailureCode`, `lastVerification`,
   `consecutiveFailures`, retained `artifacts`, and `nextRunAt`.
2. For `verification_failed`, inspect the daemon log and confirm the state
   filesystem has space/inodes and no concurrent external modification.
   Failed archives are discarded, never published.
3. For `backup_write_failed`/`backup_publish_failed`, check state-dir
   permissions (the daemon needs `0700`-writable `backups/`), filesystem
   capacity/inodes, and disk health.
4. For `config_invalid`, repair with `sandman backup-schedule set ...` using
   valid values (a corrupt config fails closed with a generic error and
   disables scheduling).

**Remediation.**
- Fix the underlying condition, then run
  `sandman backup-schedule run-now` (or wait for the next interval) and
  confirm `status=success`, `verification=passed`, the alert returns healthy,
  and a retained archive appears under `backups/`.
- Independently verify an archive with `sandman backup verify <path>` before
  relying on it for restore; copy verified archives off-host as needed
  (local scheduled retention never replaces off-host copies).
- Do not delete `backups/config.json`, `backups/state.json`, or other
  authoritative state to clear an alert; recover artifacts through a run.

## Retention safety limits

Per-root retention declarations, including the `backups` root, are in
[state-ownership.md](state-ownership.md).

Retention runs after each successful publish and only considers regular
files in `<state>/backups/` whose basenames match
`sandman-backup-*.tar.gz`. Config, state, operator notes, and temp files are
never eligible. Selection is deterministic (newest first, name tie-break):

1. the newest scheduled artifact is always preserved (even if it alone
   exceeds `maxTotalBytes`);
2. artifacts beyond `retentionCount` or older than `retentionAge` are removed
   (config/state are never pruned);
3. after applying count/age, oldest kept artifacts are removed while total
   bytes exceed `maxTotalBytes` (when non-zero), still preserving the newest.

Deletion uses single-file removal inside `backups/` only (no recursive
delete) and the just-produced artifact is explicitly protected. Retention
failures are logged and never turn a successfully verified backup into a
failed run.

## Restore drill

Per-root restore behavior and excluded roots are declared in
[state-ownership.md](state-ownership.md).

`restore-drill` verifies an archive and test-restores it into an isolated
directory without reading or modifying live daemon state:

```sh
sandman backup restore-drill backups/sandman-backup-20261218-120000.tar.gz [--json]
 sandman backup restore-drill archive.tar.gz --target /var/tmp/restore-check --json
 sandman backup restore-drill archive.tar.gz --keep
 sandman backup restore-drill archive.tar.gz --deep --json
 ```

The drill performs the same manifest/state-inventory/checksum verification as
`backup verify`, then safely extracts regular files into a fresh empty target
(rejecting absolute paths, traversal segments, links/devices, and unsupported
tar entry types). It refuses a non-empty `--target` so an operator cannot
accidentally restore over live state. After extraction it validates critical
JSON records (`metadata/*.json`, job records, backup config/state) and reports
entry/byte counts, restored file count, record-check counts, invalid record
paths (relative archive paths only, never contents), duration, and status.

The default extraction directory is a temporary directory removed after a
successful or failed drill unless `--keep` is set. An explicit `--target` is
preserved on success and cleaned of partial extraction output on failure; it
must not exist or must be empty. `--skip-record-check` skips only the JSON
record validation, never archive verification. On failure the CLI emits the
standard structured error envelope and exits nonzero; `--json` success emits
the schema-version-1 drill result document. Drill results also report
 `semanticChecked`, `semanticAllowances`, and on failure `semanticIssues`
 (codes, archive-relative paths, and references — never contents).

`--deep` additionally runs the bounded logical consistency verifier from
[deep-check.md](deep-check.md) against the restored state; it adds
`deepCheck` (and `deepRequested`) to the drill result and fails with the
structured `consistency_failed` error on any logical finding. `--deep`
combines with `--skip-record-check`; archive checksum and semantic checks
still run.

Producer dispositions under `dispositions/` are restored byte-for-byte as
sealed authoritative records. A disposition whose producing job record was
deleted is valid (the job is optional); a present record must pass strict
schema/id/subject/hash validation and its output/input commit references must
resolve. Restore never fabricates a disposition: an archive with a managed
output commit but no disposition restores fail-closed (`--deep` reports
`missing_producer_disposition`; promotion stays blocked) until bounded
`sandman dispositions backfill` or a verified restore supplies evidence. A
newer disposition schema/format or corrupt record is never downgraded or
rewritten. Full reset wipes the root together with the rest of state and
aborts on corrupt disposition JSON; per-root ownership, retention, GC, and
reset rules are in [state-ownership.md](state-ownership.md) and the permanent
contract in
[correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention).

## Consistent backup snapshots

A backup is captured with a **reference-before-target ordered barrier**
(`snapshot.model = ordered-capture-v1`, recorded in `manifest.json`):

1. All metadata roots from the state-ownership registry are captured first
   (jobs, pipelines, dedup, logs, spout, triggers, transactions, deliveries,
   promotions, journal, audit, recovery, health, artifacts, backfills,
   metadata, backups, quotas, notifications, diskpressure), using atomic
   per-file reads and the registry's exclusion rules (`jobs/*/secrets`,
   scheduled archives, temp files).
2. The store-locked repos/tags tree is captured last, once, under the store
   write lock.
3. The versioned manifest records the declared state inventory, exclusions,
   SHA-256 for every regular file, and the snapshot order.

Why this is consistent without a daemon-wide lock for the whole archive:
every writer persists an immutable commit record (and starts an output
commit) before writing the job/pipeline/delivery/backfill/promotion/journal
metadata that names its commit id. Capturing metadata first and the store
last therefore guarantees that any metadata record observed in the archive
has its commits, parent chain, refs, and CAS blobs captured in the same
archive. A job or commit that lands after the metadata barrier appears in
the later repo capture as a harmless extra/open revision; it can never
produce a job record whose output commit is missing from the repo capture
(the C3 audit skew). The store write lock is held only for the repos/tags
copy, not across the metadata roots or the whole archive.

Design options considered:

- **Short metadata barrier (chosen)** — capture metadata roots first and
  repos/tags last under the existing store write lock. Writers already
  persist references before targets; no new daemon-wide lock or journal
  format is needed, and post-barrier repo writes are benign extra commits.
  Cost: metadata capture is lock-free; the store lock covers only the
  repos/tags serialization.
- **Immutable metadata generations** — write every job/pipeline record into
  a new generation directory and publish a generation pointer. Stronger
  all-metadata atomicity, but requires coordinated changes in every writer
  and doubles metadata disk churn/retention.
- **Checkpoint + journal watermark** — snapshot metadata at a checkpoint and
  replay journals up to a watermark at restore. Compact archives, but adds
  journal retention/compaction and replay correctness obligations across
  every subsystem.
- **Copy-on-write / filesystem snapshot** — clone the state tree briefly and
  stream the clone. Shortest lock hold, but depends on filesystem-specific
  reflink/LVM/ZFS facilities and portability; not guaranteed on all hosts.

The chosen model is the smallest change that closes the reference/target
skew without a daemon-wide lock for the backup duration; the semantic
verifier is the backstop for any remaining cross-root deletion race.

Failure behavior: any capture or streaming error aborts the archive (no
partial archive is published by the scheduled path); the scheduled writer
verifies the landed `.tmp-backup-*` archive before an atomic rename. Restore
and verify never mutate live state.

Cost and boundaries: metadata roots are small atomic JSON/JSONL records; the
repos/tags copy is the dominant I/O and holds the store write lock while it
is serialized. The implementation lives in `backup.go`,
`internal/backup/snapshot.go`, and `internal/backup/**`; no daemon-wide
lock is added. A future store-level hardlink/copy snapshot staging method
could shorten the store lock hold time further, but is not required for the
reference-before-target guarantee above.

Legacy archives without `manifest.json` snapshot metadata still pass the
manifest/checksum checks; semantic verification applies the same reference
rules, with legacy/synthetic archive compatibility for repositories that
carry no commit records at all.

## Semantic verification

`backup verify`, `backup restore-drill`, and scheduled backup verification
(the scheduler calls the same `internal/backup.Verify`) all run the semantic
reference verifier in `internal/backup/semantic.go` after the
manifest/state-inventory/SHA-256 checks. Failures are structured
(`SemanticIssue{code, path, reference, message}`) and identify archive
paths/commit or object references, never file contents or host paths.

Checked reference classes:

- **Jobs** — `job.json` (and embedded manifest) `inputCommits`,
  `inputBindings[].commit`, `outputCommit`, `statsCommit`, `specCommit`,
  datum result `outputCommit`/`carriedFromOutputCommit`/`specCommit`, and
  manifest datum output/input blob hashes; `quality.json` output and
  quarantine commit evidence.
- **Repositories** — every `refs/<branch>` head resolves to a finished
  commit in the same repo; `<repo>/default` points at an existing ref;
  every commit's `id`/`repo` agree with its path, `parentId` exists and
  parent chains are acyclic, and every commit op (append/overwrite/legacy
  file) has its content-addressed object under `repos/.objects/aa/rest`;
  commit provenance commit ids exist.
- **Pipelines** — current records and immutable version archives parse,
  names/versions agree with their paths, and `specCommit` exists in the spec
  repository.
- **Deliveries** — live records and compacted tombstones parse, keys agree
  with filenames, active (`pending`/`delivering`) deliveries reference
  existing commits and subscriber jobs; the derived `.index` is ignored and
  rebuilt.
- **Transactions and journal** — staged operation records, finish
  `journal.json` entries, rollback backup files, deployment outcomes, and
  `<state>/journal/*.json` operation records parse; transaction/journal
  `specCommit`, `commitId`, and `prevHead` references exist.
- **Backfills** — manifest/plan metadata/plan chunks parse and agree on
  id/generation/counts; item `revision`, immutable `inputBindings[].commit`,
  `specCommit`, frozen pipeline `specCommit`, provenance, `outputCommit`,
  and progress `jobId`/`outputCommit`/`provenance` resolve.
- **Promotions** — source/destination heads, `resultRevision`,
  `rollbackRevision`, provenance producer job refs, validation evidence
  output commits, and completed promotion delivery keys resolve.
- **Producer dispositions** — every `dispositions/<outputCommit>/<producer>.json`
  record strictly validates its schema/seal, subject/path/filename binding,
  output commit, and frozen input commit/binding references; a missing
  producing job is an explicit allowance (`deleted_job_disposition`), while a
  missing output/input commit is an issue. Restored records are never
  rewritten or fabricated.
- **Quarantine** — quality report/job quarantine commit references resolve.

### Legitimate retention, deletion, and compaction allowances

The verifier tolerates known legitimate deletions and records each as a
`SemanticAllowance` (code/path/reference/reason) instead of failing:

- unreferenced `.objects` blobs may be garbage-collected — only blobs
  referenced by commits or job datum evidence must exist;
- terminal job scratch trees (`in/out/view/datum/tmp`) and rotated logs may
  be pruned — job records and repo evidence are authoritative;
- terminal deliveries (`delivered`/`suppressed`) may be compacted to
  `.compacted/` tombstones and may outlive commits/jobs removed by
  operational deletion (`deleted_commit_delivery`, `deleted_job_delivery`);
  active deliveries still fail on missing commits/jobs;
- deleted branches do not make commits unusable for job/audit references
  (only existing refs are checked);
- immutable promotion audit records for an entirely deleted repository are
  tolerated (`deleted_repository`); a present repository with a missing
  commit is corruption;
- failed/killed/skipped backfill progress entries whose job record was
  deleted may retain stale output/job references (`deleted_job_backfill_ref`);
  success/pending entries and plan items remain strict;
- a sealed producer disposition may outlive its deleted producing job record
  (`deleted_job_disposition`); its output/input commit references remain
  strict and the disposition itself is never dropped or downgraded.

Non-canonical opaque labels in legacy/synthetic fixtures (non-16-hex commit
references or non-node-hex job ids) are not treated as durable commit/job
references; all real daemon commit ids are 16 lowercase hex and real job ids
end in 12 hex chars.

### Corruption classes and remediation

Examples caught by semantic verification and restore-drill:

| Code (examples) | Meaning | Remediation |
|---|---|---|
| `missing_output_commit` | job/manifest/quality names a commit absent from archive | do not restore; re-run backup from live state and verify |
| `missing_input_commit` | job input/binding names a missing commit | same; check whether a commit deletion raced backup |
| `missing_cas_object` | commit/datum blob digest absent or invalid | archive is incomplete/corrupt; repeat backup and check disk/inodes |
| `dangling_branch_head`, `branch_head_unfinished`, `missing_parent_commit`, `parent_cycle` | repo ref/parent graph inconsistent | restore rejected; inspect repo consistency via `sandman check`/`doctor` and re-backup |
| `missing_spec_commit` | pipeline/transaction/journal spec commit absent | re-run backup after ensuring spec repo health |
| `missing_delivery_commit`, `missing_delivery_job` | active delivery references missing target | check publication crash/recovery state before re-backup |
| `missing_journal_commit`, `missing_journal_prev_head` | open operation journal target missing | inspect `sandman explain commit`/recovery before restore |
| `missing_backfill_revision`, `missing_backfill_output_commit`, `missing_backfill_job` | backfill plan/progress ref missing | inspect backfill record; cancel/recreate or re-backup |
| `missing_promotion_commit`, `missing_promotion_delivery`, `missing_quarantine_commit` | promotion/quarantine evidence dangling | inspect promotion records; re-run backup from healthy state |
| `invalid_disposition_record`, `disposition_subject_mismatch`, `missing_disposition_output_commit`, `missing_disposition_input_commit` | producer disposition is corrupt/tampered, bound to the wrong subject/path, or references a missing commit | restore the sealed record/commit from verified state, re-backup, and run `sandman check --deep`; never rewrite or downgrade the record |

A semantic failure is never repaired by deleting state or by weakening the
manifest; take a fresh backup after resolving the underlying condition and
verify it with both `sandman backup verify` and `sandman backup
restore-drill`.

## Property, fault-injection, and restore qualification gate

The bounded backup consistency fixtures run as a qualification gate:

```sh
make test-backup-properties
```

With `-count=1` and a 5-minute per-package timeout, the target runs the
property/fault fixtures in the root package
(`TestBackupConcurrentWritesRestoreProperty`,
`TestBackupCaptureBarrierConcurrentWritesStayConsistent`,
`TestBackupCaptureAllRootsDetectMissingOrCorruptEntries`,
`TestBackupBackfillCaptureLockAndStagingHygiene`,
`TestBackupArchiveWalkToleratesVanishedEntries`,
`TestBackupConcurrentBackfillRewriteStaysConsistent`,
`TestBackupReverseReferenceOrderPreventsJobDeliverySkew`,
`TestBackupRestoreDaemonStartupReconcileServeReplay`, and
`TestPersistenceFault*`) and the semantic/property fixtures in
`./internal/backup` (`TestSemanticVerifier*` and
`TestCapturePlanOrdersDependentsBeforeTargets`). The fixtures cover
concurrent writes during capture, boundary fault injection across
authoritative roots, archive verification refusal of dangling references,
and restored-daemon startup/reconciliation/serve/replay with retained outputs
and no duplicate work.

The gate is wired into `make qualify-consistency`, `make release-qualify`, and
`scripts/release-check.sh` (labeled `backup property and fault-injection
fixtures`), CI `correctness`, the nightly `consistency-qualification` job, and
the release workflow's `consistency-qualification` job. A failing fixture
names the property or fault test and exits non-zero, blocking the gate.
