# Released-binary compatibility matrix

This document covers the executable compatibility harness in
`scripts/compat-matrix.sh` — a thin CLI/orchestrator over the sourced
compatibility libraries in `scripts/lib/compat/` — and its fixture provenance.
It complements the
contract-fixture matrix in [compatibility.md](../reference/compatibility.md): that matrix
pins wire/record shapes from tagged releases, while this harness downloads and
executes **actual released binaries** from GitHub releases. The support
window, required moving compatibility scenarios, qualification expectations,
and result/reporting contract are defined in the
[compatibility support policy](compatibility-support-policy.md). Operator
interpretation and upgrade recommendations are in
[upgrade compatibility and verified configurations](../operations/upgrade-compatibility.md).

Default pair:

| Role | Release | Commit | Asset fixture |
| --- | --- | --- | --- |
| previous | `v0.3.30` | `c1bcd8b9c304fa14b0b6d087e1a546494309d3a7` | `testdata/compatibility/release-v0.3.30.json` |
| current | `v0.3.31` | `2388e68c99336a4b741ef76215e51356ab7c6f00` | `testdata/compatibility/release-v0.3.31.json` |

The release workflow builds `sandman-<os>-<arch>` with
`-ldflags "-X main.Version=${GITHUB_REF_NAME#v}"` and publishes a matching
`sandman-<os>-<arch>.sha256` asset next to it. The fixtures pin the published
sha256 for `linux-amd64`, `linux-arm64`, `darwin-amd64`, and `darwin-arm64`.

The last observed run against the actual pinned `v0.3.30`/`v0.3.31` assets is
recorded in
`testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json`
(43 cases: 33 pass, 8 expected-fail, 2 unsupported, 0 mismatches; timings are
single-host observations, not thresholds).

## Running

```sh
# Full matrix against the default v0.3.30 -> v0.3.31 pair (downloads assets).
scripts/compat-matrix.sh --results /tmp/compat-results.json

# Explicit fixed historical regression baseline: same pinned pair, selected
# offline without release discovery or metadata access.
scripts/compat-matrix.sh --fixed-baseline --results /tmp/compat-results.json
scripts/compat-matrix-select.sh select --fixed-baseline --platform linux-amd64
scripts/compat-matrix.sh --scenario fixed-historical-regression-pair --print-selection

# Reuse a verified download cache and retain logs/case outputs for inspection.
scripts/compat-matrix.sh \
  --cache-dir /tmp/sandman-compat-cache \
  --keep-work \
  --results /tmp/compat-results.json

# Active-job cases use this local Docker image (default alpine:latest).
scripts/compat-matrix.sh --active-job-image alpine:latest

# Lifecycle/download/verification only (no daemons or cases).
scripts/compat-matrix.sh --prepare-only --results /tmp/compat-prepare.json

# Discover published releases from GitHub releases metadata (or offline JSON).
scripts/compat-matrix-select.sh releases

# Resolve a moving scenario selection plan (offline metadata, no downloads).
scripts/compat-matrix-select.sh select \
  --scenario previous-release-to-current \
  --releases-file /tmp/releases.json --platform linux-amd64

# Print the harness selection plan without downloading assets.
scripts/compat-matrix.sh --scenario oldest-supported-to-current --print-selection

# Run a moving scenario against the discovered current/recent support window.
# Selected tags need pinned testdata/compatibility/release-<tag>.json fixtures.
scripts/compat-matrix.sh --scenario previous-release-to-current --platform linux-amd64

# Harness library seam/component self-tests (no full matrix).
scripts/compat-matrix-lib-test.sh
scripts/compat-matrix-lib-components-test.sh
make test-compatibility-lib

# Offline deterministic self-test (runs the library tests first, then fake
# release assets; no external network).
scripts/compat-matrix-test.sh

# Make targets: deterministic offline self-test and opt-in real matrix.
make test-compatibility-binary
make test-compatibility-releases

# Pass extra matrix flags through the opt-in target and choose the report path.
make test-compatibility-releases \
  COMPAT_MATRIX_RESULTS=/tmp/compat-results.json \
  COMPAT_MATRIX_ARGS="--active-job-image alpine:3.21 --keep-work"
```

Requirements: Bash 4+, `curl`, `awk`, `sed`, `grep`, `tr`, `wc`, and either
`sha256sum` or `shasum`. `python3` is required for dynamic release discovery
and moving-scenario selection (`scripts/compat-matrix-select.sh`); the default
fixed baseline and legacy explicit tag overrides do not fetch release
metadata. Fixed baseline selection still validates the pinned release fixtures
for the selected platform offline and fails closed when a fixture is missing,
invalid, or lacks that platform's sha256. `python3` or `perl` is used when present to pick a free loopback
port and parse small JSON diagnostics; there are shell fallbacks. `docker`
with a local copy of `--active-job-image` is required only
for the active-job cancellation/retry and rolling-drain cases; when Docker or
the image is unavailable those cases verify the precondition and record
`unsupported` with an explicit reason instead of fabricating a pass. The
offline self-test additionally requires `python3` for its stub binaries and
JSON assertions, and supplies a stub `docker` so the active-job paths run
deterministically offline.

### Harness layout and library seams

`scripts/compat-matrix.sh` remains the only executable harness entry point. It
owns flag parsing/validation, selection orchestration, workspace setup, the
single `EXIT` trap, acquisition call order, scenario call order, and
finalization. The implementation is split into sourced libraries that define
functions and state only (no traps, no shell-mode changes at source time):

