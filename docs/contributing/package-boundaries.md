# Package boundaries and root extraction

Status: Stable — contributor rules for package layering, root-package
extraction, and where new helpers belong.

Sandman is one Go module (`sandman`). The module root is `package main`, a
busybox-style single binary that composes the CLI, daemon HTTP/MCP/dashboard
surface, worker, and orchestration glue. Pure domains and shared mechanics
live under `internal/`, and `sandman/client` is the public typed client and
wire-type package. Keep the dependency direction and ownership boundaries
intact when adding helpers or moving code.

## Allowed import directions

| Package | May import | Must not import |
| --- | --- | --- |
| Root `main` (`sandman`) | `sandman/client` and `sandman/internal/...` | module packages outside `client`/`internal`; nothing may import the root package back |
| `sandman/internal/...` except `internal/cli` | `sandman/client` and other `sandman/internal/...` packages | root `sandman`, `sandman/cmd/...`, `sandman/internal/cli`, or other module packages |
| `sandman/internal/cli` | `sandman/client` and other `sandman/internal/...` packages | root `sandman` and `sandman/cmd/...`; no internal package other than `internal/cli` may import it |
| `sandman/client` | standard library and external dependencies | any `sandman/...` package (it is the public leaf SDK) |
| `conformance`, `cli` test packages, `scripts` | `sandman/client` where needed, standard library, external dependencies | root `sandman` and `sandman/cmd/...` |

Import direction is downward only: the root binary may use `client` and
`internal/...`; `internal/cli` may use client and other internal packages;
domain packages may use `client` and other internal packages; `client` depends
on none of them. Go rejects import cycles; the architecture guard additionally
rejects upward or library-internal imports that would compile but blur the
layout.

Several seams are narrower than the general table. Their exact `sandman/*`
imports are pinned by the package-dependency guard so a domain package cannot
quietly acquire an API, runtime, or sibling-subsystem dependency:

| Package | Allowed `sandman/*` imports | Also forbidden |
| --- | --- | --- |
| `internal/revision` | `client`, `internal/assessment`, `internal/provenance`, `internal/store` | `net/http`, `os/exec`, root, `internal/cli`, execution, connectors, scheduler |
| `internal/assessment` | `client`, `internal/project`, `internal/quality`, `internal/stateinventory` | `net/http`, `net`, `os/exec`, root, `internal/cli` |
| `internal/execution` | `client`, `internal/store` | `net/http`, `net`, `os/exec`, root, `internal/cli`, revision, connectors, scheduler |
| `internal/store` | `client`, `internal/stateinventory` | `net/http`, `net`, `os/exec`, root, `internal/cli`, execution, revision, connectors, scheduler |
| `internal/connectors` | `client`, `internal/store`, `internal/stateinventory` | `os/exec`, root, `internal/cli`, execution, revision, scheduler |
| `internal/workspace` | `client`, `internal/approvals` | `net/http`, `os/exec`, root, `internal/cli` |
| `internal/approvals` | `client`, `internal/promotion`, `internal/stateinventory` | `net/http`, `os/exec`, root, `internal/cli` |
| `internal/promotion` | `client`, `internal/assessment`, `internal/disposition`, `internal/execution`, `internal/quality`, `internal/stateinventory`, `internal/store` | `net/http`, `os/exec`, root, `internal/cli` |
| `client` | none (standard library and external dependencies only) | all `sandman/...` packages |

The root service-pipeline adapter (`service.go` and `service_*.go`) is pinned
separately. It uses `client` for wire types, `internal/execution` for planning,
`internal/runner` for command execution and `internal/store` for durable state.
Other module imports are disallowed.

## Guards

`make test-architecture` runs the root package tests named
`TestArchitectureBoundary...` (including in CI, `make release-qualify`, and
`scripts/release-check.sh`):

