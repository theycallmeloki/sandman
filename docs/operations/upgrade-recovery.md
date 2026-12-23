# Upgrade and interrupted-migration recovery

This guide is the operator procedure for upgrading a Sandman daemon across
metadata schema changes, diagnosing migration status, recovering from a failed
or interrupted migration, validating the result, and deciding when rollback
requires restoring a pre-upgrade backup. The schema registry, ordered runner,
and rollback constraints are defined in [migrations.md](migrations.md);
cross-release compatibility evidence is in [compatibility.md](../reference/compatibility.md);
per-root ownership, backup inclusion, restore behavior, and retention
declarations are in [state-ownership.md](state-ownership.md); backup and
restore mechanics are in [backup.md](backup.md) and
[runbook-operations.md](runbook-operations.md). The operator view of the
supported release window, mixed-version behavior, backup/upgrade
compatibility, and published verified-combination reports is in
[upgrade-compatibility.md](upgrade-compatibility.md).

## Before upgrading: mandatory backup

Migrations rewrite persisted records in place. A backup taken before the
upgrade is the only supported rollback source across a migration boundary.

1. Drain workers if a rolling maintenance window requires it, then stop the
   daemon and any workers that can write to the daemon state directory. Never
   run the old and new binaries against the same state directory.
2. Keep the previous binary and its configuration available for rollback.
3. Take and verify a backup while the daemon is stopped:

   ```sh
   sandman backup /var/backups/sandman-pre-upgrade-$(date +%Y%m%d-%H%M%S).tar.gz
   sandman backup verify /var/backups/sandman-pre-upgrade-YYYYMMDD-HHMMSS.tar.gz
   sandman backup restore-drill /var/backups/sandman-pre-upgrade-YYYYMMDD-HHMMSS.tar.gz --json
   ```

   Require `backup verify` exit `0`. For the drill require `status: success`,
   `stateInventoryOk: true`, and an empty `invalidRecords` list. Copy the
   archive off-host.
4. Record the currently running release and the contents of
   `<state>/metadata/versions.json` if it exists. Retain the archive and the
   metadata copy with the upgrade record.

Current backups include the `metadata` root (including `versions.json` when
present), so a restored backup preserves the schema versions from the time of
the backup. Backups exclude secrets (`secrets/` and per-job secret mounts) and
operator-managed fleet configuration (`peers`); after any restore, recreate
secrets from the operator-controlled secret store and re-attach static peers
if needed. See [state-ownership.md](state-ownership.md) for every included and
excluded root.

## Migration status and diagnostics

