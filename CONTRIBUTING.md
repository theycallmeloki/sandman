# Contributing

Sandman is developed as a single Go module. This guide covers repository
setup and local builds, test selection, the behavior contract, coding and
documentation conventions, the issue/PR workflow, compatibility and
qualification expectations, where the deeper documentation lives, and release
cutting. The curated [documentation home](docs/README.md) is the map of all
product, operator, and reference docs.

## Requirements and repository setup

The core workflow needs:

- Linux or macOS and a Go toolchain matching [`go.mod`](go.mod) (CI reads the
  version from `go.mod`; `GOTOOLCHAIN` is pinned in CI and release
  instructions).
- `make` for the standard targets (the underlying `go` commands also work
  directly).
- `python3` for the Markdown link/terminology checkers, the local-first
  quickstart smoke, and the reference document-intelligence workflow.
- Node 18+ for `make test-k8s` and `make test-web`.
- A Docker CLI and daemon for container-backed conformance tests, `sandman
  dev`, and the smoke benchmarks. Tests that need Docker skip with an explicit
  diagnostic when it is absent; they never silently pass. `make
  test-local-first-smoke` uses a local `docker` CLI shim and needs no real
  Docker daemon, network, or host-state changes.
- `kubectl` only for the cluster smoke script (`make smoke-k8s`), not for the
  bounded unit or conformance suites.

The generated `sandman` binary is gitignored; build it locally and do not
commit it, local state directories, or `.sandman/dev/` artifacts.

## Build, vet, and test

```sh
make build                     # static binary
go vet ./...                   # sanity
make test-local-first-smoke    # offline init -> validate -> dev --once smoke
go test ./conformance/         # behaviour contract: boots a daemon, drives the API
```

`make build` runs `CGO_ENABLED=0 go build -trimpath -ldflags ... -o sandman .`
so the result is a static binary; `make clean` removes it. For the same
sanity loop CI runs, check formatting with `gofmt -l .` (it must print
nothing) and lint with `golangci-lint run` (configuration in
[`.golangci.yml`](.golangci.yml); CI pins golangci-lint v2.12.2). `go build
./...` and `go test ./...` also compile every package.

The full conformance suite (`go test ./conformance/`) boots daemons and
drives the API through the `client` package; its container-backed cases need
Docker and are Docker-heavy, so CI splits it into shards rather than running
it on one runner. A targeted `go test ./conformance/ -run '...'` subset is
fine for a focused change; state what was not run in the PR. The bounded
targets below are the fast, deterministic checks for most changes.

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

Useful focused commands:

| Area | Command |
| --- | --- |
| Architecture boundaries | `make test-architecture` |
| JSON output/error-envelope contracts | `make test-json-contracts` |
| Dataset contract and drift fixtures | `make test-contracts` |
| Deep semantic consistency checks | `make test-deep-check` |
| Backup properties and fault injection | `make test-backup-properties` |
| Seeded lifecycle models | `make test-lifecycle` |
| Long-chain workflow invariants | `make test-workflow-invariants` |
| Mixed-version compatibility matrix | `make test-compatibility` |
| Released-binary harness self-test (offline) | `make test-compatibility-binary` |
| Verified-combinations report self-test (offline) | `make test-compatibility-report` |
| Local-first quickstart smoke (offline) | `make test-local-first-smoke` |
| Kubernetes worker hook / dashboard helper tests | `make test-k8s`, `make test-web` |
| Race detector over chosen packages | `make test-race RACE_PACKAGES='.' RACE_TIMEOUT=10m` |
| Bounded deterministic release gates | `make release-qualify` |

`make release-qualify` is the local aggregate of the deterministic gates wired
into CI and `scripts/release-check.sh`; see
[docs/contributing/release-qualification.md](docs/contributing/release-qualification.md)
for the gate inventory and wiring. It does not run the full benchmark suite,
the full conformance suite, or the opt-in network/Docker released-binary
matrix.

## Test selection and the zero-selection guard

