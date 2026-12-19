# Cross-release compatibility matrix

This document states the tested compatibility matrix across the previous
releases captured in `testdata/migrations` (v0.3.9, v0.3.18, v0.3.21) and the
current tree. Fixture provenance (source tag/commit, struct/storage sources,
and construction method) is in `testdata/migrations/provenance.json`; the
migration framework, upgrade procedure, and rollback constraints are in
[migrations.md](migrations.md).

The test harness does not retain previous-release binaries, so cross-version
CLI/worker/daemon combinations are pinned by **wire and record contract tests**
using the tagged releases' request/response/record shapes, endpoint inventory,
and protocol handshake, not by spawning old binaries. Claims below say
"contract-tested" when that is the level of evidence; no executable old-binary
compatibility is claimed.

## Protocol and API compatibility

| Combination | Status | Evidence / behavior |
| --- | --- | --- |
| Old CLI → new daemon: text protocol handshake | Supported (contract-tested) | `HELLO sandman/0.1` (unchanged v0.3.9-v0.3.23) receives `OK node=... docker=... version=...`; old `NODES`/`STATS`/`RUN` commands route as before. Test: `TestCompatOldCLITextHandshakeWithCurrentDaemon`. |
| Old CLI → new daemon: HTTP endpoints/bodies | Supported for pre-existing endpoints (contract-tested) | Endpoint inventory and request bodies recorded from the tagged clients (repos, pipelines, jobs, hosts, services, secrets, tags, transactions, logs, dag, metrics, health, backup, manifests) route on the current API; legacy repo/secret/pipeline/transaction bodies are accepted. Test: `TestCompatOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon`. New features remain unavailable to the old CLI by nature. |
| New CLI → old daemon (v0.3.9, v0.3.18, v0.3.21): existing calls | Supported (contract-tested) | Old `/api/v1/version` and job-list response shapes decode with current client types; v0.3.18/v0.3.21 manifest documents (`schemaVersion: 1`) decode with additive post-v0.3.21 fields (`sideEffects`, `executionIdentity`, `datumResults`) left empty. Test: `TestCompatNewCLIAgainstOldDaemonCapabilities`. |
| New CLI → old daemon: endpoints absent in the old release | Fails clearly (contract-tested) | Missing endpoints return an HTTP 404; the current client surfaces a readable `*client.Error` with status 404 instead of an empty/decode failure (e.g. healthy `GET /api/v1/health` or manifest endpoints against a v0.3.9 daemon). Features introduced after v0.3.21 (deployment idempotency/outcome routes, backfill historical job-binding/pipeline-snapshot routes) likewise require a newer daemon; there is no silent fallback. |
| Old worker → new daemon | Supported (contract-tested) | `execRequest` is unchanged since v0.3.9; additive `shipFile.digest` is ignored by old workers, and `cacheRef` is only sent to workers advertising cache support. Old `execResult` (without `missingInputs`) decodes and executes normally. Host registration body shape is unchanged. Test: `TestCompatMixedWorkerDaemonWireContracts`, `TestCompatMixedHostRegistrationAndWorkerToken`. |
| New daemon → old worker (v0.3.21 cache worker) | Supported (contract-tested) | v0.3.21 `execRequest`/`execResult` already include cache/missingInput shapes; current requests/results decode with the same additive fields. |
| Old daemon → new worker | Supported (contract-tested) | Older `execRequest` bodies (v0.3.9/v0.3.18 fixtures, no cache fields) decode into the current request type; `execResult` additions are `omitempty` so old daemons ignore them. |
| Worker token (`SANDMAN_WORKER_TOKEN` / `X-Sandman-Worker-Token`) | Supported when both ends are configured | The shared token exists since v0.3.9; the header is additive and worker endpoints are default-off when unset. A legacy worker without the header meeting a token-enforcing daemon fails clearly with 401 + `WWW-Authenticate: Bearer realm="sandman-worker"` before registration/execution; a legacy worker with the token joins. Tests: `TestCompatMixedHostRegistrationAndWorkerToken`, `TestCompatWorkerTokenIsAdditiveHeader`, plus existing `worker_token_test.go`. |
| Mixed old/new workers against one daemon | Supported (contract-tested) | Placement is keyed by host name/address/labels/GPUs; cache fields are advisory and only used when a host advertises cache support. Workers do not share daemon state files; heartbeat/registration is in-memory per daemon. |
| Worker/daemon capability and version negotiation | Supported with explicit refusal/warnings | Registration advertises `version`, `protocol`, and `capabilities`; legacy registrations omitting them are accepted as protocol 0 with `legacyProtocol: true` and a `compatibilityWarning`. Same-major minor/patch skew and unparseable versions negotiate with a warning; unsupported protocol versions and major-version skew are refused with HTTP 426 before registry mutation. `GET /api/v1/capabilities` reports daemon version, protocol range, advertised daemon capabilities, and known worker capabilities. CLI `sandman capabilities` exposes the same document (see [worker capabilities](capabilities.md)). Tests: `TestHostRegistrationLegacyAndCurrentCapabilities`, `TestHostRegistrationRefusesUnsupportedProtocolAndMajorVersion`, `TestCapabilitiesEndpointAdvertisesProtocolAndFeatures`. |

