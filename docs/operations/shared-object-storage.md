# Shared object-store backend and CAS mirror migration

Status: Preview — bounded, opt-in daemon-written filesystem object-store mirror
and CAS migration path; local CAS remains sole authority and worker direct
read, peer transfer, replication, and cloud drivers remain out of scope.

This document describes the bounded, opt-in object-store backend abstraction
and the migration path that mirrors the authoritative local content-addressed
store (CAS) to an operator-provided shared filesystem root. It implements the
bounded backend and migration portion of
[shared-object-storage-and-transfer.md](../architecture/shared-object-storage-and-transfer.md);
worker-to-worker peer transfer, replication, identity/federation, and
cross-installation storage remain out of scope.

Related contracts: [state-ownership.md](state-ownership.md) (the generated
inventory including the `objectstore` root), [migrations.md](migrations.md)
(metadata family `objectstore`), [storage-retention.md](storage-retention.md)
(GC and retention boundaries), [backup.md](backup.md) (archive/restore
behavior), and [cloud-connector-abstraction.md](../connectors/cloud-connector-abstraction.md)
(source-only connector contracts that are not reused for mirror writes).

## Authority, identity, and compatibility defaults

- **Local CAS remains the sole authority.** Repository objects stay at
  `<state>/repos/.objects/<aa>/<rest>` and all publication, commit
  references, backup/restore, retention, and GC semantics are unchanged.
- **The shared backend is a derived mirror.** It stores immutable copies keyed
  by the lowercase hex SHA-256 plus exact byte size and can be lost or
  disabled without changing object identity or local state. Restore never
  imports mirror objects as authority; it restores local CAS from the verified
  archive and reconciles the mirror by verification or idempotent backfill.
- **Default off.** A missing `<state>/objectstore/config.json` or
  `enabled: false` leaves existing deployments, restored state, workers,
  connectors, and all existing local streaming paths unchanged. No config is
  created merely by reading status.
- **Additive changes only.** No commit, manifest, checkpoint, connector
  declaration, backup format, or object layout changes. No replication,
  identity, federation, worker peer transfer, or cloud SDK is introduced.

## Backend abstraction

`internal/objectstore` defines one `Backend` interface for immutable,
digest-addressed objects:

```go
type Backend interface {
    Name() string
    TargetID() string // stable, non-secret namespace identity for journals
    Capabilities() Capabilities
    Put(ctx, sha string, size int64, r io.Reader) (PutResult, error)
    Open(ctx, sha string) (ObjectReader, error)
    Stat(ctx, sha string) (ObjectInfo, error)
    Delete(ctx, sha string) error
    List(ctx, ListOptions, func(ObjectInfo) error) error
    Close() error
}
```

Common rules for every backend:

- Identity is canonical lowercase SHA-256 + exact size. `Put` verifies source
  bytes and size while streaming a fixed 64 KiB buffer and stages into a
  temporary object before an atomic, no-clobber publish. Publishing the same
  digest with identical bytes is idempotent (`Created=false`); an existing
  corrupt target or conflicting bytes return `ErrCorrupt` and are never
  silently overwritten.
- `Open` returns an `ObjectReader` that re-computes SHA-256 and exact size as
  it reaches EOF; full consumption (`VerifyObject`) reports
  `ErrDigestMismatch` / `ErrSizeMismatch`. Digests and sizes are never trusted
  from paths, listings, ETags, or metadata.
- `List` is deterministic ascending digest order with an exclusive `After`
  cursor and an optional `Limit`; it ignores hidden temp files and invalid
  names. `Delete` is idempotent. All operations honor context cancellation.
- Temporary keys use hidden `.tmp-* ... .tmp` names in the same directory as
  the final key and are removed on every failure path; partial keys are never
  visible as complete.

### Shipped backends and provider parity

| Backend | Constructor | Layout | Capabilities | Use |
|---|---|---|---|---|
| Local CAS filesystem | `NewLocalBackend(<state>/repos/.objects)` | `<objects>/<aa>/<rest>` (`local-cas-v1`) | durable, immutable keys, atomic publish, verified read/write, list, delete | source authority for backfill; wraps the existing local CAS layout unchanged |
| Shared filesystem | `NewSharedBackend(root, FilesystemOptions{Layout: LayoutShared})` | `<root>/objects/sha256/<aa>/<rest>` (`shared-digest-v1`) | same as local, with optional `ReadOnly` | mounted/attached shared mirror, or local temp directory in tests; no live cloud service |
| Read-only view | `NewReadOnlyBackend(base)` or `FilesystemOptions{ReadOnly:true}` | base layout | verified reads/list; writes/deletes return `ErrReadOnly`; capabilities honestly report read-only | worker-facing read-only credential/mount model |
| In-process memory | `NewMemoryBackend(MemoryOptions{})` | `memory-digest-v1` | same semantics, non-durable, bounded (default 8 MiB/object) | deterministic parity/failure tests and embedded fakes; never daemon configurable, backed up, or authoritative |

