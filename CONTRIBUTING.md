# Contributing

Sandman is developed as a single Go module. This guide covers the local
development loop, the behavior contract, testing knobs, documentation and
release gates, and release cutting.

## Build, vet, and test

```sh
make build                     # static binary
go vet ./...                   # sanity
make test-local-first-smoke    # offline init -> validate -> dev --once smoke
go test ./conformance/         # behaviour contract: boots a daemon, drives the API
```

`make test-local-first-smoke` is the bounded, deterministic check for the
documented local-first quickstart: it uses the local `docker` CLI shim and
isolated `HOME`/state (no real Docker, network, or host-state changes),
verifies `init`/`validate` and `dev --once`, and covers the
Docker-unavailable preflight failure. It requires `python3`; the Go test skips
with an explicit diagnostic if it is missing. See
[docs/getting-started/quickstart.md](docs/getting-started/quickstart.md#verify-the-quickstart-offline).

Focused test targets (see the `Makefile` for the full list, including
`test-local-first-smoke`, `test-lifecycle`, `test-architecture`,
`test-json-contracts`, `test-workflow-invariants`, `test-contracts`,
`test-compatibility`, `test-deep-check`, `test-backup-properties`, and
qualification targets) let you run the relevant contract without the whole
suite.

## Behavior contract

The `client` package is the typed Go client for the whole API, and the
conformance suite (`go test ./conformance/`) is the behavior contract: one
test per spec record, driving the API through the `client` package against a
booted daemon. If you change behavior, the suite is what says so. The
Python SDK is documented in [docs/guides/sdk.md](docs/guides/sdk.md); shared JSON
conventions are in [docs/reference/json-contracts.md](docs/reference/json-contracts.md).

## Local test fabric

mDNS loopback lets two daemons see each other on one host:

```sh
./sandman daemon -name b1 -port 4242 -state /tmp/sandman-a &
./sandman daemon -name b2 -port 4243 -state /tmp/sandman-b &
sleep 3 && ./sandman nodes -state /tmp/sandman-a
echo hi | ./sandman run -state /tmp/sandman-a b2 -- alpine cat
```

Test environment conventions, isolation, timing, and cleanup are in
[docs/contributing/test-environment.md](docs/contributing/test-environment.md).

Two environment knobs cover running the suite somewhere slower than a
native Linux runner (Docker Desktop behind a VM, a loaded laptop):

- `SANDMAN_TEST_TIMEOUT_FACTOR` scales every wait budget (default `1`). The
  container-start and spout-cycle budgets are tuned for native docker; on
  Docker Desktop give them headroom, e.g. `SANDMAN_TEST_TIMEOUT_FACTOR=3`.
- `SANDMAN_TEST_TMP` moves the suite's scratch state (default `os.TempDir()`).
  On macOS that default is `/var/folders/…`, which Docker Desktop shares but
  **colima does not**: colima's VM mounts `$HOME` only, so the container-gated
  tests otherwise fail with empty bind mounts. Point it somewhere the VM
  shares: `SANDMAN_TEST_TMP=$HOME/.cache/sandman-tests`.

## Documentation policy and public/private review

Documentation checks:

```sh
scripts/check-lifecycle-docs-policy.sh --static-only   # or: make check-lifecycle-docs-policy
```

 The deterministic lifecycle/state documentation policy gate checks the
 fixed lifecycle/state document set for existence, required anchors,
 resolving relative links, and bounded Go sync guards; it also runs the
 internal Markdown link and heading-anchor checker
 `scripts/check-markdown-links.sh` over README, CONTRIBUTING, SECURITY,
 `docs/`, `deploy/`, and `examples/` (see
 [docs/contributing/link-checking.md](docs/contributing/link-checking.md) for
 scope and fixes), and the terminology guard `scripts/check-terminology.sh`
 over current user docs and product CLI/description strings; CI runs the full
 gate in `.github/workflows/go.yml`. Narrow terminology allowlist exceptions
 are in `scripts/terminology-allowlist.txt` with rationale, owner, and removal
 condition; its self-test is `scripts/check-terminology-test.sh`. The link
 checker self-test is `scripts/check-markdown-links-test.sh`.

Current product docs and code name behavior, contracts, and versions, not
development history (audit rounds, milestone codes, bead IDs, or process
labels); historical records live in the frozen
[engineering archive](docs/audits/archive/README.md). Follow
[docs/naming-and-archive-policy.md](docs/naming-and-archive-policy.md) for the
naming patterns, archive boundary, migration rules, and review checklist,
[docs/documentation-conventions.md](docs/documentation-conventions.md) for
capability maturity labels and the inline `Status:` metadata convention, and
[docs/contributing/documentation-history-policy.md](docs/contributing/documentation-history-policy.md)
for separating current guarantees from historical records, extracting lasting
guarantees and ADRs, and archive-linking rules. Closure criteria, required
verification, current status, and remaining dependencies for previously partial
correctness areas are recorded in
[docs/contributing/closure-criteria.md](docs/contributing/closure-criteria.md).

Public/private boundary: Sandman is a generic public control plane. Private
business logic, pipeline specs and data, credentials, customer or supplier
records, program economics, and a private deployment's endpoints and
topology do not belong in this repository. Read
[docs/contributing/public-private-boundary.md](docs/contributing/public-private-boundary.md)
for the boundary rule, the review requirement, the release checklist, and
the procedure for handling leaked material. Before publishing content, run:

```sh
scripts/release-hygiene.sh
scripts/secret-scan.sh --tree
```

New docs must not add credentials, private endpoints, personal data, or
credential-shaped examples.

## Cutting a release

The release workflow (`.github/workflows/release.yml`) builds and publishes
on every pushed `v*` tag, with no manual build or upload:

```sh
git tag v<version> && git push origin v<version>
```

Before publish, the workflow runs:

- hygiene: public/private boundary check, secret scan, qualification
  registry declarations, and qualification matrix freshness;
- qualification gates for correctness, revision-assessment, and promotion;
- qualification gates for deep-check, backup property/fault-injection,
  workflow invariants, contract/compatibility harnesses, bounded benchmark
  and transfer-fault profile, benchmark history tool tests).

A failing gate stops publishing. See
[docs/contributing/release-qualification.md](docs/contributing/release-qualification.md),
[docs/contributing/qualification-matrix.md](docs/contributing/qualification-matrix.md), and the
workflow itself.

The release job builds with the tag baked in (`-X main.Version`),
checksum-ships `sandman-<os>-<arch>` + `.sha256` for linux/amd64,
linux/arm64, darwin/amd64, and darwin/arm64, and creates the release with a
changelog of the commits since the previous tag. All four are static
(`CGO_ENABLED=0`) and built on one runner; `make install-release` and
`sandman update` select the asset by `uname -s`/`uname -m` on the target.
Fork binary-only releases are supported where repository secrets are absent.

For rolling a running fleet, see
[docs/getting-started/installation.md](docs/getting-started/installation.md#updating-the-binary),
[docs/operations/rolling-upgrades.md](docs/operations/rolling-upgrades.md), and
[docs/operations/upgrade-recovery.md](docs/operations/upgrade-recovery.md).
