# Metadata schema registry and migrations

Sandman persists control-plane state as JSON/text records under the state
directory. This document defines the persisted metadata schema-version registry,
the ordered migration runner, the startup/upgrade procedure, and rollback
constraints. Operator-facing upgrade and interrupted-migration recovery steps
are in [upgrade-recovery.md](upgrade-recovery.md); persistent state ownership
and cleanup boundaries are inventoried in [state-ownership.md](state-ownership.md).
Previous-release fixtures and compatibility contracts are documented in
[compatibility.md](../reference/compatibility.md); the supported release
window and upgrade-compatibility policy are in
[upgrade-compatibility.md](upgrade-compatibility.md).

## Registry and persisted files

Two files live under `<state>/metadata/` (declared in the central
[state ownership registry](state-ownership.md) as authoritative,
backup-included, restore-extract):

- `versions.json` — the schema-version registry.
- `migration.json` — an in-flight migration crash-recovery hint (never
  authoritative; absent when no migration is running).

The registry document has its own format version and one record per persisted
metadata family:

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

`format` identifies the registry document; `formatVersion` versions the
registry document shape itself. A missing registry (new state or restored
pre-framework backup) is treated as every family at version 0, so the startup
runner bootstraps and records the baseline.

### Registered families

`internal/migrations` owns the built-in registry (`BuiltinRegistry`). Every
persisted top-level metadata family has an explicit descriptor; features
register additional families through `Registry.Register(Descriptor)` before
applying a registry. The family version is the migration-registry generation,
which for most families is an explicit baseline (`v1`) matching read-compatible
records; it is independent of per-record `schemaVersion` fields where those
exist.