- `TestArchitectureBoundaryPackages` — dependency-light packages
  (`internal/execution`, `internal/datum`, `internal/jobs`, `internal/jobs/explain`, `internal/backfill`,
  `internal/cache`, `internal/transactions`, `internal/recovery`,
  `internal/retention`, `internal/logs`, `internal/publication`, `internal/project`,
  `internal/workspace`, `internal/watch`, `internal/hoststats`, `internal/placement`) must not import
  the root package or `internal/cli`, and
  must not declare mutable package-level variables. The immutable schema trees
  in `internal/project/parse.go` are the only allowlisted package variables.
- `TestArchitectureBoundaryImportDirections` — scans the root, `client`,
  `internal`, `conformance`, `cli`, and `scripts` Go files for the allowed
  import directions above, including both production and test files.
- `TestArchitectureBoundaryPackageDependencies` — enforces the exact
  `sandman/*` allowlists and forbidden runtime imports for `internal/revision`,
  `internal/execution`, `internal/store`, `internal/connectors`,
  `internal/workspace`, `internal/approvals`, and `internal/promotion`, and keeps
  `client` a leaf through the import-direction guard.
- `TestArchitectureBoundaryExecutionService` — restricts the root
  `service.go`/`service_*.go` runtime adapter to `client`,
  `internal/execution`, `internal/runner` and `internal/store` module imports.
- `TestArchitectureBoundaryRootExtraction` — rejects re-adding extracted root
  helper files (`platform.go`/`platform_*.go`, `secretfs.go`/`secretfs_*.go`,
  `evidence_provenance.go`/`evidence_provenance_*.go`) or redeclaring the
  helper symbols that moved into `internal/cli`, `internal/store`,
  `internal/provenance`, `internal/contextpack`, `internal/retention`, and
  `internal/workspace` ownership helpers.
- `TestArchitectureBoundaryRejectsForbiddenSources`,
  `TestArchitectureBoundaryRejectsForbiddenImports`,
  `TestArchitectureBoundaryRejectsReaddedRootHelpers`,
  `TestArchitectureBoundaryRejectsPackageCoupling`, and
  `TestArchitectureBoundaryRejectsServiceCoupling` — synthetic fixtures that
  prove each guard catches a regression.

The guard is intentionally deterministic and filesystem-only: it parses Go
sources with the standard library and does not invoke a daemon, Docker,
network, or timing-sensitive checks. When an intended package boundary
changes, update the guard fixture and the table in this document together.

## Root package responsibilities

Keep at the module root only binary and daemon composition:

- Process entry and Cobra command assembly (`main.go`), version/global flags
  and dispatch between scheduled jobs and direct peer runs.
- Daemon runtime, HTTP/MCP/Sandman Console wiring (`api.go` plus the root `web/`
  asset tree), worker startup and registration, job orchestration, persistence/API
  integration, and daemon-only adapters over internal packages.
- Binary-specific wire and release contracts: `capabilities.go`,
  and the `-ldflags "-X main.Version=..."` variable in `main.go`.
- Root integration tests and package-main test fixtures.

Do not add new low-level leaf helpers to the root package. A helper that is
pure or only needs narrow data/callbacks belongs in an internal package; the
root adapter should call it. The files and symbols listed in the extraction
guard above are denied at the root so extraction does not silently regress.

### Runtime boundaries

- [Event payloads](../../internal/events/payload/) map domain records to
  event types, subjects, timestamps, fields, and idempotency keys. The daemon
  checks for duplicates, supplies secrets for redaction, and appends events.
- [Events](../../internal/events/) reads log snapshots and resolves cursor
  positions against retained history. [Event delivery](../../internal/events/delivery/)
  owns subscription and delivery files, acknowledgements, replay resets,
  webhook batches, leases, retries, and dead letters. The daemon schedules
  dispatch, supplies secrets, and emits lifecycle events. The dispatcher
  releases the store lock before network requests and lifecycle callbacks.
- [Notifications](../../internal/events/notify/) owns integration configuration,
  the durable queue, redaction, rendering, and HTTP and email delivery. The
  daemon supplies secret lookup, emits job events, and schedules dispatch.