| File | Responsibility |
| --- | --- |
| `scripts/lib/compat/common.sh` | `log`/`fail`, JSON escaping/arrays, required-tool and SHA helpers, `clean_cli_env` environment stripping, `run_bounded`. |
| `scripts/lib/compat/results.sh` | Case context and `case_begin`/`case_step`/`case_metric`/`case_finish` capture with caseGroup-only declarations, assertion helpers, result fragments, summary counters, and the version-2 result JSON writer (`write_results`). |
| `scripts/lib/compat/artifacts.sh` | Pinned release-fixture readers, download/cache, double digest verification (published checksum and pinned fixture), asset lifecycle fragments, and fail-closed `fail_lifecycle`. |
| `scripts/lib/compat/environment.sh` | Isolated workspace/cleanup, port allocation, daemon/worker process lifecycle, host/HTTP/job polling, active-job Docker preflight (image inspection only), metadata family bump, and CLI/local step wrappers. |
| `scripts/lib/compat/scenarios/cli-daemon.sh` | Previous CLI -> current daemon and current CLI -> previous daemon cases. |
| `scripts/lib/compat/scenarios/workers.sh` | Previous/current worker registration, placement/execution, drain/cancel-retry, and protocol/major refusal cases. |
| `scripts/lib/compat/scenarios/rolling.sh` | Mixed-version rolling-upgrade cases over a shared daemon and workers. |
| `scripts/lib/compat/scenarios/state-backup.sh` | Previous state/backup upgrade, restore-drill, and execute cases. |
| `scripts/lib/compat/scenarios/rollback.sh` | Pre-upgrade backup rollback, current-state read-compatible rollback, and newer-registry refusal cases. |

The extraction is behavior-preserving: CLI flags/help/exit codes, all 43 case
IDs/order/outcomes, shared fixture lifetimes, and lifecycle counts are
unchanged. Current scenario modules declare only the behavioral case group:

```sh
case_begin "<id>" "<caseGroup>" "<dimension>" "<from>" "<to>" "<expectedOutcome>" "<detail>"
```

Ordinary execution validates that `caseGroup` against the seven behavior names
and performs no tracker lookup or reconciliation. The version 2 result schema
emits `caseGroup` only and no `bead` field. Historical version 1 `bead` ->
`caseGroup` conversion is isolated to the read-only report validator
(`scripts/compat-verified-combinations.sh`) so old result documents remain
readable. Scenario filtering and pair-dependent capability/version predicates
remain separate future work.

Hermetic tests cover the seams at two depths without network, Docker, released
binaries, or a Go toolchain:

- `scripts/compat-matrix-lib-test.sh` — fast seam test: shell syntax, function
  inventory, JSON/env/SHA primitives, `file://` acquisition/cache/tamper
  rejection, case/result capture and schema, workspace/port/cleanup basics, and
  scenario entry-point presence.
- `scripts/compat-matrix-lib-components-test.sh` — deeper component test:
  common escaping/arrays/tool failures/bounded run; artifact fixture, checksum,
  download, cache, and fail-closed lifecycle failure matrix; result truncation
  boundaries, sanitization, metrics, matched overrides, summary/schema fields,
  idempotent writes, and assertion helpers; workspace/cleanup ordering, port
  uniqueness, stub daemon/worker lifecycle, `SANDMAN_*`/HOME/TMPDIR/log
  isolation, HTTP/host/job polling, metadata bump, Docker preflight (only
  `image inspect`), and CLI/local step capture; scenario source/trap/option
  boundaries, the exact 43-case inventory/order, and orchestrator
  source/call-order wiring.
- `scripts/compat-matrix-test.sh` invokes both library self-tests, then the
  selector/report self-tests, before the full stub-binary lifecycle matrix so
  library regressions fail immediately.

Flags:

| Flag | Meaning |
| --- | --- |
| `--scenario NAME` | Select a behavior scenario: `previous-release-to-current`, `oldest-supported-to-current`, `current-daemon-previous-worker`, `previous-daemon-current-worker`, `historical-backup-to-current`, or `fixed-historical-regression-pair`. Moving scenarios resolve the support window through `scripts/compat-matrix-select.sh`; the fixed scenario selects the pinned pair offline. |
| `--fixed-baseline` | Alias for `--scenario fixed-historical-regression-pair`; the default when no scenario or tag override is supplied. The fixed pair `v0.3.30` -> `v0.3.31` is never retargeted and its selection never reads release metadata or the network. |
| `--previous TAG`, `--current TAG` | Release tags (fixed defaults `v0.3.30`, `v0.3.31`). Each selected tag needs a pinned fixture `release-<tag>.json` in the fixtures directory. Explicit overrides label the run `explicit-manual`. |
| `--oldest-supported TAG` | Explicit oldest-supported (`N-2`) tag override for oldest-supported/backup scenarios. |
| `--source SOURCE` | Discovery source: `releases`, `tags`, or `metadata`. Defaults to `metadata` with `--releases-file`, otherwise `releases`. |
| `--releases-file FILE` | Offline GitHub-releases-shaped JSON metadata for deterministic discovery/selection (`-` reads stdin). |
| `--releases-api-url URL`, `--tags-api-url URL` | Override the GitHub releases/tags metadata URLs (also `COMPAT_RELEASES_API_URL`, `COMPAT_TAGS_API_URL`). |
| `--minimum-isolation-tag TAG` | Earliest release with harness isolation flags (default `v0.3.30`); older releases fail closed and are not moving-window partners. |
| `--historical-fixture-tags CSV` | Historical backup fixture releases for `historical-backup-to-current` (default `v0.3.9,v0.3.18,v0.3.21`). |
| `--print-selection` | Resolve and print the selection plan JSON (`sandman-compat-selection`, version 1), then exit without downloading or starting processes. |
| `--release-base-url URL` | Download base; assets are fetched from `<base>/<tag>/sandman-<os>-<arch>[.sha256]`. Defaults to `https://github.com/theycallmeloki/sandman/releases/download`. |
| `--release-fixtures-dir DIR` | Pinned release fixture directory (default `testdata/compatibility`). |
| `--platform OS-ARCH` | Asset platform (default derived from `uname`, e.g. `linux-amd64`). |
| `--cache-dir DIR` | Optional asset cache. Cached binaries and checksum files are reverified on every run; corruption fails instead of silently reinstalling. |
| `--results FILE` | Result JSON path (default `./compat-matrix-results.json`; `-` writes JSON to stdout and progress to stderr). |
| `--work-dir DIR` | Use a new/empty work directory and retain it (daemon/worker logs, state dirs, per-case outputs). |
| `--keep-work` | Retain the auto-created temp work directory. Without it, the temp directory is removed on exit. |
| `--prepare-only` | Download, verify, record asset lifecycle, and exit before starting daemons. |
| `--startup-timeout SECONDS` | Daemon readiness timeout (default 20). |
| `--active-job-image IMAGE` | Local Docker image used by active-job cases (default `alpine:latest`). |

