# Compatibility workflow, harness, and release-job inventory

Status: point-in-time analysis report for the release-compatibility
consolidation epic (`sandman-4c0g.14`, child `sandman-4c0g.14.1`). No code,
test, Makefile, workflow, script, fixture, or other document is changed by this
report. Worktree: `/tmp/sandman-fifth-i1`, detached at `0883f06`
(`v0.3.62-12-g0883f06`). Analysis date: 2026-12-22.

Related current documents:
[compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md) (executable
released-binary harness), [compatibility.md](../reference/compatibility.md)
(contract-fixture matrix), [release-qualification.md](../contributing/release-qualification.md)
(gate wiring), [qualification-evidence.md](../contributing/qualification-evidence.md)
(observed evidence E9/E11/E12/E16/E17), and the prior inventories
[repository-terminology-inventory.md](repository-terminology-inventory.md) and
[test-ci-naming-inventory.md](test-ci-naming-inventory.md).

## 1. Scope and method

Inventory sources read at the worktree HEAD:

- `.github/workflows/{compatibility-releases,go,nightly,release,operator-qualification,sdk,security,reference-document-intelligence}.yml`
- `Makefile` compatibility/qualification targets and `scripts/release-check.sh`
- `scripts/compat-matrix.sh`, `scripts/compat-matrix-test.sh`
- `compatibility_matrix_test.go`, `testdata/compatibility/*`,
  `testdata/migrations/provenance.json`
- Compatibility, release-qualification, qualification-evidence, naming-policy,
  and registry/matrix documents under `docs/`
- `scripts/check-lifecycle-docs-policy.sh`, `scripts/check-terminology.sh`,
  `scripts/terminology-allowlist.txt`, `scripts/test-inventory/*`,
  `scripts/qualification-matrix.sh`, `scripts/qualification-release-notes.sh`

Findings are evidence-backed by file/line references below. Line numbers are
from the detached worktree at `0883f06`; later edits can shift them.

## 2. Executive summary

- There are **two distinct compatibility lanes** with very different evidence
  strength and gating:
  1. **Contract-fixture lane**: `make test-compatibility` runs
     `compatibility_matrix_test.go` against checked-in v0.3.9/v0.3.18/v0.3.21
     wire/record/state fixtures plus current-tree code; it never executes old
     binaries. It is deterministic, in-process, and required in PR, nightly,
     release, and release-check.
  2. **Released-binary lane**: `scripts/compat-matrix.sh` downloads actual
     pinned GitHub release assets, verifies checksums against both the
     published `.sha256` and `testdata/compatibility/release-<tag>.json`, and
     executes isolated previous/current daemons and workers. Its network-free
     self-test (`scripts/compat-matrix-test.sh` via
     `make test-compatibility-binary`) is required in PR, nightly, release,
     and release-check; the real network/Docker run
     (`make test-compatibility-releases`) is **opt-in** locally and in
     `.github/workflows/compatibility-releases.yml` (weekly schedule/manual
     dispatch), never a pull-request check or branch-protection requirement.
- The released-binary harness is currently **hardwired to the historical pair
  `v0.3.30 -> v0.3.31`** in the script defaults, Make comment/help text,
  self-test stub generation/assertions, workflow dispatch defaults/env, and
  documentation. There is no dynamic release discovery, scenario selection,
  support-window policy, or verified-combination publication yet.
