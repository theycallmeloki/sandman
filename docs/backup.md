# Scheduled backups, retention, and verification

Sandman can schedule the existing control-plane backup subsystem to run
inside the daemon, verify each archive before publishing it, retain a
bounded number of local archives, and report failures/status through the API,
CLI, durable run state, and the mutation audit trail. The backup format and
secrets exclusion contract are unchanged: see
[state-ownership.md](state-ownership.md) and
[runbook-operations.md](runbook-operations.md) for the archive manifest and
manual restore procedure. Backup-before-upgrade and restore rollback
boundaries are in [upgrade-recovery.md](upgrade-recovery.md).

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
  `runbook=docs/backup.md#alerts`) with status `healthy`, `unknown` (enabled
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
the schema-version-1 drill result document.
