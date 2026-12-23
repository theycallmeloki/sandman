# Cross-release compatibility matrix

This document states the tested compatibility matrix across the previous
releases captured in `testdata/migrations` (v0.3.9, v0.3.18, v0.3.21) and the
current tree. Fixture provenance (source tag/commit, struct/storage sources,
and construction method) is in `testdata/migrations/provenance.json`; the
migration framework, upgrade procedure, and rollback constraints are in
[migrations.md](../operations/migrations.md).

The contract-fixture harness does not retain previous-release binaries, so
cross-version CLI/worker/daemon combinations are pinned by **wire and record
contract tests** using the tagged releases' request/response/record shapes,
endpoint inventory, and protocol handshake, not by spawning old binaries.
Claims below say "contract-tested" when that is the level of evidence; no
executable old-binary compatibility is claimed by this matrix.

The compatibility support window, required moving released-binary scenarios
(previous release to current, oldest supported to current, mixed worker
directions, historical backup to current, and the fixed historical regression
pair), qualification gates, and result/reporting contracts are defined in the
[compatibility support policy](../contributing/compatibility-support-policy.md).
Executable released-binary coverage is documented separately in the
[released-binary compatibility matrix](../contributing/compatibility-binary-matrix.md).
Operators should use the
[upgrade compatibility and verified configurations](../operations/upgrade-compatibility.md)
policy for the supported release window, mixed-version upgrade behavior, and
interpretation of published verified-combination reports. Capability-level maturity,
supported environments, restrictions, and compatibility support windows are
recorded in the [capability support matrix](capability-support-matrix.md).

## Running the automated matrix

The checked-in outcome fixture is
`testdata/compatibility/expected-outcomes.json`. It lists every matrix case
with its dimension, source/target versions, expected outcome, evidence, and
limitation detail. Run the whole matrix with:

```sh
go test -count=1 -run '^TestCompatibilityMatrix' .
```

That target executes:

- `TestCompatibilityMatrixExpectedOutcomes`, which loads the fixture, requires
  every case to have an automated probe (and every probe to be listed), and
  compares the observed outcome with the expected `pass`, `fail`, or
  `unsupported` value;
- the named contract tests referenced in the table below.

Related persisted-state and migration tests can be included with:

```sh
go test -count=1 -run 'TestPreviousRelease|TestSyntheticLegacy|TestCurrentBackup|TestMigrationRefusesNewerRecordSchema' .
```

Outcome categories used by the fixture and by this document:

- **pass**: the contract-compatible behavior is verified against tagged-release
  fixtures and the current tree (for example a legacy wire payload decodes or
  an old state directory migrates and loads).
- **fail**: the combination is expected to fail explicitly, and the test pins
  the failure (for example HTTP 401/404/426 refusal, backup verify rejection,
  or `migrations.ErrNewerVersion`). A `fail` outcome is not a test failure; it
  means no silent fallback is allowed.
- **unsupported**: the combination is not supported or cannot be executed in
  this harness (for example no retained old binary, no v0.3.9 backup verifier,
  or post-release endpoints that old clients cannot call). `unsupported` cases
  document a limitation and verify its fixture precondition; they are not
  reported as passing compatibility.

## Protocol and API compatibility