### Discovery and scenario selection

`scripts/compat-matrix-select.sh` (subcommands `select` and `releases`)
discovers published `v*` releases from GitHub releases/tags metadata or an
offline JSON file. Drafts, prereleases, and non-version tags are ignored;
release order uses `published_at`/`created_at` newest-first when present and
falls back to natural version order. The moving support window is
`{N, N-1, N-2}`, with `N-2` resolving to the earliest published release when
fewer than three exist.

Scenario selection is deterministic and fails closed with a named limitation
when a required release lacks a pinned platform fixture, lacks published
asset/checksum metadata (releases source), or predates the harness isolation
flags. The fixed historical regression pair (`fixed-baseline-v0.3.30-v0.3.31`)
is selected only by the default/baseline mode (`--fixed-baseline` or
`--scenario fixed-historical-regression-pair`), never by moving discovery. Its
selection is permanent and independent of discovery metadata, network access,
and moving-window configuration such as `--minimum-isolation-tag`; it
validates the pinned `v0.3.30`/`v0.3.31` fixtures for the selected platform
offline and refuses retargeting via `--previous`, `--current`, or
`--oldest-supported`, as well as conflicting moving scenario selection.
Explicit `--previous`/`--current`/`--oldest-supported`
overrides remain available; runs using them are labeled `explicit-manual`.
`--scenario` also works directly with the harness, which records the
scenario, selection mode/source/overrides, resolved support window, and
baseline in the result document.

## Gates and CI wiring

The harness has two deliberately separate lanes:

| Lane | Command | Wiring | Failure semantics |
| --- | --- | --- | --- |
| Harness library self-test | `make test-compatibility-lib` (`scripts/compat-matrix-lib-test.sh`, `scripts/compat-matrix-lib-components-test.sh`) | Deterministic part of `make release-qualify` (through the full self-test script), `scripts/release-check.sh` gate `compatibility harness library self-test`, and CI steps `Compatibility harness library self-test` in `.github/workflows/go.yml`, `.github/workflows/nightly.yml`, and `.github/workflows/release.yml` | Non-zero exit fails the gate/step with the failing component assertion. Uses local `file://` assets, stub processes/servers/Docker, and no network/Docker/Go; also run first by `scripts/compat-matrix-test.sh`. |
| Deterministic offline self-test | `make test-compatibility-binary` (`scripts/compat-matrix-test.sh`; invokes both library self-tests, then selector and verified-combinations self-tests) | Part of `make release-qualify`; invoked by `scripts/release-check.sh`; `.github/workflows/go.yml` job `correctness` step `Released-binary compatibility harness self-test` | Non-zero exit fails the gate/step. `release-check.sh` prints `release-check: gate: released-binary compatibility harness self-test` and fails with `release-check: gate failed: released-binary compatibility harness self-test`. |
| Verified-combinations report self-test | `make test-compatibility-report` (`scripts/compat-verified-combinations-test.sh`, also called by `scripts/compat-matrix-test.sh`) | Deterministic part of `make test-compatibility-binary` / `make release-qualify` / CI `correctness` | Non-zero exit fails the gate with the failing report, active-job mismatch, failed/missing fail-closed, summary/publication-shape, release-staging, or workflow-config assertion; mock metadata and `file://` assets only, no network or Docker. |
| Real released-binary matrix (network + Docker) | `make test-compatibility-releases` / `scripts/compat-matrix.sh` | Explicit opt-in locally; `.github/workflows/compatibility-releases.yml` job `released-binary-matrix` on weekly schedule and `workflow_dispatch` (inputs `previous`, `current`, `active_job_image`); required moving scenarios run in `.github/workflows/nightly.yml` `compatibility-qualification` and `.github/workflows/release.yml` `compatibility-qualification` | Not a pull-request or push check and not required for branch protection. Docker/image preflight failure, lifecycle failure, any case mismatch, missing scenario, or strict result validation failure fails the job/report gate; no retries or `continue-on-error`. |

The opt-in workflow job:

- runs on `ubuntu-latest` with `--platform linux-amd64`, default tags
  `v0.3.30`/`v0.3.31`, and default pinned active-job image `alpine:3.21`
  (override via dispatch input; the script default remains `alpine:latest`);
- preflights `docker info`, pulls/inspects the active-job image, and fails
  explicitly if Docker or the image is unavailable instead of letting the
  active-job cases silently record `unsupported`;
- runs `scripts/compat-matrix.sh --results compat-matrix-results.json
  --work-dir compat-matrix-work`;
- validates that result format is `sandman-binary-compatibility-results`,
  `status` is `pass`, `summary.mismatches` is `0`, and
  `activeJobsAvailable` is `true`;
- writes a compact summary to the GitHub step summary and uploads
  `compat-matrix-results.json` plus `compat-matrix-work/` (daemon/worker logs,
  state dirs, per-case outputs) as artifact
  `released-binary-compatibility-<run_id>-<run_attempt>` with 30-day
  retention, on both success and failure (`if: always()`);
- has a 30-minute job timeout with 10/20/5-minute step timeouts for preflight,
  matrix execution, and result validation.

`make release-qualify` and `scripts/release-check.sh` never download release
assets or run the network/Docker matrix. They run the offline self-test,
which uses fake `file://` release assets and a stub `docker` and exercises
the same lifecycle, cases, active-job paths, metrics, and result schema
deterministically.

### Moving scenarios in nightly and release qualification

The support policy's required moving scenarios and the fixed historical
regression baseline are wired into both `.github/workflows/nightly.yml` and
`.github/workflows/release.yml` as three jobs:

1. **`compatibility-prepare`** resolves the `{N, N-1, N-2}` support window once
   and shares it with the scenario and report jobs. In nightly it fetches
   published GitHub releases metadata and resolves
   `previous-release-to-current`. In a release it builds the linux-amd64
   binary for the tag under publication, verifies it against the pinned
   `testdata/compatibility/release-<tag>.json` fixture, downloads the two
   preceding published releases' assets/checksums, and stages them with
   `scripts/compat-release-stage.sh` into a local `file://` release base plus
   `releases.json` metadata. Missing fixtures, missing predecessors, or
   checksum mismatches fail closed before any scenario runs.
