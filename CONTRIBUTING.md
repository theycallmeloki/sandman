# Contributing

Sandman is a single Go module. This guide covers repository setup, builds,
focused tests, code placement, conventions, the issue/PR workflow, and where
the deeper documentation lives. The curated [documentation home](docs/README.md)
and generated [documentation catalogue](docs/reference/documentation-catalogue.md)
map all product, operator, and reference docs.

## Requirements

- Linux or macOS and a Go toolchain matching [`go.mod`](go.mod) (CI reads the
  version from `go.mod`; `GOTOOLCHAIN` is pinned in CI and release work).
- `make` for standard targets (`go` commands also work); `python3` for doc
  checkers, quickstart smoke, and reference workflows; Node 18+ for
  `make test-k8s` and `make test-web`; `kubectl` only for `make smoke-k8s`.
- A Docker CLI and daemon for container-backed conformance tests, `sandman
  dev`, and smoke benchmarks. Tests needing Docker skip with an explicit
  diagnostic when absent; they never silently pass. `make
  test-local-first-smoke` uses a local `docker` shim and needs no real daemon,
  network, or host-state changes.

## Build, vet, and focused tests

```sh
make build                     # static CGO_ENABLED=0 binary
gofmt -l .                     # must print nothing
go vet ./...
make test-local-first-smoke    # offline init -> validate -> dev --once smoke
go test ./conformance/         # behavior contract: boots a daemon, drives the API
```

`golangci-lint run` must be clean under [`.golangci.yml`](.golangci.yml)
(CI pins v2.12.2). The full conformance suite is Docker-heavy and CI splits it
into shards; a targeted `go test ./conformance/ -run '...'` subset is fine for
a focused change, and the PR should note what was not run.