## Persisted state compatibility

| Fixture | Current load after startup migration | Notable migrations/limitations |
| --- | --- | --- |
| v0.3.9 state (`jobs`, `pipelines`, `triggers`, `transactions`, repo/tag store) | Loads (`TestPreviousReleaseStateFixturesLoadAndMigrate`) | Job has no input bindings (`inputBindingVersion` 0) and uses the documented legacy binding compatibility path; no embedded manifest (manifest is derived lazily for terminal jobs). Trigger ledger is version-less with a `.seen.json` sidecar → migrated to `version: 2` with processed entries and sidecar removal. Repo commit/tag store loads unchanged. |
| v0.3.18 state (`jobs` with bindings + manifest, `pipelines`, `artifacts`, `health`, `triggers`, `transactions`) | Loads | Input bindings v1 and embedded/returned manifest schemaVersion 1 are preserved. Artifact manifest schemaVersion 1 loads. Trigger ledger version 1 → v2 rewrite. Health tracker loads. |
| v0.3.21 state (adds `backfills` schemaVersion 1) | Loads | Backfill schemaVersion 1 → v2: `inputPolicy: "original"`, legacy reconstruction warning appended once, all fields preserved; items without frozen execution plans reconstruct bindings at dispatch or fail explicitly. Job/artifact/health records load as above. |
| Synthetic pre-schema records (artifact manifest / embedded job manifest missing `schemaVersion`, v1 backfill with sentinel) | Loads (`TestSyntheticLegacyRecordsMigratePreservingFields`) | Schema fields materialized; unknown sentinel fields preserved; warnings not duplicated on replay. |
| Record schemaVersion newer than supported (job manifest >1, artifact >1, backfill >2, trigger >2) | Refused | `ErrNewerVersion` naming the field/version; no rewrite. Test: `TestMigrationRefusesNewerRecordSchema` and trigger migration paths. |

Before/after state-dir snapshots, load tests, and idempotent replay are covered
by `internal/migrations` tests; startup hook idempotency and fixture loads are
covered by `metadata_migrations_test.go`.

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

## Rollback safety summary

See [migrations.md](migrations.md#rollback-and-downgrade-constraints) for the
full rules. Operators should treat backup-before-upgrade as mandatory: current
binary's backup preserves the metadata registry; pre-release backups do not
carry it. In-place downgrade to a binary that implements the migration runner
is refused when versions are newer; in-place downgrade to pre-framework
releases is not refused by those binaries and may lose semantics (notably
v0.3.9 trigger replay state after the `.seen.json` merge), so restore a
pre-upgrade backup when downgrading across those boundaries.