2. **`compatibility-qualification`** is a fail-fast-false matrix over
   `previous-release-to-current`, `oldest-supported-to-current`,
   `current-daemon-previous-worker`, `previous-daemon-current-worker`,
   `historical-backup-to-current`, and `fixed-historical-regression-pair`.
   Each job runs on `linux-amd64` with the pinned active-job image
   (`alpine:3.21`), preflights `docker info`/pull/inspect so active-job cases
   must execute, validates its own result strictly with
   `scripts/compat-verified-combinations.sh check-result`, and uploads its
   result JSON plus retained work directory with 30-day retention on success
   and failure. Job/step timeouts are explicit (35-minute job; 10-minute
   Docker preflight; 20-minute matrix run; 5-minute result validation) and
   there are no retries or `continue-on-error`.
3. **`compatibility-report`** aggregates scenario artifacts, generates the
   `sandman-verified-combinations` report, writes a compact step summary,
   validates it strictly (any missing or failed moving scenario or fixed
   baseline makes the report `fail` and fails the job), and uploads the report
   plus per-scenario results and work directories on every outcome. The
   nightly report is published as
   `compatibility-verified-combinations-<run_id>-<run_attempt>`; the release
   report is published as
   `release-verified-combinations-<tag>-<run_id>-<run_attempt>`.

Release publication is gated by `compatibility-qualification` and
`compatibility-report` in the `release` job's `needs`, so a missing scenario,
failed result, checksum/fixture failure, or Docker precondition failure blocks
publishing. The release job copies the verified-combinations report into the
release assets as `verified-combinations.json`. Nightly failures remain
visible in the nightly run and the same required scenarios are re-run for the
release window before publication, so an unresolved nightly regression blocks
release qualification. The pull-request `correctness` job stays deterministic,
network-free, and bounded (10-minute self-test step); the opt-in
`compatibility-releases.yml` fixed-pair workflow remains available for
manual/scheduled diagnosis.

#### Verified-combinations report

`scripts/compat-verified-combinations.sh` (offline, Python 3) provides:

| Subcommand | Purpose |
| --- | --- |
| `generate` | Build `sandman-verified-combinations` version `1` from per-scenario result JSON (`--results-dir` or repeated `--result SCENARIO=FILE`), a selection plan (`--selection`) or explicit `--window`, required platform/active-job image, and run reference. Reports missing scenarios explicitly with status `missing`; failed/invalid results get status `fail`; explicit-manual selection is rejected for moving qualification. |
| `validate` | Fail unless the report is well-formed, overall `status: pass`, contains every required moving scenario with resolved tags matching the recorded support window, and (with `--require-baseline`) a passing fixed baseline. |
| `check-result` | Strict per-scenario result validation used by each matrix job (status pass, moving/fixed selection mode, support window present for moving scenarios, platform/image match, `activeJobsAvailable: true`, zero mismatches, non-zero matched cases, and schema-version-aware `caseGroup` validation: version 2 rejects any `bead`, historical version 1 maps bead-only cases). |
| `check-schema` | Validate a result document's format, schema version, and per-case `caseGroup` rules only; used by the released-binary matrix workflow. Schema version `1` accepts historical bead-only cases through the mapping, while version `2` requires `caseGroup` and rejects any `bead` field. |
| `summary` | Render the compact Markdown summary written to `GITHUB_STEP_SUMMARY`. |

Report fields: `format`, `version`, `status`, `generatedAt`, `releaseTag`
(`release` alias), `supportWindow` (`{current, previous, oldestSupported}`),
`policy`/`policyReference`
(`docs/contributing/compatibility-support-policy.md`), `platform`,
`activeJobImage`, `runReference`, `requiredScenarios`, `scenarios[]`
(per-scenario resolved `previous`/`current` tags, `roles`, `resolvedTags`,
`supportWindow`, `platform`, `activeJobImage`, `activeJobsAvailable`,
`selection`, `summary`, `resultArtifact`, `runReference`, and `error` when
failed/missing), `baseline` (the pinned `fixed-baseline-v0.3.30-v0.3.31` entry
when it ran or was required), `missingRequiredScenarios`, and summary counts.
Validation never fabricates a `pass`: a missing required scenario is listed
with `status: missing` and makes the report `fail`.

Example offline checks:

```sh
make test-compatibility-report
scripts/compat-verified-combinations.sh generate \
  --results-dir compat-results --selection selection.json \
  --release-tag v0.3.63 --platform linux-amd64 \
  --active-job-image alpine:3.21 --require-baseline \
  --output compat-verified-combinations.json
scripts/compat-verified-combinations.sh validate \
  --report compat-verified-combinations.json --require-baseline --strict
scripts/compat-verified-combinations.sh summary \
  --report compat-verified-combinations.json
```

`scripts/compat-release-stage.sh` prepares the release-qualification local
asset base described above; its `--releases-file` and `file://`
`--source-base-url` inputs make the release path fully testable offline with
mock metadata and assets. `scripts/compat-verified-combinations-test.sh`
covers report generation/validation/negative paths (failed/missing scenarios
and active-job availability/image mismatches fail closed), summary and
release/nightly artifact/asset publication shape, release staging
(fixture/checksum/fail-closed paths), and the release/nightly workflow
configuration without contacting GitHub or Docker. Section rendering from the
report into release notes is covered by `scripts/release-notes-test.sh` /
`make test-release-notes`.

## Lifecycle and isolation

1. **Fixture validation.** For each tag the harness reads
   `release-<tag>.json`, requires `format: sandman-release-fixture`,
   `version: 1`, matching `tag`, matching `versionNumber`, and a 64-hex
   `sha256` for the selected platform.
2. **Download.** The binary and its `.sha256` asset are downloaded (or taken
   from `--cache-dir`) into per-tag directories. Downloads use temporary files
   and atomic rename.