- The current result schema (`sandman-binary-compatibility-results` version 1)
  emits a `"bead"` field per case, and the observed result fixture contains 43
  `"bead"` fields. This is explicitly a policy exception and the migration
  target recorded in
  [naming-and-archive-policy.md](../naming-and-archive-policy.md#63-exception-rules)
  and section 6.1; it must migrate atomically to a behavior field such as
  `caseGroup`/`matrixGroup`.
- The offline self-test is the long pole of the deterministic gate: recorded
  as 5m43.508s in
  [qualification-evidence.md](../contributing/qualification-evidence.md) E12. Current
  limits are 10 minutes in `go.yml` `correctness`, 15 minutes in
  `nightly.yml`, and 25 minutes for the aggregate `make qualify-consistency`
  step in `release.yml` (40-minute job). Adding scenarios or slower stub paths
  can erode those margins.

## 3. Baseline pair, fixtures, and artifact sources

### 3.1 Fixed baseline pair

| Role | Tag | Commit | Pinned fixture |
| --- | --- | --- | --- |
| previous | `v0.3.30` | `c1bcd8b9c304fa14b0b6d087e1a546494309d3a7` | `testdata/compatibility/release-v0.3.30.json` |
| current | `v0.3.31` | `2388e68c99336a4b741ef76215e51356ab7c6f00` | `testdata/compatibility/release-v0.3.31.json` |

Sources: [compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md)
lines 9-19; fixtures include `format: sandman-release-fixture`, `version: 1`,
`tag`, `versionNumber`, `commit`, `releaseUrl`, and per-platform pinned
`sha256`/asset/checksumAsset for `linux-amd64`, `linux-arm64`,
`darwin-amd64`, and `darwin-arm64`.

### 3.2 Artifact sources and flow

| Artifact | Source | Consumer |
| --- | --- | --- |
| `sandman-<os>-<arch>` and `.sha256` | `.github/workflows/release.yml` build job for pushed `v*` tags (`CGO_ENABLED=0 go build -trimpath -ldflags "-X main.Version=${GITHUB_REF_NAME#v}"`; checksums written inside `dist/`) and published via `gh release create/upload` | `scripts/compat-matrix.sh` downloads from `https://github.com/theycallmeloki/sandman/releases/download/<tag>/sandman-<os>-<arch>[.sha256]` unless `--release-base-url` overrides (including `file://` in self-test) |
| Pinned release fixtures | Checked-in `testdata/compatibility/release-<tag>.json` derived from published `.sha256` assets | Fixture validation and double verification in `acquire_release` (`scripts/compat-matrix.sh:320-417`) |
| Observed full-matrix evidence | `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json` (format `sandman-binary-matrix-observation`, version 1) | Documentation and qualification evidence; not consumed as an executable gate input |
| Contract-fixture matrix | `testdata/compatibility/expected-outcomes.json` (format `sandman-compatibility-matrix`, version 1) plus `testdata/migrations/*` | `compatibility_matrix_test.go` (`TestCompatibilityMatrixExpectedOutcomes`) |
| Harness result JSON | `scripts/compat-matrix.sh --results` (default `./compat-matrix-results.json`; `-` for stdout) | Workflow validation step, uploaded CI artifact, local operator inspection |
| Retained work directory | `--work-dir` or auto temp dir; contains per-case step stdout/stderr/rc/command, daemon/worker logs, state dirs, backups | Uploaded CI artifact on both success and failure (`if: always()`, 30-day retention); removed on exit unless retained |
| Workflow step summary | `compatibility-releases.yml` writes compact Markdown summary to `$GITHUB_STEP_SUMMARY` | Human review in GitHub Actions run |
| Qualification registry/matrix | `docs/qualification-registry.json` feature `compatibility-migrations`; generated `docs/qualification-matrix.{json,md}` | `check-qualification-registry`, `check-qualification-matrix`, release notes generator, `release.yml` hygiene/release jobs |

Current-tree release distance: the checked-in observation is for
`v0.3.30/v0.3.31` while HEAD is `v0.3.62-12-g0883f06`; the matrix is a fixed
historical regression baseline, not current-release qualification. This gap is
already recorded in `docs/qualification-registry.json:498,505`.

## 4. Released-binary harness baseline (`scripts/compat-matrix.sh`)

### 4.1 Command surface and defaults

From usage and defaults (`scripts/compat-matrix.sh:19-57`):

| Flag | Default | Behavior |
| --- | --- | --- |
| `--previous TAG` | `v0.3.30` | Previous release tag; normalized with leading `v`, validated `^v[0-9][0-9A-Za-z._-]*$`; must differ from current |
| `--current TAG` | `v0.3.31` | Current release tag; same validation |
| `--release-base-url URL` | `https://github.com/theycallmeloki/sandman/releases/download` | Assets fetched at `URL/TAG/sandman-<os>-<arch>[.sha256]` |
| `--release-fixtures-dir DIR` | `testdata/compatibility` | Required pinned fixture `release-<tag>.json` |
| `--platform OS-ARCH` | derived from `uname` (`linux`/`darwin`, `amd64`/`arm64`) | Asset platform selector; CI forces `linux-amd64` |
| `--cache-dir DIR` | none | Optional asset cache; cached files are always reverified |
| `--results FILE` | `./compat-matrix-results.json` | Result JSON path; `-` writes JSON to stdout and progress to stderr |
| `--work-dir DIR` | auto temp dir | Must be new or empty; retained on exit |
| `--keep-work` | off | Retain auto-created work dir |
| `--prepare-only` | off | Download/verify/record lifecycle only; no daemons/cases |
| `--startup-timeout SECONDS` | 20 | Daemon readiness (and host/lease polling) timeout; positive integer |
| `--active-job-image IMAGE` | `alpine:latest` | Local Docker image for active-job cases; unsupported when Docker/image absent |
| `-h/--help` | — | Prints usage to stderr |

Other hard-coded constants (`scripts/compat-matrix.sh:42-57`):
`OUTPUT_LIMIT=4096` bytes per captured stdout/stderr stream;
download timeout `DOWNLOAD_TIMEOUT_SECONDS` default 300s (`:316-317`); daemon
readiness poll every 100ms up to `STARTUP_TIMEOUT` (`:511-527`); host
registration/lease polling defaults to `STARTUP_TIMEOUT` (`:724-808`);
`run_bounded` wraps selected env/CLI invocations in `timeout`/`gtimeout` when
available (`:839-849`).

### 4.2 Lifecycle, verification, and isolation

1. **Tag/fixture validation** (`:98-147,266-342`): tags normalized/validated,
   distinct; platform validated; required tools `curl awk sed grep tr wc` and
   `sha256sum`/`shasum`; fixture requires format `sandman-release-fixture`,
   version 1, matching tag, matching `versionNumber`, and a 64-hex platform
   `sha256`.
2. **Acquisition/verification** (`:314-417`): downloads binary + `.sha256`
   atomically (temp files + `mv`), or reads `--cache-dir`; validates lowercase
   64-hex digest and asset label; computed digest must equal both published
   checksum and pinned fixture digest. Any mismatch records a failed asset,
   writes a failed result JSON, and exits before daemon startup.
3. **Workspace/isolation** (`:147-225,475-536,659-712`): private `0700` work
   dir (auto temp or `--work-dir`); per-case step files under
   `results/cases/`, state dirs/backups/logs/HOME/TMPDIR under the work dir;
   existing `SANDMAN_*` environment variables stripped (`clean_cli_env`,
   `start_daemon_instance`, `start_worker_instance`).
4. **Daemons** (`:488-536`): launched as
   `daemon -state <work>/state/<instance> -port <free> -bind 127.0.0.1 -no-mdns -runner process -name compat-<instance> -job-retention 0 -job-view-retention 0`;
   free loopback ports never 4242; readiness via `GET /api/v1/version` with
   exact version match against tag.
5. **Workers** (`:659-712`): launched as
   `worker -name <hostname> -control http://127.0.0.1:<port> -port <free> -advertise 127.0.0.1:<port> -shutdown-grace 3s -label ...`;
   isolated HOME/TMPDIR/logs; no mDNS; SIGTERM deregistration on replacement.
6. **Cleanup** (`:197-225`): EXIT trap terminates workers then daemons, waits,
   and removes auto-created work dir unless retained.

### 4.3 Current scenarios and case groups

There are **43 cases** grouped by the current `"bead"` field (7 values) with a
finer `"dimension"` and `from`/`to` release roles. Current counts from the
script and observed fixture: **33 pass, 8 expected-fail, 2 unsupported, 0
mismatches** (when Docker/active-job image are available). Case tables are in
[compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md) lines
238-336; script sections and case counts:

| Current `"bead"` value | Script section | `dimension` values used | Cases | Scenario behavior |
| --- | --- | --- | ---: | --- |
| `sandman-xix` | `scripts/compat-matrix.sh:1219-1379` | `previous-cli-current-daemon` | 10 | Previous CLI against current daemon: version, capabilities, repo/commit/file, tag/secret, status/ps, promotion plan, backup verify, missing-repo/missing-job 404s (`fail`), override flags unavailable (`unsupported`). |
| `sandman-ajr` | `:1381-1606` | `current-cli-previous-daemon` | 11 | Current CLI against previous daemon: version, capabilities (JSON+human), repo/commit/file, status/ps, legacy promotion plan decode, promotion apply, backup verify, missing-job 404, override plan/apply explicit refusal (`fail`, no mutation), absent capabilities fallback (`unsupported`). |
| `sandman-4nk` | `:1609-1786` | `previous-worker-current-daemon`, `legacy-worker-registration` | 4 | Previous worker on current daemon: register with version-skew warning, legacy registration shape accepted, placement/execution via `transform: {}`, active-job cancel/retry (Docker-conditional). |
| `sandman-ihj` | `:1787-1876` | `current-worker-previous-daemon`, `capability-refusal` | 4 | Current worker on previous daemon: register, placement/execution, previous daemon refuses protocol-2 declaration (426 before mutation), refuses major 1.0.0 (426). |
| `sandman-837` | `:1878-2170` | `mixed-version-fleet`, `rolling-upgrade` | 5 | Dedicated current daemon with two previous + one current workers: mixed fleet registration, rolling wait-drain active job (Docker-conditional), rolling cancel active job + retry on replacement (Docker-conditional), fleet convergence (runs without Docker), final job accounting no loss/duplication (Docker-conditional). |
| `sandman-z0f` | `:2172-2307` | `previous-state-current-daemon`, `previous-backup-current-daemon` | 4 | Previous daemon/CLI creates state and backup; current daemon starts on state (metadata preservation/no-op migration between pair), executes work, verifies/restore-drills previous backup, executes on restored state. |
| `sandman-1hh` | `:2309-2452` | `rollback`, `current-state-previous-binary`, `current-backup-previous-binary` | 5 | Pre-upgrade backup restored under previous binary; previous binary starts on current-state copy (asserted read-compatible for this pair), executes work, verifies/restores current backup; synthetic newer `backfills` version 3 refused by previous binary without rewriting state (`fail`). |

Conditional active-job logic: `detect_active_jobs` (`:851-862`) checks Docker
CLI and local image; `active_job_precondition` (`:772-779`) records
`unsupported` with explicit reason rather than fabricating pass. Cases affected
at minimum: `prev-worker-current-daemon-cancel-retry`,
`rolling-wait-drain-active-job`, `rolling-cancel-active-job-retry`, and
`rolling-job-accounting-no-loss-duplication` (`:1718-1722,1941-1945,2018-2022,2141-2145`).
The workflow preflight deliberately fails if Docker/image are unavailable so
release evidence cannot silently degrade to unsupported.

### 4.4 Result schema and reporting

`record_case_result` (`:1014-1088`) emits per-case fragments; `write_results`
(`:1096-1166`) assembles:

- Format `sandman-binary-compatibility-results`, `version: 1`, `status`,
  `generatedAt`, `documentation: docs/compatibility-binary-matrix.md`,
  `platform`, `previous`, `current`, `releaseBaseUrl`, `releaseFixturesDir`,
  `workDir`, `workDirRetained`, `activeJobImage`, `activeJobsAvailable`
  (+ `activeJobsUnavailableReason`, `error` on failure).
- `lifecycle.assets[]`, `lifecycle.daemons[]`, `lifecycle.workers[]`, and
  `lifecycle.isolation` (loopback host, no mDNS, process runner, retention
  disabled, state/worker logs under work dir).
- `cases[]`: `id`, **`bead`** (`:1031`), `dimension`, `from`, `to`,
  `expectedOutcome`, `outcome`, `matched`, optional non-negative integer
  `metrics`, `detail`, and ordered `steps[]` (`command`, `exitCode`, `stdout`,
  `stderr`, `stdoutTruncated`, `stderrTruncated`). Captured streams capped at
  4096 bytes; full outputs remain in the work dir when retained.
- `summary`: `total`, `pass`, `fail`, `unsupported`, `matched`, `mismatches`.
- Outcome semantics: `pass` expected success; `fail` expected explicit
  refusal/error (matched `fail` is a harness success); `unsupported` verified
  precondition with recorded limitation, never counted as compatibility pass.
  Any `matched: false` produces status `fail`, exit 1 (`:2456-2461`).

Workflow reporting (`compatibility-releases.yml:91-140`): strict validation
requires format `sandman-binary-compatibility-results`, `status: pass`,
`summary.mismatches: 0`, and `activeJobsAvailable: true`; writes a compact
Markdown summary to `GITHUB_STEP_SUMMARY`; uploads
`compat-matrix-results.json` and `compat-matrix-work` as artifact
`released-binary-compatibility-<run_id>-<run_attempt>` on success and failure
with 30-day retention.

## 5. Offline self-test baseline (`scripts/compat-matrix-test.sh`)

- Generates fake `v0.3.30` and `v0.3.31` release directories, a Python stub
  `fake-sandman.py` (implements daemon/CLI/worker subset with version-dependent
  behavior), matching `.sha256`, and `release-v0.3.30.json`/`release-v0.3.31.json`
  fixtures (`:28-32,34-1616`).
- Provides a stub `docker` on PATH (`:1618-1625`) so active-job paths execute
  offline.
- Runs the real `scripts/compat-matrix.sh` with `file://` base URL,
  `--platform linux-amd64`, `--work-dir`, `--startup-timeout 10` (`:1627-1641`),
  then validates full result JSON: format/version/status, pair, lifecycle
  isolation, 2 assets, 10 daemons, 7 workers, all 43 case IDs/outcomes/matched/
  step shapes/metrics, explicit refusal wording, summary counts, and retained
  artifacts (`:1643-1836`).
- Validates cache lifecycle with two `--prepare-only` runs (`:1838-1862`) and
  tampered-asset rejection (`:1864-1892`).
- Requires `python3` plus `curl awk sed grep tr wc` and
  `sha256sum`/`shasum` (`:20-26`).
- Pair-specific stub behavior: `SUPPORTS_OVERRIDE = vt(VERSION) >= (0, 3, 31)`
  (`:62`) drives override-plan/apply and flag rejection; fixture/gen loops
  hardcode `0.3.30`/`0.3.31` (`:1594-1616`); expected daemons/workers/cases and
  the allowed seven-ID set are hardcoded (`:1676-1780`).
- Recorded self-test runtime: **5m43.508s** (E12, 2026-12-21) with the current
  stub and 43-case matrix. The script itself has no top-level wall-clock
  timeout; callers bound it via CI step timeouts.

## 6. Commands, gates, and required checks

### 6.1 Make targets

| Target | Definition | Wiring |
| --- | --- | --- |
| `test-compatibility` | `CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m -run '^TestCompatibilityMatrix' .` (`Makefile:181-187`) | `qualify-consistency`; `release-qualify`; `release-check.sh` gate "compatibility matrix"; `go.yml` `correctness` step "Compatibility matrix"; `nightly.yml` step "Mixed-version compatibility matrix" |
| `test-compatibility-binary` | `scripts/compat-matrix-test.sh` (`Makefile:189-196`) | `qualify-consistency`; `release-qualify`; `release-check.sh` gate "released-binary compatibility harness self-test"; `go.yml` `correctness` step (10m timeout); `nightly.yml` step (15m timeout) |
| `test-compatibility-releases` | `scripts/compat-matrix.sh --results "$(COMPAT_MATRIX_RESULTS)" $(COMPAT_MATRIX_ARGS)` (`Makefile:198-208`) | Opt-in only; not in `qualify-consistency`, `release-qualify`, or `release-check.sh`; manual dispatch/schedule via `compatibility-releases.yml` |
| `qualify-consistency` | `test-deep-check test-backup-properties test-compatibility test-compatibility-binary benchmark-qualification` (`Makefile:385-396`) | `release-qualify`; `release.yml` `consistency-qualification` job |
| `release-qualify` | Aggregate including `qualify-consistency` and docs/registry/matrix checks (`Makefile:402-424`) | Local deterministic release qualification; does not run the network/Docker matrix |
| `release-check` | `scripts/release-check.sh $(VERSION)` (`Makefile:603-607`) | Manual pre-release gate; not called by `release.yml` |

### 6.2 Contract-fixture lane (`make test-compatibility`)

- `compatibility_matrix_test.go` holds `TestCompatibilityMatrix*` functions:
  old CLI text handshake; old CLI HTTP endpoint/body acceptance; new CLI vs old
  daemon capabilities; mixed worker/daemon wire contracts; mixed host
  registration/worker token; additive token header; and
  `TestCompatibilityMatrixExpectedOutcomes`.
- `TestCompatibilityMatrixExpectedOutcomes` loads
  `testdata/compatibility/expected-outcomes.json`, requires every case to have
  exactly one automated probe and every probe to be listed, validates
  format/version/documentation/provenance/evidence, and pins explicit
  `pass`/`fail`/`unsupported` outcomes (`compatibility_matrix_test.go:676-810`).
- `testdata/migrations/provenance.json` anchors the tagged-release fixtures;
  no old binaries are retained or executed.

### 6.3 Required PR check

The only required PR status check relevant here is the `correctness` job in
`.github/workflows/go.yml` (documented at
[release-qualification.md](../contributing/release-qualification.md) and the `go.yml`
comments). It runs `make test-compatibility` (no explicit step timeout; job
30m) and `make test-compatibility-binary` with `timeout-minutes: 10`
(`go.yml:208-221`). There is no retry or `continue-on-error`. Renaming this job
would change branch protection; keep the job ID `correctness` stable.

## 7. CI/nightly/release job structure and timeouts

| Workflow / job | Trigger | Job timeout | Compatibility steps and timeouts | Failure/publication behavior |
| --- | --- | ---: | --- | --- |
| `go.yml` / `correctness` | push `main`, pull request | 30m (`go.yml:105`) | `make test-compatibility` (no step timeout); `make test-compatibility-binary` (step 10m) | No retries/continue-on-error; fails required PR check; no compatibility artifacts uploaded |
| `nightly.yml` / `consistency-qualification` | daily cron `17 3 * * *`, manual dispatch | 40m (`nightly.yml:107`) | `make test-compatibility` step 10m; `make test-compatibility-binary` step 15m (`:130-136`) | No retries/continue-on-error; no compatibility artifacts uploaded |
| `release.yml` / `consistency-qualification` | pushed `v*` tag | 40m (`release.yml:78`) | one `make qualify-consistency` step 25m (`:89-91`), which runs both compatibility targets; separate workflow-invariants/benchmark-history steps 10m each | No retries/continue-on-error; `release` job has `needs: [hygiene, promotion-qualification, consistency-qualification]`; failing compatibility blocks publishing |
| `release.yml` / `hygiene` | pushed `v*` tag | 15m (`:29`) | none of the executable compatibility harness; runs release hygiene, secret scan, `check-qualification-registry`, `check-qualification-matrix` | Blocks `release` |
| `release.yml` / `release` | pushed `v*` tag | no explicit timeout in job | Builds/publishes binaries, runs `scripts/qualification-release-notes.sh --previous-ref "$prev"` only when previous tag exists | Not a compatibility gate; release notes currently emit qualification-level changes, not verified compatibility combinations |
| `compatibility-releases.yml` / `released-binary-matrix` | weekly Monday cron `23 4 * * 1`, `workflow_dispatch` inputs `previous`/`current`/`active_job_image` | 30m (`:49`) | preflight Docker/image 10m (`:60-73`); run matrix 20m (`:75-89`); validate result 5m (`:91-129`); upload artifact always (`:131-140`) | No retries/continue-on-error; not a PR check and should not be branch protection; strict result validation fails if `status != pass`, mismatches != 0, or `activeJobsAvailable` false; writes step summary + 30-day artifact |
| local `scripts/release-check.sh <version>` | manual / operator | none (per-command test bounds) | runs docs policy then per-gate `make` targets including `test-compatibility` and `test-compatibility-binary` with labels (`scripts/release-check.sh:147-174`); `--no-build` with no Go runs only static docs + pin checks | Fails fast with `release-check: gate failed: <label>`; never runs `test-compatibility-releases` or Docker/network matrix (`:26-33`); not called by `release.yml` |

`compatibility-releases.yml` workflow details (`:17-55`): inputs default
`previous: v0.3.30`, `current: v0.3.31`, `active_job_image: alpine:3.21`
(script default remains `alpine:latest`); env `COMPAT_PREVIOUS`,
`COMPAT_CURRENT`, `COMPAT_ACTIVE_JOB_IMAGE`, `COMPAT_RESULTS=compat-matrix-results.json`,
`COMPAT_WORK_DIR=compat-matrix-work`; concurrency group keyed by `github.ref`
and inputs with `cancel-in-progress: false`; permissions `contents: read`.
The matrix step refuses a non-empty work directory and passes
`--previous/--current/--platform linux-amd64/--active-job-image/--results/--work-dir`.
The observed fixture used `alpine:latest`; reproducing it requires dispatching
with `active_job_image: alpine:latest` (documented limitation in
[compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md#explicit-limitations)).

## 8. Policy, naming, and generated-document constraints

- `docs/compatibility-binary-matrix.md` is an active doc; its case sections
  currently label groups with `Bead sandman-*` identifiers
  (`:242,257,275,287,302,315,327`). `scripts/terminology-allowlist.txt:35`
  temporarily allows `bead-id` for this path with removal condition tied to the
  compatibility-matrix field migration, and
  [naming-and-archive-policy.md](../naming-and-archive-policy.md#63-exception-rules)
  records the `"bead"` field exception in the table at lines 225-227.
- The policy requires atomic migration: when the `"bead"` field changes,
  update `scripts/compat-matrix.sh`, `scripts/compat-matrix-test.sh` allowed
  sets/assertions, `testdata/compatibility/*`, and
  `docs/compatibility-binary-matrix.md` together (policy section 6.1,
  lines 159-166).
- `docs/qualification-registry.json` (feature `compatibility-migrations`,
  lines 472-509) and generated `docs/qualification-matrix.json`/`.md` cite the
  compatibility scripts/tests/commands and observation counts. If registry
  paths/commands/notes change, regenerate with `scripts/qualification-matrix.sh
  --write` and pass `scripts/qualification-matrix.sh --check`; promoted
  qualification levels also need valid evidence kinds and caveats
  (`scripts/qualification-matrix.sh:167-215`).
- `scripts/check-lifecycle-docs-policy.sh --static-only` runs required-doc/
  link/anchor checks plus the terminology guard; it does not scan this
  report's path for policy anchors, but the terminology guard treats
  `docs/audits/**` as a permanent analysis/archive exemption
  (`scripts/terminology-allowlist.txt:18`).
- `docs/README.md:142,277` links both compatibility documents; any rename or
  split must update navigation and inbound links.

## 9. Safe integration points for moving compatibility coverage

### 9.1 Keep lanes and boundaries stable

- Keep deterministic PR gates offline and bounded:
  `make test-compatibility` and `make test-compatibility-binary` must remain
  network-free (self-test uses `file://` fake releases and stub Docker).
- Keep the real released-binary network/Docker run opt-in and separate from
  `correctness` branch protection; it currently lives in
  `compatibility-releases.yml`.
- Keep the job ID `correctness` in `go.yml` unchanged unless maintainer
  branch-protection coordination is explicitly done.
- Preserve `test-compatibility-releases` as an opt-in local target and
  `compatibility-releases.yml` dispatch inputs; add optional flags/inputs
  rather than silently repurposing existing ones.

### 9.2 Where dynamic discovery/selection can attach

| Concern | Current anchor | Safe extension point |
| --- | --- | --- |
| Pair/tag selection | defaults `scripts/compat-matrix.sh:45-46`; workflow defaults `compatibility-releases.yml:26,31,51-52`; Make comments `:198-203` | Add explicit mode flags (e.g. fixed baseline vs discovered moving scenarios) while preserving `--previous/--current` override behavior and validation; keep default behavior deterministic and documented |
| Fixture validation | `acquire_release` requires `release-<tag>.json` (`:320-342`) | Either generate/refresh pinned fixtures from published `.sha256` with recorded provenance, or add a clearly distinguished verified-checksum-only mode; never weaken double verification or skip provenance for the fixed baseline |
| Scenario definitions | `case_begin` calls encode bead/dimension/from/to; 43 cases | Parameterize pair-dependent cases and group them by behavior (`caseGroup`) and capability/availability predicates; keep fixed-baseline expectations pinned separately from moving-pair expectations |
| Result/report schema | `record_case_result:1031` emits `bead`; `write_results` format/version at `:1105-1107`; docs schema `:162-189` | Migrate `bead` -> behavior field (`caseGroup` or `matrixGroup`) atomically across emitter, self-test assertions, fixtures, observed observation, and docs; decide additive vs version bump (see section 10) |
| Stub/self-test | `scripts/compat-matrix-test.sh:1594-1780` hardcodes pair and expected sets | Parameterize stub version matrix or add fixture generations for moving scenarios; keep the fixed `v0.3.30/v0.3.31` baseline self-test path intact and bounded |
| CI publication | `compatibility-releases.yml:114-140` only step summary + artifact; `release.yml` release notes only qualification changes | Publish verified combinations (scenario/pair list, result JSON, platform, active-job image, run ID) as release/nightly artifact and/or release-notes section without altering `correctness`; make failures blocking according to the policy defined in I2 |
| Docs/policy | `docs/compatibility-binary-matrix.md`, `docs/compatibility.md`, `docs/release-qualification.md`, `docs/qualification-evidence.md`, allowlist, registry/matrix | Update docs and registry/matrix in the same change; remove temporary allowlist entry once doc section labels use behavior names |

### 9.3 Pair-dependent assumptions to address before running arbitrary pairs

These are the concrete places where the current harness/self-test assumes
`v0.3.30 -> v0.3.31` or a protocol/migration shape, and therefore where dynamic
scenario selection must guard or parameterize expectations:

1. **Defaults and workflow inputs** hardwire `v0.3.30`/`v0.3.31`
   (`scripts/compat-matrix.sh:45-46`, `compatibility-releases.yml:26,31,51-52`).
2. **Override flags**: `prev-cli-override-flags-unavailable` describes
   v0.3.31-only flags as absent from the previous CLI; a newer previous release
   may support them, changing the expected outcome (`:1366-1379`).
3. **Legacy promotion response**: `cur-cli-promotion-plan-legacy-response-prev-daemon`
   expects the previous daemon's response to lack v0.3.31 additive fields
   (`:1452`); a moving previous release may include them.
4. **Capabilities endpoint**: `cur-cli-absent-capabilities-endpoint-prev-daemon`
   assumes the previous daemon already serves `/api/v1/capabilities` (`:1600-1607`);
   an older supported release may not, making the fallback executable rather
   than `unsupported`.
5. **Version-skew warning regex**: registration cases match
   `0\.3\.3[01]` / hardcoded version patterns (`:1806,1928`); moving versions
   may not match.
6. **Worker capabilities**: registration cases assert `streamInputs`,
   protocol 1, and capability/version fields (`:1618-1665,1789-1812`); older
   supported releases may advertise different fields or legacy behavior.
7. **State migration assertion**: `prev-state-current-migrate-start` asserts
   metadata format/family presence and describes the current startup pass as a
   no-op because `v0.3.30`/`v0.3.31` share family versions (`:2189-2243`);
   moving pairs across real migration boundaries need migration verification
   and different expectations.
8. **Newer-registry refusal**: `current-state-prev-binary-refuses-newer-registry`
   bumps `backfills` to version 3 assuming previous supports version 2
   (`:2423-2449`); moving previous releases may support a different version.
9. **Daemon/worker bootstrap flags**: `-bind`, `-no-mdns`, `-runner process`,
   `-job-retention`, `-job-view-retention`, `-shutdown-grace` (`:498-503,673-678`);
   releases predating these flags cannot be executed by this isolated harness
   (documented pre-framework limitation), so discovery must filter such tags or
   record a bounded unsupported/oldest-supported policy.
10. **Self-test stub version gates**: `SUPPORTS_OVERRIDE` uses `>= 0.3.31` and
    the expected daemon/worker/case/ID sets are fixed (`scripts/compat-matrix-test.sh:62,1594-1780`).

## 10. Behavior-based naming and migration map for I2-I4

Sibling tasks under epic `sandman-4c0g.14`:
I2 = `sandman-4c0g.14.2` (define moving scenarios/support policy),
I3 = `sandman-4c0g.14.3` (dynamic discovery/scenario selection),
I4 = `sandman-4c0g.14.4` (wire moving scenarios into release/nightly CI and
publish verified combinations). Coordination inputs/consumers:
`sandman-4c0g.14.5` preserves the fixed `v0.3.30->v0.3.31` baseline;
`.14.8`/`.14.9` cover release-note/compatibility reporting tests and policy docs.

### 10.1 Proposed behavior vocabulary

| Current identifier / term | Proposed behavior-based term | Scope |
| --- | --- | --- |
| `"bead"` JSON field in result cases (`scripts/compat-matrix.sh:1031`) and observation `outcomes[]` | `caseGroup` (or `matrixGroup`; pick one and use consistently) | Machine-readable result/observation schema |
| `sandman-xix` | `previous-cli-current-daemon` | CLI -> newer daemon contract group |
| `sandman-ajr` | `current-cli-previous-daemon` | Newer CLI -> previous daemon contract group |
| `sandman-4nk` | `previous-worker-current-daemon` | Previous worker on newer daemon |
| `sandman-ihj` | `current-worker-previous-daemon` | Newer worker on previous daemon |
| `sandman-837` | `mixed-fleet-rolling-upgrade` | Mixed-version fleet/rolling replacement |
| `sandman-z0f` | `previous-state-backup-current-daemon` | Previous state/backup upgraded by current daemon |
| `sandman-1hh` | `current-state-backup-previous-binary` | Current state/backup rollback/refusal under previous binary |
| `Bead sandman-*` doc labels (`docs/compatibility-binary-matrix.md:242-327`) | Case-group headings using the same behavior names (e.g. "Previous CLI -> current daemon") | Active documentation |
| Fixed pair baseline name | `historical-baseline` or `fixed-baseline-v0.3.30-v0.3.31` as a scenario/selection name, clearly labeled historical regression baseline | Docs, selection metadata, CI inputs/artifacts |

Do **not** rename release tags, asset names, API/JSON wire fields, CLI flags,
persisted state paths, or schema identifiers; those are compatibility surface
([naming-and-archive-policy.md](../naming-and-archive-policy.md) section 6.2).
The `dimension` field is already behavior-named in most places and can remain
the finer scenario axis.

### 10.2 I2 (`sandman-4c0g.14.2`) — scenario/support policy and naming decision

Deliverables and safe touch points:

1. Define required scenario families and pass/fail criteria in a behavior-named
   policy document (likely extending
   [compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md) and/or
   [compatibility.md](../reference/compatibility.md), plus
   [release-qualification.md](../contributing/release-qualification.md) wiring):
   previous release -> current; oldest supported -> current; current daemon +
   previous worker; previous daemon + current worker; historical backup ->
   current; fixed historical regression pair. Specify supported-version window
   (oldest supported tag/policy), how "current"/"recent"/"previous" are
   determined, and explicit qualification expectations per scenario.
2. Define artifact versioning rules: result JSON format/version,
   observation format/version, release-published verified-combination artifact
   schema, and the compatibility/additivity decision for removing `"bead"`.
   Recommended baseline for I2: treat the `"bead"` -> `caseGroup` rename as a
   breaking schema change and bump the version (or, if external consumers are
   confirmed absent, document an atomic versioned replacement in the same
   change); do not emit private tracker identifiers in new fields.
3. Record the case-group vocabulary from section 10.1 and the pair-dependent
   cases from section 9.3 as scenario selection/expectation rules.
4. Keep fixed `v0.3.30 -> v0.3.31` selectable as a permanent regression
   baseline (coordinate with `.14.5`) and distinct from moving scenarios.
5. Update docs navigation/links if a new policy doc is created; run
   `scripts/check-lifecycle-docs-policy.sh --static-only`.

### 10.3 I3 (`sandman-4c0g.14.3`) — dynamic discovery and selection implementation

Deliverables and safe touch points:

1. Add deterministic discovery of release tags/versions from GitHub
   releases/tags/metadata (with explicit `--previous`/`--current` and scenario
   overrides plus pinned fixed baseline); avoid nondeterministic “latest”
   resolution by requiring resolved tags to be logged/recorded in result JSON
   and artifacts.
2. Keep `scripts/compat-matrix.sh` flags backward-compatible for the fixed
   baseline; add explicit scenario-selection flags/modes (e.g. baseline vs
   moving) and select pairs according to I2 policy.
3. Resolve the fixture-provenance contract for discovered tags: either add a
   pinned-fixture generation/refresh path anchored to published `.sha256`
   assets, or allow checksum/asset verification with recorded provenance while
   keeping the fixed baseline's double verification. Do not skip checksum or
   provenance checks.
4. Parameterize pair-dependent expectations in section 9.3 (override flags,
   legacy promotion response, capabilities endpoint, version-skew regex,
   worker capability asserts, migration family/version assumptions, newer
   registry bump target, pre-framework flag filtering).
5. Replace `"bead"` emission with the I2 behavior field across
   `scripts/compat-matrix.sh` (`case_begin`/`record_case_result:568-577,1014-1032`),
   `scripts/compat-matrix-test.sh` assertions (`:1766-1780`), the observed
   fixture `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json`,
   and `docs/compatibility-binary-matrix.md` (`:182,242-327`); update the
   policy exception row and remove the temporary
   `scripts/terminology-allowlist.txt:35` entry when the active doc no longer
   uses bead labels.
6. Extend/parameterize the offline self-test (`scripts/compat-matrix-test.sh`)
   so new selection paths are covered deterministically without weakening the
   fixed baseline assertions; preserve a bounded runtime with margin under the
   10m PR step/15m nightly step.
7. Update `docs/qualification-registry.json` if commands/paths/notes change,
   regenerate `docs/qualification-matrix.{json,md}`, and pass
   `scripts/qualification-matrix.sh --check`. Update
   `docs/release-qualification.md` and qualification/evidence references.

### 10.4 I4 (`sandman-4c0g.14.4`) — release/nightly wiring and verified-combination publication

Deliverables and safe touch points:

1. Wire moving scenarios into release/nightly qualification with explicit
   blocking semantics per I2: decide which combinations run in
   `nightly.yml`/`release.yml`/`compatibility-releases.yml`, which failures
   block publishing, and which remain advisory/opt-in. Preserve the
   `correctness` PR job ID and existing deterministic offline self-test gate.
2. Make release publishing depend on the required compatibility gate (currently
   `release.yml` `release` already needs `consistency-qualification`, which
   runs offline self-test + contract matrix; add moving released-binary
   verification only where policy and runner capacity require, with bounded
   timeouts and no retries/continue-on-error).
3. Publish exactly which combinations were verified for each release:
   include resolved tags/scenarios/platforms/active-job image/result summary in
   a release artifact and/or release-notes section, and record failures
   visibly. Today `compatibility-releases.yml` uploads result JSON/work dir
   and step summary but `release.yml` does not publish verified combinations;
   `scripts/qualification-release-notes.sh` only emits qualification-level
   changes. Generate user-facing compatibility/verified-configuration content
   without internal process language (coordinate with `.14.7`/`.14.8`/`.14.9`).
4. Keep the real network/Docker matrix off PR/branch protection unless
   explicitly approved; update `docs/release-qualification.md`,
   [compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md),
   [compatibility.md](../reference/compatibility.md), and `CONTRIBUTING.md` /
   `.github/PULL_REQUEST_TEMPLATE.md` where commands or CI wiring are named.
5. Re-run the focused checks listed in section 11 after changes.

## 11. Risks, constraints, and validation expectations

| Risk / constraint | Evidence / impact | Mitigation / expected check |
| --- | --- | --- |
| **Fixed-pair hardcoding** | Defaults in script/workflow/Make/docs/self-test; changing discovery without parameterizing scenarios breaks non-baseline pairs | Make baseline explicit and selection deterministic; test both fixed baseline and moving selection paths |
| **Pair-specific case expectations** | Override flags, legacy promotion fields, capabilities endpoint, skew regex, migration no-op, `backfills` v2/v3 assumptions (section 9.3) | Guard/parameterize per scenario; fail closed on unsupported/unknown rather than fabricating pass |
| **Fixture availability** | `acquire_release` hard-fails without `release-<tag>.json` (`:320-342`); workflow inputs say "must have a pinned fixture" | Provide fixture generation/refresh or explicit verified-checksum path with provenance; document per-tag requirement |
| **Schema compatibility** | `bead` field removal affects result JSON, observed fixture, self-test assertions, docs; policy says atomic migration and version/additivity decision | Choose version bump vs documented additive/removal in I2; update emitter/self-test/fixtures/docs/registry together |
| **Offline gate runtime** | Self-test recorded 5m43s; PR step 10m, nightly 15m, release aggregate step 25m, `release-check` runs all gates sequentially | Keep stub matrix bounded; add focused tests rather than duplicating whole matrix; monitor step margins |
| **Docker/network boundary** | Released-binary matrix needs GitHub download + Docker (`alpine`); self-test must stay network-free; workflow preflight fails explicitly on missing Docker/image | Keep lanes separate; preserve preflight and `unsupported` semantics; never make PR check depend on network/Docker |
| **Workflow/branch-protection names** | `correctness` is required PR check; compatibility-releases job is explicitly not required | Do not rename `correctness`; add new jobs/steps with documented old->new mapping if names change |
| **Policy/docs links** | Active doc has temporary `bead-id` allowlist entry; docs policy checks anchors/links; qualification registry/matrix must stay synchronized | Atomic docs/allowlist/registry updates; `check-lifecycle-docs-policy.sh --static-only`, terminology guard, `qualification-matrix.sh --check`, self-test |
| **Release notes lack verified combinations** | `release.yml` release notes call `qualification-release-notes.sh`; no compatibility combination publication today | I4 adds verified-combination publication/notes with user-facing sections and tests (`.14.8`) |
| **Pre-framework releases** | Old releases lack isolation flags and are intentionally not started; `compat-matrix-test` stubs abstract behavior | Support policy should define oldest runnable supported release and record unexecutable ranges explicitly as unsupported/limitation |

Validation for this report (run in the isolated worktree with Go/Python
environment as required):

- Markdown links in this report resolve to existing repository paths (relative
  link check only; no link rewrite).
- `scripts/check-lifecycle-docs-policy.sh --static-only` passes (`lifecycle-docs-policy: OK`).
- No `__pycache__` directories remain in the worktree.
- No code, tests, Makefile, workflows, scripts, fixtures, or other documents
  were modified; this report is the only changed file.