| Combination | Status | Evidence / behavior |
| --- | --- | --- |
| Old CLI → new daemon: text protocol handshake | Supported (contract-tested) | `HELLO sandman/0.1` (unchanged v0.3.9-v0.3.23) receives `OK node=... docker=... version=...`; old `NODES`/`STATS`/`RUN` commands route as before. Test: `TestCompatibilityMatrixOldCLITextHandshakeWithCurrentDaemon`. |
| Old CLI → new daemon: HTTP endpoints/bodies | Supported for pre-existing endpoints (contract-tested) | Endpoint inventory and request bodies recorded from the tagged clients (repos, pipelines, jobs, hosts, services, secrets, tags, transactions, logs, dag, metrics, health, backup, manifests) route on the current API; legacy repo/secret/pipeline/transaction bodies are accepted. Test: `TestCompatibilityMatrixOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon`. New features (capabilities, promotions, backfills) remain unavailable to the old CLI by nature and are recorded as `unsupported`. |
| New CLI → old daemon (v0.3.9, v0.3.18, v0.3.21): existing calls | Supported (contract-tested) | Old `/api/v1/version` and job-list response shapes decode with current client types; v0.3.18/v0.3.21 manifest documents (`schemaVersion: 1`) decode with additive post-v0.3.21 fields (`sideEffects`, `executionIdentity`, `datumResults`) left empty. Test: `TestCompatibilityMatrixNewCLIAgainstOldDaemonCapabilities`. |
| New CLI → old daemon: endpoints absent in the old release | Fails clearly (contract-tested) | Missing endpoints return an HTTP 404; the current client surfaces a readable `*client.Error` with status 404 instead of an empty/decode failure (e.g. healthy `GET /api/v1/health` or manifest endpoints against a v0.3.9 daemon). Features introduced after v0.3.21 (deployment idempotency/outcome routes, backfill historical job-binding/pipeline-snapshot routes) likewise require a newer daemon; there is no silent fallback. |
| Old worker → new daemon | Supported (contract-tested) | `execRequest` is unchanged since v0.3.9; additive `shipFile.digest` is ignored by old workers, and `cacheRef` is only sent to workers advertising cache support. Old `execResult` (without `missingInputs`) decodes and executes normally. Host registration body shape is unchanged. Tests: `TestCompatibilityMatrixMixedWorkerDaemonWireContracts`, `TestCompatibilityMatrixMixedHostRegistrationAndWorkerToken`. |
| New daemon → old worker (v0.3.21 cache worker) | Supported (contract-tested) | v0.3.21 `execRequest`/`execResult` already include cache/missingInput shapes; current requests/results decode with the same additive fields. |
| Old daemon → new worker | Supported (contract-tested) | Older `execRequest` bodies (v0.3.9/v0.3.18 fixtures, no cache fields) decode into the current request type; `execResult` additions are `omitempty` so old daemons ignore them. |
| Worker token (`SANDMAN_WORKER_TOKEN` / `X-Sandman-Worker-Token`) | Supported when both ends are configured | The shared token exists since v0.3.9; the header is additive and worker endpoints are default-off when unset. A legacy worker without the header meeting a token-enforcing daemon fails clearly with 401 + `WWW-Authenticate: Bearer realm="sandman-worker"` before registration/execution (`fail` outcome); a legacy worker with the token joins (`pass` outcome). Tests: `TestCompatibilityMatrixMixedHostRegistrationAndWorkerToken`, `TestCompatibilityMatrixWorkerTokenIsAdditiveHeader`, plus existing `worker_token_test.go`. |
| Mixed old/new workers against one daemon | Supported (contract-tested) | Placement is keyed by host name/address/labels/GPUs; cache fields are advisory and only used when a host advertises cache support. Workers do not share daemon state files; heartbeat/registration is in-memory per daemon. |
| Worker/daemon capability and version negotiation | Supported with explicit refusal/warnings | Registration advertises `version`, `protocol`, and `capabilities`; legacy registrations omitting them are accepted as protocol 0 with `legacyProtocol: true` and a `compatibilityWarning`. Same-major minor/patch skew and unparseable versions negotiate with a warning; unsupported protocol versions and major-version skew are refused with HTTP 426 before registry mutation. `GET /api/v1/capabilities` reports daemon version, protocol range, advertised daemon capabilities, and known worker capabilities. CLI `sandman capabilities` exposes the same document (see [worker capabilities](capabilities.md)). Matrix outcome probes cover legacy-registration warning, current registration, minor-skew warning, unparseable-version warning, and 426 refusal for major skew or unsupported protocol (`TestCompatibilityMatrixExpectedOutcomes`). Unit/integration tests: `TestHostRegistrationLegacyAndCurrentCapabilities`, `TestHostRegistrationRefusesUnsupportedProtocolAndMajorVersion`, `TestCapabilitiesEndpointAdvertisesProtocolAndFeatures`. |

## Persisted state compatibility