3. **Verification.** The `.sha256` file must be lowercase 64-hex with the
   binary asset label; the computed binary digest must equal both the published
   checksum and the pinned fixture digest. Any failure is recorded in the
   lifecycle section and stops the run before daemon startup.
4. **Isolated daemons.** Primary previous/current daemons and dedicated
   upgrade/rollback daemons are started with:
   - unique temporary `-state` directories under the work directory;
   - loopback bind `-bind 127.0.0.1` and dynamically allocated free ports
     (never the default 4242);
   - `-no-mdns` (no LAN discovery/advertisement);
   - `-runner process`, `-job-retention 0`, `-job-view-retention 0`;
   - `SANDMAN_*` control/auth/worker-token/state/update environment variables
     removed, isolated `HOME`/`TMPDIR`, and isolated daemon names.

   Readiness is polled via `GET /api/v1/version`; the reported version must
   match the release tag.
5. **Isolated workers.** Worker processes from the previous and current
   binaries are started with explicit `-control http://127.0.0.1:<port>`,
   loopback `-advertise 127.0.0.1:<port>`, dynamically allocated ports,
   `-shutdown-grace 3s`, isolated `HOME`/`TMPDIR`/logs, and no mDNS. Workers
   deregister on SIGTERM during rolling replacement.
6. **Cases.** The matrix runs the cases below. Every command's exit code,
   stdout, and stderr are captured as ordered `steps` in the result JSON;
   timing observations are recorded in optional `metrics` objects.
7. **Cleanup.** Workers and daemons are terminated and waited on via an EXIT
   trap. Auto-created work directories are removed unless `--keep-work`;
   `--work-dir` is retained. Live state (`/var/lib/sandman`, default daemon
   port, mDNS) is never touched. Restore-drill targets and state copies live
   under the work directory.

## Results schema and outcomes

Result JSON format `sandman-binary-compatibility-results` version `2`:

- Top-level: `status`, `generatedAt`, `platform`, `previous`, `current`,
  `scenario`, `selection` (`mode` = `moving`, `explicit-manual`, or
  `fixed-baseline`; `source`; explicit `overrides`), `supportWindow`
  (`{current, previous, oldestSupported}` for moving discovery, otherwise
  `null`), `baseline` (`fixed-baseline-v0.3.30-v0.3.31` for the fixed
  historical baseline, otherwise `null`), `releaseBaseUrl`,
  `releaseFixturesDir`, `workDir`, `workDirRetained`, `activeJobImage`,
  `activeJobsAvailable` (and `activeJobsUnavailableReason` when false).
  Each case carries the behavior `caseGroup` (one of the seven case groups in
  [compatibility-support-policy.md](compatibility-support-policy.md)) declared
  directly by its scenario module; no tracker identifier is declared or
  reconciled during ordinary execution. New documents emit `caseGroup` only
  and no `bead` field. Readers accept historical version `1` documents that
  only have `bead` through the isolated mapping in the report validator, and
  reject a `caseGroup` that disagrees with `bead` or is outside the
  seven-name vocabulary. Schema version `2` documents require `caseGroup` and
  reject any `bead` field. The released-binary matrix workflow requires schema
  version `2`, validates the result schema (`check-schema`) after its strict
  active-job/status checks, and release/nightly qualification validates each
  scenario with `check-result`.
- `status`: `pass` when lifecycle verification succeeded and every case matched
  its expected outcome; otherwise `fail` (harness exits non-zero).
- `lifecycle.assets[]`: per-release role, tag, asset, URLs, `cacheHit`,
  `downloaded`, `sha256`, `checksumSha256`, `fixtureSha256`, `computedSha256`,
  `checksumVerified`, `fixtureVerified`, `status`, and `error` on failure.
- `lifecycle.daemons[]`: role/instance, tag, binary, isolated `stateDir`,
  loopback `host`/`port`, daemon `args`, observed `versionObserved`, `status`,
  log path, and a bounded `logTail`.
- `lifecycle.workers[]`: role/instance, owning daemon instance, tag, binary,
  control URL, worker `name`, loopback `host`/`port`, labels, args, observed
  `versionObserved`, `status`, log path, and bounded `logTail`.
- `lifecycle.isolation`: loopback host, mDNS disabled, process runner,
  retention disabled, state dirs under the work directory, loopback worker
  ports, and worker logs under the work directory.
- `cases[]`: `id`, `caseGroup`, `dimension`, `from`, `to`, `expectedOutcome`, `outcome`, `matched`, optional
  `metrics` (non-negative integers, e.g. `drainWaitMs`, `cancelMs`, `retryMs`,
  `registerMs`, `convergeMs`), `detail`, and `steps[]` (`command`, `exitCode`,
  `stdout`, `stderr`, truncation flags).
  Captured text is sanitized/capped at 4096 bytes per stream; full outputs are
  in the work directory when retained.
- `summary`: counts of `total`, `pass`, `fail`, `unsupported`, `matched`, and
  `mismatches`.

Outcome categories follow [compatibility.md](../reference/compatibility.md):

- **pass**: the command/contract succeeded as asserted.
- **fail**: the combination is expected to fail explicitly (404, unknown field,
  rejected flag, 426 refusal, newer-state refusal) and the case pins that
  failure. A matched `fail` is a harness success; it means no silent fallback
  or silent success is allowed.
- **unsupported**: the combination cannot be executed or is not applicable in
  this harness; the precondition is verified and the limitation is recorded.
  It is not counted as passing compatibility. Active-job cases record
  `unsupported` when Docker or `--active-job-image` is unavailable.

`matched` is independent of the outcome category: an unexpected failure in a
`pass` case, or an error without the required contract wording, records
`matched: false` and fails the run. Conditional active-job expectations are
`pass` when the precondition holds and `unsupported` otherwise; the result
records which path ran via `activeJobsAvailable` and the case's precondition
step.

## Observed outcomes