- [Capacity planning](../../internal/capacity/) builds forecasts, diagnoses
  resource pressure, and manages bounded sample history. The daemon gathers
  live observations, schedules samples, and translates errors into HTTP
  responses. The placement engine receives a snapshot of measured history.
- [Datum planning](../../internal/datum/) turns frozen views into ordered
  work, records cache decisions, and verifies outputs carried by failed-only
  replay. The daemon selects the cache namespace, loads original records,
  and checks whether the stored output blobs are still available.
- [Job records](../../internal/jobs/record/) own the durable schema, plan
  validation, file access, and client projections. The daemon coordinates
  terminal evidence before saving and updates indexes after publication.
  Startup repair can read raw evidence, while normal reads validate the plan.
- [Job explain projections](../../internal/jobs/explain/) own the pure
  immutable datum-evidence precedence, sorted datum-result formatting, and
  attempt aggregation. The daemon keeps live state lookups such as the legacy
  pipeline dedup table and supplies them to the projections. Explain output
  ordering and immutable evidence always win over later live state.
- Each daemon owns a [job index](../../internal/jobs/index/). The daemon
  supplies projections of authoritative job records. The index serializes
  in-memory updates with log appends and handles filtering and pagination.
  Provenance reads use `LoadReadOnly` to avoid scans or writes during inspection.

- [Promotion](../../internal/promotion/) computes downstream impact, validation,
  warnings and plan hashes, and owns durable promotion record paths, id
  validation, atomic save/load, and listing. Its
  [evidence reader](../../internal/promotion/evidence/) resolves refs and verifies
  ancestry and file contents for promotion and rollback. The daemon assembles job
  and policy evidence, checks approvals, applies changes, and emits promotion events
  after successful saves.
- [Dataset reads](../../internal/dataset/) resolve revisions and compute
  diffs, previews and profiles from the store. Revision comparisons use the
  same bounded profile scan. Pure profile contract-semantics projection
  (binding selection and contract field metadata attachment over
  already-loaded bindings and decoded contract documents) also lives here;
  the daemon keeps contract store lookups and document decoding. Root
  handlers register routes, record metrics and map
  [typed errors](../../internal/apierr/) to HTTP responses.
- [Peer networking](../../internal/peer/) owns the peer registry, mDNS,
  text protocol and fleet polling. The daemon and worker supply callbacks
  for the operations each supports. Scheduling uses the separate host registry.
- [CLI](../../internal/cli/) owns fleet commands, direct peer streaming and
  terminal dashboard rendering. Each dashboard caches its own discovery results.
- [Console](../../internal/console/) serves the embedded dashboard from an
  injected filesystem. The daemon owns routing and the API error format.
- [Host statistics](../../internal/hoststats/) samples CPU and memory using
  platform-specific readers. The daemon and worker choose the sampling interval
  and encode the results in the peer protocol.
- [Worker fleet](../../internal/worker/fleet/) handles registration messages,
  heartbeat updates, cache reports, and GPU allocation. [Drain policy](../../internal/worker/drain/)
  owns durable drain marks, cancellation deadlines, and status projections.
  The daemon coordinates timers, placement locks, and cancellation.
- [Quotas](../../internal/quota/) manages durable reservations, admission,
  waiting jobs, and usage by scope. The daemon resolves workspace ownership,
  checks job state at startup, and sends refusal notifications.
- [Disk pressure](../../internal/diskpressure/) evaluates thresholds and
  persists status. The daemon supplies storage observations and runs retention.
- [Backup scheduling](../../internal/backup/) owns deadlines, history, archive
  publication, and retention. The daemon runs the scheduler and verifies backups.
- [Job logs](../../internal/logs/) handles capture, rotation, bounded tail
  reading across rotated segments, and queries. The daemon supplies job
  metadata and serves HTTP requests.
- [Usage reports](../../internal/report/) computes usage totals and cost
  estimates and redacts report fields. The daemon supplies records and secrets.
