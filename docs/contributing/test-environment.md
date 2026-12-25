# Test environment and determinism

This document records the environment assumptions for the bounded verification
suites and the conventions used to keep tests deterministic under parallel
package load. The guidance applies to local runs and CI; it is not a product
feature contract.

## Required tools

- Go toolchain matching `go.mod` (`GOTOOLCHAIN` is pinned in CI and release
  instructions).
- Node 18+ for `make test-k8s` (`deploy/k8s/test/sync.test.js`).
- Python 3 (`python3`) for `make test-reference-document-intelligence`
  (`examples/document-intelligence` stage scripts and
  `scripts/document-intelligence-reference-test.sh` use only the standard
  library, and fail with a named diagnostic when `python3` is absent) and for
  `make test-local-first-smoke` (the local docker shim executes the embedded
  template script with `python3`; the Go test skips with an explicit
  diagnostic when `python3` is absent).
- Docker daemon for the container-backed conformance subset and the smoke
  benchmarks. Tests that require Docker call `dockerAvailable()` and skip with
  an explicit message when it is absent; they never silently pass. The
  local-first quickstart smoke (`make test-local-first-smoke`) uses a local
  `docker` CLI shim with isolated `HOME`/state and does not need or touch a
  real Docker daemon; with real `docker` unavailable, a placed `dev --once`
  run is verified to fail preflight cleanly with no child processes or state.
- `kubectl` only for the cluster smoke script (`make smoke-k8s`), never for the
  bounded unit/conformance suites.
- Chrome or Chromium for the optional offline dashboard browser smoke
  (`make test-browser-smoke`, wrapping
  `node scripts/dashboard-browser-smoke.mjs`). The harness searches `PATH`
  and honors `CHROME_BIN`; the Make target checks browser availability before
  launch and prints a named `SKIP` diagnostic when no browser is installed
  instead of silently passing. Setting `SANDMAN_BROWSER_SMOKE_REQUIRE=1`
  (or `BROWSER_SMOKE_REQUIRE=1` on the make command line) turns a missing
  browser into a fail-closed error; CI's `browser-smoke` job uses that policy.
  `SANDMAN_BIN` can reuse an existing daemon binary; otherwise the script
  builds a temporary binary with Go.

## Zero-selection test guard

`go test -run PATTERN` exits 0 when `PATTERN` matches no tests, which would let
a renamed or mistyped required test group pass silently. The bounded subset
gates route their `go test` invocations (both `-run` and `-bench` selectors)
through `scripts/run-selected-tests`. It lists the selected tests with
`go test -list` (no test execution) using the same packages and build-selection
flags, fails closed before running tests when the selector matches zero
tests/benchmarks, and otherwise execs the original `go test` command unchanged.

Example failure (exit 1 before any test runs):

```sh
scripts/run-selected-tests: FAIL: -run '^TestRenamedGroup$' selected zero tests in packages: . ./internal/cli
```

Bounded promotion, consistency, compatibility, and historical Make gates also
route through `scripts/run-test-group`, which resolves a named behavioral group
from `scripts/test-inventory/selectors.json`, verifies every declared test and
benchmark identity exists in the live tree (failing closed before execution
when one is removed, renamed, or left undeclared), and then invokes
`scripts/run-selected-tests`. The guard's hermetic fixture self-tests cover
both the zero-selection failure and normal pass-through paths via
`make test-test-selection-guard`. Selectors that intentionally run a whole
package without `-run`/`-bench` pass through unchanged.

`scripts/test-inventory/selectors.json` owns the primary executable membership
for named behavioral groups; `scripts/test-inventory/guarantees.json` names only
the small required release-critical subset of each owning selector, and
`scripts/test-inventory/baseline.json` is generated from the selectors with
`scripts/check-test-inventory --update` and verified by `--check`.

Intentional zero-match cases are limited to two optional exceptions:

- **Benchmark-only invocations:** `-run '^$'` is allowed only when paired with
  `-bench` (`scripts/benchmarks.sh` and the selection-guard self-tests); the
  guard still requires the `-bench` pattern to select at least one benchmark.
- **Nightly 100k-history benchmark:** the optional
  `.github/workflows/nightly.yml` `benchmark-100k` job probes
  `BenchmarkResolveView100kHistory` with `go test -list` and emits a notice
  when it is absent instead of failing. It is not a required PR gate and starts
  running automatically once the benchmark lands under that name. Every
  required Make target and CI selector must match at least one test or
  benchmark; no required selector may rely on a zero-match alternative.

## Browser offline dashboard smoke

