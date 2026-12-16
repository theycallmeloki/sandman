# Recovery and operations runbook

This runbook covers everyday operator workflows for health, backup/restore,
storage and retention, stale-head conflicts, and explain diagnostics. It
complements the alert-to-action mapping in
[runbook-alerts.md](runbook-alerts.md).

## Health: check and doctor

```sh
sandman check                 # human summary; exits nonzero on metadata/health failure
sandman check --json          # stable health JSON, same snapshot as dashboard/API/doctor
sandman doctor                # aggregate operational report
sandman doctor --json         # stable JSON for automation
sandman doctor --fail-on-critical   # exit 2 when health status is critical
```

Health JSON (`schemaVersion: 1`) includes daemon, hosts, pipelines, pending
commit/trigger deliveries and oldest undelivered revision, interrupted
transactions (IDs/oldest), orphaned/stale open commits, unavailable workers,
failed metadata writes, last successful backup and age, reclaimable storage,
filesystem/inode capacity, queue state, alerts, and issues. Healthy empty
state is explicit zeros; an unreachable/unreadable daemon or health endpoint
is reported as unknown/unavailable, not as a healthy zero report. Names,
counts, timestamps, and sizes are included; secrets and free-form failure text
are not.

Procedures:

- **Pending deliveries / oldest undelivered age:** inspect `sandman explain
  commit <id>` for delivery/subscriber state, then check the daemon's own
  reconciliation logs. Do not delete unresolved delivery records or recovery
  journals; they are authoritative until acknowledged.
- **Interrupted transactions:** inspect `sandman transaction list` and
  `sandman transaction inspect <id>`. Preserve the transaction journal for
  recovery; do not delete it to "clear" a health warning.
- **Orphaned/stale commits:** inspect with `sandman commit inspect <id>` and
  `sandman explain commit <id>`. Use the supported finish/recovery workflow
  below rather than direct head edits.
- **Failed metadata writes / last backup age / storage pressure:** use
  `sandman doctor` plus `docs/runbook-alerts.md`; check filesystem blocks and
  inodes, prune only via a reviewed retention plan, and take/verify a fresh
  backup when backup age is stale.

## Backup verification and restore

```sh
sandman backup /var/backups/sandman-$(date +%Y%m%d-%H%M%S).tar.gz
sandman backup verify /var/backups/sandman-YYYYMMDD-HHMMSS.tar.gz
```

`backup verify` reads the archive only. It validates the versioned manifest
against every included regular file's path, size, and SHA-256, and fails
nonzero with a diagnostic for missing, corrupt, unexpected, duplicate, or
truncated entries. A successful verify prints a summary of entries and state
roots. Verification never overlays live state.

Restore procedure:

1. Run `sandman backup verify <archive>` and require exit `0`.
2. Stop the daemon (and workers that may be writing to the daemon state).
3. Extract the verified archive into the state directory, preserving the
   relative layout.
4. Start the daemon and check `sandman check --json` and `sandman doctor`.
5. Secrets are excluded from backups by design (`secrets/` and per-job secret
   mounts). Restore secret material from the operator-controlled secret store,
   then verify affected pipelines.

## Storage accounting and retention

```sh
sandman storage
sandman storage --json
sandman retention plan
sandman retention plan --json
sandman retention apply --yes
```

`storage` reports repository logical/unique/dedup bytes, job scratch, logs,
metadata, pending deliveries, reclaimable objects/bytes, and filesystem/inode
capacity. `reclaimableKnown=false` or `capacity.known=false` means unknown, not
zero. See [storage-retention.md](storage-retention.md) for the JSON contract.

`retention plan` is read-only. It lists `terminal_jobs_scratch`, `logs`,
`terminal_deliveries`, and `unreferenced_blobs` with retained/remove/protected
counts and bytes. Review the plan before applying; `retention apply` requires
explicit `--yes` on the CLI (and `{"confirm":true}` on the API). Apply protects
active jobs, pending/retryable deliveries, open commits, and referenced blobs:
active jobs block blob GC and are reported under `skipped`. Never delete
`<state>/journal`, `<state>/recovery`, `<state>/deliveries`, transaction
journals, or open commits to force space reclamation; use the plan and fix the
underlying condition.

## Stale-head conflict recovery

A stale-head 409 means the branch moved while a commit was open. The error
names the concrete working commands for that commit and branch.

```sh
sandman commit inspect <id>
sandman commit diff <id> --against <branch-or-commit>
sandman commit diff <id> --against <branch-or-commit> --json

# Clean rebase onto the current branch head (atomic; detects concurrent moves)
sandman commit rebase <id> --onto <branch-or-commit> --expect <head> --json
# If conflicts are reported, resolve them in a new commit/flow; unresolved
# paths remain explicit and the failed rebase leaves state unchanged.
sandman commit recover <id> --expect <head> --json   # finish a clean open commit
```

- `commit diff` shows the target, conflicting paths/changes, and resolution
  requirements.
- `commit rebase` preserves commit identity where clean and fails safely on
  conflicts or a concurrent head change; it does not silently overwrite branch
  state.
- `commit recover` is the supported finish path after resolving stale-head
  conflicts; dirty/unresolved states fail with actionable output naming what
  remains unresolved. Do not call internal Reparent or write refs by hand.

## Reading explain output

```sh
sandman explain pipeline <name> [--json]
sandman explain job <id> [--json]
sandman explain commit <id> [--json]
sandman explain worker <name> [--json]
```

- **pipeline:** current state, last success, input watched branch/latest commit
  and readiness, version/spec commit, placement/GPU constraints, eligible vs
  available workers, queued jobs/oldest age, and explicit waiting reasons.
- **job:** immutable input bindings, pipeline version, image/digest, selected
  worker, queue age, blockers, attempts/retries, failure reason, terminal
  outcome, and bounded log tail. Distinguishes queued, running, failed,
  succeeded, and blocked jobs.
- **commit:** repo, branches, parent, bounded file-change summary,
  open/finished state, publication/delivery/subscriber status, downstream jobs,
  provenance, and orphaned/stale warnings. Use it first when a commit is stuck.
- **worker:** heartbeat/version, labels, capacity including GPU devices,
  running/queued jobs, recent failures, and unschedulable reasons. Use it to
  distinguish an unavailable worker from a placement mismatch.

All explain commands are bounded (capped scans, logs, and file lists) and
never dump unbounded history. JSON fields are stable for scripting.

## Safety rules

- Never delete recovery journals, transaction journals, delivery records, or
  open commit records to silence an alert.
- Do not run destructive GC or `retention apply` without reviewing
  `retention plan` and verifying a recent backup.
- Use `backup verify` before any restore; verification does not modify live
  state.
- Keep secrets out of command lines/logs; the health/explain/storage/retention
  surfaces redact secret values and host paths.