The checked-in observation
`testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json` records
the last observed run against the pinned `v0.3.30`/`v0.3.31` assets on
`linux-amd64` with Docker `alpine:latest` available. It records provenance,
the pinned asset sha256 values, `activeJobImage`,
`activeJobsAvailable: true`, the summary (43 cases: 33 pass, 8 expected-fail,
2 unsupported, 0 mismatches), per-case outcomes with `caseGroup` in schema
version `2` and no `bead` field, and single-host timing metrics (observations,
not thresholds). Two unsupported cases are inherent to
this pair: `prev-cli-override-flags-unavailable` and
`cur-cli-absent-capabilities-endpoint-prev-daemon`. Active-job cases are
expected to execute (`pass`) in release evidence; if `activeJobsAvailable` is
false, they are recorded `unsupported` and are not compatibility passes.

CI runner artifacts from `compatibility-releases.yml` use the same result
schema (`compat-matrix-results.json`) plus the retained `compat-matrix-work/`
logs and state. To record a new release pair:

1. Add `testdata/compatibility/release-<tag>.json` fixtures for both tags with
   the published `.sha256` values for the platform(s) being covered.
2. Run `scripts/compat-matrix.sh --previous <prev> --current <cur>` locally or
   dispatch `Released-binary compatibility` with the tag inputs; confirm
   `status: pass`, `summary.mismatches: 0`, and `activeJobsAvailable: true`.
3. Record a refreshed observation JSON with `observedAt`, provenance, pinned
   asset digests, summary, outcomes, and metrics; keep timings labeled as
   observations.

## Matrix cases

### CLI/daemon contract matrix

Previous CLI -> current daemon:

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `prev-cli-version-current-daemon` | pass | Previous CLI reports its build and reaches current daemon version. |
| `prev-cli-capabilities-current-daemon` | pass | Previous CLI decodes current `/api/v1/capabilities` JSON. |
| `prev-cli-repo-commit-file-current-daemon` | pass | Previous CLI creates repo/commit, puts and gets a file, lists repos on current daemon. |
| `prev-cli-tag-secret-current-daemon` | pass | Previous CLI tag put/list/get and secret create/list against current daemon. |
| `prev-cli-status-ps-current-daemon` | pass | Previous CLI `status` and `ps --json` against current daemon. |
| `prev-cli-promotion-plan-current-daemon` | pass | Previous CLI promotion plan request accepted; applyable plan returned by current daemon. |
| `prev-cli-backup-verify-current-daemon` | pass | Previous CLI downloads current-daemon backup; current verifier accepts it. |
| `prev-cli-missing-repo-error-current-daemon` | fail | Missing repo returns readable `repo "..." not found (404)`. |
| `prev-cli-missing-job-error-current-daemon` | fail | Missing job returns readable `job "..." not found ... (404)`. |
| `prev-cli-override-flags-unavailable` | unsupported | v0.3.30 CLI has no `--override-actor`/`--override-reason`; flags are rejected locally (`unknown flag`). |

Current CLI -> previous daemon:

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `cur-cli-version-prev-daemon` | pass | Current CLI reports previous daemon version. |
| `cur-cli-capabilities-prev-daemon` | pass | Current CLI decodes previous daemon capability document in JSON and human modes, including every advertised capability. |
| `cur-cli-repo-commit-file-prev-daemon` | pass | Current CLI creates repo/commit, puts and gets a file, lists repos on previous daemon. |
| `cur-cli-status-ps-prev-daemon` | pass | Current CLI `status` and `ps --json` against previous daemon. |
| `cur-cli-promotion-plan-legacy-response-prev-daemon` | pass | Current CLI decodes the previous daemon's legacy promotion plan response (without v0.3.31 additive fields) and reports applyable. |
| `cur-cli-promotion-apply-prev-daemon` | pass | Current CLI promotion plan + apply against previous daemon moves the target branch to the resulting head. |
| `cur-cli-backup-verify-prev-daemon` | pass | Current CLI downloads a previous-daemon backup; current verifier accepts `sandman-backup v1`. |
| `cur-cli-missing-job-error-prev-daemon` | fail | Missing job returns the previous daemon's readable 404. |
| `cur-cli-promotion-override-plan-prev-daemon` | fail | Current CLI sends v0.3.31 `override` field; previous daemon explicitly rejects it as unknown (`400`), surfaced as an error. |
| `cur-cli-promotion-override-apply-prev-daemon` | fail | Current CLI override apply is rejected as unknown field; target branch remains at its prior head (no mutation, no silent fallback). |
| `cur-cli-absent-capabilities-endpoint-prev-daemon` | unsupported | v0.3.30 already serves `/api/v1/capabilities`, so an absent-endpoint fallback cannot be executed with this pair. |

### Previous worker -> current daemon

The actual previous release worker binary runs against the
current daemon:

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `prev-worker-current-daemon-register` | pass | Previous worker registers; `/api/v1/hosts` reports version `0.3.30`, protocol 1, streamInputs, `compatible: true`, worker capabilities, and an explicit version-skew warning. |
| `prev-worker-current-daemon-legacy-registration` | pass | A legacy-shaped registration POST (no version/protocol/capabilities) is accepted with `legacyProtocol: true`, `compatible: true`, explicit legacy warning, and no fabricated version/protocol. |
| `prev-worker-current-daemon-placement-execution` | pass | Current daemon creates a pipeline with placement label `compat-prev`; the auto-dispatched job is placed on `prev-worker` (verified through `/api/v1/explain/placement/{id}`), succeeds, produces exact output via `transform: {}` (no Docker needed), and records exactly one job. |
| `prev-worker-current-daemon-cancel-retry` | pass (unsupported when Docker/image absent) | A slow active job on the previous worker is observed through drain status (`inFlight`/lease), cancelled by `host drain --cancel`, settles `killed` with reason `job cancelled` and drain `cancelledJobs`, then after undrain and a pipeline update the retried job succeeds with exact output; exactly two unique jobs (1 killed, 1 success) with timing metrics. |

### Current worker -> previous daemon