`scripts/dashboard-browser-smoke.mjs` is a bounded, dependency-free browser
harness for the embedded dashboard and remains the single Make/CI entrypoint.
It composes reusable modules under `scripts/browser/` (`harness`, `fixtures`,
`navigation`, `investigation`, `comparison`, `recovery`, `promotion`, and
`accessibility`). It requires Node 18+, a daemon binary (built with Go unless
`SANDMAN_BIN` is set), and Chrome/Chromium (resolved from `--chrome`,
`CHROME_BIN`, or `PATH`). It starts:

- an isolated loopback daemon on an ephemeral `127.0.0.1` port with a
  temporary state directory, `-runner process`, and `-no-mdns`;
- headless Chrome/Chromium with a temporary profile over the DevTools pipe
  (`--remote-debugging-pipe`), so no debugging port is opened.

Before navigating, the harness enables CDP `Fetch` interception for every
request and allows only the exact dashboard origin; external requests are
failed at the browser layer and recorded. Chrome host-resolver rules also
deny non-loopback names. The smoke waits on observable state (daemon
`/api/v1/version`, rendered Flow view, `document.fonts.status`), loads every
declared local `@font-face`, sends one explicit external probe to prove
blocking is active, and fails on page exceptions, console errors, local
asset failures, or any unexpected external request. It asserts the local
HTML, Vue module, font CSS, at least one `woff2` font, and `/api/v1/version`
responses, then shuts down both processes and removes temporary state.

Run the bounded Make/CI target (or call the script directly with the same
flags):

```sh
make test-browser-smoke

# direct harness invocation
node scripts/dashboard-browser-smoke.mjs
```

The Make target performs a Chrome/Chromium availability check before starting
the harness and passes the resolved browser via `--chrome`:

- **Skip policy (local default):** if no browser is installed and
  `SANDMAN_BROWSER_SMOKE_REQUIRE` is unset/`0`, the target prints
  `test-browser-smoke: SKIP: Chrome/Chromium not found ...` and exits `0`.
  This is the only skip path: only a genuinely unavailable browser is skipped.
- **Fail policy:** with `SANDMAN_BROWSER_SMOKE_REQUIRE=1` (or
  `make test-browser-smoke BROWSER_SMOKE_REQUIRE=1`) a missing browser fails
  with a named diagnostic. The CI `browser-smoke` job in
  `.github/workflows/go.yml` sets this policy so a runner image without
  Chrome fails instead of masking the gate.
- **Always failing:** an invalid `CHROME_BIN` path, missing `node`, daemon
  build failure, smoke assertion failure, or timeout exits non-zero and never
  skips. Subprocess spawn/denial errors (missing interpreter, `ENOENT`,
  `EACCES`) are reported directly with the underlying error instead of a
  generic timeout or shell assertion failure.
- **Bounds:** the harness keeps its default 45s internal deadline
  (`--timeout-ms`, overridable with `BROWSER_SMOKE_TIMEOUT_MS`); the target
  also wraps it in `timeout(1)` at `BROWSER_SMOKE_TIMEOUT_MS / 1000 + 15`
  seconds when that utility is available, and CI caps the step at 5 minutes.
  Offline blocking (CDP Fetch interception plus host-resolver rules) is
  unchanged.

The dependency-free helper tests (`web/test/browser-harness.test.mjs`) run
with `make test-web` and do not require a browser or daemon binary; they cover
origin/CDP parsing, CLI argument handling, spawn/denial diagnostics, and the
Make target's bounded skip/fail policy.

## Network and port assumptions

- Unit and in-process tests must bind ephemeral loopback ports (`127.0.0.1:0`
  or an explicit `freePort()` helper). Fixed well-known ports are reserved for
  parsing/mock-address fixtures and must not be opened by a test.
- Daemon/worker harnesses bind loopback only. Tests must not assume outbound
  internet access; container images and `apk`/package commands used by the
  conformance suite require the prepared Docker image cache noted in
  `conformance/` and CI's image preparation step.
- Service tests allocate the external service port with `freePort()` rather
  than hard-coding a port, so parallel runs cannot collide on the control-plane
  relay listener.
- Tests invoked by `make test-historical-execution`,
  `make test-promotion-quality-recovery`, `make test-lifecycle`, and the
  bounded race shards must not depend on a
  listening port being free across process boundaries; they use in-process
  fakes or ephemeral listeners.

## Environment isolation