- [Placement](../../internal/placement/) evaluates frozen snapshots. The daemon
  assembles job and locality inputs. The host registry owns locking, reservations
  and lease release. The explain endpoint reads the recorded decision.
- [Worker](../../internal/worker/) handles datum execution, streamed inputs,
  local caching, service containers and shutdown tracking. The root authenticates
  execution requests and supplies credentials for downloads. Keep shared
  request types in [execution](../../internal/execution/wire.go) so the control
  plane can dispatch work without importing the worker runtime in service code.
- [Runners](../../internal/runner/) execute individual commands. Callers supply
  the job specification and own retry, timeout and settlement policy. Keep
  process tracking on the runner instance so independent daemons stay isolated.

## Where new helpers belong

Prefer the existing package that owns the behavior:

| Helper or rule | Owning package |
| --- | --- |
| Default state directory and `-state` help text | `internal/cli` (`platform.go`) |
| Secret directory/file modes and secret-store hardening | `internal/store` (`secretfs.go`) |
| Provenance indexes, queries, and corrupt-producer hints | `internal/provenance` |
| Context-pack references, path validation, view narrowing, dispatch-time requirement evaluation, refusal rendering | `internal/contextpack` |
| Execution plans, immutable input bindings, request identity, incremental cache explanations | `internal/execution` |
| Datum enumeration, execution identity, cache decisions and replay verification | `internal/datum` |
| Job settlement policy, outcomes, record and publication ordering | `internal/jobs` |
| Job explain datum dedup, result and attempt projections | `internal/jobs/explain` |
| Publication delivery ordering and recovery ledger | `internal/publication` |
| Retention and GC planning, durable evidence-reference scanning | `internal/retention` |
| Job log capture, rotation, bounded tails, and queries | `internal/logs` |
| State root registry and generated state-ownership doc | `internal/stateinventory` |
| Dataset contracts, evaluation, expectations, and drift | `internal/contracts` |
| Dataset reads, bounded profiles, and pure profile contract-semantics projection | `internal/dataset` |
| Workspace ownership and policy | `internal/workspace` |
| Quality checks, quarantine, and outcome policy | `internal/quality` |
| Backup capture/restore planning and drills | `internal/backup` |
| Approvals and promotion risk gates | `internal/approvals`, `internal/promotion` |
| Replication, federation prototype, and object-store backend contracts | `internal/replication`, `internal/federation`, `internal/objectstore` |
| Revision comparison resolution, side loading, and assessment derivations | `internal/revision` |
| Revision assessment schema, canonical sealing, pure classifier, evidence projections, and immutable record storage | `internal/assessment` |
| Source connectors, adapters, checkpoints, and secret references | `internal/connectors` |
| Scheduler pairing, caches, watchers, transactions, migrations, project apply | `internal/scheduler`, `internal/cache`, `internal/watch`, `internal/transactions`, `internal/migrations`, `internal/project` |

When no existing package owns the logic, choose the closest existing internal
owner rather than creating a root helper. Propose a new `internal/<name>`
package only when ownership is genuinely new, and keep it independent from the
root `main` package and free of root types or globals.

## Package seams and extension points

These seams carry distinct ownership. When adding behavior, use the owning
package and its documented extension point rather than widening the seam:

- **Revision assessment (`internal/assessment`).** Owns the schema-version-1
  immutable assessment document, canonical JSON/hash/id derivation, strict
  decode, pure classification/eligibility rules, pure evidence projections
  (datum counts, contract snapshots, quarantine policy/evidence), and the
  immutable record storage: state-layout path derivation, validated reads, and
  atomic write-once persistence. It holds no mutable package state; the daemon
  gathers durable job, quality, policy, and artifact evidence, binds producer
  identity/anchors, and orchestrates ensure before terminal settlement. Extend
  projection rules here with only `client`, `internal/project`, and
  `internal/quality` evidence types; never pass root types or add evidence
  state reads beyond the assessment record directory.