Cases:

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `cur-worker-prev-daemon-register` | pass | Actual current worker registers on the previous daemon; `/api/v1/hosts` reports version `0.3.31`, protocol 1, `compatible: true`, and an explicit skew warning; previous daemon capability document is served. |
| `cur-worker-prev-daemon-placement-execution` | pass | Previous daemon creates/places/executes a job on the current worker (placement `compat-curr`) with exact output, demonstrating additive protocol compatibility. |
| `cur-worker-prev-daemon-refuse-protocol` | fail | Actual previous daemon refuses a protocol-2 worker declaration with HTTP 426 `incompatible worker protocol` before registry mutation. |
| `cur-worker-prev-daemon-refuse-major` | fail | Actual previous daemon refuses a major-version `1.0.0` declaration with HTTP 426 before registry mutation. |

The actual current worker declares protocol 1 and major 0, so the release pair
negotiates successfully; the refusal cases pin the previous daemon's refusal
path against the same registration endpoint with incompatible declarations.

### Mixed-version fleet rolling upgrade

A dedicated current daemon runs two previous workers and
one current worker:

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `mixed-fleet-registration` | pass | `roll-prev-a`/`roll-prev-b` (v0.3.30) and `roll-curr` (v0.3.31) all register compatible; previous workers carry skew warnings and the current worker has none. |
| `rolling-wait-drain-active-job` | pass (unsupported when Docker/image absent) | Active job on the old worker is drained with `--cancel-policy wait --wait`; drain converges to zero in-flight, job succeeds once and produces exact output; old worker stops/deregisters, replacement current worker converges and registers, rerun succeeds on the replacement (`explain placement` names it), exactly two unique successful jobs; records `drainWaitMs`, `registerMs`, `rerunMs`. |
| `rolling-cancel-active-job-retry` | pass (unsupported when Docker/image absent) | Active job on the old worker is drained with `--cancel`; job settles `killed` (`job cancelled`), old worker stops/deregisters, replacement current worker registers, pipeline update triggers retry job on the replacement (verified with `explain placement`), output exact, exactly two unique jobs (1 killed, 1 success); records `cancelMs`, `replacementRegisterMs`, `retryMs`. |
| `rolling-fleet-convergence` | pass | Old worker names are absent from `/api/v1/hosts`, replacements and `roll-curr` are registered at `0.3.31`, compatible, no warnings; records `convergeMs`. Runs even when active-job cases are unsupported. |
| `rolling-job-accounting-no-loss-duplication` | pass (unsupported when Docker/image absent) | Final accounting over both fixtures: 2 unique `rollwait` jobs (both success), 2 unique `rollcancel` jobs (1 killed, 1 success), zero cross-fixture ID overlap, all durable job records present. |

### Previous state/backup -> current daemon

State and a backup are created by the actual previous
release daemon/CLI, then loaded by the actual current daemon:

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `prev-state-current-migrate-start` | pass | Previous daemon creates repo/commit/tag/pipeline, executes a job, and writes a backup; current daemon then starts on that state directory. Verifies metadata (`sandman-metadata`, `formatVersion: 1`, `backfills` family), no `migration.json`, repo/file/job preservation, and startup log. Between v0.3.30 and v0.3.31 the registered family versions are identical, so the current startup migration is an observed no-op; previous startup applied its 22 fresh-state steps. |
| `prev-state-current-execute` | pass | Current daemon runs a new job on the upgraded state and produces exact output. |
| `prev-backup-current-verify-restore-drill` | pass | Current CLI `backup verify` and `backup restore-drill --json --target` accept the previous backup (`sandman-backup v1`, `stateInventoryOk: true`); extraction into a stopped state directory and current daemon start preserve metadata, repo, file, and jobs. |
| `prev-backup-current-restored-execute` | pass | Current daemon executes a new job on the state restored from the previous backup with exact output. |

### Current state -> previous binary and rollback

A pure current-created state directory and a current
backup are tested against the actual previous binary:

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `supported-rollback-pre-upgrade-backup-prev-binary` | pass | The verified pre-upgrade v0.3.30 backup is extracted into a stopped empty state dir; the previous binary starts, preserves repo/file/jobs, and executes a new job with exact output (the supported rollback path). |
| `current-state-prev-binary-supported-start` | pass | Previous binary starts directly on a copy of current v0.3.31 state, serves the repo/file/jobs, and preserves metadata. Observed read-compatible rollback for this pair (no migration family version advanced). |
| `current-state-prev-binary-execute` | pass | Previous binary executes a new job on the current-state copy with exact output. |
| `current-backup-prev-binary-verify-restore` | pass | Previous binary verifies and restore-drills the current backup, then starts on the extracted state preserving repo/file/jobs. |
| `current-state-prev-binary-refuses-newer-registry` | fail | A synthetic copy of current state with `metadata/versions.json` family `backfills` bumped to version 3 is refused by the actual previous binary before serving: exit non-zero with `metadata migration: metadata written by a newer sandman release: metadata family "backfills" version 3 is newer than supported version 2`. Verifies versions.json bytes unchanged and no migration journal written. |

## Evidence levels and unsupported combinations

Versioned compatibility evidence is anchored to release fixtures in
`testdata/compatibility/` and the observed result fixture
[`binary-matrix-observed-v0.3.30-v0.3.31.json`](../../testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json).

| Evidence level | Releases / pairs | What is verified | Not claimed |
| --- | --- | --- | --- |
| Actual released-binary pair | `v0.3.30` ↔ `v0.3.31` (`linux-amd64`, 43 cases; 33 pass, 8 expected-fail, 2 unsupported depending on Docker availability) | Real downloaded/checksum-verified binaries, isolated daemons/workers, CLI/daemon and worker/daemon negotiation, mixed-version rolling upgrade, previous state/backup migration/restore/execution, current-state rollback/refusal | Arbitrary older releases; other platforms in CI (platform flag supported locally when a fixture/host exists) |
| Offline deterministic self-test | Stub release pairs and mocked release metadata generated by `scripts/compat-matrix-test.sh` (`scripts/compat-matrix-lib-test.sh`, `scripts/compat-matrix-lib-components-test.sh`, `scripts/compat-matrix-select-test.sh`, and `scripts/compat-verified-combinations-test.sh` run first) | Full matrix lifecycle, result schema, cache/reverification, tamper rejection, worker/host/drain/backup paths; extracted component seams (common/artifacts/results/environment/scenarios); release discovery, support-window resolution, six scenario selections, explicit overrides, fail-closed limitations, fixed baseline selection/retarget refusal/offline fixture validation, and selection result fields | Real Go binary behavior (covered by the pair above) |
| Contract/fixture matrix | Pre-framework `v0.3.9`–`v0.3.21` and protocol/wire contracts | Compatibility contracts in `docs/reference/compatibility.md` and Go fixture tests (`TestCompatibilityMatrix*`) | Starting those old binaries (they predate `-no-mdns`/`-bind` isolation) |
| Live Kubernetes rollout evidence | Active cluster fleet, `scripts/rollout-worker.sh` / `scripts/rolling-upgrade-smoke.sh` | Drain/delete/ready/undrain ordering, legacy worker compatibility, final host versions | Captured by released-binary harness (Kubernetes rollout is operator-run separate evidence) |