- Do not export daemon auth variables (`SANDMAN_ADDR`, `SANDMAN_AUTH_USER`,
  `SANDMAN_AUTH_PASSWORD`, `SANDMAN_AUTH_PASSWORD_FILE`) into a test shell that
  starts in-process conformance daemons; they enable Basic Auth and cause the
  local test client to receive `401 unauthorized`. Unset them or run the suite
  in a clean environment.
- Conformance and CLI smoke tests use temporary state directories and isolated
  `HOME`/config paths; they must not touch the operator's real state root or
  context files.
- Locale-dependent output is avoided or asserted structurally (JSON fields,
  sorted lists) rather than by translated text.

## Timing and cleanup conventions

- Wait on observable state (job terminal record, host registration, file
  creation, listener readiness) with a bounded deadline instead of a fixed
  sleep. Polling helpers should use short intervals and report the last
  observed state on timeout.
- Terminal job records may be persisted before settlement's deferred cleanup
  and dedup writes complete. Tests asserting on post-settlement resources,
  active reservations, dedup files, or running handles must wait for the job
  goroutine/running-handle count to reach zero (see `waitForJobCleanup` in
  `shutdown_test.go`) rather than reading the terminal record alone.
- Shutdown tests must release child processes and temporary state before
  returning; conformance harnesses pre-kill orphaned children by parent PID on
  test failure as a belt-and-braces measure.
- Do not make tests depend on wall-clock ordering between independent jobs.
  When testing timeout boundaries, assert a tolerance around the configured
  deadline and never reuse a job ID or dedup namespace across subtests.

## Known flake classes resolved

- **Terminal-before-cleanup assertions:** quota, deadline, disk-pressure, and
  worker-loss tests now use `waitForJobCleanup` before inspecting deferred
  resource release.
- **Auto-triggered job races:** tests spawning a manual job for a pipeline that
  also auto-triggers wait for their own job ID to settle instead of selecting
  the first terminal job for the pipeline.
- **Replay dedup snapshots:** replay regression tests wait for the original
  job's deferred dedup write before snapshotting the live dedup table.
- **Fixed service port:** `conformance/service_test.go` allocates its external
  relay port dynamically instead of hard-coding `31801`.
- **Conformance timeout expectation:** timeout conformance asserts the
  structured `job_timeout:` reason and timeout evidence instead of the legacy
  plain cancellation text.
- **Backfill concurrency/head ordering:** a single pipeline's backfill items
  are serialized by the pipeline gate, but when `maxConcurrency > 1` the
  concurrently spawned items can reach that gate in scheduling order. Tests
  asserting a specific destination-branch head content for one pipeline use
  `MaxConcurrency: 1`; concurrency-bound coverage stays in the dedicated
  gated-runner test.

 ## Restricted network environments

Some audit/CI sandboxes disallow opening TCP listeners even on loopback. The
bounded suites separate two classes so coverage is not weakened:

- **In-memory/local harnesses (no listener):** HTTP handlers can be exercised
  with `httptest.NewRecorder`/in-process muxes, storage and recovery checks
  use temporary state directories, and pure derivation/validation code takes
  direct inputs. `TestRestrictedEnvironmentHandlersWithoutTCPListeners`
  exercises health/version/dataset-page/promotion-plan handlers and the deep
  consistency scanner through these seams with no `net.Listen` call.
- **Listener-dependent coverage (requires loopback):** in-process daemon/API
  and worker/socket tests bind ephemeral `127.0.0.1` ports; conformance
  service/worker tests and the compatibility matrix require ephemeral
  loopback listeners (and in some cases Docker). These remain authoritative
  and are not replaced by mocks.

Run the deterministic no-listener subset with:

```sh
go test -count=1 -run 'TestRestrictedEnvironment' .
```

For a stronger OS-level check in environments that support user namespaces,
run listener-dependent tests under a network namespace only when the test
itself allocates loopback sockets as documented; do not silently skip socket
tests in normal CI. Document any restricted-environment exclusions in the
PR/release note instead of weakening assertions.

## Commands

```sh
# bounded historical-execution, promotion-quality-recovery, and lifecycle suites
make test-historical-execution
make test-promotion-quality-recovery
make test-lifecycle

# deterministic document-intelligence reference workflow
make test-reference-document-intelligence

 # offline local-first quickstart smoke (fake docker CLI shim; requires python3)
 make test-local-first-smoke

# offline dashboard browser smoke (requires Chrome/Chromium and Go)
make test-browser-smoke
# direct harness invocation
node scripts/dashboard-browser-smoke.mjs

# compatibility matrix
go test -count=1 -run '^TestCompatibilityMatrix' .

# race detector over the bounded package set
go test -race -count=1 -timeout 10m .
```