- **Revision derivations (`internal/revision`).** Read-only, deterministic
  derivations behind revision comparison and dataset assessment surfaces:
  reference resolution, side loading, producer summaries, inputs/pipeline/
  quality/cost/compare answers. The daemon supplies durable evidence through
  the narrow `Resolver` and `Source` ports defined in the package; revision
  code must not hold daemon state, globals, HTTP handlers, or process
  execution. Extend an existing derivation in place, keep unavailable
  evidence explicit and fail-closed, and keep permutation/ordering behavior
  covered by the package tests. The root API adapters
  (`api_revision_compare.go`, `api_dataset_*.go`, `assessment_surface.go`)
  implement the ports; other internal packages must not import revision.
- **Execution plans and bindings (`internal/execution`).** Owns immutable
  execution-plan schemas and builders, mode policy defaults, input-leaf
  binding validation and materialization, request resolution, and input
  matching. `ModeService`/`BuildServicePlan` planning lives here; the
  long-lived service process, proxy listeners, and execution-host RPC stay in
  the root service adapter. Plan changes require a schema-version decision
  and ADR 0002 contract updates; binding changes require compatibility review
  for legacy `InputCommits` records. Keep builders pure: no network, HTTP, or
  process control in this package.
- **Incremental execution/cache explanation (`internal/execution/incremental.go`).**
  Owns the pure decision-first rules: recorded-vs-inferred decision
  precedence and completeness, predecessor eligibility/history
  classification, strictly-earlier ordering and tie rules, live/historical
  cache namespace scope, reason selection, evidence completeness, explicit
  gaps, truncation flags, and conserved aggregate counts. The root adapter
  (`api_incremental.go`) stays limited to reading durable job records and
  blobs, supplying the bounded history scan callback, projecting records into
  `execution.IncrementalJob`/`IncrementalDatumState` views, formatting
  navigation link targets, and returning the wire-compatible
  `client.JobIncremental`. Extend decision/history rules in
  `internal/execution/incremental.go` with unit tests there; do not add
  daemon state, storage access, or URL formatting to the domain. When every
  dispatched datum carries a complete recorded decision, the domain never
  invokes the history scan; partial legacy evidence rebuilds only missing
  pieces and unavailable evidence stays an explicit gap.
- **Service-pipeline runtime (`service.go`, `service_*.go`).** Owns service
  job spawn/lifecycle, serve-directory refresh, proxy listeners, and remote
  service RPC. It composes `internal/execution` plans, `internal/runner` backends
  and `internal/store` state and must not import connectors, scheduler, revision, workspace, or
  other runtime subsystems. New service behavior belongs in this adapter when
  it is process/network lifecycle, in `internal/execution` when it is plan or
  binding policy, and in `internal/store` when it is durable state.
- **Persistence (`internal/store`).** Owns durable state layout, commit/view
  reads and writes, metadata, checkpoints, recovery, promotion CAS, backups,
  and secret-file hardening. It may depend on `client` wire types and
  `internal/stateinventory` root names only; it must not become an HTTP/API
  layer or import execution, revision, connectors, or scheduler. State-path
  or registry changes belong here with `docs/operations/state-ownership.md`
  regeneration. Its filesystem case cache is the only package-level mutable
  state and is not part of the dependency-light guarded set.
- **Public client (`client`).** The public leaf SDK and wire-type package.
  It must not import any `sandman/...` package. New wire fields and typed
  client methods are extension points here, but changing them requires the
  mixed-version compatibility contracts and tests; internal packages consume
  these shared types downward rather than defining parallel DTOs in root or
  API handlers.
- **Source connectors (`internal/connectors`).** Owns source declaration and
  credential-reference validation, redaction, driver/adapter protocols,
  schema discovery/validation, checkpointing, run admission/lease state, and
  connector service orchestration. Adapters register with the connector
  `Service` through the adapter interface; they use `client` types,
  `internal/store` for commit persistence, and `internal/stateinventory` for
  state roots. Connectors may speak HTTP by design, but must not spawn
  processes, depend on execution/revision/scheduler packages, or require
  daemon types. Root connector API/CLI wiring stays in `api_connectors.go`,
  `runtime_state.go`, and `internal/cli/connectors.go`.