| Fixture | Current load after startup migration | Notable migrations/limitations |
| --- | --- | --- |
| v0.3.9 state (`jobs`, `pipelines`, `triggers`, `transactions`, repo/tag store) | Loads (`TestPreviousReleaseStateFixturesLoadAndMigrate`) | Job has no input bindings (`inputBindingVersion` 0) and uses the documented legacy binding compatibility path; no embedded manifest (manifest is derived lazily for terminal jobs). Trigger ledger is version-less with a `.seen.json` sidecar → migrated to `version: 2` with processed entries and sidecar removal. Repo commit/tag store loads unchanged. |
| v0.3.18 state (`jobs` with bindings + manifest, `pipelines`, `artifacts`, `health`, `triggers`, `transactions`) | Loads | Input bindings v1 and embedded/returned manifest schemaVersion 1 are preserved. Artifact manifest schemaVersion 1 loads. Trigger ledger version 1 → v2 rewrite. Health tracker loads. |
| v0.3.21 state (adds `backfills` schemaVersion 1) | Loads | Backfill schemaVersion 1 → v2: `inputPolicy: "original"`, legacy reconstruction warning appended once, all fields preserved; items without frozen execution plans reconstruct bindings at dispatch or fail explicitly. Job/artifact/health records load as above. |
| Synthetic pre-schema records (artifact manifest / embedded job manifest missing `schemaVersion`, v1 backfill with sentinel) | Loads (`TestSyntheticLegacyRecordsMigratePreservingFields`) | Schema fields materialized; unknown sentinel fields preserved; warnings not duplicated on replay. |
| Record schemaVersion newer than supported (job manifest >1, artifact >1, backfill >2, trigger >2) | Refused | `ErrNewerVersion` naming the field/version; no rewrite. Test: `TestMigrationRefusesNewerRecordSchema`, trigger migration paths, and the `newer-record-schema-refusal` matrix case. |

Before/after state-dir snapshots, load tests, and idempotent replay are covered
by `internal/migrations` tests; startup hook idempotency and fixture loads are
covered by `metadata_migrations_test.go`. The compatibility matrix re-runs the
three release state fixtures and the synthetic pre-schema fixtures through
startup migration and current loaders in
`TestCompatibilityMatrixExpectedOutcomes` (`state-*-load-migrate`,
`synthetic-legacy-records-migrate`, `newer-record-schema-refusal`).

## Backup and manifest compatibility

| Combination | Status | Evidence / behavior |
| --- | --- | --- |
| v0.3.9 backup → current `backup verify` | Unsupported, explicit error | v0.3.9 wrote an unversioned tar.gz with no `manifest.json`; current verify fails `missing manifest.json`. Manual restore (extract into stopped state dir) was contract-tested with the current startup migration (`TestPreviousReleaseBackupFixtures.../v0.3.9-unversioned`). |
| v0.3.18 / v0.3.21 backup → current `backup verify` | Unsupported as-is, explicit error | Format is `sandman-backup` v1 with valid entry checksums, but the declared state inventory predates `backfills` and `metadata`; current verify rejects with `missing state root "backfills"`. The fixture manifests are accepted by the release's own verifier contract (`legacyBackupVerify`), pinning the exact legacy format. |
| v0.3.18 / v0.3.21 backup extraction → current startup | Supported (contract-tested) | The state files in the fixtures are the same records loaded by `TestPreviousReleaseStateFixturesLoadAndMigrate`; extracting an old archive into a stopped state dir and starting this release bootstraps `metadata/` and applies migrations. Verify with the matching release binary (or accept the documented inventory limitation) before extracting. |
| Current backup → current `backup verify` | Supported | `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`; manifest v1, full current inventory, includes `metadata/versions.json`. |
| Current backup → v0.3.21 CLI verifier | Supported (contract-tested) | Current backups keep `sandman-backup` v1 and include a superset of the release's state roots/entries; the legacy verifier logic accepts the archive (`legacyBackupVerify`). Extra roots are ignored by the old verifier as long as every archive entry is listed. |
| Current backup → v0.3.9 CLI | Contract-limited | v0.3.9 has no manifest verifier; restore is manual extraction. Additive record fields should be ignored by old decoders, but executable old-binary restore is not tested; use a pre-upgrade backup for rollback. |
| Restored current backup → older migration-framework binary | Refused explicitly | `metadata/versions.json` is restored with the backup; an older registry reading a newer family version returns `ErrNewerVersion` before serving. Tested in `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`. |
| Corrupt/truncated/duplicate manifest or entries | Rejected | Existing `internal/backup`/CLI verifier tests; old fixture manifests are checked for entry sizes/SHA-256 before use. |