Focused targets and test-selection internals are documented in
[docs/contributing/test-environment.md](docs/contributing/test-environment.md)
and [docs/contributing/release-qualification.md](docs/contributing/release-qualification.md).
Every bounded selector routes through `scripts/run-selected-tests`, which
fails closed when a selector matches zero tests; see the
[zero-selection guard](docs/contributing/test-environment.md#zero-selection-test-guard).
Useful starting targets:

| Area | Command |
| --- | --- |
| Architecture and JSON/contracts | `make test-architecture`, `make test-json-contracts`, `make test-contracts` |
| Deep check and backup properties | `make test-deep-check`, `make test-backup-properties` |
| Lifecycle and workflow invariants | `make test-lifecycle`, `make test-workflow-invariants` |
| Compatibility harness | `make test-compatibility`, `make test-compatibility-binary` |
| Local-first smoke and release gates | `make test-local-first-smoke`, `make release-qualify` |

`make release-qualify` aggregates the deterministic gates wired into CI and
`scripts/release-check.sh` (not the full benchmark/conformance suites or the
opt-in released-binary matrix). Keep selectors routed through
`scripts/run-selected-tests`, update `scripts/test-inventory/selectors.json`
and `scripts/check-test-inventory --update` for intentional changes, and see
[docs/contributing/test-environment.md](docs/contributing/test-environment.md)
for isolation, timing, and environment-knob rules.

## Behavior contract and where code belongs

The `client` package is the typed Go client for the API, and
`go test ./conformance/` is the behavior contract: one test per spec record
driving the API through `client` against a booted daemon. Behavior or contract
changes belong in focused conformance coverage and the owning docs in the same
change.

Place new code in the package that owns it. `make test-architecture` guards
import direction, root extraction, package-state boundaries, and internal
package independence; see
[docs/contributing/package-boundaries.md](docs/contributing/package-boundaries.md).
The root `main` package may import `client` and `internal/...`; internal
packages stay independent of `main`; `client` is a public leaf package. The
daemon job lifecycle is split across `job_*.go` files with pure rules in
`internal/jobs`, `internal/execution`, and `internal/scheduler`; see
[docs/architecture/architecture-runjob.md](docs/architecture/architecture-runjob.md)
and [docs/architecture/lifecycle-models.md](docs/architecture/lifecycle-models.md).

## Coding conventions

- **Formatting and static checks.** Run `gofmt`, `go vet ./...`, and
  `golangci-lint run`. Do not add blanket error-checking exclusions; a call
  site that can propagate an error should do so.
- **Compatibility by default.** Treat API/JSON wire fields, CLI flags,
  environment variables, persisted state paths, schemas, and release versions
  as published contracts unless the change includes a documented
  compatibility/deprecation/migration path. See
  [docs/contributing/compatibility-support-policy.md](docs/contributing/compatibility-support-policy.md).
- **Errors and outputs.** Preserve the JSON error envelope and exit-code
  contracts in [docs/reference/json-contracts.md](docs/reference/json-contracts.md);
  diagnostics go to stderr and job output stays deterministic.
- **Tests.** Add focused, deterministic, isolated tests for changed behavior
  and edge cases (failure/cancel/retry, empty or boundary input, migration,
  auth failure). Use behavior-scoped test names, not development-process
  names. A test needing Docker, a cluster, or `python3` skips with an explicit
  diagnostic when the prerequisite is missing.
- **No local artifacts or private data.** Do not commit the built binary,
  local state, credentials, private endpoints, or customer/business data; see
  the [public/private boundary](docs/contributing/public-private-boundary.md).

## Documentation

Follow the single documentation policy in
[docs/documentation-conventions.md](docs/documentation-conventions.md): it
covers audience, placement, navigation, `Status:` metadata, behavior naming,
current versus historical records, the archive, generated docs, validation,
and the review checklist. In short:

- Update the owning active doc, its `Status:` label, the docs home or landing
  index, and inbound links in the same change; never hand-edit generated files.
- Keep current guarantees in active behavior-named docs or ADRs; `Design` pages
  and point-in-time reviews/plans/closures are not active documentation.
- Run `scripts/check-lifecycle-docs-policy.sh --static-only` after doc or link
  changes (failure fixes in [link-checking.md](docs/contributing/link-checking.md));
  terminology exceptions are in `scripts/terminology-allowlist.txt`.

## Reporting issues and pull requests

**Bugs:** use the
[bug report template](.github/ISSUE_TEMPLATE/bug_report.yml). Search existing
issues first, keep one problem per report, and include version/commit, OS and
deployment shape, minimal reproduction, expected versus actual behavior, and
redacted logs (`sandman doctor` / `sandman check`). Redact secrets, tokens,
cookies, keys, credential-bearing URLs, private endpoints/topology, and private
data.

**Feature requests:** use the
[feature request template](.github/ISSUE_TEMPLATE/feature_request.yml).
Describe the user problem, current workaround, proposed behavior,
compatibility/migration and security implications, scope alignment with
[feature boundaries](docs/architecture/feature-boundaries.md) and
[expansion priorities](docs/architecture/expansion-priorities.md), and
alternatives considered.

**Security vulnerabilities:** do not open a public issue or PR with exploit
details. Use private vulnerability reporting as described in
[SECURITY.md](SECURITY.md#reporting-a-vulnerability); if unavailable, open only
a minimal public issue asking for a private channel. Leaked material follows
the [public/private boundary](docs/contributing/public-private-boundary.md#if-material-leaks).

Pull requests:

1. Work from `main` on a focused branch and change code, focused tests (and
   conformance where applicable), and docs together, including docs-home
   navigation and compatibility records.
2. Verify locally with relevant focused targets plus `gofmt -l .`, `go vet
   ./...`, `make build`, and `make check-lifecycle-docs-policy` for doc/policy
   changes; run `scripts/release-hygiene.sh` and `scripts/secret-scan.sh --tree`
   for boundary, workflow, or release changes. Record exact commands/results.
3. Complete [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md)
   with behavior, tests, compatibility, docs/maturity, security, rollout, and
   rollback notes.
4. Every PR needs maintainer review; authors do not self-approve. Auth,
   secrets, images, registries, deploy manifests, CI, release scripts, example
   data, and environment docs need explicit public/private review. Do not
   weaken a gate, retry away a failure, or leave a skipped required check
   unexplained.
5. Describe behavior, not process: public issue/ADR references only, no
   private-tracker or bead IDs, and no secrets or private deployment details.

## Compatibility, qualification, and releases

Compatibility is a tested contract: the support window, required moving
scenarios, and outcome categories live in
[docs/contributing/compatibility-support-policy.md](docs/contributing/compatibility-support-policy.md),
and the released-binary harness and result schema live in
[docs/contributing/compatibility-binary-matrix.md](docs/contributing/compatibility-binary-matrix.md).
Qualification levels are defined in
[docs/contributing/qualification-levels.md](docs/contributing/qualification-levels.md);
`docs/qualification-registry.json` is the source registry and
`docs/contributing/qualification-matrix.md` is generated. Never declare a
level the recorded evidence does not support.

Gate inventory, CI wiring, release-check, and
[release-note generation](docs/contributing/release-qualification.md#release-note-generation)
are in [docs/contributing/release-qualification.md](docs/contributing/release-qualification.md).
Core releases publish from pushed `vX.Y.Z` tags via
`.github/workflows/release.yml` (SDK releases use `sdk-v*` and
`.github/workflows/sdk.yml`); a failing gate stops publishing. Fleet upgrade
procedures are in
[docs/getting-started/installation.md](docs/getting-started/installation.md#updating-the-binary)
and [docs/operations/rolling-upgrades.md](docs/operations/rolling-upgrades.md).

## Where deeper docs live

- [docs/README.md](docs/README.md) and the generated
  [documentation catalogue](docs/reference/documentation-catalogue.md) —
  curated home and full active-page index.
- [docs/documentation-conventions.md](docs/documentation-conventions.md) —
  documentation policy and review checklist.
- [docs/architecture/architecture.md](docs/architecture/architecture.md),
  [correctness-invariants.md](docs/architecture/correctness-invariants.md), and
  [docs/adr/](docs/adr/) — system design, normative contracts, and decisions.
- [docs/contributing/](docs/contributing/), [docs/guides/](docs/guides/),
  [docs/reference/](docs/reference/), and [docs/operations/](docs/operations/) —
  contributor procedures, task workflows, contracts, and operator procedures.
- [SECURITY.md](SECURITY.md) — vulnerability reporting, supported versions,
  and trust assumptions; [docs/audits/archive/README.md](docs/audits/archive/README.md)
  — frozen archive index (historical evidence only).