All shipped backends run the same parity tests: idempotent write-once
publish, digest/size rejection, verified streaming reads, bounded listing
ordering/cursor/limit, idempotent delete, read-only enforcement, and temp
cleanup. The memory backend is explicitly bounded and test-only; its object
limit is configurable for tests.

**Provider parity contract for future drivers** (for example S3-compatible,
GCS, or Azure Blob mirror drivers without adding live-service dependencies
here):

- Required capabilities: immutable digest-addressed keys, atomic single-object
  publish (or multipart with abort and no complete partial key), checksum and
  exact-size verification on put and read, deterministic list with cursor,
  delete, and bounded streaming. Callers check `RequireMirrorBackend`; a
  backend missing a capability fails explicitly (`ErrUnsupportedBackend`)
  rather than degrading silently.
- Provider versions/ETags are optional metadata and change detectors only;
  they are never substituted for content digest/size verification. Provider
  lifecycle rules (bucket expiration, versioning, soft delete) must be disabled
  or aligned so they cannot delete objects the daemon still treats as
  protected, as required by the design.
- Endpoint/SSRF validation, credential secret references, redaction, timeouts,
  and bounded retries must follow the safety rules in
  [cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md), but
  this interface is separate from source connectors: no connector
  declarations, checkpoints, leases, spec hashes, or credentials are reused,
  and source connectors remain read/list/GET-only.

## Configuration

Configuration lives at `<state>/objectstore/config.json` (`schemaVersion: 1`):

```json
{
  "schemaVersion": 1,
  "enabled": true,
  "backend": "filesystem",
  "root": "/srv/sandman-object-mirror"
}
```

- `schemaVersion`: `1` (missing/zero normalizes to `1` for compatibility; newer
  versions are refused with `ErrNewerVersion`).
- `enabled`: opt-in switch; default `false`. Disabled configs do not require a
  root.
- `backend`: `filesystem` is the shipped backend; unsupported/unknown values
  are refused (in-process memory is test-only and not configurable).
- `root`: required when enabled, absolute, cleaned, and a dedicated directory
  whose path does not overlap the daemon state directory in either direction
  (so a mirror cannot become state/backup authority or recursively include
  state). Treat it as a dedicated mirror namespace; its digest layout is
  `<root>/objects/sha256/<aa>/<rest>`.

Config contains no credentials, tokens, or secrets. Credentials for a mounted
shared root, if any, are the operator/OS concern and never enter state,
journals, backups, logs, or job payloads.

Operator surfaces:

- HTTP API (also exposed by the client package):
  - `GET /api/v1/object-store/status` / `GET /api/v1/object-store/config` /
    `GET /api/v1/object-store`: effective config, whether it was persisted,
    and migration journal status (`journalError` is a path-free error class;
    config/journal errors are refused explicitly).
  - `PUT /api/v1/object-store/config`: strict JSON body (unknown fields and
    trailing data rejected), validated and atomically persisted.
  - `POST /api/v1/object-store/migrate` with optional
    `{"maxObjects": N, "repair": bool}`: run/resume bounded mirror backfill.
  - `POST /api/v1/object-store/verify` with optional
    `{"after": "<sha>", "maxObjects": N, "checkExtras": bool}`: verify mirror
    parity against local CAS.
  - `POST /api/v1/object-store/rollback` with optional
    `{"prune": bool, "after": "<sha>", "maxObjects": N}`: mark rolled back and
    optionally remove derived mirror keys absent from local CAS.
- Startup validates the config through the same loader (an invalid or newer
  config aborts daemon startup rather than serving partially understood
  state). No migration or mirror I/O runs automatically at startup; backfill
  is an explicit operator action and is resumable after interruption.
- CLI: `sandman object-store status|config|set|migrate|verify|rollback`.

## Migration path for existing CAS and state

There are two additive migrations, neither of which rewrites existing local
object bytes or other state:

1. **Metadata schema family.** `internal/migrations` registers family
   `objectstore` (version 1). Its `0→1` step materializes `schemaVersion: 1`
   on an existing `objectstore/config.json` that predates the field, preserving
   every raw field; a missing config is a disabled no-op, and a newer unknown
   schema version is refused. The local CAS layout is untouched. This family is
   part of the normal startup migration registry and rollback constraints in
   [migrations.md](migrations.md).