| Family | Current | Migration behavior |
| --- | --- | --- |
| `artifacts` | 1 | `0→1`: materialize `schemaVersion: 1` on `artifacts/<job>/manifest.json` records missing it; all other fields preserved. A newer manifest schemaVersion is refused (wrapped `ErrNewerVersion`). |
| `assessments` | 1 | `0→1` baseline: immutable per-job revision assessments under `assessments/<jobId>.json`; records are created only by new terminal settlements and never rewritten. Unknown newer record `schemaVersion`/`rulesVersion` is refused and classified `unverified`. |
| `audit` | 1 | `0→1` baseline: append-only JSONL; format read-compatible since v0.3.9. |
| `backfills` | 2 | `0→1` baseline: legacy schema-version-1 records (v0.3.21) are readable without frozen execution plans; `1→2`: set `schemaVersion: 2`, default `inputPolicy: "original"`, append the documented legacy reconstruction warning once, preserve all other raw fields. Items without reconstructable bindings fail explicitly at dispatch. |
| `capacity` | 1 | `0→1` baseline: opt-in bounded capacity observability root (`capacity/config.json`, `capacity/state.json`, `capacity/history/segments/*.jsonl`); advisory only, never admission/placement authority; newer unknown schema versions are refused. |
| `dedup` | 1 | `0→1` baseline: rebuildable skip memory; torn/invalid content fails open. |
| `contracts` | 1 | `0→1` baseline: versioned dataset contract definitions, immutable versions, selector bindings, and evaluation records under `contracts/`; schemaVersion 1; newer unknown versions are refused. |
| `deliveries` | 1 | `0→1` baseline: delivery journal records read-compatible; `.index` is derived. |
| `dispositions` | 1 | `0→1` baseline: immutable per-output-commit producer dispositions under `dispositions/<outputCommit>/<producer>.json`; settlement and deletion guards write sealed schemaVersion-1 records once, backfill is idempotent, and unknown newer schema versions are refused fail-closed. Legacy managed output commits are backfilled off the startup path in bounded, resumable passes with `sandman dispositions backfill` (see [Disposition backfill](#disposition-backfill)). |
| `events` | 1 | `0→1` baseline: durable structured event log under `events/` (`schemaVersion: 1` envelope segments, `meta.json` log identity, rebuildable dedupe index, additive `subscriptions/` and `deliveries/` subscription runtime records); missing log initializes and torn active tails truncate; newer record schema versions are refused. |
| `health` | 1 | `0→1` baseline: durable counters under `health/state.json`; missing/corrupt state resets safely. |
| `identity` | 1 | `0→1`: create `identity/principals/`, `identity/tokens/`, and the default empty `workspaces/access.json` (schemaVersion 1, version 1) when absent; existing principal/token records and access bindings are preserved (missing record `schemaVersion` is materialized as 1), and newer unknown identity/access schema versions are refused rather than downgraded. |
| `indexes` | 1 | `0→1` baseline: rebuildable job index (`sandman.job.index v1`) and reverse provenance index (`sandman.provenance.index v1`, `projectionVersion` 1, `classifierRulesVersion` 1). Missing, corrupt, or version-mismatched derived files rebuild deterministically from authoritative records; no authoritative record rewrite or version bump is required, and legacy pre-index state backfills lazily on first lookup/observer. |
| `jobs` | 1 | `0→1`: materialize `schemaVersion: 1` on embedded job manifests that predate the field; job/manifest fields preserved. Records without a manifest are untouched. Newer embedded manifest schemaVersion is refused. |
| `journal` | 1 | `0→1` baseline: operation-journal hints only; unknown fields ignored and terminals verified against durable state. |
| `logs` | 1 | `0→1` baseline: append-only JSONL telemetry, additive field rules. |
| `objectstore` | 1 | `0→1`: materialize `schemaVersion: 1` on existing `objectstore/config.json` records that predate the field, preserving all other raw fields; a missing config is a disabled no-op; newer unknown schema versions are refused. Local CAS under `repos/.objects` is untouched (see [shared-object-storage.md](shared-object-storage.md)). |
| `peers` | 1 | `0→1` baseline: whitespace-separated peer lines; operator-managed. |
| `pipelines` | 1 | `0→1` baseline: v0.3.9+ `pipelineRec` JSON is read-compatible; version archives preserved. |
| `recovery` | 1 | `0→1` baseline: orphan report/checkpoint; checkpoint version mismatch rescans. |
| `registry` | 1 | `0→1` baseline: rebuildable plain-text peer snapshot, rewritten on startup. |
| `replay-dedup` | 1 | `0→1` baseline: rebuildable replay cache; torn/unknown content fails open. |
| `secrets` | 1 | `0→1` baseline: opaque secret records; values are never rewritten by migrations and secrets are excluded from backups. |
| `spout` | 1 | `0→1` baseline: spout marker state; cycle output remains authoritative in commits. |
| `store` | 1 | `0→1` baseline: repository commit/ref/object/tag layout; legacy `files`/`deleted` supersede fields are converted on read by `internal/store`. |
| `transactions` | 1 | `0→1` baseline: staged operations, finish journals, and deployment outcomes read-compatible across v0.3.9-v0.3.21. |
| `triggers` | 2 | `0→1` baseline: legacy bare-count/version-less ledger compatibility; `1→2`: materialize `version: 2`, normalize/deduplicate debits and processed entries, merge and remove legacy `.seen.json` replay-guard sidecars. Ledger write precedes sidecar removal; retry deduplicates. |
| `workspaces` | 1 | `0→1`: create the implicit `default` workspace and ownership index, assigning existing repositories and pipelines to `default/default`; existing workspace records and ownership entries are preserved, and newer schema versions are refused. |

All built-in migrations are marked `Reversible: true` in the descriptor (`Step`
reports this in diagnostics). Reversible describes whether the rewritten state
remains interpretable by the documented previous-release readers; it does not
make in-place downgrade safe for every release (see Rollback below).

## Runner semantics

`internal/migrations` exposes:

- `Inspect(stateDir)` / `Registry.Inspect(stateDir)` — read-only status:
  persisted flag, registry format/version, per-family stored/supported/pending
  versions, ordered pending `Step`s, journal status, compatibility flag and
  blocked reason. Never writes.
- `Plan(stateDir)` / `Registry.Plan(stateDir)` — ordered pending steps only.
- `Apply(stateDir, Options{DryRun: true})` — returns the planned steps and
  before/after versions without creating `metadata/` or touching state.
- `Apply(stateDir, Options{})` — runs pending steps in deterministic sorted
  family order and `From → To` order within a family.

Each family step executes in this order:

1. Atomically write `metadata/migration.json` (`in_progress`, family, from, to,
   step name, startedAt).
2. Run the migration. Each migration rewrites records atomically (same-directory
   temp file, fsync, rename, directory sync), so no partial record is ever
   authoritative.
3. Atomically commit the stepped family version to `metadata/versions.json`.
   This is the recovery commit point.
4. Remove the journal hint.

Consequences:

- **Crash during a migration:** the registry still holds the old version and
  the journal records the interrupted family. The next startup re-runs the
  idempotent migration; already-migrated records are detected and left alone.
- **Crash after the migration but before registry commit:** same replay; the
  migration's detect-and-skip behavior makes it idempotent (for backfills, the
  warning marker prevents duplicate warnings).
- **Crash after registry commit but before journal removal:** the journal is
  stale; the next startup clears it without re-running the committed family.
- **Corrupt journal:** the journal is only a hint; it is cleared and the
  registry-driven plan still runs (a corrupt journal can never skip a step).
- **Migration failure:** startup aborts with the error; the journal and last
  committed registry version remain for diagnosis/retry, and the daemon does
  not recover or serve partially migrated state.

### Refusal rules

`Inspect`/`Apply` return typed errors and write nothing when state is not
understood:

- Registry `formatVersion` newer than supported, or unsupported `format`:
  `ErrNewerVersion` / `ErrCorruptRegistry`.
- A persisted family unknown to this binary with a positive version, or a
  family version above the registered current version: `ErrNewerVersion`. This
  is the downgrade guard for binaries implementing this framework.
- An older stored family version with no contiguous registered migration path:
  `ErrUnsupportedMigration` naming the missing `from` version.
- Malformed registry JSON or negative versions: `ErrCorruptRegistry`.

Startup logs the applied step count and any interrupted-migration recovery, and
exits via `log.Fatalf` on a migration/refusal error before store recovery
begins.

## Upgrade procedure

1. **Back up before upgrading.** Stop the daemon (and avoid writes), then run
   `sandman backup <file>` and `sandman backup verify <file>`. Current backups
   include the `metadata` root (`metadata/versions.json` when present), so a
   restored backup preserves the schema versions and downgrade-refusal state.
   Keep the previous binary for rollback.
2. **Stop old daemon/workers.** Extraction/upgrade is offline with respect to
   the state directory; do not run old and new daemons against one state dir.
3. **Start the upgraded daemon.** The startup hook runs migrations before
   recovery, pipeline loading, or serving. Legacy state is advanced through
   the registered steps; an already-current state is a strict no-op (registry
   bytes unchanged).
4. **Verify.** Check startup logs (applied step count), `sandman doctor`,
   `sandman check --json`, and inspect `<state>/metadata/versions.json` to
   confirm stored versions equal the current registry. A crash mid-upgrade is
   resolved by restarting the same binary; do not delete
   `metadata/migration.json` to "clear" it.
5. **Backfill legacy producer dispositions (optional, bounded).** Historical
   managed output commits that predate settlement-written dispositions can be
   backfilled after startup with `sandman dispositions backfill` (or `--all`
   for repeated bounded passes). The daemon does not scan and rewrite the
   whole history synchronously at startup. Existing valid records are never
   rewritten, newer/corrupt records are reported and left fail-closed, manual
   commits are untouched, and unknown producer evidence is recorded as an
   explicit fail-closed `unknown` disposition. See
   [Disposition backfill](#disposition-backfill).
6. **Do not interpret an unsupported/newer-version startup failure as
   corruption.** It means the state was written by a newer release (or an
   unknown migration path); use a matching/newer binary or restore a
   pre-upgrade backup with an older binary.

## Disposition backfill

`dispositions` is a metadata family with a reversible `0→1` baseline. The
baseline does not fabricate records; deriving records from existing state is an
explicit bounded backfill:

```sh
sandman dispositions backfill --dry-run            # show the bounded batch plan
sandman dispositions backfill --limit 200          # one bounded pass (default 100)
sandman dispositions backfill --all                # resumable passes until done
```

- Each pass inspects at most `--limit` commit records (capped by the daemon),
  starting after a durable cursor persisted inside the dispositions root while
  a pass is incomplete. Interrupting a pass and restarting the daemon resumes
  from that cursor; repeating after completion is a no-op because existing
  sealed records verify byte-identically.
- For a managed output commit (`managedJobId`, `managedPipeline`, or managed
  lifecycle), the daemon derives the record from the surviving terminal job
  record, commit lifecycle, revision assessment (if persisted), and quality
  evidence using the same classifier as settlement. If the job record is
  missing, only provable negative evidence (a failed assessment or protected
  quality report) is used; anything else records an explicit `unknown`
  disposition with `producer_record_deleted`/`evidence_unknown` and stays
  promotion-ineligible.
- Existing valid records are verified and left untouched. A differing
  derived record, corrupt record, or unsupported newer `schemaVersion`/format
  is reported in the result issues and never overwritten. Unmanaged/manual
  commits with no managed markers are skipped and never given fabricated job
  dispositions.
- Progress and bounded issues are printed by the CLI (`--json` returns the
  stable result document with `scanned`, `managed`, `created`, `existing`,
  `unknown`, `unmanaged`, `conflicts`, `skipped`, `remaining`, `done`, the
  next cursor, and bounded issue details). A non-zero exit reports conflicts
  or errors after the result; re-run after addressing corrupt/newer records.

Backfill is bounded to at most 1000 commit records per pass (default 100) and
never runs synchronously over repository history at daemon startup; it is an
explicit post-upgrade/operator step (`--all` repeats resumable passes). It
creates missing records only: settlement-written and deletion-guard-written
records are never rewritten, differing derived bytes are reported as a
conflict, and manual/unmanaged commits retain their external/manual status.
The migration family baseline also creates no records by itself. A newer
`dispositions` family version is refused by the migration runner
(`ErrNewerVersion`); a newer record `schemaVersion`/format is refused as
unsupported by every reader and remains fail-closed (`unknown`/ineligible),
never downgraded or reinterpreted. Unknown, unverified, corrupt, conflicting,
newer-schema, and mismatched evidence all remain non-promotable; explicit
`unknown` records preserve uncertainty rather than inventing `complete`.
Recovery is a matching/newer binary, a verified pre-upgrade backup, or
remediation per [runbook-operations.md](runbook-operations.md) — never
deleting job records, commits, or disposition files. The permanent
correctness/retention/backup contract is in
[correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention);
backup/restore/reset and retention/GC behavior are declared in
[state-ownership.md](state-ownership.md).

Enforced by: `TestProducerDispositionBackfillComplete`,
`TestProducerDispositionBackfillPartial`, `TestProducerDispositionBackfillFailed`,
`TestProducerDispositionBackfillAbandoned`,
`TestProducerDispositionBackfillMissingProducerWritesUnknown`,
`TestProducerDispositionBackfillMissingProducerNegativeEvidence`,
`TestProducerDispositionBackfillManualCommitNotFabricated`,
`TestProducerDispositionBackfillIdempotentAcrossRestart`,
`TestProducerDispositionBackfillPartialBatchAndResume`,
`TestProducerDispositionBackfillDoesNotRewriteValidRecord`,
`TestProducerDispositionBackfillStartupBoundedAndResponsive`,
`TestProducerDispositionBackfillHTTPRouteBounded`,
`TestProducerDispositionRejectNewerSchemaAndMigrationFamily`, and
`TestProducerDispositionUnknownFailsClosed`.

## Rollback and downgrade constraints

- **Supported rollback:** restore a verified backup taken before the upgrade
  into a stopped state directory (or an empty directory) and start the previous
  binary. Current backups carry `metadata/`; backups from before this release
  do not (see compatibility limitations).
- **In-place downgrade across migration-framework releases:** an older binary
  reading a registry with a newer format/family version refuses startup
  explicitly (`ErrNewerVersion`). This is tested (`TestNewerAndUnsupportedStateRefused`
  and the restored-backup downgrade check in `metadata_migrations_test.go`).
  Recovering from a refusal requires restoring a pre-upgrade backup; there is
  no silent downgrade path.
- **In-place downgrade to pre-framework releases (v0.3.9–v0.3.21):** those
  binaries do not read `metadata/versions.json`, so they will not refuse newer
  state. Record-level migrations here are additive/read-compatible with v0.3.21
  readers, but this is a contract observation, not an executable-tested
  guarantee against old binaries. In particular:
  - the trigger migration converts legacy ledgers to `version: 2` and removes
    `.seen.json` sidecars; v0.3.9's loader does not understand the `processed`
    ledger field, so rolling back to v0.3.9 after this migration can lose the
    replay window. Restore a pre-upgrade backup before downgrading to v0.3.9.
  - backfill records are rewritten to `schemaVersion: 2` with
    `inputPolicy: "original"` and a warning; v0.3.21 ignores the additive
    fields but has no frozen-plan support.
  - restored old backups lack `metadata/`; the first start of this release
    treats families as version 0 and bootstraps/migrates.
- **Irreversible migrations:** `Migration.Reversible` records whether a step's
  rewritten state is expected to remain readable by previous release readers.
  All current built-in steps declare `Reversible: true`. A future irreversible
  step (`Reversible: false`) must be rolled back only by restoring a
  pre-upgrade backup; the framework's explicit refusal protects
  framework-aware binaries, not pre-framework binaries.
- **Backup-before-upgrade is mandatory** for any downgrade/rollback decision.
  A backup restored against an incompatible older schema is not supported; use
  the backup taken before the migration that produced the incompatible state.

## Tested failure/recovery coverage

- `internal/migrations` unit/integration tests: registry validation, ordered
  chains, dry-run/status no-write, no-op idempotency, legitimate upgrades with
  field preservation, newer/unknown/corrupt/unsupported-path refusal, downgrade
  refusal, per-family injected crash after migration/before registry commit
  with resume + no-op replay, mid-family crash after one of two backfill files,
  stale-journal cleanup after registry commit without rerun, corrupt journal
  recovery that cannot skip migration, newer per-record schemaVersion refusal,
  and no leftover temp files.
- `metadata_migrations_test.go`: previous-release fixtures (v0.3.9, v0.3.18,
  v0.3.21) load through current loaders after the startup hook, synthetic
  pre-schema records migrate preserving sentinel fields, old backup manifests
  match their own release verifier and fail current verification explicitly,
  and current backups preserve `metadata/versions.json` through restore.