`go test -run PATTERN` exits `0` when `PATTERN` matches no tests, which would
let a renamed or mistyped required test group pass silently. Every bounded
selector in the `Makefile` and CI therefore routes through
`scripts/run-selected-tests`. It lists the selected tests with `go test -list`
(no test execution) using the same packages and build-selection flags, fails
closed before running tests when `-run` matches zero tests (unless it is the
`^$` suppression paired with `-bench`) or `-bench` matches zero benchmarks,
and otherwise executes the original `go test` command unchanged. Selectors
without `-run`/`-bench` pass through unchanged.

Example failure (exit `1` before any test runs):

```sh
scripts/run-selected-tests: FAIL: -run '^TestRenamedGroup$' selected zero tests in packages: . ./internal/cli
```

Use the wrapper for new Make or CI selectors:

```sh
CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m \
  -run '^TestMyBehaviorContract$' ./internal/... .
```

The guard's hermetic fixture self-tests cover both the zero-selection failure
and normal pass-through paths via `make test-test-selection-guard`. The full
rules and environment conventions are in
[docs/contributing/test-environment.md](docs/contributing/test-environment.md#zero-selection-test-guard).

Selector and inventory hygiene targets:

- `make check-test-inventory` verifies the selected behavioral test inventory
  in `scripts/test-inventory/selectors.json` against the committed baseline
  using `go test -list` only; run `scripts/check-test-inventory --update` for
  intentional inventory changes, and `make test-test-inventory` for its
  self-tests.
- `make check-qualification-registry` validates the machine-readable feature
  registry in
  [docs/qualification-registry.json](docs/qualification-registry.json) without
  overclaiming evidence; `make check-qualification-matrix` regenerates and
  verifies the derived matrix; `make qualification-matrix-test` tests the
  generator.
- Keep test names behavior-scoped (for example
  `TestProducerDeletionCannotBypassPromotionValidation`), not tied to
  development process names; see
  [docs/naming-and-archive-policy.md](docs/naming-and-archive-policy.md).

## Behavior contract

The `client` package is the typed Go client for the whole API, and the
conformance suite (`go test ./conformance/`) is the behavior contract: one
test per spec record, driving the API through the `client` package against a
booted daemon. If you change behavior, the suite is what says so. The
Sandman Python SDK is documented in [docs/guides/sdk.md](docs/guides/sdk.md); shared JSON
conventions are in [docs/reference/json-contracts.md](docs/reference/json-contracts.md).

Behavior and contract changes should be reflected in focused conformance tests
(or a targeted subset) and in the owning docs in the same change. API, JSON,
CLI, and stored-state surfaces also carry compatibility expectations (see
[Compatibility and qualification expectations](#compatibility-and-qualification-expectations)).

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
The main rules to keep tests deterministic under parallel package load:

- Bind ephemeral loopback ports (`127.0.0.1:0` or the `freePort()` helper),
  not fixed ports; use temporary state directories and isolated
  `HOME`/config paths.
- Wait on observable state with a bounded deadline instead of fixed sleeps,
  and clean up child processes and temporary state before returning.
- Do not export daemon auth variables (`SANDMAN_ADDR`, `SANDMAN_AUTH_USER`,
  `SANDMAN_AUTH_PASSWORD`, `SANDMAN_AUTH_PASSWORD_FILE`) into a shell or test
  process that starts in-process conformance daemons.
- In restricted environments that disallow TCP listeners, the
  no-listener subset is `go test -count=1 -run 'TestRestrictedEnvironment' .`.
  Do not silently skip listener-dependent tests in normal CI.

Two environment knobs cover running the suite somewhere slower than a
native Linux runner (Docker Desktop behind a VM, a loaded laptop):

- `SANDMAN_TEST_TIMEOUT_FACTOR` scales every wait budget (default `1`). The
  container-start and spout-cycle budgets are tuned for native docker; on
  Docker Desktop give them headroom, e.g.
  `SANDMAN_TEST_TIMEOUT_FACTOR=3`.
- `SANDMAN_TEST_TMP` moves the suite's scratch state (default `os.TempDir()`).
  On macOS that default is `/var/folders/…`, which Docker Desktop shares but
  **colima does not**: colima's VM mounts `$HOME` only, so the container-gated
  tests otherwise fail with empty bind mounts. Point it somewhere the VM
  shares: `SANDMAN_TEST_TMP=$HOME/.cache/sandman-tests`.

## Coding conventions

- **Formatting and static checks.** Run `gofmt` and `go vet ./...`; keep
  `golangci-lint` clean under [`.golangci.yml`](.golangci.yml). Do not add new
  blanket error-checking exclusions: the existing exclusions are documented
  per-function classes in the config; a call site that can propagate an error
  should do so.
- **Package boundaries.** `make test-architecture` guards import direction,
  root extraction, and package-state boundaries: the root `main` package may
  import `client` and `internal/...`, internal packages stay independent from
  `main`, `client` is a public leaf package, and dependency-light packages
  stay free of mutable package-level state. Put new pure helpers in the owning
  internal package rather than at the root; see
  [package boundaries and root extraction](docs/contributing/package-boundaries.md).
  Keep shared behavior in the package that owns it, and update that
  guard only when the intended boundary changes. The daemon job lifecycle is
  split by responsibility across `job_record.go`, `job_store.go`,
  `job_outcome.go`, `job_read.go`, `job_runtime.go`, `job_gate.go`,
  `job_cancel.go`, `job_retention.go`, `job_completion.go`, `job_trigger.go`,
  `job_pairing.go`, `job_active_index.go`, `job_output_index.go`, and
  `job_recovery.go`, with pure rules in `internal/jobs`, `internal/execution`,
  and `internal/scheduler`; see
  [architecture-runjob.md](docs/architecture/architecture-runjob.md) and
  [lifecycle-models.md](docs/architecture/lifecycle-models.md).
- **Compatibility by default.** Treat API/JSON wire fields, CLI flags,
  environment variables, persisted state paths, schemas, and release/version
  identifiers as published contracts unless the change includes a documented
  compatibility and deprecation/migration path (see
  [Compatibility and qualification expectations](#compatibility-and-qualification-expectations)).
- **Errors and outputs.** Preserve the shared JSON error envelope and exit-code
  contracts in [docs/reference/json-contracts.md](docs/reference/json-contracts.md);
  diagnostics go to stderr and job output contracts stay deterministic.
- **Tests.** Add focused tests for changed behavior and edge cases
  (failure/cancel/retry, empty or boundary input, migration, auth failure), keep
  them deterministic and isolated as described in
  [docs/contributing/test-environment.md](docs/contributing/test-environment.md),
  and use behavior-scoped test names. A test that requires Docker, a cluster,
  or `python3` must skip with an explicit diagnostic when the prerequisite is
  missing rather than silently passing.
- **No local artifacts.** Do not commit the built `sandman` binary, local
  `.sandman/` state, credentials, or private endpoints and data; see the
  [public/private boundary](docs/contributing/public-private-boundary.md).

## Documentation conventions

The curated [docs home](docs/README.md) is the reader navigation map. Start
there when adding a page and update its table row when a capability page is
added, renamed, moved, or reclassified. The
[documentation style and navigation guide](docs/contributing/documentation-style-and-navigation.md)
is the practical how-to for directory placement, headings and anchors,
relative links, contents lists, generated files, and validation commands;
the policies below remain authoritative. Deeper authoring rules:

- **Maturity and `Status:` metadata.** Follow
  [docs/documentation-conventions.md](docs/documentation-conventions.md):
  every capability document carries exactly one inline `Status:` line directly
  after its H1, starting with one of the canonical labels `Stable`, `Preview`,
  `Experimental`, `Design`, `Historical`, or `Generated`, optionally followed
  by `— <qualifier>.`. The docs-home status row and the page `Status:` line
  must agree, and PRs that add or change capability docs update both.
  Generated docs state their source and warn against hand-editing.
- **Current behavior vs history.** Current docs describe present behavior and
  guarantees in the present tense and have one authoritative active home. Dated
  audit, review, planning, and investigation evidence belongs in the frozen
  engineering archive ([docs/audits/archive/README.md](docs/audits/archive/README.md))
  per [docs/naming-and-archive-policy.md](docs/naming-and-archive-policy.md)
  and [docs/contributing/documentation-history-policy.md](docs/contributing/documentation-history-policy.md).
  Do not create new numbered audit documents; extract lasting guarantees into
  current behavior-named docs or an ADR first. Active docs link the archive
  only as clearly labeled historical evidence, never as current authority.
- **Behavior naming, not process naming.** Name files, headings, anchors,
  tests, Make targets, CI jobs, scripts, and docs by behavior, capability,
  contract, or version. Do not add audit-round ordinals, milestone/gate codes,
  bead or private-tracker IDs, finding/phase/batch labels, or ephemeral
  worktree/process narration to current product surfaces. See
  [docs/naming-and-archive-policy.md](docs/naming-and-archive-policy.md) for
  the rule, protected false positives, the archive boundary, and the review
  checklist.
- **Generated docs.** Never hand-edit a generated file. Regenerate
  `docs/operations/state-ownership.md` from `internal/stateinventory` and
  `docs/qualification-matrix.json`/`.md` from the qualification registry and
  its generator; a stale generated file fails its sync/check gate.
- **Links and heading anchors.** Relative Markdown links and heading anchors
  must resolve. Use GitHub heading slugs (lowercase, punctuation removed,
  spaces to hyphens, duplicate headings suffixed `-1`, `-2`, ...). Run
  `scripts/check-markdown-links.sh` (or `make check-lifecycle-docs-policy`).
  Scope, archive exemptions, and fixes are in
  [docs/contributing/link-checking.md](docs/contributing/link-checking.md).
- **Release and scope records.** Keep
  [docs/architecture/feature-boundaries.md](docs/architecture/feature-boundaries.md)
  accurate for implemented-versus-deferred scope, and record durable design
  decisions as numbered ADRs under [docs/adr/](docs/adr/).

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

## Issue and pull request workflow

### Reporting issues

- **Bugs:** use the
  [bug report template](.github/ISSUE_TEMPLATE/bug_report.yml). Search existing
  issues first, keep the report to one problem, and include the Sandman
  version/commit, OS and deployment shape, minimal reproduction, expected
  versus actual behavior, and redacted logs or diagnostics (`sandman doctor`
  / `sandman check` where available). Redact secrets, authentication tokens,
  passwords, session cookies/IDs, CSRF values, OIDC client secrets, worker
  tokens, private keys, credential-bearing URLs, private endpoints/topology,
  and private data before submitting; use synthetic placeholders for values.
- **Feature requests:** use the
  [feature request template](.github/ISSUE_TEMPLATE/feature_request.yml).
  Describe the user problem and workload, current workaround, proposed
  behavior, compatibility/migration implications, security/trust implications,
  scope alignment with
  [feature boundaries](docs/architecture/feature-boundaries.md) and
  [expansion priorities](docs/architecture/expansion-priorities.md), and
  alternatives considered. Keep requests public and free of private material.
- **Security vulnerabilities:** do **not** open a public issue, pull request,
  discussion, or commit containing exploit details or sensitive material.
  Use the repository Security tab's private vulnerability reporting
  ("Report a vulnerability" / security advisory, also linked from the
  [issue chooser](.github/ISSUE_TEMPLATE/config.yml)) as described in
  [SECURITY.md](SECURITY.md#reporting-a-vulnerability); if that channel is
  unavailable, open only a minimal public issue asking for a private channel,
  with no reproduction steps, payloads, logs, or secrets. If you find leaked
  material in the repository, follow the leak-response rules in the
  [public/private boundary](docs/contributing/public-private-boundary.md#if-material-leaks)
  and never repeat the secret value.

### Pull requests

1. **Branch and scope.** Work from `main` on a focused branch. Keep unrelated
   changes out of the PR, and do not commit credentials, private endpoints,
   private data, or generated local state.
2. **Change code, tests, and docs together.** Reflect behavior changes in
   focused tests (and conformance where the behavior contract applies), update
   the owning docs and docs-home navigation, keep maturity labels accurate, and
   update compatibility/qualification records when the change touches those
   surfaces.
3. **Verify locally.** Run the relevant focused targets above, plus
   `gofmt -l .`, `go vet ./...`, `make build`, and
   `make check-lifecycle-docs-policy` when docs or policy-checked files change.
   Run `scripts/release-hygiene.sh` and `scripts/secret-scan.sh --tree` for
   changes near the public/private boundary, workflows, or release scripts.
   Record the exact commands and results — do not write "looks good".
4. **Fill in the PR template.** Complete every section of
   [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md):
   behavioral summary and public issue/ADR references only; tests and edge
   cases with exact commands/results (note anything not run); compatibility and
   migration; docs and maturity; security and secret handling; rollout and
   release-note impact; rollback and risk notes.
5. **CI and review.** Every pull request gets human maintainer review before
   merge; the author does not self-approve. Changes touching
   authentication/authorization, secret handling, container images, registries,
   deploy manifests, CI workflows, release scripts, example data, or
   environment docs require explicit maintainer review under the public/private
   boundary policy. CI runs formatting, vet, lint, the documentation policy
   gate, the `correctness` job (the required branch-protection status check),
   conformance shards, and the `security` secret-scan/release-hygiene workflow
   (see [.github/workflows/go.yml](.github/workflows/go.yml) and
   [.github/workflows/security.yml](.github/workflows/security.yml)). Do not
   weaken a gate, retry away a failure, or leave a skipped required check
   unexplained.
6. **Naming and references.** Describe behavior, not the development process:
   use public issue/ADR references only, no private-tracker or bead IDs, and
   keep commit/PR text free of secrets and private deployment details.

## Compatibility and qualification expectations

Sandman's rolling-upgrade shape means compatibility is a tested contract, not
an accident: a fleet can run mixed daemon, CLI, and worker versions during an
upgrade. The current guarantees and boundaries are in
[docs/architecture/compatibility.md](docs/architecture/compatibility.md) and
[docs/reference/compatibility.md](docs/reference/compatibility.md);
persisted-state migration and rollback rules are in
[docs/operations/migrations.md](docs/operations/migrations.md#rollback-and-downgrade-constraints);
the durable schema decision is
[ADR 0019](docs/adr/0019-schema-compatibility-and-mixed-version-interoperation.md).

- **Additive evolution and explicit refusal.** Prefer additive wire/record
  fields. Unknown or newer schemas, unsupported protocol/major versions, and
  unsupported combinations must fail explicitly (for example an HTTP refusal,
  `ErrNewerVersion`, or a documented `fail` outcome), never silently fall back
  or be reported as a pass.
- **Support window.** The compatibility support policy in
  [docs/contributing/compatibility-support-policy.md](docs/contributing/compatibility-support-policy.md)
  defines the moving window (current release and the two immediately preceding
  published releases), required moving scenarios, evidence lanes, and outcome
  categories (`pass`, `fail`, `unsupported`). Security-fix support is separate
  and narrower: fixes land on the current development line and the newest
  published release only (see [SECURITY.md](SECURITY.md#supported-versions)).
- **What to run for a change.** Run `make test-compatibility` for the
  contract-fixture matrix and `make test-compatibility-binary` for the offline
  released-binary harness self-test (which includes
  `make test-compatibility-report` for verified-combinations report
  generation/validation, release staging, and workflow wiring).
  `make test-compatibility-releases` is an opt-in network/Docker run against
  published release assets and is not a required PR gate. Required moving
  compatibility scenarios run in the nightly and release qualification jobs
  on `linux-amd64` with Docker active-job cases executed; they publish
  per-scenario result artifacts and the `sandman-verified-combinations`
  report, and a missing or failed scenario blocks release publishing. Update
  [docs/reference/compatibility.md](docs/reference/compatibility.md) when the
  compatibility impact changes, and update
  [docs/contributing/compatibility-binary-matrix.md](docs/contributing/compatibility-binary-matrix.md)
  together with the harness when released-binary cases change.
- **Breaking changes.** A change to an API/JSON wire field, CLI flag,
  environment variable, persisted state path, or schema version needs a
  documented compatibility/deprecation path, a migration or upgrade step, and
  updated tests/fixtures/docs in the same change. Do not rename published
  product identifiers in a terminology cleanup.
- **Qualification evidence.** Feature maturity is tracked with the L1-L6
  evidence ladder in
  [docs/contributing/qualification-levels.md](docs/contributing/qualification-levels.md).
  `docs/qualification-registry.json` is the source registry; the generated
  [qualification matrix](docs/contributing/qualification-matrix.md) must stay
  reproducible (`make check-qualification-matrix`), and declarations must not
  overclaim evidence (`make check-qualification-registry`). A feature is not
  promoted past the level its recorded, runnable evidence supports.
- **Release gates.** The bounded deterministic gates are listed in
  [docs/contributing/release-qualification.md](docs/contributing/release-qualification.md)
  and run through `make release-qualify` and `scripts/release-check.sh`. If you
  change a gate, selector, qualification record, or workflow wiring, update the
  `Makefile`, CI/nightly/release workflows, `scripts/release-check.sh`, and
  docs together, and run the affected gates. Branch-protection/required-check
  changes must be called out and coordinated.

## Where deeper docs live

- [docs/README.md](docs/README.md) — curated documentation home and status
  legend; start here for reader-facing navigation.
- [docs/architecture/architecture.md](docs/architecture/architecture.md) —
  control plane, workers, discovery, jobs, wire protocol, and state overview;
  [architecture-runjob.md](docs/architecture/architecture-runjob.md) for job
  orchestration boundaries,
  [correctness-invariants.md](docs/architecture/correctness-invariants.md)
  for normative behavior contracts,
  [lifecycle-models.md](docs/architecture/lifecycle-models.md) for state
  machines, and
  [feature-boundaries.md](docs/architecture/feature-boundaries.md) for
  implemented-versus-deferred scope.
- [docs/adr/](docs/adr/) — numbered architecture decision records and their
  decision status.
- [docs/contributing/](docs/contributing/) — contributor procedures and
  policies: [test-environment.md](docs/contributing/test-environment.md),
  [package-boundaries.md](docs/contributing/package-boundaries.md),
  [link-checking.md](docs/contributing/link-checking.md),
  [public-private-boundary.md](docs/contributing/public-private-boundary.md),
  [documentation-style-and-navigation.md](docs/contributing/documentation-style-and-navigation.md),
  [documentation-history-policy.md](docs/contributing/documentation-history-policy.md),
  [release-qualification.md](docs/contributing/release-qualification.md),
  [qualification-levels.md](docs/contributing/qualification-levels.md),
  [qualification-matrix.md](docs/contributing/qualification-matrix.md),
  [compatibility-support-policy.md](docs/contributing/compatibility-support-policy.md),
  [compatibility-binary-matrix.md](docs/contributing/compatibility-binary-matrix.md),
  [benchmarks.md](docs/contributing/benchmarks.md),
  [benchmark-history.md](docs/contributing/benchmark-history.md),
  [workflow-invariants.md](docs/contributing/workflow-invariants.md),
  [historical-execution-regressions.md](docs/contributing/historical-execution-regressions.md),
  [promotion-quality-recovery-fixtures.md](docs/contributing/promotion-quality-recovery-fixtures.md),
  and [closure-criteria.md](docs/contributing/closure-criteria.md).
- [docs/naming-and-archive-policy.md](docs/naming-and-archive-policy.md) and
  [docs/documentation-conventions.md](docs/documentation-conventions.md) —
  behavior naming, archive boundary, and maturity labels.
- [docs/guides/](docs/guides/) — user workflows, including
  [sdk.md](docs/guides/sdk.md), [project-definition.md](docs/guides/project-definition.md),
  [pipelines.md](docs/guides/pipelines.md), and
  [workflows.md](docs/guides/workflows.md).
- [docs/getting-started/](docs/getting-started/) — [quickstart.md](docs/getting-started/quickstart.md)
  and [installation.md](docs/getting-started/installation.md).
- [docs/reference/](docs/reference/) — [cli-reference.md](docs/reference/cli-reference.md),
  [json-contracts.md](docs/reference/json-contracts.md),
  [compatibility.md](docs/reference/compatibility.md), and other contract
  references.
- [docs/operations/](docs/operations/) — operator procedures and runbooks,
  including [operations.md](docs/operations/operations.md),
  [runbook-operations.md](docs/operations/runbook-operations.md),
  [backup.md](docs/operations/backup.md),
  [state-ownership.md](docs/operations/state-ownership.md),
  [migrations.md](docs/operations/migrations.md), and
  [authentication.md](docs/operations/authentication.md).
- [SECURITY.md](SECURITY.md) — private vulnerability reporting, supported
  versions, trust assumptions, residual risks, and scope; see also the
  [threat model](docs/concepts/sandman-threat-model.md).
- [docs/audits/archive/README.md](docs/audits/archive/README.md) — frozen
  engineering-archive index; historical evidence only.
- [.github/ISSUE_TEMPLATE/config.yml](.github/ISSUE_TEMPLATE/config.yml),
  [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md),
  [bug_report.yml](.github/ISSUE_TEMPLATE/bug_report.yml), and
  [feature_request.yml](.github/ISSUE_TEMPLATE/feature_request.yml) — issue
  chooser (with private security-reporting links) and issue/pull-request
  templates.

## Cutting a release

The release workflow (`.github/workflows/release.yml`) builds and publishes
core releases on every pushed `vX.Y.Z` tag, with no manual build or upload:

```sh
git tag v<version> && git push origin v<version>
```

Core release tags are `vX.Y.Z` only. Python SDK releases use a separate
`sdk-v*` tag family and `.github/workflows/sdk.yml`; SDK tags never trigger a
core release. Core version discovery (Makefile `VERSION`), `sandman update`,
and release-note previous-tag selection accept only `vX.Y.Z` tags and skip
`sdk-v*` and other non-core tags.

Before publish, the workflow runs:

- hygiene: public/private boundary check, secret scan, qualification
  registry declarations, and qualification matrix freshness;
- qualification gates for correctness, revision-assessment, and promotion;
- qualification gates for deep-check, backup property/fault-injection,
  workflow invariants, contract/compatibility harnesses, bounded benchmark
  and transfer-fault profile, benchmark history tool tests;
- moving released-binary compatibility qualification for the tag under
  publication (five required moving scenarios plus the fixed historical
  regression baseline on `linux-amd64`, Docker active-job cases executed,
  fail-closed with no retries or `continue-on-error`) and the published
  `sandman-verified-combinations` report.

A failing gate stops publishing; the release attaches the verified-combinations
report as `verified-combinations.json`. See
[docs/contributing/release-qualification.md](docs/contributing/release-qualification.md),
[docs/contributing/qualification-matrix.md](docs/contributing/qualification-matrix.md), and the
workflow itself.

The release job builds with the tag baked in (`-X main.Version`),
checksum-ships `sandman-<os>-<arch>` + `.sha256` for linux/amd64,
linux/arm64, darwin/amd64, and darwin/arm64, and creates the release body with
`scripts/release-notes.sh` in stable user-facing sections (New functionality,
Correctness fixes, Operational changes, Compatibility/migrations, Known
limitations, Verified configurations, and Full change history with the compare
link). Commits are classified deterministically from conventional types,
compatibility/migration scopes and paths, and fallback rules; use the
`Release-Note-Category:` commit trailer (or `--override TARGET=CATEGORY`) and
`Release-Note-Summary:` to correct a classification or wording explicitly.
The classification rules are documented in
[docs/contributing/release-qualification.md](docs/contributing/release-qualification.md#release-note-generation).
All four binaries are static
(`CGO_ENABLED=0`) and built on one runner; `make install-release` and
`sandman update` select the asset by `uname -s`/`uname -m` on the target.
Fork binary-only releases are supported where repository secrets are absent.

For rolling a running fleet, see
[docs/getting-started/installation.md](docs/getting-started/installation.md#updating-the-binary),
[docs/operations/rolling-upgrades.md](docs/operations/rolling-upgrades.md), and
[docs/operations/upgrade-recovery.md](docs/operations/upgrade-recovery.md).