2. **CAS mirror backfill (`Migrate`).** Existing objects are already
   content-addressed locally. Backfill walks local CAS objects in ascending
   digest order after the durable journal cursor. For each object it:
   - verifies the local source bytes/size when the target exists and verifies
     both sides; if the local source vanished (for example GC race) it advances
     without publishing; a corrupt local source fails without publishing;
   - copies to the mirror through verified atomic write-once `Put`;
   - commits the new cursor and counters atomically to
     `<state>/objectstore/migration.json` after each object.

Journal semantics (`schemaVersion: 1`):

```json
{
  "schemaVersion": 1,
  "state": "in_progress|completed|failed|rolled_back",
  "backend": "filesystem",
  "targetId": "<stable non-secret backend identity hash>",
  "cursor": "<last committed digest>",
  "scanned": 0, "copied": 0, "skipped": 0, "verified": 0, "failed": 0,
  "lastError": "corrupt|digest_mismatch|size_mismatch|not_found|io_error|...",
  "startedAt": "...", "updatedAt": "...", "completedAt": "..."
}
```

- **Resumable and idempotent:** the cursor advances only after an object is
  copied/verified and the journal is atomically committed. A crash before
  that commit leaves the cursor at the previous object; retry verifies the
  already-written target and advances without duplicate or overwritten data.
  A completed migration rerun starts a fresh incremental scan (empty cursor)
  and skips every already-verified target while copying newly added objects.
- **Bounded invocation:** `maxObjects > 0` processes at most that many objects
  and returns `done: false` with the advanced cursor so large CAS trees can be
  backfilled in operator-sized batches. `maxObjects <= 0` scans to completion.
- **Target switch safety:** the journal records a stable `targetId` derived
  from the backend layout and root path. If the configured root/backend changes,
  the next migration starts a new journal instead of reusing an old cursor that
  could skip objects in the new target. No path is stored in the journal.
- **Journal is not authority:** a corrupt journal is treated as lost progress
  and safely restarted from the beginning (every copy is verified and
  idempotent). A newer journal `schemaVersion` is refused (`ErrNewerVersion`).
- **Explicit repair:** an object that exists in the mirror with wrong bytes or
  size is corruption. Migration returns `ErrCorrupt` and leaves it untouched
  unless `repair: true` is explicitly requested, in which case only then is
  the derived target deleted and re-copied from verified local CAS.

### Verification

`Verify` streams every local CAS object in digest order (optionally bounded by
`after`/`maxObjects`) and verifies the mirror has exact size and matching
SHA-256. It reports `missing`, `corrupt`, and (when `checkExtras` is true)
`extra` derived mirror keys with full counts and capped digest samples (256).
It never writes state. `OK()` requires a complete scan and zero missing,
corrupt, or extra entries.

### Rollback and cleanup

- **Disable/rollback:** marking rollback writes `state: rolled_back` to the
  journal (corrupt journal replaced safely; newer refused) and never modifies
  local CAS. Set `enabled: false` (or remove the config file) to return the
  system to local-only behavior with no data rewrite. Local state continued to
  work unchanged even while the mirror was enabled.
- **Prune derived leftovers:** `rollback` with `prune: true` (or separate
  `PruneMirror`) walks mirror keys in bounded digest order and deletes only
  derived keys absent from local CAS. It never deletes local CAS objects and
  never trusts a mirror key as authority. The shared root must be a dedicated
  mirror namespace owned by this daemon; operator-owned files outside
  `<root>/objects/sha256` are never listed or deleted.
- **GC coordination:** local retention/GC still deletes only unreferenced
  blobs in `repos/.objects`. The `objectstore` state root (config + journal) is
  declared GC-protected in [state-ownership.md](state-ownership.md). External
  mirror keys are outside the daemon state tree and are not automatically
  deleted by local GC; after local GC removes unreferenced blobs, stale mirror
  keys are derived leftovers removed only by explicit verify/prune/rollback.
- **Backup/restore/reset:** the `objectstore` root is included in backups as a
  directory and restored by extraction; external mirror contents are never in
  a backup and never imported. A restored config/journal is validated on
  startup, and an interrupted migration resumes idempotently from the restored
  cursor. Reset wipes the declared `objectstore` state root; external mirror
  leftovers remain derived data for operator cleanup. Restoring a pre-feature
  backup boots with the root absent (disabled, no-op migration).

