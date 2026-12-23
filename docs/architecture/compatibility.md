# Compatibility and mixed-version interoperation

Status: Stable — architecture contract for additive wire and record
evolution, schema refusal, migration boundaries, mixed-version fleets,
backup compatibility, and rollback.

This document describes how Sandman keeps daemons, CLIs, workers, persisted
records, backups, and releases interoperating across upgrades, and where an
older or newer component must refuse instead of silently degrading. The
normative behavioral contract remains
[compatibility and mixed-version interoperation](correctness-invariants.md#14-compatibility-and-mixed-version-interoperation);
the tested matrix and detailed outcomes are in the
[cross-release compatibility matrix](../reference/compatibility.md), and the
support window, evidence lanes, moving scenario requirements, and reporting
contract are in the
[compatibility support policy](../contributing/compatibility-support-policy.md).
This page synthesizes the architecture and boundaries of those documents.

Related decisions and procedures:
[ADR 0019](../adr/0019-schema-compatibility-and-mixed-version-interoperation.md)
(schema compatibility and mixed-version interoperation),
[ADR 0001](../adr/0001-input-binding-late-binding-replay.md) (legacy
binding read path), [ADR 0002](../adr/0002-immutable-execution-plan.md)
(strict plan schema and refusal),
[ADR 0018](../adr/0018-crash-consistent-metadata-and-recovery.md)
(migration and backup compatibility),
[worker and daemon capabilities](../reference/capabilities.md),
[migrations](../operations/migrations.md),
[upgrade and interrupted-migration recovery](../operations/upgrade-recovery.md),
[rolling worker upgrades](../operations/rolling-upgrades.md),
[worker draining](../operations/worker-draining.md), and
[released-binary compatibility matrix](../contributing/compatibility-binary-matrix.md).

## Guarantees

### Additive evolution with explicit version refusal

Within a supported schema, new evidence and optional fields are additive,
default to empty or `omitempty` on the wire, and are ignored by older decoders
where the contract allows unknown fields. Per-record `schemaVersion` values
and metadata-family registry versions are independent compatibility contracts.
A newer record schema, a newer family version, an unknown persisted positive
family, or an unsupported registry format is refused with an explicit error
and no rewrite — there is no best-effort decode or silent downgrade.

An older stored record version loads only through a registered contiguous
migration path. Legacy read paths are explicit and bounded: version-0 input
bindings match frozen input commits by original repository/branch and fail
when an unmatched side or retargeted watched identity cannot be reconstructed;
legacy records without frozen execution plans or datum results remain readable
and executable through their documented request compatibility path; legacy
side-effect policies default to historical scope for replay/backfill lineage
and live scope for ordinary jobs; legacy outcomes are derived on read without
mutating the record. Legacy paths fail closed when required identity or
evidence is unavailable and never re-resolve current branch heads.

Migrations preserve documented unknown raw fields and never rewrite secret
values. New evidence that cannot be represented within the current schema
requires a new schema version and explicit refusal rules, not an additive
semantic field hidden inside an existing version.

### Mixed daemon, CLI, and worker negotiation

The daemon advertises its version, protocol range, and capabilities at
`GET /api/v1/capabilities` and `sandman capabilities [--json]`; workers
advertise version, protocol, and capabilities at registration. The
negotiation contract in [capabilities.md](../reference/capabilities.md) is:

- Legacy registrations omitting protocol/version/capabilities are accepted as
  protocol `0` with `legacyProtocol: true` and a compatibility warning.
- Matching protocol with same-major minor/patch skew or unparseable versions
  negotiates with an explicit warning; matching versions register cleanly.
- Unsupported protocol versions and major-version skew are refused with HTTP
  `426` before any registry mutation.
- Missing endpoints introduced after an older release return HTTP `404` and a
  typed client error; a newer feature has no silent fallback on an older peer.
- A worker without the shared worker-token header meeting a token-enforcing
  daemon fails clearly before registration or execution; the token header is
  additive and enforcement is off when no token is configured.
- Mixed old and new workers against one daemon are supported for the additive
  wire contract; optional capabilities such as input cache, streaming input,
  worker draining, backup schedules, and chunked backfill are used only when
  advertised. Unknown capability strings are preserved for diagnostics and do
  not enable behavior by themselves.

### Persisted state and migration compatibility

Previous-release state fixtures (`v0.3.9`, `v0.3.18`, `v0.3.21`) load after
startup migration through the ordered, resumable migration runner described
in [durability.md](durability.md) and [migrations.md](../operations/migrations.md):

- Version-0 job records use the legacy input-binding path; version-1
  bindings and embedded schema-version-1 manifests are preserved.
- Artifact and job manifest schema versions are materialized where absent and
  unknown sentinel fields are preserved.
- Version-less or version-1 trigger ledgers with `.seen.json` sidecars migrate
  to version 2 with processed entries and sidecar removal; the ledger write
  precedes sidecar removal so retries deduplicate.
- Backfill schema version 1 migrates to version 2 with `inputPolicy:
  "original"` and a one-time legacy reconstruction warning while preserving
  fields; items without reconstructable bindings fail explicitly rather than
  running with unresolved empty sides.
- Records with a schema version newer than supported are refused
  (`ErrNewerVersion`) without rewrite; newer/unknown registry state,
  unsupported migration paths, and corrupt registries are refused before
  serving.
- Identity and object-store migration families have their own strict schema
  refusal and preservation rules; baseline append-only families such as audit
  and logs follow their documented read-compatible contracts. Capability-gated
  optional roots remain opt-in partial implementations with their own
  non-claims.

### Backup and rollback compatibility

Current backups preserve the `sandman-backup` version-1 manifest format and
include the current state inventory plus the metadata migration registry. An
older verifier that accepts every listed entry can verify a current archive
when the state roots are a superset of its expected inventory. Older archives
predating the current state inventory or carrying no manifest fail current
`backup verify` explicitly; their state files remain extractable into a
stopped state directory and load through current startup migration when
handled safely.

Restoring a current backup preserves `metadata/versions.json`, so an older
framework-aware binary refuses to serve newer state (`ErrNewerVersion`) before
reading state. In-place downgrade across migration-framework releases is
therefore refused; in-place downgrade to pre-framework releases is
contract-limited because those binaries do not guard newer state. The safe
rollback is restoring a verified pre-upgrade backup into a stopped state
directory and starting the previous binary; backup-before-upgrade is
mandatory. See [migrations.md](../operations/migrations.md#rollback-and-downgrade-constraints)
and [upgrade-recovery.md](../operations/upgrade-recovery.md).

### Rolling upgrades and worker drain

A rolling upgrade replaces workers one at a time through the control plane's
drain/undrain contract. Draining is a durable administrative mark keyed by
worker name under the health state root; it removes the host from new
placement before scoring or constraints, while in-flight leases finish or
cancel per the drain policy (`wait` or `cancel`) and queued work re-evaluates
after undrain. Drain marks survive restarts and re-registration. An upgrade
does not reinterpret or rewrite in-flight job records: drain state, leases,
and placement belong to the control plane. Operators verify protocol and
capability compatibility before treating rolled workers as eligible, and
daemon state migrations are never run in place against a live mixed binary
fleet; the stop-upgrade-validate procedure applies to the daemon.

### Compatibility evidence and support window

Compatibility claims are layered by evidence lane and never upgraded between
lanes:

- **Contract-fixture lane** — `make test-compatibility` runs
  `TestCompatibilityMatrix*` against checked-in reconstructed wire, record,
  state, and backup fixtures and the current tree; it is deterministic and
  network-free.
- **Offline harness self-test** — `make test-compatibility-binary` runs
  `scripts/compat-matrix-test.sh` with fake `file://` release assets, stub
  binaries, and stub Docker to verify harness lifecycle, checksums, tamper
  handling, case expectations, and result schema. The extracted
  `scripts/lib/compat/*` components are covered first by
  `make test-compatibility-lib` (`scripts/compat-matrix-lib-test.sh` and
  `scripts/compat-matrix-lib-components-test.sh`), hermetic tests of common
  primitives, artifact failure modes, result schema/truncation, stub
  environment/HTTP/cleanup helpers, and scenario inventory/wiring.
- **Released-binary lane** — the thin `scripts/compat-matrix.sh` CLI over the
  sourced `scripts/lib/compat/*` libraries downloads pinned release assets,
  verifies published checksums and pinned fixtures, and executes isolated
  daemon, worker, and CLI processes; real runs need network access and Docker
  for active-job cases.
- **Manual or explicit-override runs** count as qualification only when they
  match a required scenario's tags, platform, active-job image, and pass
  criteria and are reported as such.

Every combination outcome is `pass` (compatible behavior verified), `fail`
(the combination is expected to fail explicitly and the refusal is pinned,
such as HTTP 401/404/426, unknown-field rejection, backup verification
rejection, or `ErrNewerVersion`), or `unsupported` (not executable in the
harness or outside the claim, with the precondition recorded). A matched
`fail` is a harness success; `unsupported` is never counted as a passing
compatibility result, and `matched` is independent of the outcome category.

The support policy defines the moving support window as the current release
and the two immediately preceding published releases, plus the permanently
pinned historical regression pair (`v0.3.30` to `v0.3.31`). `linux-amd64` is
the required platform for release qualification; other platforms are
separate evidence when matching fixtures and hosts exist. Required moving
scenarios and result/reporting evolution are normative requirements in
[compatibility-support-policy.md](../contributing/compatibility-support-policy.md);
until a moving-scenario result artifact is recorded, the policy's own
implementation-status statement governs what may be claimed. No claim from
one evidence lane upgrades another.

## Boundaries and scope

In scope: daemon/CLI/worker wire and capability negotiation; persisted record
schema versions and the metadata migration registry; previous-release state
load and migration; backup archive compatibility and verification outcomes;
rollback and downgrade boundaries; rolling worker upgrade/drain semantics;
JSON/wire/state path compatibility surfaces; and the evidence-lane, outcome-
category, and support-window policy that governs compatibility claims.

Adjacent authorities:

- Atomic writes, migration runner mechanics, backup capture/verification, and
  recovery: [durability.md](durability.md),
  [migrations.md](../operations/migrations.md), and
  [backup.md](../operations/backup.md).
- Job lifecycle, plan and manifest schemas, historical modes, and outcomes:
  [execution-lifecycle.md](execution-lifecycle.md) and
  [provenance.md](provenance.md).
- Security, authentication modes, worker token scope, and secret isolation:
  [authentication and trust boundary](../operations/authentication.md) and
  [threat model](../concepts/sandman-threat-model.md).
- Bounded replication, object-store mirror, federation, and capacity slices
  carry their own compatibility and non-claim boundaries in
  [feature-boundaries.md](feature-boundaries.md); none expands this
  compatibility contract into live federation or multi-tenant qualification.

Out of scope: long-term support or backport lines; in-place daemon downgrade
across a migration boundary; semantic compatibility for fields a decoder is
allowed to ignore; execution of retained old binaries in the default
contract-fixture harness; cross-platform qualification without matching
release fixtures and hosts; and operational Kubernetes rollout/drain
procedures beyond the documented control-plane contract.

## Failure and recovery semantics

| Situation | Failure behavior | Recovery |
| --- | --- | --- |
| Worker protocol/major mismatch or unsupported protocol range | HTTP `426` refusal before registry mutation; no placement. | Use a worker and daemon within the supported protocol/major range; drain/upgrade the incompatible worker. |
| Legacy registration omitted version/protocol/capabilities | Accepted as protocol `0` with `legacyProtocol: true` and a warning; capabilities are not fabricated. | Upgrade the worker; inspect the compatibility warning/capability document. |
| New client calls an endpoint absent on an old daemon | HTTP `404` surfaced as a typed, readable client error; no empty/decode fallback. | Upgrade the daemon or use an older client path; do not rely on post-release features against the old daemon. |
| Newer/unknown state, newer record schema, corrupt registry, or missing migration path | Startup or record load refuses explicitly without writing state (`ErrNewerVersion`, `ErrCorruptRegistry`, `ErrUnsupportedMigration`); daemon does not serve. | Install a matching/newer binary, fix the underlying record/disk condition, or restore a verified pre-upgrade backup with the matching previous binary. Never edit or delete registry/journal/records to force a load. |
| Interrupted migration step | Registry retains last committed version and hint names the interrupted step; partially rewritten records are individually atomic; retry replays idempotently. | Restart the same binary; preserve diagnostics; do not delete `metadata/migration.json` to clear it. A corrupt hint is cleared safely and cannot skip a step. |
| Failed migration step | Startup aborts with error, journal, and last committed version; no partial serving. | Fix the disk/permission/record condition and restart the same binary, or restore a verified pre-upgrade backup. |
| Old backup verification | Missing manifest or incomplete state inventory fails `backup verify` explicitly; corrupt/truncated/duplicate entries are rejected. | Verify with the matching release binary where its verifier exists, or extract safely into a stopped state directory and let current startup migration handle the state; restore-drill first. |
| Restoring current backup into an older framework binary | Refused before serving due to newer registry/family version (`ErrNewerVersion`); state is not rewritten. | Start a matching/newer binary or restore the pre-upgrade backup with the previous binary. |
| In-place downgrade across migration boundary / pre-framework releases | Framework-aware older binaries refuse; pre-framework releases do not guard newer state and are contract-limited (for example removed trigger `.seen.json` state can be lost). | Restore a verified pre-upgrade backup into a stopped state directory and start the previous binary; do not downgrade in place across a migration boundary. |
| Lost deployment or worker response | Retry with the same idempotency key/outcome discovery; never compensate by hand-editing state. | Use the recorded outcome or drain/undrain recovery; inspect capabilities for skew. |
| Rolling upgrade finds incompatible or unhealthy worker | Drain the host first with the documented wait/cancel policy; do not place new work on the incompatible worker; in-flight jobs settle through the control plane. | Roll back the worker pin/image using the previous known-good release or finish draining/replacing the worker; keep daemon state migrations offline from the mixed fleet. |
| Compatibility fixture/result mismatch | Run/harness fails with a mismatch; an unexpected error in a `pass` case or a refusal without required contract wording is not accepted. | Fix the contract, fixture, or expectation together; refresh observations for a new release pair; never fabricate `pass` or downgrade `unsupported` to pass. |

Compatibility refusal is deliberate; see
[correctness and mixed-version recovery](correctness-invariants.md#14-compatibility-and-mixed-version-interoperation)
and [upgrade and interrupted-migration recovery](../operations/upgrade-recovery.md).

## Enforcing tests and gates

- Contract-fixture matrix and outcome fixture:
  `TestCompatibilityMatrixExpectedOutcomes`,
  `TestCompatibilityMatrixOldCLITextHandshakeWithCurrentDaemon`,
  `TestCompatibilityMatrixOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon`,
  `TestCompatibilityMatrixNewCLIAgainstOldDaemonCapabilities`,
  `TestCompatibilityMatrixMixedWorkerDaemonWireContracts`,
  `TestCompatibilityMatrixMixedHostRegistrationAndWorkerToken`,
  `TestCompatibilityMatrixWorkerTokenIsAdditiveHeader`,
  `testdata/compatibility/expected-outcomes.json`,
  `make test-compatibility`, and `make test-compatibility-binary`.
- Persisted-state, backup, and migration compatibility:
  `TestPreviousReleaseStateFixturesLoadAndMigrate`,
  `TestPreviousReleaseBackupFixturesHaveExplicitLimitations`,
  `TestSyntheticLegacyRecordsMigratePreservingFields`,
  `TestMigrationFixtureProvenanceAndDirectories`,
  `TestMigrationRefusesNewerRecordSchema`,
  `TestNewerAndUnsupportedStateRefused`,
  `TestInterruptedMigrationRecoveryForEveryFamily`,
  `TestBackfillMigrationCrashMidFamilyIsResumable`,
  `TestTriggerMigrationCrashBetweenLedgerAndSidecar`,
  `TestStaleJournalAfterRegistryCommitIsClearedWithoutRerun`,
  `TestCorruptJournalIsClearedAndCannotSkipMigration`,
  `TestNoTempFilesLeftAfterApplyAndFault`,
  `TestRegistrySchemaVersionsStable`,
  `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`.
- Record-level legacy and refusal contracts:
  `TestLegacyBasicAndDisabledCompatibility`,
  `TestJobOutcomeLegacyDerivedOnRead`,
  `TestExecutionPlanLoadValidationAndLegacyCompatibility`,
  `TestSideEffectPolicyLegacyDefaults`, `TestLegacyBindingsCompatibility`,
  `TestLegacyRequestCompatibilityAndUnsatisfiedBindings`,
  `TestJobManifestLegacyRecordWithoutDatumResultsCompatible`,
  `TestIdentityV2MigrationRefusalAndStrictState`,
  `TestObjectStoreConfigMigrationPreservesFieldsAndNoOps`,
  `TestObjectStoreConfigMigrationRefusesNewerSchema`,
  `TestHostRegistrationLegacyAndCurrentCapabilities`.
- Worker token, draining, and legacy worker registration:
  `TestWorkerDrainQueuesJobAndUndrainRestoresPlacement`,
  `TestRegisterHostRequiresWorkerToken`,
  `TestRegisterHostWorkerTokenCoexistsWithBasicAuth`,
  `TestRegisterHostWorkerTokenDefaultOff`,
  `TestRegisterHostSendsWorkerToken`,
  `TestWorkerExecRequiresWorkerToken`,
  `TestWorkerExecWorkerTokenDefaultOff`,
  `TestExecOnHostSendsWorkerToken`,
  `TestExecOnWorkerSendsTokenFromEnv`.
- Released-binary harness and observations:
  `scripts/compat-matrix.sh`, `scripts/lib/compat/*`,
  `scripts/compat-matrix-lib-test.sh`,
  `scripts/compat-matrix-lib-components-test.sh`,
  `scripts/compat-matrix-test.sh`,
  `make test-compatibility-lib`, `make test-compatibility-binary`,
  `make test-compatibility-releases` (network-dependent opt-in),
  [compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md),
  `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json`,
  and the opt-in `compatibility-releases` workflow.
- Release-qualification wiring: `make qualify-consistency`,
  `make test-json-contracts`, `make test-contracts`,
  `make test-architecture`, `make test-compatibility`,
  `make test-compatibility-binary`, and the `correctness` CI job in
  [correctness invariants enforcement](correctness-invariants.md#16-enforcement-and-ci).
  See also [release qualification gates](../contributing/release-qualification.md).

## Compatibility expectations

- Additive wire/record evolution is required within a supported schema;
  unknown newer schemas, newer registry/family versions, corrupt registries,
  and unsupported migration paths are fail-closed refusals, never best-effort
  decode. Legitimate repairs are a matching/newer binary, a fix to the
  underlying state condition, or restore of a verified pre-upgrade backup.
- Published wire fields, flags, JSON envelope/error names, persisted state
  paths, schema identifiers, and compatibility headers are compatibility
  surfaces; changing or removing them requires a separate versioned change
  with updated docs/tests and migration/deprecation handling. Unknown optional
  fields tolerated by a decoder are not permission to add semantic fields
  without a schema-version decision.
- Compatibility claims must name their evidence lane and may not upgrade
  contract-fixture evidence into executable old-binary evidence. Moving
  support is `{N, N-1, N-2}` by release order, with `linux-amd64` required for
  release qualification and the fixed historical regression pair pinned
  permanently; releases outside the window are fail-closed/unsupported, not
  implicit compatibility. The moving-window workflow and result schema are
  implemented only to the extent stated in
  [compatibility-support-policy.md](../contributing/compatibility-support-policy.md).
- Backup-before-upgrade is mandatory for rollback across a migration boundary;
  safe rollback restores a verified pre-upgrade backup into a stopped state
  directory and starts the previous binary. Restoring a current backup into an
  older framework binary is refused; pre-framework downgrade is
  contract-limited and not protected.
- JSON/CLI contracts, exit codes, and structured errors follow
  [JSON output contracts](../reference/json-contracts.md). Compatibility
  matrix `fail` cases are pinned explicit refusals; `unsupported` cases record
  limitations and are never counted as passing compatibility.

## Limitations

- No previous-release binaries are retained by the default compatibility
  harness. Old-CLI/old-daemon/old-worker rows are contract-tested from
  reconstructed wire, record, state, and backup fixtures
  (`testdata/migrations/provenance.json`, `testdata/compatibility/`), not by
  executing tagged release binaries. The opt-in released-binary lane runs
  pinned assets separately; its checked-in observation records one fixed pair
  (`v0.3.30`–`v0.3.31`, `linux-amd64`, 43 cases: 33 pass, 8 expected-fail,
  2 unsupported with Docker active-job preconditions) and is not a
  current-release qualification by itself.
- The moving compatibility workflow, window selection across three releases,
  and result schema direction described in the support policy are normative
  requirements; the current harness remains a fixed-pair contract/observation
  implementation until that workflow records its own passing result artifact.
  Explicit overrides and manual runs are diagnostic evidence, not
  qualification, unless they satisfy the required scenario contract.
- `v0.3.9` backups have no manifest; `v0.3.18`/`v0.3.21` manifests declare a
  state inventory predating `backfills`/`metadata`. Current verification
  rejects those archives explicitly. Extraction into a stopped state
  directory followed by current startup migration is contract-tested, but
  verification with the matching release binary and restore execution with an
  old binary are not executed by this harness.
- Restoring with an old binary and in-place downgrade to pre-framework
  releases are not executed by the harness. Removed trigger `.seen.json`
  state cannot be recovered by `v0.3.9` after trigger-ledger migration;
  restore a pre-upgrade backup. In-place migration never runs against a live
  mixed daemon fleet, and downgrading across a migration boundary is refused
  rather than repaired.
- Active-job released-binary cases require Docker and the configured image;
  without them the case is recorded `unsupported` with a reason, never passed.
  Kubernetes rollout/drain verification is operator-run separate evidence;
  stubbed rollout smoke tests do not qualify a live cluster.
- Compatibility checks are single-host/local-harness unless released-binary
  evidence says otherwise; other platforms require matching release fixtures
  and a host. Network-dependent release matrices are opt-in and not a
  pull-request requirement. Secrets remain excluded from backups and must be
  recreated out of band after restore.
- Compatibility does not create live federation, cross-installation
  active-active replication, cloud object-store authority, or multi-tenant
  isolation; opt-in partial implementations and their non-claims remain
  authoritative in [feature-boundaries.md](feature-boundaries.md).