Migration state lives under `<state>/metadata/`, declared as the `metadata`
root in [state-ownership.md](state-ownership.md#daemon-state-directory-state).
The files are plain JSON and can be inspected read-only while the daemon is
stopped:

```sh
cat <state>/metadata/versions.json
cat <state>/metadata/migration.json
```

### `metadata/versions.json`

This is the authoritative schema-version registry. It is written only by the
migration runner and is preserved through backup and restore.

```json
{
  "format": "sandman-metadata",
  "formatVersion": 1,
  "updatedAt": "2026-12-17T00:00:00Z",
  "families": {
    "artifacts": {
      "version": 1,
      "lastMigration": "artifacts-manifest-schema-v1",
      "migratedAt": "2026-12-17T00:00:00Z"
    },
    "backfills": {
      "version": 2,
      "lastMigration": "backfills-schema-v2",
      "migratedAt": "2026-12-17T00:00:00Z"
    }
  }
}
```

- `format` must be `sandman-metadata` and `formatVersion` must be `1` for
  this framework.
- Each `families.<name>.version` is the last committed migration generation
  for that family. It advances only after a step's record rewrite succeeds;
  that commit is the recovery commit point.
- A missing file is normal for fresh state or a restored pre-framework backup.
  The runner treats every family as version `0` and bootstraps the current
  schema. Do not delete the file to work around a refusal or failure.
- The current family list and supported versions are in
  [migrations.md](migrations.md#registered-families).

### `metadata/migration.json`

This is a non-authoritative crash-recovery hint written immediately before a
migration step starts and removed after the registry commit.

```json
{
  "format": "sandman-migration",
  "formatVersion": 1,
  "state": "in_progress",
  "family": "backfills",
  "from": 1,
  "to": 2,
  "step": "backfills-schema-v2",
  "startedAt": "2026-12-17T00:00:00Z"
}
```

- Absent when no migration is in flight. Normal successful startup leaves no
  journal file.
- Present during a step and after an abrupt interruption. On the next start
  the runner reports the interruption, compares the registry version with the
  step target, and either resumes the idempotent migration or clears a stale
  hint when the registry already committed the step.
- A corrupt or unreadable hint is cleared safely. It can never mark a pending
  step as done because only `versions.json` decides what must run.
- Do not delete `migration.json` to "clear" an interruption or edit
  `versions.json` by hand. Restart the binary and let the runner reconcile.

### Startup log signals

The startup hook runs before recovery, pipeline loading, or serving. The
Sandman daemon emits these log lines with its historical `sandmand:` prefix;
look for:

- `sandmand: applied N metadata migration step(s)` when steps ran.
- `sandmand: recovered an interrupted metadata migration` when a journal hint
  was present.
- `sandmand: metadata migration: ...` followed by process exit when the
  runner failed or refused state. The daemon does not serve partially
  migrated state.

An already-current state produces no applied-step log and leaves the registry
bytes unchanged.

## Failure and interruption recovery

All built-in migrations are idempotent and rewrite each record atomically
(same-directory temp file, fsync, rename, directory sync), then commit the
family version atomically. The registry, not the hint, is authoritative.

| Situation | What remains on disk | Recovery |
| --- | --- | --- |
| Crash during a migration step | Old registry version, journal hint naming the family/step, prior or fully rewritten records (no partial record) | Restart the same binary. The pending step replays; already-migrated records are detected and left alone. |
| Crash after records are rewritten but before registry commit | Old registry version, journal hint, migrated records | Restart the same binary. The step replays idempotently, then commits the version. |
| Crash after registry commit but before journal removal | New registry version, stale journal hint | Restart the same binary. The runner clears the stale hint without re-running the committed family. |
| Crash mid-family with multiple records (for example backfills) | Registry stays at the previously committed version; some records migrated, others untouched | Restart the same binary. Completed records are detected and skipped; remaining records migrate once. Backfill legacy warnings are appended once. |
| Crash between trigger ledger rewrite and `.seen.json` sidecar removal | Version-2 ledger containing merged entries, old sidecar still present | Restart the same binary. The retry deduplicates against the ledger, then removes the sidecar. |
| Corrupt or forged journal hint | Hint cannot be parsed, or claims work that is still pending | Restart the next binary. The hint is cleared and the registry-driven plan still runs; a hint can never skip a step. |
| Migration returned an error (I/O, permissions, malformed record) | Registry at last committed version, journal hint for the failed step, records as rewritten so far | Read the startup error, fix the underlying condition (disk space, permissions, ownership), then restart the same binary. Preserve the journal and records for diagnosis. |
| Multi-record file does not rewrite atomically at the family level | Earlier records in the family may already be rewritten while the family version is unchanged | This is the documented replay case: retry the same binary; idempotent migrations complete the rest without duplicating warnings or side effects. |

Do not "fix" a failed migration by deleting `metadata/`, deleting
`metadata/migration.json`, editing `metadata/versions.json`, deleting
records, or running `sandman reset`. Those actions discard version history or
authoritative records and can bypass newer-state refusal.

### Refusals and what they mean

The runner refuses state without writing when it cannot safely understand it:

- **Newer or unknown state (`ErrNewerVersion`):** the registry `formatVersion`
  is newer than supported, the registry contains a family unknown to this
  binary with a positive version, a family stored version exceeds this
  binary's supported version, or a record carries a newer per-record
  schema version than the migration understands. The state was written by a
  newer release, or is not compatible with this binary. Do not downgrade or
  hand-edit the registry. Install the matching or newer binary, or restore a
  verified pre-upgrade backup and start the previous binary.
- **Corrupt registry (`ErrCorruptRegistry`):** malformed JSON, unsupported
  registry `format`, invalid `formatVersion`, or negative family versions.
  The daemon will not serve. Preserve the file for diagnosis and restore a
  verified backup into a stopped state directory; do not delete the registry
  to force a bootstrap.
- **Unsupported migration path (`ErrUnsupportedMigration`):** a family is at
  an older stored version with no contiguous registered path from that
  version. Use a binary that registers the missing path, or restore a
  verified pre-upgrade backup with the matching previous binary.
- **Ordinary migration error:** I/O failure, permission failure, or an
  unexpected record shape that is not a newer-version refusal. The daemon
  exits before serving and leaves the journal plus last committed registry
  version. Fix the environment or record issue, keep the state intact, and
  retry the same binary.

If the failure is a refusal rather than a transient or interrupted step,
retrying the same binary will keep refusing until the binary or restored
state matches. Record the exact `sandmand: metadata migration:` error and the
contents of both metadata files before changing anything.

## Restore rollback procedure

Use a backup restore when the upgraded state is refused, when a migration
cannot complete safely, or when rolling back across a migration boundary.

1. Stop the daemon and any workers writing to the state directory.
2. Preserve diagnostics: copy the daemon log and the failed state's
   `metadata/` files before replacing anything. If possible, keep a copy of
   the entire failed state directory for analysis.
3. Verify the pre-upgrade archive again with `sandman backup verify <archive>`
   and confirm it is the archive taken before the upgrade, preserving the
   previous registry versions. Run `sandman backup restore-drill <archive>
   --json` and require success.
4. Restore offline into a stopped state directory: extract the verified
   archive into an empty directory (or replace the stopped state directory
   contents with the extracted layout). Do not extract over a running daemon.
5. Start the previous binary against the restored state. Restore secrets from
   the operator-controlled secret store and re-attach static peers as needed;
   both are excluded from backups by design.
6. Validate with startup logs, `sandman check --json`, and `sandman doctor`.
   Confirm `metadata/versions.json` matches the pre-upgrade versions and no
   stale `metadata/migration.json` remains.

The per-root restore behavior for every state location is declared in
[state-ownership.md](state-ownership.md). Only restore the backup taken before
the migration that produced the incompatible state.

## Post-upgrade validation

After the upgraded daemon starts successfully:

1. Check the startup log: no fatal migration error, expected applied-step
   count, and an interruption-recovery message if a prior start was
   interrupted.
2. Inspect `<state>/metadata/versions.json`: `format` is `sandman-metadata`,
  `formatVersion` is `1`, each family version equals the supported version
  in [migrations.md](migrations.md#registered-families), and
   `<state>/metadata/migration.json` is absent.
3. Run:

   ```sh
   sandman check --json
   sandman doctor
   ```

   Require healthy metadata checks and no unresolved critical doctor issues.
4. Take and verify a fresh post-upgrade backup once validation passes, and
   keep the pre-upgrade backup until the upgrade is accepted.
5. For rolling worker-only upgrades, drain/undrain and version checks are
   covered in [rolling-upgrades.md](rolling-upgrades.md); daemon state
   migrations still require this stop-upgrade-validate procedure.

## Rollback boundaries

- **Supported rollback:** restore a verified pre-upgrade backup into a
  stopped state directory (or an empty directory) and start the previous
  binary. Current backups carry `metadata/versions.json`; backups from
  pre-framework releases do not.
- **In-place downgrade across migration-framework releases is refused:** an
  older framework-aware binary reading a restored or in-place registry with
  a newer format or family version exits with `ErrNewerVersion` before
  serving. There is no silent downgrade path.
- **In-place downgrade to pre-framework releases (v0.3.9 through v0.3.21) is
  not protected by refusal:** those binaries do not read
  `metadata/versions.json`. Record rewrites are additive and read-compatible
  with v0.3.21 readers as a contract observation, not an executable-tested
  guarantee. In particular, rolling back to v0.3.9 after the trigger ledger
  migration can lose the replay window because v0.3.9 does not understand
  the `processed` ledger field and the `.seen.json` sidecar was removed.
  Restore a pre-upgrade backup before downgrading to v0.3.9 or whenever the
  old binary's semantics matter.
- **Restored pre-framework backups:** archives without `metadata/` cause the
  first start of this release to treat every family as version `0` and
  bootstrap/migrate. Older backup manifests also fail current
  `backup verify` explicitly because their state inventory predates newer
  roots; see [compatibility.md](../reference/compatibility.md) for the per-release
  limitations and the release-specific verifier contract.
- **Irreversible migrations:** every current built-in step declares
  `Reversible: true`, meaning the rewritten state is expected to remain
  readable by documented previous-release readers; this is not a promise
  that in-place downgrade is safe. A future `Reversible: false` step must be
  rolled back only by restoring a pre-upgrade backup.

## Tested recovery coverage

The documented behaviors above are exercised by existing repository tests and
fixtures (do not modify the fixtures to make a recovery pass):

- `internal/migrations/migrations_test.go`:
  `TestInspectPlanAndDryRunDoNotWrite`,
  `TestApplyUpgradesLegacyRecordsThenNoOps`,
  `TestNewerAndUnsupportedStateRefused`,
  `TestInterruptedMigrationRecoveryForEveryFamily`,
  `TestBackfillMigrationCrashMidFamilyIsResumable`,
  `TestTriggerMigrationCrashBetweenLedgerAndSidecar`,
  `TestStaleJournalAfterRegistryCommitIsClearedWithoutRerun`,
  `TestCorruptJournalIsClearedAndCannotSkipMigration`,
  `TestMigrationRefusesNewerRecordSchema`,
  `TestNoTempFilesLeftAfterApplyAndFault`, and
  `TestRegistrySchemaVersionsStable`.
- `metadata_migrations_test.go` with fixtures under `testdata/migrations/`
  (`v0.3.9`, `v0.3.18`, `v0.3.21`, `synthetic`, and `provenance.json`):
  `TestPreviousReleaseStateFixturesLoadAndMigrate`,
  `TestSyntheticLegacyRecordsMigratePreservingFields`,
  `TestPreviousReleaseBackupFixturesHaveExplicitLimitations`, and
  `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`.
- State ownership documentation and inventory checks:
  `TestStateOwnershipDocInSync` and `TestStateOwnershipRegistryGuard`.

Targeted validation commands (developer or CI):

```sh
go test ./internal/migrations
go test ./internal/stateinventory
go test -count=1 -run '^TestStateOwnershipOperatorDocLinks$' .
go test -run 'TestPreviousReleaseStateFixturesLoadAndMigrate|TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier' .
```