Supported pair rules for the actual-binary matrix:

- Previous and current daemons/workers share protocol `1` and compatible
  metadata family versions; current CLI/worker against previous daemon is
  verified and additive/unsupported cases are recorded explicitly.
- Previous state/backup is upgraded/restored by current daemon and can execute
  new work; current state is read-compatible with the previous binary for this
  release pair.
- Safe refusal for newer state is verified with an explicit synthetic
  metadata-version bump; a downgrade below a real migration boundary requires
  restoring a pre-upgrade backup, not forcing an old daemon onto newer state.

Unsupported/explicitly limited combinations: releases that lack isolated
bind/no-mdns flags (pre-framework range), active-job Docker cases when Docker
or the configured image is unavailable (recorded `unsupported`, never passed),
cross-platform matrices without matching release fixtures, and daemon
downgrades across an actual state migration boundary. The opt-in
`compatibility-releases.yml` workflow records new release-pair runs; update
the observed fixture and this table when adding a pair.

## Explicit limitations

- **Active-job cases and Docker.** Cancellation/retry and rolling active-job
  cases execute real Docker commands on the worker (image
  `--active-job-image`, default `alpine:latest`). When `docker` or that image
  is unavailable, those cases verify the precondition and record `unsupported`
  with the reason in `activeJobsUnavailableReason`; no outcome is fabricated.
  The offline self-test uses its own stub binaries and stub `docker`, so it
  always exercises these paths deterministically without a Docker daemon.
- **Release pair migration boundary.** `v0.3.30` and `v0.3.31` share the same
  metadata family versions, so actual current state is read-compatible with
  the previous binary (observed in `current-state-prev-binary-supported-start`).
  Safe refusal is pinned with a synthetic copy of current state whose
  `backfills` family version is raised to 3; the fixture change is explicit in
  the case steps and state bytes are verified unchanged after refusal. Older
  pre-framework releases (`v0.3.9`-`v0.3.21`) predate `-no-mdns`/`-bind` and are
  not started by this harness; their state/backup/rollback contracts remain
  covered by the contract matrix in [compatibility.md](../reference/compatibility.md) and
  the Go fixture tests.
- **Legacy registration and refusal with actual binaries.** The `v0.3.30`
  worker itself already sends protocol 1, version, and capabilities; it does
  not emit a legacy registration. Legacy registration is exercised by posting
  the legacy shape to the actual current daemon, and the previous daemon's
  refusal path is exercised by posting incompatible protocol/major
  declarations to the actual previous daemon (the actual `v0.3.31` worker
  shares major 0/protocol 1 and is accepted with a warning).
- **Migration coverage.** Between the pinned pair no registry family version
  advances, so the upgrade case verifies metadata preservation and an observed
  no-op migration start rather than a 0->N rewrite; older fixture migrations
  are covered by the contract matrix and `internal/migrations` tests.
- **Rolling-upgrade scope.** The rolling fixture uses local daemon/worker
  processes and process/container execution, not Kubernetes. Kubernetes
  rollout/drain/legacy-verification behavior remains covered by
  `scripts/rolling-upgrade-smoke.sh` and `scripts/rollout-worker.sh` tests.
- **Backup semantics.** Restore cases extract verified archives into stopped
  directories under the work directory only; secrets remain excluded as
  documented in [state-ownership.md](../operations/state-ownership.md) and
  [backup.md](../operations/backup.md). Backup verify/drill checks the archive contract;
  operator secret recreation after restore remains manual by design.
- **Network and CI boundaries.** Network access happens only when
  `scripts/compat-matrix.sh` runs in the released-binary lane (nightly/release
  qualification, `compatibility-releases.yml`, or opt-in local runs) and when
  `compatibility-prepare`/`compat-release-stage.sh` fetch release metadata or
  published predecessor assets for qualification. The offline self-test
  (`scripts/compat-matrix-test.sh`, including
  `scripts/compat-matrix-lib-test.sh`,
  `scripts/compat-matrix-lib-components-test.sh`, and
  `scripts/compat-verified-combinations-test.sh`) uses `file://` fake release
  assets, mock release metadata/assets, and a stub `docker` and verifies
  lifecycle, cache, tamper rejection, isolated daemons/workers, matrix outcome
  paths, metrics, result schema, report generation/validation, staging, and
  workflow wiring; it never downloads real releases and runs in the
  deterministic release qualification gates and CI `correctness` job. The
  real network/Docker moving scenarios run in nightly and release
  qualification (fail-closed; no retries/`continue-on-error`), and the
  fixed-pair opt-in run remains available via
  `make test-compatibility-releases` and `compatibility-releases.yml`; none
  of these is a pull-request requirement.
- **Custom release tags.** The harness and the opt-in workflow require
  `release-<tag>.json` fixtures for custom tags. For a new release pair, add
  the fixture from the published `.sha256` assets and pass
  `--previous`/`--current`.
- **Opt-in matrix limitation.** The opt-in workflow defaults to
  `--active-job-image alpine:3.21` (pinned to avoid silent base-image drift),
  while the checked-in observation used `alpine:latest`; pass
  `active_job_image: alpine:latest` to reproduce that exact local image. The
  workflow runs on `linux-amd64`; other platforms remain available through
  `--platform` locally when a matching release fixture and host exist.
