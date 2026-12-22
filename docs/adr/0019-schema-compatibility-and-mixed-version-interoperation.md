# ADR 0019: Persisted schema compatibility and mixed-version interoperability

- Status: Accepted
- Date: 2026-12-22
- Scope: Compatibility between daemon, CLI, workers, persisted records, backup
  archives, and previous-release state across rolling upgrades and rollback.
- Related: [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (legacy input-binding read compatibility), [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (plan schema refusal and mode compatibility), [compatibility](../reference/compatibility.md),
  [migrations](../operations/migrations.md), [capabilities](../reference/capabilities.md),
  [rolling upgrades](../operations/rolling-upgrades.md),
  [worker draining](../operations/worker-draining.md),
  [compatibility binary matrix](../contributing/compatibility-binary-matrix.md),
  [upgrade and recovery](../operations/upgrade-recovery.md).

## Context

Daemon, CLI, and worker processes are released independently and can run
mixed versions during a rolling upgrade. Persisted records, backup archives,
and the line-oriented job protocol outlive any one release. Compatibility must
be explicit: an old reader must ignore additive fields it does not know, a
new reader must refuse state it cannot safely interpret, and a missing old
endpoint or unsupported capability must fail visibly rather than silently
degrading.

The project does not retain previous-release binaries for automated tests;
compatibility claims are therefore pinned by wire and record contract fixtures
reconstructed from released versions, and executable old-binary claims are
kept distinct from contract-tested claims.

## Decision

### 1. Additive wire and record evolution, explicit version refusal

- New evidence and optional fields are additive within a supported schema
  version, default to empty or `omitempty` on the wire, and are ignored by
  older decoders where the contract allows unknown fields.
- Per-record `schemaVersion` values and metadata-family registry versions are
  independent compatibility contracts. A newer record schema, newer family
  version, unknown positive family, or unsupported registry format is refused
  with an explicit error and no rewrite. There is no best-effort decode.
- An older stored version loads only through a registered contiguous migration
  path. Legacy read paths are explicit and bounded (for example version-0
  input bindings matched by original repo/branch, or legacy records without
  frozen backfill plans); they fail when required identity or evidence is
  unavailable and never re-resolve current branch heads.
- Unknown fields are preserved where documented during migration; secret
  values are never rewritten.

### 2. Mixed daemon, CLI, and worker negotiation

- The daemon advertises version, protocol range, and capabilities; workers
  advertise version, protocol, and capabilities at registration.
- Legacy registrations omitting protocol/capabilities are accepted as protocol
  0 with `legacyProtocol: true` and a compatibility warning. Same-major minor
  or patch skew and unparseable versions negotiate with a warning. Unsupported
  protocol versions and major-version skew are refused before registry
  mutation.
- New clients calling endpoints absent from an older daemon receive a clear
  HTTP 404/typed client error; features introduced after the older release
  have no silent fallback. The current diagnostic surface is the capabilities
  document and CLI command.
- The worker shared token remains an additive header, and token enforcement is
  off when no token is configured. A worker without the header meeting a
  token-enforcing daemon fails clearly before registration or execution.
- Mixed old and new workers against one daemon are supported for the
  additive wire contract; cache and other optional capabilities are used only
  when advertised by the worker.

### 3. Compatibility fixtures and explicit outcome categories

Compatibility evidence classifies each combination as:

- **pass** — the contract-compatible behavior is verified against released
  fixtures and the current tree;
- **fail** — the combination is expected to fail explicitly and the test pins
  that refusal (401/404/426, backup verification rejection, newer-version
  refusal);
- **unsupported** — the combination cannot be executed in the harness or is
  outside the claim, and its precondition is documented rather than reported
  as passing.

The fixture set pins previous-release state load and startup migration,
synthetic pre-schema records, newer-record refusal, text handshake and HTTP
endpoint/bodies, old/new worker payloads, worker token behavior, backup
verification/extraction, and rollback/downgrade outcomes. A `fail` outcome is
an intentional explicit refusal, never permission to silently fall back.

### 4. Backup compatibility and rollback boundaries

- Current backups preserve the backup manifest format and include a superset
  of older state roots; older verifiers that accept every listed entry can
  verify a current archive.
- Older archives that predate the current state inventory or carry no
  manifest fail current `backup verify` explicitly; their state files remain
  extractable into a stopped state directory and load through current startup
  migration. Operators verify with the matching release binary when its
  verifier exists.
- Restoring a current backup preserves the migration registry, so an older
  framework binary refuses to serve it before reading state. In-place
  downgrade across framework releases is not supported; restore a verified
  pre-upgrade backup and start the previous release.
- In-place downgrade to pre-framework releases is contract-limited because
  those binaries do not guard newer state and may lose newer ledger state.

### 5. Rolling upgrade and drain contract

A rolling upgrade drains workers through the supported drain/undrain procedure,
verifies protocol/capability compatibility before placing work, and keeps a
mixed fleet serving only compatible job payloads. Drain state, in-flight
leases, and job placement are owned by the control plane; an upgrade does not
reinterpret or rewrite in-flight job records.

## Consequences

- Compatibility is a deterministic, tested contract where older binaries are
  not executable in the harness; claims are stated at contract-fixture
  strength, not executable binary strength.
- Operators must back up before upgrading; rollback uses restore of that
  backup rather than in-place downgrade across migration-framework versions.
- New features are additive on existing wire shapes where possible, but an
  older peer either ignores optional fields or fails explicitly with a
  recognizable status/error.
- Persisted state written by a newer release is fail-closed for older
  binaries that enforce the version registry; pre-framework binaries do not
  provide that guard and are not safe in-place downgrade targets.
- Unknown fields tolerated by a decoder are not an invitation to add semantic
  fields without a schema-version decision.

## Alternatives considered

- **Best-effort decode and silent fallback for unknown or newer records.**
  Rejected because it can drop evidence or reinterpret newer semantics.
- **Assume compatibility with all retained releases and skip negotiation.**
  Rejected because protocol, capabilities, and persisted schema change
  independently across releases.
- **Allow in-place downgrade by editing the migration registry.** Rejected
  because the older binary cannot safely interpret newer records; restore the
  pre-upgrade backup instead.
- **Treat missing old endpoints or backup verification failures as empty
  success.** Rejected because absence must surface as a typed refusal, not look
  like an empty result.
- **Rewrite published wire fields or persisted paths to simplify naming.**
  Rejected because wire fields, flags, state paths, and schema identifiers are
  compatibility surfaces; changing them requires a separate versioned change.

## Related contracts

- [Compatibility](../reference/compatibility.md): tested matrix, outcome categories,
  persisted-state fixtures, backup/rollback outcomes, and explicit limits.
- [Migrations](../operations/migrations.md): registry and refusal rules.
- [Capabilities](../reference/capabilities.md): negotiation and diagnostics.
- [Rolling upgrades](../operations/rolling-upgrades.md) and
  [worker draining](../operations/worker-draining.md): operator upgrade procedure.
- [Compatibility binary matrix](../contributing/compatibility-binary-matrix.md): released
  binary observations and limits.
- [Upgrade and recovery](../operations/upgrade-recovery.md): rollback and interrupted
  upgrade handling.