The backup/rollback matrix cases are executed by
`TestCompatibilityMatrixExpectedOutcomes`: old backup fixtures fail current
verification (`backup-v0.3.9-current-verify`,
`backup-v0.3.18-current-verify`, `backup-v0.3.21-current-verify`), match their
release verifier contract where one exists (`backup-v0.3.18-legacy-verify`,
`backup-v0.3.21-legacy-verify`), extract and load through current startup
(`backup-*-restore-startup`, `backup-v0.3.9-manual-restore-startup`), current
backups verify and remain legacy-verifier compatible
(`backup-current-current-verify`, `backup-current-legacy-verifier`), and
v0.3.9 has no manifest verifier (`backup-v0.3.9-legacy-verifier`,
`backup-current-v0.3.9-cli`, both `unsupported`).

## Rollback and downgrade outcomes

See [migrations.md](../operations/migrations.md#rollback-and-downgrade-constraints) for the
full rules. Operators should treat backup-before-upgrade as mandatory: current
binary's backup preserves the metadata registry; pre-release backups do not
carry it.

| Rollback path | Outcome | Evidence / limitation |
| --- | --- | --- |
| Restore a pre-upgrade backup into a stopped state dir, then start the previous binary | Supported procedure (`pass` at extraction/current-startup contract) | Manual extraction into an empty state dir plus current startup migration loads the restored records (`rollback-pre-upgrade-backup-restore`, `backup-*-restore-startup`). Previous-release binary execution is not retained in this harness (`unsupported` below). |
| Restore a current backup, then run an older migration-framework binary | Fail explicit refusal (`fail`) | `metadata/versions.json` is restored with the archive; an older registry reading a newer family version returns `migrations.ErrNewerVersion` before serving (`rollback-restored-current-backup-older-binary`, `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`). |
| In-place downgrade to pre-framework releases (v0.3.9-v0.3.21) | Unsupported/contract-limited (`unsupported`) | Those binaries do not read `metadata/versions.json` and do not refuse newer state. Record migrations are additive/read-compatible with v0.3.21 readers, but trigger ledger v2 and removed `.seen.json` sidecars can lose v0.3.9 replay state, and executable old-binary restore is not tested (`rollback-downgrade-pre-framework`). Restore a pre-upgrade backup instead. |
| In-place downgrade across migration-framework releases | Fail explicit refusal (`fail`) | Older framework binaries refuse newer registry/family versions with `ErrNewerVersion`; recover by restoring a pre-upgrade backup, not by editing the registry. |
| Current backup -> current startup | Supported (`pass`) | Current backup verifies, includes `metadata/versions.json`, and restores into a no-op compatible startup state (`backup-current-current-verify`). |

## Explicit limitations

- No previous-release binaries are retained. Every old-CLI/old-daemon/old-worker
  row is contract-tested from reconstructed wire/record fixtures
  (`testdata/migrations/provenance.json`), not by executing tagged release
  binaries. The `unsupported` outcomes record combinations that cannot be
  executed here, including post-release endpoints in old clients and the
  v0.3.9 verifier path.
- v0.3.9 backups have no manifest; v0.3.18/v0.3.21 manifests declare a state
  inventory that predates `backfills` and `metadata`. Current verification
  rejects those old archives explicitly; restore extraction and current startup
  migration are contract-tested, while verification with the matching old
  binary is not.
- Restoring with an old binary and in-place downgrade to pre-framework releases
  are not executed by this harness. The documented safe rollback is to restore
  a verified backup taken before the upgrade and start the previous binary;
  migrating state forward again on the current binary is what the automated
  fixtures pin.
- `fail` outcomes in the matrix are intentional explicit refusals/errors (401,
  404, 426, `ErrNewerVersion`, backup verify rejection), not permission to
  silently fall back or ignore version skew.