## Locality cost-model hint (placement-policy-v3)

The placement cost model accepts an optional, fail-closed object-store hint
(`PlacementObjectStoreHint`) when `placement-policy-v3` is enabled. The hint
is advisory planning input only: it is not a worker read transport and
changes no authority, manifest, backup, GC, or verification behavior. A
shared object-store path is modeled only when the hint is explicitly enabled,
available, fresh (`measured` within `metricsTTL` or `configured`),
coverage-known for the input digest, has a known rate no slower than the
control-plane baseline, and is labeled `modeled` / `observed: false` with an
explicit non-observation caveat. Unknown coverage/rate, stale hints, disabled
hints, or the shipped runtime (which reports `worker_direct_read_unsupported`
because no direct worker read path exists) leave the path unavailable and
route modeled bytes over `control_plane_stream`. In `locality.mode=strict`,
stale or unknown hints that claim availability are refused with
`locality_stale`/`locality_unknown`. See
[worker-placement.md](worker-placement.md#opt-in-locality-aware-scheduling-and-transfer-cost-model-v3).

## Failure semantics and limits

| Condition | Detection | Behavior |
|---|---|---|
| Digest or size mismatch on write/read | Incremental SHA-256 + exact count | Reject/discard temp, no publish/cache, `ErrDigestMismatch`/`ErrSizeMismatch`; never bootstraps another transport or overwrites authority |
| Corrupt existing mirror object | Existing-target verification | `ErrCorrupt`; untouched unless explicit `repair: true` deletes/re-copies derived target |
| Corrupt local CAS source | Source verification/stream | `ErrCorrupt`; nothing published to mirror |
| Local object vanished during migration scan (GC race) | `ErrNotFound` on source | Skipped and cursor advanced; no partial object |
| Crash/failure mid-migration | Fault before/after object or journal commit | Atomic journal retains prior cursor; resume verifies/skips already-written targets idempotently |
| Corrupt migration journal | Decode/validation | Treated as non-authoritative hint: restart scan from beginning; newer schema refused |
| Configured root changed | Journal `targetId` mismatch | New journal/reset cursor; never skip objects in a new target |
| Backend disabled/read-only/missing capability | Capability check | Explicit `ErrDisabled` / `ErrReadOnly` / `ErrUnsupportedBackend`; no partial work |
| Backup restore / reset | State ownership lifecycle | Restored local CAS authority + validated config/journal; external mirror unimported; reset wipes config/journal root |

Resource bounds:

- Fixed 64 KiB streaming buffer throughout; no whole-object buffering in
  filesystem/shared paths; JSON/base64 re-encoding is never used. The memory
  fake is bounded (default 8 MiB/object, configurable) and test-only.
- One object is staged at a time per operation; config writes and
  migrate/verify/rollback are serialized per daemon; per-object journal
  commits bound lost work. No unbounded retry loops; context cancellation is
  checked between chunks and before each object.
- Verification reports cap digest samples at 256 with full counts. Listing is
  streamed and deterministic; `maxObjects` bounds batch work. No time-based
  grace markers or durable read leases are introduced.
- No network, cloud credentials, TLS configuration, or provider SDK is
  required or used by the shipped implementation; the only shared backend is
  an operator-provided local/mounted directory. The filesystem backend
  publishes via an atomic no-clobber hard link and requires a filesystem that
  supports hard links; if a mount cannot link, publication fails explicitly
  while local CAS authority and the control-plane path remain intact.

## Tested coverage

- `internal/objectstore`: backend parity across local, shared filesystem, and
  memory backends; idempotent write-once and idempotent delete; digest/size
  rejection; verified streaming readers; deterministic list cursor/limit;
  read-only views; bounded memory and context cancellation; temp cleanup;
  filesystem corruption/truncation detection; resumable migration across
  injected crash before/after object and journal commit; bounded batches;
  target-switch reset; explicit repair; verification missing/corrupt/extra;
  prune; rollback leaving local CAS untouched; corrupt/newer journal handling;
  config defaults/default-off, validation, normalization, persistence, and
  overlap refusal.
- `internal/migrations`: objectstore family fixture migration preserves
  unknown fields, materializes `schemaVersion`, is idempotent, and participates
  in per-family crash/replay coverage.
- Root package: config/status/migrate/verify/rollback HTTP API, corruption and
  repair flow, backup inclusion and offline verification, local GC preserving
  the GC-protected objectstore root and not touching derived mirrors, rollback
  prune, reset wiping the objectstore root while leaving the external mirror
  untouched, disabled migration refusal, and newer-config refusal.