- **Workspace ownership (`internal/workspace`).** Owns strict definition
  validation, canonicalization, and the pure ownership index operations:
  lookup, set, per-workspace count/filter, removal, derivation from validated
  definitions, kind normalization, and kind labels. The root daemon owns
  persistence (`workspaces/<name>.json`, `workspaces/ownership.json`), locking
  and workspace-epoch invalidation, implicit default/default resolution
  against live repositories/pipelines, and HTTP error mapping. Extend pure
  ownership rules in `internal/workspace` with unit tests there; do not move
  persistence or daemon locks into the package.

## Extraction checklist

1. **Choose the owner and keep the seam thin.** Move pure logic or narrow
   data-in/data-out functions. A helper that needs daemon state should receive
   data, interfaces, or callbacks; do not pass or import root types such as
   `*daemon`, `jobRec`, or package globals.
2. **Preserve contracts.** Keep exact error wording, JSON tags and field
   ordering, `omitempty` behavior, persisted-state field names and path
   spelling, file-mode bits, CLI help text, and text-protocol framing. These
   are compatibility surfaces pinned by tests and operator docs.
3. **Respect the hard constraints.**
   - `package main` is not importable: moved implementation must live in the
     target internal package, and internal packages must stay independent from
     `main`.
   - Do not add root/CLI imports to the dependency-light packages or mutable
     package-level state to any guarded package.
   - State paths come from `internal/stateinventory`; use its root names (for
     example `stateinventory.RootSecrets`) and regenerate
     `docs/operations/state-ownership.md` when the registry changes.
   - Embedded assets are package-relative. Keep the embed directive in `api.go` and the root `web/`
     tree together; do not move one without re-verifying the binary resource
     contract.
   - Release version injection stays at `main.Version` unless every release
     build path and test is updated deliberately.
4. **Move the whole behavior and its tests.** Move pure unit tests with the
   helper into the owning package; keep daemon/HTTP integration tests and
   root fixtures at the root. Update every caller and type reference in the
   same change.
5. **Verify.**
   - Run `gofmt -l .` (no output) and `go vet ./...`.
   - Run `make test-architecture` and focused tests for the owning package,
     root callers, and any moved tests.
   - When docs, links, or state ownership change, run
     `make check-lifecycle-docs-policy`.
   - For state-registry changes, regenerate with
     `UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'`.

## Updating the guard

- Add a package to `architectureBoundaryPackages` only when it is genuinely
  dependency-light and can keep the no-root/CLI-import and no-mutable-package-
  state rules.
- Keep `packageImportAllowlist` and `packageForbiddenImports` in step with the
  seam table above. Widening an internal package's allowed imports (for
  example letting execution reach connectors or revision reach an HTTP
  adapter) is a deliberate architectural decision; update the guard fixture
  and this document together instead of adding a broad allowlist. The client
  leaf rule stays enforced by `TestArchitectureBoundaryImportDirections`, and
  the root service adapter seam stays pinned by
  `serviceRuntimeImportAllowlist`/`TestArchitectureBoundaryExecutionService`.
- Keep `extractedRootFilePrefixes` and `extractedRootHelperSymbols` narrow and
  tied to a real extraction. Do not weaken them or add broad allowlists to
  make an accidental root re-accumulation pass; change the intended boundary
  and the contributor guide together instead.
- Keep the synthetic reject fixtures passing so a guard refactor cannot silently
  become a no-op.

## Related documents

- [Architecture overview](../architecture/architecture.md)
- [runJob orchestration boundary](../architecture/architecture-runjob.md)
- [State ownership](../operations/state-ownership.md)
- [Release qualification gates](release-qualification.md)
- [Test environment and determinism](test-environment.md)
- [Documentation conventions](../documentation-conventions.md)
- [Contributing guide](../../CONTRIBUTING.md)
