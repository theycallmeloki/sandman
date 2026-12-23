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

## Guards

`make test-architecture` runs the root package tests named
`TestArchitectureBoundary...` (including in CI, `make release-qualify`, and
`scripts/release-check.sh`):

- `TestArchitectureBoundaryPackages` — dependency-light packages
  (`internal/execution`, `internal/jobs`, `internal/backfill`,
  `internal/cache`, `internal/transactions`, `internal/recovery`,
  `internal/retention`, `internal/publication`, `internal/project`,
  `internal/watch`) must not import the root package or `internal/cli`, and
  must not declare mutable package-level variables. The immutable schema trees
  in `internal/project/parse.go` are the only allowlisted package variables.
- `TestArchitectureBoundaryImportDirections` — scans the root, `client`,
  `internal`, `conformance`, `cli`, and `scripts` Go files for the allowed
  import directions above, including both production and test files.
- `TestArchitectureBoundaryRootExtraction` — rejects re-adding extracted root
  helper files (`platform.go`/`platform_*.go`, `secretfs.go`/`secretfs_*.go`,
  `evidence_provenance.go`/`evidence_provenance_*.go`) or redeclaring the
  helper symbols that moved into `internal/cli`, `internal/store`,
  `internal/provenance`, `internal/contextpack`, and `internal/retention`.
- `TestArchitectureBoundaryRejectsForbiddenSources`,
  `TestArchitectureBoundaryRejectsForbiddenImports`, and
  `TestArchitectureBoundaryRejectsReaddedRootHelpers` — synthetic fixtures that
  prove each guard catches a regression.

The guard is intentionally deterministic and filesystem-only: it parses Go
sources with the standard library and does not invoke a daemon, Docker,
network, or timing-sensitive checks. When an intended package boundary
changes, update the guard fixture and the table in this document together.

## Root package responsibilities

Keep at the module root only binary and daemon composition:

- Process entry and Cobra command assembly (`main.go`), version/global flags,
  fabric text client, and dashboard rendering.
- Daemon runtime, HTTP/MCP/Sandman Console (`web.go` plus the root `web/`
  asset tree), worker process, job orchestration, persistence/API
  integration, and daemon-only adapters over internal packages.
- Binary-specific wire and release contracts: `protocol.go`, `capabilities.go`,
  and the `-ldflags "-X main.Version=..."` variable in `main.go`.
- Root integration tests and package-main test fixtures.

Do not add new low-level leaf helpers to the root package. A helper that is
pure or only needs narrow data/callbacks belongs in an internal package; the
root adapter should call it. The files and symbols listed in the extraction
guard above are denied at the root so extraction does not silently regress.

### Deferred extraction candidates

These root files remain in `package main` until a deliberate dependency seam
is designed; do not move them mechanically:

- **Placement scoring** (`placement_*.go`, `locality_cost.go`): the file split
  is behavior-preserving, but extracting the pure engine into a new
  `internal/placement` package is deferred. History, locality, and object-store
  inputs need a placement-local seam, stored-explain validation stays with the
  HTTP surface, and `hostRegistry` snapshot/lease methods and daemon adapters
  must remain in `package main`. Fleet-scale latency remains unmeasured;
  placement benchmarks are synthetic whole-function measurements.
- **Type-coupled leaves**: `job_phases.go` (neutral timestamps into
  `internal/jobs`), `zero_datum.go` (neutral outcome input plus persistence
  schema tests), `worker_exec_json.go` (wire DTO/codec into
  `internal/execution`), and `promotion_managed_commits.go` (formatter).
- **New-owner decisions**: host telemetry (`hoststats*.go`) needs a deliberate
  `internal/hoststats` package with build-tag parity, and the text protocol
  (`capabilities.go`, `protocol.go`) needs a protocol package or injected
  version contract. Neither is a mechanical move.

## Where new helpers belong

Prefer the existing package that owns the behavior:

| Helper or rule | Owning package |
| --- | --- |
| Default state directory and `-state` help text | `internal/cli` (`platform.go`) |
| Secret directory/file modes and secret-store hardening | `internal/store` (`secretfs.go`) |
| Provenance indexes, queries, and corrupt-producer hints | `internal/provenance` |
| Context-pack references, path validation, view narrowing, dispatch-time requirement evaluation, refusal rendering | `internal/contextpack` |
| Execution plans, immutable input bindings, datum/request identity | `internal/execution` |
| Job settlement policy, outcomes, record and publication ordering | `internal/jobs` |
| Publication delivery ordering and recovery ledger | `internal/publication` |
| Retention and GC planning, durable evidence-reference scanning | `internal/retention` |
| State root registry and generated state-ownership doc | `internal/stateinventory` |
| Dataset contracts, evaluation, expectations, and drift | `internal/contracts` |
| Workspace ownership and policy | `internal/workspace` |
| Quality checks, quarantine, and outcome policy | `internal/quality` |
| Backup capture/restore planning and drills | `internal/backup` |
| Approvals and promotion risk gates | `internal/approvals`, `internal/promotion` |
| Replication, federation prototype, and object-store backend contracts | `internal/replication`, `internal/federation`, `internal/objectstore` |
| Source connectors | `internal/connectors` |
| Scheduler pairing, caches, watchers, transactions, migrations, project apply | `internal/scheduler`, `internal/cache`, `internal/watch`, `internal/transactions`, `internal/migrations`, `internal/project` |

When no existing package owns the logic, choose the closest existing internal
owner rather than creating a root helper. Propose a new `internal/<name>`
package only when ownership is genuinely new, and keep it independent from the
root `main` package and free of root types or globals.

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
   - Embedded assets are package-relative. Keep `web.go` and the root `web/`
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
     `make check-lifecycle-docs-policy` (including the Markdown link and
     terminology guards).
   - For state-registry changes, regenerate with
     `UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'`.

## Updating the guard

- Add a package to `architectureBoundaryPackages` only when it is genuinely
  dependency-light and can keep the no-root/CLI-import and no-mutable-package-
  state rules.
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
- [Naming and engineering-archive policy](../naming-and-archive-policy.md)
- [Contributing guide](../../CONTRIBUTING.md)
