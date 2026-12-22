# Compatibility script responsibilities inventory (G11.1)

Status: point-in-time analysis report for bead `sandman-4c0g.11.1` (G11.1). This
report maps `scripts/compat-matrix.sh` and its compatibility-lane helpers,
identifies the shell and result contracts to preserve, and proposes an
incremental component split. No code, test, script, Makefile, workflow,
fixture, or other document is changed by this report. Worktree:
`/tmp/sandman-fifth-g111`, detached at
`50ff0480ef0a0aacc182e7712accd6d8f018df3c`. Analysis date: 2026-12-22.
Line references are from this worktree and will shift as extraction batches
land.

Related current documents:
[compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md)
(executable harness contract, cases, and schema),
[compatibility-support-policy.md](../contributing/compatibility-support-policy.md)
(support window, scenarios, pair-dependent expectations, and schema direction),
[compatibility.md](../reference/compatibility.md) (contract-fixture lane),
[release-qualification.md](../contributing/release-qualification.md) (gate and
CI wiring), [upgrade-compatibility.md](../operations/upgrade-compatibility.md)
(operator interpretation), [naming-and-archive-policy.md](../naming-and-archive-policy.md)
(`bead` field exception and migration direction), and the prior inventories
[compatibility-workflow-inventory.md](compatibility-workflow-inventory.md),
[repository-terminology-inventory.md](repository-terminology-inventory.md), and
[test-ci-naming-inventory.md](test-ci-naming-inventory.md).

## 1. Scope and method

Primary source read in full: `scripts/compat-matrix.sh` (2,755 lines, 66 shell
functions, 43 cases across seven case-group sections). Supporting sources read
for consumer and contract inventory:

- `scripts/compat-matrix-select.sh` (860 lines), `scripts/compat-matrix-select-test.sh`
  (642 lines), `scripts/compat-matrix-test.sh` (1,905 lines),
  `scripts/compat-verified-combinations.sh` (837 lines),
  `scripts/compat-verified-combinations-test.sh` (960 lines),
  `scripts/compat-release-stage.sh` (475 lines), and `scripts/release-check.sh`
- `Makefile` compatibility/qualification targets and `docs/qualification-registry.json`
- `.github/workflows/{compatibility-releases,go,nightly,release}.yml`
- `compatibility_matrix_test.go`, `testdata/compatibility/*`, and
  `testdata/migrations/provenance.json`
- `scripts/check-lifecycle-docs-policy.sh`, `scripts/check-markdown-links.sh`,
  `scripts/check-terminology.sh`, and `scripts/terminology-allowlist.txt`

The script grew beyond the ~2,461-line estimate in the assignment; the current
footprint includes moving-scenario selection, promotion-override predicates,
and backup/rollback cases. Counts below are exact for HEAD `50ff048`.

## 2. Executive summary

1. `scripts/compat-matrix.sh` is an **orchestrator with five mixed
   responsibilities**: (a) CLI/config validation and scenario selection,
   (b) release artifact retrieval and double-digest verification, (c) isolated
   workspace plus daemon/worker/active-job environment management, (d) seven
   version-role scenario groups (43 cases with inline assertions), and
   (e) per-step capture, JSON result assembly, lifecycle records, and exit
   status. There is no internal module boundary between these concerns: one
   global shell state and one EXIT trap span the entire file.
2. **Artifact retrieval is already a near-pure seam.** `acquire_release`
   (`scripts/compat-matrix.sh:581-681`) and its fixture helpers
   (`:233-253`) depend on workspace paths, the SHA-256 tool, and the result
   fragment writer, but not on daemons, cases, or HTTP helpers. `--prepare-only`
   (`:1455-1461`) already exercises this seam end to end and is covered by the
   selector and full-matrix self-tests.
3. **Environment management is the second clean seam, but it owns the mutation
   surface.** Workspace creation (`:427-476`), cleanup (`:479-506`), port
   allocation (`:685-747`), daemon lifecycle (`:749-825`), worker lifecycle and
   host/job polling (`:895-1257`), environment stripping (`:749-797`, `:888-893`,
   `:920-951`), active-job detection (`:1112-1123`), and `run_bounded`
   (`:1100-1110`) are generic four-version-pair mechanics, yet cases rely on
   their global arrays and variables directly.
4. **Scenarios are not yet isolated from each other or from the fixed pair.**
   Although selection resolves scenario roles and `caseGroups`, the harness only
   consumes the resolved tags/selection metadata: it always starts previous and
   current daemons (`:1474-1475`) and always executes all 43 cases. Rolling and
   state/backup cases reuse daemons, workers, state directories, and backups
   created by earlier cases. This is the highest-risk part of any split and must
   move last, with shared-fixture lifetimes made explicit first.
5. **Moving-scenario gaps are visible in the monolith.** Several assertions
   still hardcode the fixed pair (`0.3.30`/`0.3.31` warning regexes, a literal
   `version:"0.3.31"` in the protocol-refusal request, fixed
   `v0.3.31-only` wording, fixed metadata `backfills` version `3` / "supported
   version 2"), and `historical-backup-to-current` backup releases and
   historical fixtures returned by the selector are not consumed by the
   harness. The policy's
   [pair-dependent expectations](../contributing/compatibility-support-policy.md)
   already flag these as required capability/version predicates.
6. **The result schema is a hard compatibility boundary.** `write_results`
   (`:1357-1435`) emits `sandman-binary-compatibility-results` version `1`,
   including the temporary `bead` field per case (`:1298`, allowed set in
   `scripts/compat-matrix-test.sh:1776-1790`). The self-test pins all 43 case
   IDs, expected outcomes, 10 daemons, 7 workers, 2 assets, output truncation
   flags, metrics keys, and summary counts. A split must preserve byte-level
   JSON shape/fields and exact behavior before any schema v2 migration.
7. **Two distinct failure regimes must not be blurred.** Locally, missing
   Docker/image or an older/release-specific feature records a matched
   `unsupported` outcome and the harness exits 0; required qualification uses
   `scripts/compat-verified-combinations.sh check-result` to reject
   `activeJobsAvailable != true`, missing/mismatched selection metadata,
   non-pass status, mismatches, or an empty case set. The split must keep both
   levels distinctly testable.
8. **Safe extraction order:** shared primitives (logging/JSON/case-step result
   capture) -> artifact retrieval/verification -> environment/process lifecycle
   -> scenario modules preserving current order and shared fixtures -> scenario
   filtering and pair predicates as an explicit behavior change -> schema v2 /
   `bead` migration as a separate atomic change. The thin CLI keeps existing
   flags, stdout/stderr, exit codes, and result paths throughout.

## 3. Responsibility map of `scripts/compat-matrix.sh`

### 3.1 File-level block map

| Lines | Responsibility | Main declarations / behavior |
| --- | --- | --- |
| 1-22 | Header, shell mode, repo root | `set -euo pipefail`; `repo_root` relative to `BASH_SOURCE`; documents network/binary confinement and test entrypoint |
| 24-68 | CLI usage and error primitives | `usage` (writes to **stderr**), `log` (stderr), `fail` (log + exit 1) |
| 70-104 | Defaults and flag state | Fixed pair `v0.3.30`/`v0.3.31`, scenario/flags, selector path, release base URL, fixtures dir, results default `$PWD/compat-matrix-results.json`, startup timeout 20, active-job image `alpine:latest`, `OUTPUT_LIMIT=4096` |
| 106-231 | Argument parsing and validation | All flags; positive-integer startup timeout; tag normalization/validation (`^v[0-9][0-9A-Za-z._-]*$`); scenario/source validation; fixed-baseline conflict/retarget rules; platform derivation/validation |
| 233-253 | Fixture readers | `fixture_expected_sha` validates fixture format/version/tag and extracts platform SHA-256; `fixture_version_number` |
| 254-425 | Release/scenario selection | `json_opt_tag`, `emit_bash_selection_plan`, decision between offline fixed baseline and selector call for moving scenarios, plan JSON parsing into shell variables, `--print-selection` early exit |
| 427-506 | Workspace and teardown | New/empty work-dir validation, `0700`, auto temp dir, result/case/state/backup/log/home/tmp tree, global state/counter/associative arrays, EXIT-trap `cleanup` (workers then daemons, TERM/wait, delete auto work dir unless kept) |
| 508-542 | JSON helpers | `json_escape_text`, `json_escape`, `json_bool`, `emit_json_array` (concatenates prebuilt fragments) |
| 544-681 | Artifact retrieval and verification | `record_asset`, `fail_lifecycle`, `download_file`, `acquire_release` |
| 683-825 | Daemon lifecycle | `pick_free_port`, `port_in_use_list`, `record_daemon`, `allocate_port`, `start_daemon_instance`, `start_daemon`, `stop_daemon_instance` |
| 827-893 | Case/step/result harness | `case_begin`, `case_metric`, `now_ms`, `case_step`, `clean_cli_env` |
| 895-1257 | Worker/host/HTTP/job helpers | `record_worker`, `start_worker_instance`, `start_worker_if_missing`, `stop_worker_instance`, host-list/registration/gone waits, `worker_record_started`, `http_request_step`, `http_status`, `active_job_precondition`, `host_drain_inflight`, `wait_for_host_lease`, `bump_metadata_family_version`, `run_bounded`, `detect_active_jobs`, JSON host/job parsers and state waits, `run_cli_step`, `run_local_step` |
| 1270-1273 | Assertion matchers | `contains_fixed`, `contains_regex`, `combined_contains_fixed`, `combined_contains_regex` |
| 1275-1435 | Result recording/writing | `record_case_result` (fragments + summary counters), `case_finish` (expected comparison + mismatch annotation), `write_results` (one-shot final document, lifecycle arrays, schema, output target) |
| 1437-1445 | Assertion value helpers | `file_nonempty`, `extract_first_commit_id`, `extract_json_field_16hex` |
| 1447-1495 | Pre-scenario setup | Version derivation, log line, acquire previous/current, `--prepare-only` exit, previous promotion-override capability probe, start primary previous/current daemons, active-job detection, shared payload files |
| 1497-1661 | Previous CLI -> current daemon | 10 cases |
| 1663-1901 | Current CLI -> previous daemon | 11 cases |
| 1903-2079 | Previous worker -> current daemon | 4 cases |
| 2081-2170 | Current worker -> previous daemon | 4 cases |
| 2172-2464 | Mixed-version fleet rolling upgrade | 5 cases over a shared current daemon and three workers |
| 2466-2601 | Previous state/backup -> current daemon | 4 cases over shared upgrade state/restored state |
| 2603-2746 | Current state -> previous binary / rollback | 5 cases over shared current-created state/backup |
| 2748-2755 | Finalize | If `COUNT_MISMATCH > 0`: write fail result + exit 1; else write pass result + stderr summary |

### 3.2 Artifact retrieval and verification (`:233-253`, `:544-681`, `:1447-1464`)

Flow:

1. **Selection/fixture preconditions.** Fixed baseline validates both pinned
   fixtures offline during selection (`:328-349`). Moving scenarios rely on
   `scripts/compat-matrix-select.sh` to validate required fixtures, isolation
   support, and asset metadata before returning a selected plan (`:357-397`).
2. **Required tools.** After selection, requires `curl awk sed grep tr wc` and
   `sha256sum` or `shasum` (`:414-425`). `python3` is explicitly required only
   for moving selection (`:356`) but is de facto required by host-field parsing
   (`json_get_host_field` has no functional non-Python fallback, `:1125-1153`)
   and recommended for port/JSON/timing helpers.
3. **Fixture validation in acquisition.** `acquire_release` reloads
   `release-<tag>.json`, requires `format: sandman-release-fixture`, version 1,
   matching tag and `versionNumber`, and a 64-hex per-platform SHA-256
   (`:581-606`). Missing/mismatched fixture records a failed asset fragment and
   calls `fail_lifecycle`.
4. **Download/cache.** Asset names are `sandman-<platform>` and
   `sandman-<platform>.sha256`, URLs `RELEASE_BASE_URL/<tag>/<asset>`;
   `file://` works through `curl`. Cache path is
   `<cache-dir>/<tag>/` else `<work>/assets/<tag>/`. A cache hit requires both
   files and is always reverified; otherwise both are downloaded to `.tmp.$$`
   and atomically `mv`d (`:608-646`). Download failures remove temp files,
   record the asset failure, and stop via `fail_lifecycle`.
5. **Double verification.** Parses checksum file as two whitespace fields;
   requires lowercase 64-hex, optional leading `*`, basename equal to asset,
   computed digest equals published checksum, and computed digest equals pinned
   fixture digest (`:648-676`). Any error records `checksumVerified` /
   `fixtureVerified` false as appropriate and stops before daemon startup.
   Success marks executable and assigns `PREV_BIN`/`CURR_BIN`.
6. **Lifecycle-only mode.** `--prepare-only` writes a pass result with assets
   and zero cases and exits 0 before promotion probing/daemons (`:1455-1461`).

Dependencies: workspace paths already created; result fragment machinery
initialized; `fail_lifecycle` writes a fail result and exits 1. No daemon/worker
state is otherwise required.

### 3.3 Environment and container management (`:427-506`, `:683-825`, `:895-1257`, `:1472-1481`)

- **Workspace:** explicit `--work-dir` must be new or empty, is chmod 0700 and
  retained; otherwise `mktemp -d` under `${TMPDIR:-/tmp}`, auto-removed unless
  `--keep-work`. Fixed tree: `results/{assets,daemons,workers,cases}`,
  `cases`, `backups`, `logs`, `state`, `home`, `tmp`. All state, backups,
  restore drills, logs, and per-case captures live under it.
- **Process cleanup:** single EXIT trap (`:507`) in `cleanup` (`:479-506`):
  TERM all tracked workers, wait, TERM all tracked daemons, wait, then remove
  auto work dir when not kept. Explicit `--work-dir` always sets `KEEP_WORK=1`.
  No signal-specific trap beyond EXIT; mid-run `set -e` errors or signals rely
  on EXIT cleanup, and only lifecycle helpers explicitly write result JSON.
- **Ports:** `pick_free_port` prefers Python socket bind, then Perl, then random
  loopback probe; rejects ports already in `USED_PORTS`; never selects 4242 by
  omission in practice (random range 20000-49999); daemon/worker default port
  4242 is never passed. Allocation is inherently TOCTOU between probe and
  process bind.
- **Daemon launch (`start_daemon_instance`):** creates per-instance state,
  HOME, TMPDIR, log; runs binary with
  `daemon -state <state> -port <port> -bind 127.0.0.1 -no-mdns -runner process -name compat-<instance> -job-retention 0 -job-view-retention 0`;
  strips `SANDMAN_ADDR`, `SANDMAN_AUTH_USER`, `SANDMAN_AUTH_PASSWORD`,
  `SANDMAN_AUTH_PASSWORD_FILE`, `SANDMAN_WORKER_TOKEN`, `SANDMAN_STATE`,
  `SANDMAN_UPDATE_PATH`, `SANDMAN_UPDATE_REEXEC`. Polls
  `GET /api/v1/version` every 100ms up to `STARTUP_TIMEOUT * 10` checks and
  requires exact expected version; records pass/fail daemon fragment; lifecycle
  failure exits 1. Main roles `previous`/`current` are started unconditionally
  after acquisition.
- **Daemon stop:** TERM, wait up to 20s, then KILL; unsets PID map entry but
  retains address/port maps for later reference.
- **Worker launch (`start_worker_instance`):** per-instance HOME/TMPDIR/log,
  same env stripping, `worker -name <hostname> -control http://<daemon_addr> -port <port> -advertise 127.0.0.1:<port> -shutdown-grace 3s [-label ...]`;
  no readiness wait inside launch; cases wait on `/api/v1/hosts`. Stop uses
  TERM/wait (default 15s)/KILL. `start_worker_if_missing` and
  `worker_record_started` make rolling replacement idempotent and deduplicate
  worker lifecycle fragments.
- **HTTP/CLI steps:** `run_cli_step` always adds `-addr <addr>` and strips
  `SANDMAN_*`; `run_local_step` runs without `-addr`; `http_request_step`
  appends `HTTP_STATUS:<code>` to captured stdout; parsers use Python with
  awk/sed fallbacks (except host-field extraction noted above). Poll helpers use
  100ms/200ms sleeps and bounded timeouts.
- **Active-job Docker handling (`detect_active_jobs`, `active_job_precondition`):**
  The script does **not** start or manage containers directly. It only checks
  that `docker` is on PATH and `docker image inspect <active-job-image>` succeeds,
  records `activeJobsAvailable`/reason, injects the image into pipeline JSON
  transforms, and records precondition steps. The sandman daemon under test
  performs actual container execution. Workflows preflight `docker info`,
  pull, and inspect the image so required qualification cannot downgrade active
  cases to `unsupported`.
- **`--repeated-`/isolation evidence:** result `lifecycle.isolation` is a fixed
  literal block (`:1415-1423`) asserting loopback, mDNS disabled, process runner,
  retention disabled, state dirs under work dir, worker loopback ports/logs
  under work dir. Keep this synchronized with actual launch flags and tests.

### 3.4 Version-specific scenario catalog (43 cases)

All cases are inline blocks calling `case_begin` / `case_step` / helper
predicates / `case_finish`. Unless noted, expected `pass`; explicit `fail` means
an expected refusal/error contract that must match wording, and `unsupported`
means a verified precondition makes the combination inapplicable. Most cases
record an ordered `steps[]` list, including setup/precondition probes; the
conditional unsupported branches for promotion overrides finish without a
step when the older release already supports the flags, which matters for
moving-pair result assertions.

| Section (lines) | Dimension/case-group | Cases (expected) | Purpose and key assertions |
| --- | --- | --- | --- |
| Previous CLI -> current daemon (`1497-1661`) | `previous-cli-current-daemon` | `prev-cli-version-current-daemon` (pass), `prev-cli-capabilities-current-daemon` (pass), `prev-cli-repo-commit-file-current-daemon` (pass), `prev-cli-tag-secret-current-daemon` (pass), `prev-cli-status-ps-current-daemon` (pass), `prev-cli-promotion-plan-current-daemon` (pass), `prev-cli-backup-verify-current-daemon` (pass), `prev-cli-missing-repo-error-current-daemon` (fail), `prev-cli-missing-job-error-current-daemon` (fail), `prev-cli-override-flags-unavailable` (unsupported) | Banner version, capabilities schema 1/streamInputs/backfillChunking, repo/commit/file exact bytes, tag/secret, status/ps JSON list, applyable promotion plan + planHash, backup verified as sandman-backup v1; 404 wording `(404)`; override flags absent and rejected locally (`unknown flag: --override-actor`), or matched unsupported if older CLI already supports flags |
| Current CLI -> previous daemon (`1663-1901`) | `current-cli-previous-daemon` | `cur-cli-version-prev-daemon` (pass), `cur-cli-capabilities-prev-daemon` (pass), `cur-cli-repo-commit-file-prev-daemon` (pass), `cur-cli-status-ps-prev-daemon` (pass), `cur-cli-promotion-plan-legacy-response-prev-daemon` (pass), `cur-cli-promotion-apply-prev-daemon` (pass), `cur-cli-backup-verify-prev-daemon` (pass), `cur-cli-missing-job-error-prev-daemon` (fail), `cur-cli-promotion-override-plan-prev-daemon` (fail/unsupported), `cur-cli-promotion-override-apply-prev-daemon` (fail/unsupported), `cur-cli-absent-capabilities-endpoint-prev-daemon` (unsupported) | Capability document protocol 1 and all 10 advertised capabilities in JSON + human output; repo/commit/file; legacy promotion plan/apply advances target branch to resultingHead; backup verify; 404 wording; override plan/apply rejected as `unknown field "override"` and apply preserves target branch; absent-endpoint fallback unsupported when previous already serves `/api/v1/capabilities` |
| Previous worker -> current daemon (`1903-2079`) | `previous-worker-current-daemon` plus `legacy-worker-registration` dimension | `prev-worker-current-daemon-register` (pass), `prev-worker-current-daemon-legacy-registration` (pass), `prev-worker-current-daemon-placement-execution` (pass), `prev-worker-current-daemon-cancel-retry` (pass/unsupported) | Register: host version=prev, protocol 1, streamInputs true, compatible true, skew warning regex. Legacy POST returns 200, `legacyProtocol:true`, compatible true, empty version/protocol, legacy warning. Placement execution: exact output, explain placement names worker, exactly one job. Cancel/retry (Docker): drain `--cancel`, killed `job cancelled`, undrain + pipeline update retries on same worker, exact output, 2 unique jobs (1 killed, 1 success), `cancelMs`/`retryMs` |
| Current worker -> previous daemon (`2081-2170`) | `current-worker-previous-daemon`, `capability-refusal` | `cur-worker-prev-daemon-register` (pass), `cur-worker-prev-daemon-placement-execution` (pass), `cur-worker-prev-daemon-refuse-protocol` (fail), `cur-worker-prev-daemon-refuse-major` (fail) | Current worker version/protocol 1/compatible/skew warning; previous daemon serves capabilities; previous daemon runs job on current worker with exact output; POST protocol 2 and version 1.0.0 rejected HTTP 426 before host registration (`incompatible worker protocol`, protocol/major wording) |
| Mixed fleet rolling upgrade (`2172-2464`) | `mixed-version-fleet`, `rolling-upgrade` | `mixed-fleet-registration` (pass), `rolling-wait-drain-active-job` (pass/unsupported), `rolling-cancel-active-job-retry` (pass/unsupported), `rolling-fleet-convergence` (pass), `rolling-job-accounting-no-loss-duplication` (pass/unsupported) | Shared `roll-current` daemon + prev/prev/current workers. Registration versions/compatible/warning; wait drain `inFlight>0` -> 0 and job succeeds once, old worker replaced by current worker (`registerMs`), rerun `explain` names replacement, 2 unique successes (`drainWaitMs`, `rerunMs`); cancel drain kills active job, replacement converges, update retries (`cancelMs`, `retryMs`, `replacementRegisterMs`), 2 unique (1 killed/1 success); convergence old hosts gone/current versions/no warnings (`convergeMs`); accounting across both pipelines 2+2 unique, zero overlap |
| Previous state/backup -> current daemon (`2466-2601`) | `previous-state-current-daemon`, `previous-backup-current-daemon` | `prev-state-current-migrate-start` (pass), `prev-state-current-execute` (pass), `prev-backup-current-verify-restore-drill` (pass), `prev-backup-current-restored-execute` (pass) | Previous daemon creates repo/commit/tag/pipeline/job and backup, stops; current daemon starts on same state, metadata format/version/backfills preserved, no `migration.json`, repo/file/job data served; new job executes with exact output; current verifies and restore-drills previous backup (`stateInventoryOk:true`), extracts into stopped dir, starts current, preserves data; restored state executes job |
| Current state -> previous binary / rollback (`2603-2746`) | `rollback`, `current-state-previous-binary`, `current-backup-previous-binary` | `supported-rollback-pre-upgrade-backup-prev-binary` (pass), `current-state-prev-binary-supported-start` (pass), `current-state-prev-binary-execute` (pass), `current-backup-prev-binary-verify-restore` (pass), `current-state-prev-binary-refuses-newer-registry` (fail) | Reuses pre-upgrade backup for supported rollback, previous binary serves data + executes; current-state copy starts under previous binary read-compatibly, executes; current backup verified/restored by previous binary; synthetic copy with `backfills` family bumped to 3 is refused non-zero (not timeout 124) with exact `metadata migration`/`newer sandman release`/`backfills`/"newer than supported version 2" wording, versions.json bytes unchanged, no migration journal |

Fixed-baseline expected counts (self-test and observed fixture): 43 total, 33
pass, 8 expected-fail, 2 unsupported, 0 mismatches. The two inherent unsupported
cases for the pinned pair are `prev-cli-override-flags-unavailable` and
`cur-cli-absent-capabilities-endpoint-prev-daemon`.

### 3.5 Assertion model and step capture (`:827-894`, `:1019-1274`, `:1275-1356`, `:1437-1445`)

- `case_begin` initializes case context (`CASE_ID`, `CASE_BEAD`, dimension,
  from/to, expected, description), creates `$WORK/cases/<id>`, clears steps/
  metrics, resets `STEP_RC`/`LAST_OUT`/`LAST_ERR`.
- `case_step` writes `<step>.command` (`printf %q`), runs any shell function or
  command with stdout/stderr redirected to files, records `.rc`, and **always
  returns 0** so expected failures do not abort the script under `set -e`.
  Callers inspect `STEP_RC`, `LAST_OUT`, `LAST_ERR`.
- Assertions are inline shell conditions over captured files/JSON: exact fixed
  strings, ERE regexes, file comparison with `cmp`, non-empty file, 16-hex
  commit/field extraction, HTTP status extraction, host registration, job/
  pipeline state waits, and output text checks. `case_finish` compares
  `outcome` to `expectedOutcome` unless a case explicitly supplies `matched`
  (`"true"`/`"false"`) to encode refusal/precondition assertions; mismatches
  append `(expected: <description>)` and increment `COUNT_MISMATCH`.
- Case-level expected outcomes can be conditional (active-job cases
  `pass` when Docker image available, else `unsupported`; promotion-override
  cases `fail` when older daemon/CLI lacks fields, else `unsupported`).
- Metrics are non-negative integers only (`case_metric` rejects others) and are
  omitted unless recorded. Observation timings are never gates.
- Shared helper state is global: `PREV_PORT/ADDR`, `CURR_PORT/ADDR`, daemon maps,
  worker maps, case counters, and fixture variables are read directly by later
  cases. This coupling is intentional today but must be made explicit before
  moving case blocks.

### 3.6 Reporting and output schema (`:508-542`, `:1275-1435`, `:2748-2755`)

- Result format: `format: sandman-binary-compatibility-results`, `version: 1`,
  `status: pass|fail`, `generatedAt` UTC, `documentation`, `platform`,
  `previous`, `current`, `scenario`, `selection` (`mode`, `source`,
  `overrides`), `supportWindow`, `baseline`, `releaseBaseUrl`,
  `releaseFixturesDir`, `workDir`, `workDirRetained`, `activeJobImage`,
  `activeJobsAvailable` (+ `activeJobsUnavailableReason`), optional `error`.
- `lifecycle.assets[]`: role, tag, asset, URL/checksum URL, cacheHit,
  downloaded, sha256/checksumSha256/fixtureSha256/computedSha256,
  checksumVerified, fixtureVerified, status, error. One fragment per acquire.
- `lifecycle.daemons[]` / `workers[]`: role/instance, tags, binary/control,
  isolated paths/ports/args, observed version, status, log path, bounded
  2,048-byte `logTail` when log exists.
- `lifecycle.isolation`: static boolean/string declaration of isolation
  invariants described above.
- `cases[]`: `id`, `bead` (temporary naming-policy exception), `dimension`,
  `from`, `to`, `expectedOutcome`, `outcome`, `matched`, optional `metrics`,
  `detail`, `steps[]` with `command`, `exitCode`, sanitized stdout/stderr
  capped at 4,096 bytes (`*Truncated` flags indicate real size > limit).
- `summary`: total/pass/fail/unsupported/matched/mismatches. Top-level status
  is `fail` if any case mismatch; lifecycle failure writes `status: fail` with
  error and exits 1 before cases.
- Output goes to `--results FILE` (default `$PWD/compat-matrix-results.json`;
  directory created) or stdout when `-`; progress/errors go to stderr. `-`
  prints only JSON on stdout.
- Work directory is retained if explicit `--work-dir` or `--keep-work`;
  auto-created directory is deleted on exit after result copy. Result JSON
  records actual `workDir` and `workDirRetained` even when later deleted.
- Final success logs `OK (N cases: P pass, F expected-fail, U unsupported; 0
  mismatches)` to stderr and exits 0.

### 3.7 Selection boundary gaps seen in the map

- `scripts/compat-matrix.sh:296-405` duplicates a small selection-plan emitter
  for fixed/manual modes while delegating only non-fixed scenarios to
  `compat-matrix-select.sh`; the selector's plan parser consumes only scenario,
  tags, mode, source, overrides, support window, baseline, and limitations. It
  discards `caseGroups`, `roles`, `requiredReleases`, `backupReleases`, and
  `historicalFixtureReleases`.
- Result JSON records `SCENARIO`/selection metadata but still runs all seven
  case sections for every scenario (`:1474-2755`). There is no case-group
  filter or per-scenario case registry.
- Pair-dependent assumptions explicitly called out by the policy remain in
  case logic: warning regexes `0\.3\.3[01]...` (`:1933`, `:2104`, `:2226`),
  literal `"version":"0.3.31"` in protocol refusal (`:2143`), fixed
  "v0.3.31-only"/"v0.3.30 already serves" descriptions, fixed
  `backfills`/supported version 2 refusal (`:2715-2742`), legacy-registration
  comments/assertions tied to the fixed pair, and state migration text assuming
  previous/current family versions are identical.
- The harness fixed/manual selection path (`:312-355`) duplicates only a
  subset of the selector's validation and does not invoke the selector for
  fixed mode; for example it checks fixture existence/versionNumber/SHA but not
  the fixture `harnessIsolation` flag that `compat-matrix-select.sh` fixed mode
  validates. This can drift before any scenario split.
- `historical-backup-to-current` selection validates historical fixtures and
  returns backup releases, but the harness does not execute those historical
  backup fixtures or iterate `backupReleases`; it only runs the two-role
  upgrade/rollback cases. This is a gap to address in the scenario-policy
  batch, not a mechanical extraction.

## 4. Helper scripts, workflows, fixtures, and tests inventory

### 4.1 Helper scripts

| File | Lines | Role and contract exposed to the harness / gate |
| --- | ---: | --- |
| `scripts/compat-matrix-select.sh` | 860 | Bash wrapper around embedded Python 3. Subcommands `select` (default) and `releases`; supports `--scenario`, `--fixed-baseline`, `--previous/--current/--oldest-supported`, `--source releases|tags|metadata`, `--releases-file` (`-` = stdin via temp file), releases/tags API URLs, `--fixtures-dir`, `--migration-fixtures-dir`, `--platform`, `--minimum-isolation-tag`, `--historical-fixture-tags`, `--timeout`, `--help`, and `--flag=value` normalization. Discovers published non-draft/non-prerelease `v*` releases, sorts by release order/timestamps/natural key, resolves `{N,N-1,N-2}` window, checks pinned release fixtures, platform SHA, asset metadata (releases source), `harnessIsolation`, and historical migration fixtures. Emits `sandman-compat-selection` v1 (`status: selected|blocked`, scenario, selection mode/source/overrides, supportWindow, baseline, roles, previous/current, caseGroups, requiredReleases, backupReleases, historicalFixtureReleases, limitations, error on block). Exit: 0 selected/help, 1 blocked/discovery failure (blocked JSON still on stdout + stderr error), 2 usage/Python missing. Fixed baseline never reads metadata/network; refuses retargeting; ignores `--minimum-isolation-tag` except fixture `harnessIsolation=false`; `releases` returns `sandman-release-discovery` v1. |
| `scripts/compat-verified-combinations.sh` | 837 | Bash wrapper around embedded Python 3. Subcommands `generate`, `validate`, `check-result`, `summary`. Generates `sandman-verified-combinations` v1 from per-scenario result JSONs, selection/window, release tag, platform, active-job image, run reference; fail-closed on missing/failed required scenarios/baseline, manual selection, window conflicts, inactive Docker cases, bad image, invalid JSON, mismatched pair. `check-result` strictly validates one `sandman-binary-compatibility-results` document (format, version 1/2, pass status, scenario/platform, baseline/moving selection contract, supportWindow and resolved pair, activeJobsAvailable true, image, summary counts/mismatches/zero total rejection). `summary` renders Markdown; exits 1 when absent/failed report conditions require it. Exit 0 pass/help, 1 validation/report fail, 2 usage/load error. |
| `scripts/compat-release-stage.sh` | 475 | Bash wrapper around embedded Python 3 used by `release.yml` prepare job. Stages local release-asset base for a tag about to publish: verifies freshly built current asset against `.sha256` (optional) and pinned fixture; downloads/verifies preceding published releases against their fixtures; writes `releases.json` metadata (`sandman-compat-release-metadata` v1) so selector resolves `{N,N-1,N-2}`; supports offline `--releases-file`, `file://` source base; fails closed on missing fixture/predecessor, checksum mismatch, non-new/non-empty output, invalid args. Exit 0 pass/help, 1 fail, 2 usage/Python missing. |
| `scripts/release-notes.sh` | 1,432 | Consumes verified-combinations report via `compat-verified-combinations.sh summary` to render release-note "Verified configurations" section and compatibility/migrations classification; tested by `scripts/release-notes-test.sh`. |
| `scripts/release-check.sh` | — | Runs deterministic gates only; includes `test-compatibility` (contract fixtures) and `test-compatibility-binary` (offline harness self-test), never network/Docker matrix (`:155-176`). |
| `scripts/check-lifecycle-docs-policy.sh` | 217 | Static Markdown link/anchor guard (`check-markdown-links.sh`), terminology guard, required lifecycle/state docs/anchors; `--static-only` skips Go sync guards. Included in `release-qualify` and CI `build`/hygiene; this report was verified with it. |
| `scripts/check-markdown-links.sh` | 572 | Checks relative file targets and GitHub heading anchors across README/CONTRIBUTING/SECURITY and `docs/`, `deploy/`, `examples/`; audits are in scope for both targets and anchors except frozen `docs/audits/archive/` anchors. |

### 4.2 Workflows

| Workflow | Jobs/steps relevant to compatibility | Contract / failure semantics |
| --- | --- | --- |
| `.github/workflows/go.yml` | `correctness` runs `make test-compatibility` and `make test-compatibility-binary` (`:211,221`); self-test step timeout 10 minutes | Pull-request/push deterministic gate; offline, network-free; non-zero fails correctness. Real released-binary matrix is not run here. |
| `.github/workflows/nightly.yml` | `consistency-qualification` runs `make test-compatibility` and `make test-compatibility-binary` (`:132,136`). `compatibility-prepare` fetches GitHub releases metadata, calls `compat-matrix-select.sh select --scenario previous-release-to-current --releases-file`, requires `status: selected`, outputs release/previous/oldest tags, uploads metadata artifact. `compatibility-qualification` matrix over six scenarios runs `compat-matrix.sh` per scenario with `COMPAT_PLATFORM=linux-amd64`, `alpine:3.21`, Docker preflight, then strict `check-result`. `compatibility-report` generates/validates `compat-verified-combinations.json`, writes step summary, fails on missing/failed scenario/baseline, uploads artifacts on all outcomes. | No retries/`continue-on-error`; fail-closed on selection, Docker preflight, matrix mismatch, strict result validation, report validation. Timeouts: qualification 35m job/20m run; report artifacts 30-day retention. |
| `.github/workflows/release.yml` | `compatibility-prepare` builds current linux-amd64 asset, stages release base with `compat-release-stage.sh`, verifies moving selection is `mode: moving` and current tag equals release tag, uploads `compat-release-base`. `compatibility-qualification` runs the same six scenarios with staged base (`file://`), fixed baseline without staged base, Docker preflight, strict `check-result`. `compatibility-report` generates/validates report; `release` job consumes `release-report/compat-verified-combinations.json`, copies to `dist/verified-combinations.json`, passes it to `release-notes.sh`, uploads assets. | Missing/failed scenario, checksum/fixture failure, Docker precondition, or report failure blocks publishing via `needs`; no retries/`continue-on-error`; artifacts 30-day retention. |
| `.github/workflows/compatibility-releases.yml` | Weekly schedule/manual dispatch `released-binary-matrix`; inputs `previous`, `current`, `active_job_image` (defaults `v0.3.30`/`v0.3.31`/`alpine:3.21`); preflights Docker and pulls image; runs `compat-matrix.sh --previous ... --current ... --platform linux-amd64 --active-job-image ... --results compat-matrix-results.json --work-dir compat-matrix-work`; inline validator requires result format, status pass, mismatches 0, `activeJobsAvailable: true`; writes step summary; uploads results/work on always. | Opt-in weekly/manual lane, never a PR check or branch-protection requirement; 30-minute job with 10m preflight/20m run/5m validation; no retries/`continue-on-error`; work dir must be new/empty. |

`docs/qualification-registry.json` records `compatibility-migrations` evidence
(`scripts/compat-matrix-test.sh` observed offline pass; `scripts/compat-matrix.sh`
recorded observation, caveat fixed pair and no Docker in worker). The
`Makefile` maps: `test-compatibility` -> `go test -run '^TestCompatibilityMatrix' .`;
`test-compatibility-binary` -> `scripts/compat-matrix-test.sh` (which first runs
`compat-matrix-select-test.sh` and `compat-verified-combinations-test.sh`);
`test-compatibility-report` -> `compat-verified-combinations-test.sh`;
`test-compatibility-releases` -> `compat-matrix.sh --results ... $(COMPAT_MATRIX_ARGS)`;
`qualify-consistency` includes `test-compatibility-binary` so
`release-qualify`/`release-check` include the deterministic harness gate.

### 4.3 Tests and fixtures

| Artifact | Lines / size | What it pins |
| --- | --- | --- |
| `compatibility_matrix_test.go` | contract tests | `TestCompatibilityMatrix*` runs old/new CLI/daemon/worker wire contracts, legacy endpoints, capability negotiation/refusal, state/backup fixtures, and `testdata/compatibility/expected-outcomes.json` + `testdata/migrations/*`; no real old binaries started (pre-framework releases predate isolation flags). |
| `testdata/compatibility/release-v0.3.30.json`, `release-v0.3.31.json` | pinned fixtures | Fixed baseline format/version/tag/versionNumber/commit/releaseUrl and per-platform asset/checksumAsset/sha256 for linux/darwin amd64/arm64. |
| `testdata/compatibility/release-v0.3.64.json` ... `release-v0.3.70.json` | pinned fixtures | Additional pinned release fixtures available to moving selection; no observed full-matrix result checked in for these at this HEAD. |
| `testdata/compatibility/expected-outcomes.json` | contract-fixture matrix | Expected outcomes for contract-fixture lane consumed by Go tests, not by `compat-matrix.sh`. |
| `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json` | observed result | `sandman-binary-matrix-observation` v1: provenance, pinned digests, activeJobImage/available, summary 43/33/8/2/0, per-case outcomes and timing observations; documentation evidence, not a harness input. |
| `scripts/compat-matrix-test.sh` | 1,905 | Runs selector and report self-tests first; generates fake Python stub binaries for v0.3.30/v0.3.31, fake fixtures and `file://` assets, stub `docker`; runs full 43-case matrix into retained work dir and asserts result/lifecycle/schema/step/metrics/summary, all 43 case IDs/outcomes/beads, archive/state files, 10 daemons/7 workers/2 assets, isolation block, Docker image and availability; then cache-hit re-verification with `--prepare-only` and tampered asset rejection (non-zero, fail JSON, asset error contains `sha256 mismatch`). |
| `scripts/compat-matrix-select-test.sh` | 642 | Tests release discovery ordering/filtering, five moving scenarios + fixed baseline, support window, roles/case groups/required releases/backup releases/historical fixtures, explicit overrides and limitations, tags source no-assets limitation, fail-closed missing/malformed/no-published metadata, usage exits 2, quick `releases`/`select`, harness `--print-selection` fixed/manual/moving plans, blocked/retarget/conflict errors, and `--prepare-only` end-to-end result schema with `bead` still intact. |
| `scripts/compat-verified-combinations-test.sh` | 960 | Tests report generation/shape/summary, strict validation (missing/failed/manual/window/bad image/inactive jobs/invalid JSON/blocked selection/tag mismatch), baseline optional vs required, check-result pass/fail, summary missing/failed/absent, release staging helper (staged file:// assets, metadata, fixture/tamper/checksum/non-empty failures), selector/harness integration against staged base, and workflow/release-note wiring assertions. |
| `scripts/release-notes-test.sh` | — | Covers user-facing verified-combinations/qualification rendering via fixture reports. |

## 5. Shell behavior and exit codes to preserve

### 5.1 `scripts/compat-matrix.sh`

| Behavior | Current contract |
| --- | --- |
| Shell mode | `set -euo pipefail`; unset variables are errors; pipeline failures propagate except inside explicit `||` capture paths (`case_step` runs commands with `|| rc=$?` and returns 0). |
| Usage/help | `--help`/`-h` prints usage to **stderr**, exits 0 (tests assert flags appear in stderr output). `usage` is not printed on errors except `(try --help)`. |
| Argument errors | Missing value, unknown flag, invalid scenario/source/tag/platform/startup timeout, conflicting flags, retargeted fixed baseline, missing fixture, invalid work dir, or missing required tool call `fail` -> stderr `compat-matrix: ERROR: ...`, exit 1. `usage`/help exit 0. |
| Selection errors | Selector missing/non-portable/missing Python -> `fail` exit 1; selector returns non-zero -> its stderr is logged and harness exits 1 before workspace creation (no result JSON for selection failure). `--print-selection` prints plan JSON to stdout and exits 0 before download/work dir; fixed/manual plan uses bash emitter, moving plan uses selector output. |
| Acquisition failure | `record_asset` writes failed asset fragment; `fail_lifecycle` logs error, calls `write_results "fail" ...`, exits 1; EXIT trap cleans workers/daemons (none started yet) and temp work dir. No daemons start after failed fixture/download/checksum. |
| Prepare-only | `--prepare-only` after both assets verified writes pass JSON with zero cases and exits 0; never starts daemons or probes Docker; work dir retention rules apply. |
| Case capture | `case_step` records command, stdout, stderr, rc and sets `STEP_RC`; command failures do not abort. Non-`case_step` setup commands are subject to `set -e` and may exit without writing result JSON (risk to note; not changed by split unless explicitly scoped). |
| Lifecycle errors | Daemon port allocation/startup/version mismatch/worker port allocation calls `fail_lifecycle`, writes fail JSON with lifecycle fragments up to failure, exits 1. |
| Mismatch vs expected failure | A case with expected `fail` and matched refusal is a successful matrix case. Any `matched: false` increments `COUNT_MISMATCH`, logs mismatch; finalize writes status `fail`, exits 1. Unsupported matched cases do not fail the harness locally, but strict qualification rejects them/preconditions as described. |
| Success | All cases matched: writes status `pass`, logs summary to stderr (`OK (N cases: P pass, F expected-fail, U unsupported; 0 mismatches)`), exits 0. |
| Output paths | Result file default `$PWD/compat-matrix-results.json`; `--results -` sends JSON only to stdout (progress still stderr); otherwise writes atomically-ish via `$WORK/results/final.json` then `cp` to target after `mkdir -p`. Parent of target must be creatable. |
| Work cleanup | EXIT trap always runs; explicit `--work-dir` sets/keeps work dir; `--keep-work` keeps auto dir; otherwise auto dir removed after result copy. No trap for INT/TERM beyond EXIT hook. |
| Environment hygiene | All daemon/worker/CLI subprocesses use `env -u` for the eight `SANDMAN_*` variables listed in section 3.3; isolated HOME/TMPDIR; loopback addresses and dynamic ports; no mDNS; no live state or default port 4242. |
| Required tools | `curl awk sed grep tr wc`, plus `sha256sum` or `shasum`; moving selection requires `python3` and executable selector. Python fallback paths exist for ports, timings, host drain, metadata bump, job JSON parsing; host field extraction fallback is not functionally implemented (return 1), so Python 3 is effectively required for full cases. `timeout`/`gtimeout` optional for `run_bounded`; without either, bounded refusal command runs unbounded (risk if previous binary hangs). |

### 5.2 Helper script exits

- `compat-matrix-select.sh`: 0 selected/releases/help; 1 blocked selection,
  discovery failure, incomplete/unsupported release set (blocked JSON is still
  printed to stdout and error to stderr); 2 usage error or missing Python.
  Never writes files except temp copy for `--releases-file -` (removed on exit).
- `compat-verified-combinations.sh`: 0 pass/help/generate non-strict pass;
  1 validation/report failure or strict generated failure; 2 usage/load/runtime
  errors. Reports/generation default output `compat-verified-combinations.json`
  or `--output -` stdout.
- `compat-release-stage.sh`: 0 pass/help; 1 fail-closed staging/checksum/fixture
  failure; 2 usage/Python missing. Output directory must be new/empty? It
  rejects non-empty as documented/tested.

## 6. Compatibility guarantees to preserve

Every extraction batch must preserve these observable contracts:

1. **Double artifact verification and fail-closed acquisition.** Fixture format/
   version/tag/versionNumber/platform SHA validation, published checksum format/
   label validation, computed digest equality against both published `.sha256`
   and pinned fixture, cache reverification, atomic download/rename, executable
   bit, and stop-before-daemon behavior on any failure.
2. **Fixed baseline immutability and offline selection.** Default/manual no-flag
   behavior resolves `fixed-historical-regression-pair` `v0.3.30 -> v0.3.31`,
   `mode`/`source` `fixed-baseline`, `supportWindow: null`, baseline id
   `fixed-baseline-v0.3.30-v0.3.31`; retargeting/conflicting flags fail; fixed
   selection never reads release metadata/network and validates fixtures offline.
3. **Moving selection fail-closed contract.** Selector only selects published
   non-draft/non-prerelease releases; resolves `{N,N-1,N-2}` and scenario roles;
   requires pinned fixtures, platform asset SHA, asset/checksum metadata when
   available from releases metadata, isolation support (unless fixed baseline);
   emits blocked JSON + exit 1 rather than silently dropping releases; explicit
   overrides remain labeled `explicit-manual` and are rejected as qualification
   evidence by strict report validation.
4. **Isolation invariants.** Private 0700 work dir; all state/logs/backups/
   restore drills under it; no live state/default port 4242; loopback only; no
   mDNS; process runner; retention disabled; stripped `SANDMAN_*`; isolated HOME/
   TMPDIR; dynamic unique ports for daemons and workers; exact daemon version
   match before cases; worker control/advertise on loopback with 3s shutdown
   grace.
5. **Lifecycle/cleanup invariants.** Workers then daemons terminated and waited
   on at EXIT; replacement workers deregister; auto work dir removed unless
   retained; explicit work dir retained; lifecycle fragments accurately record
   what was started/observed and failure reason/log tails.
6. **Case/outcome contract.** All existing 43 case IDs, case-group dimensions,
   `from`/`to`/expected/outcome semantics, step ordering, refusal wording and
   no-mutation assertions (promotion override apply, protocol/major 426 before
   registry mutation, newer-registry refusal before serving with unchanged
   bytes/no journal), active-job pass/unsupported conditional behavior, exact
   output comparisons, and timing observation keys. Expected failure is a
   matched success, never a silent pass; unsafe success is mismatch/fail.
7. **Result JSON schema compatibility.** Format `sandman-binary-compatibility-results`
   version 1, all top-level and lifecycle field names/shapes, per-case `bead`
   field until atomic schema v2 migration, additive selection metadata,
   `activeJobsAvailable`/reason, sanitized/truncated outputs (4096 bytes),
   metrics only non-negative ints, summary counts, `--results -` stdout purity,
   and result retention/copy behavior. Do not add fields that break strict
   consumers or remove v1 fields before coordinated v2 migration.
8. **Strict qualification semantics.** Keep harness-local unsupported outcomes
   distinct from strict `check-result`/report requirements (`activeJobsAvailable:
   true`, non-empty `summary.total`, matched==total, status pass, moving mode/
   window/pair fields, required scenarios/baseline present). Workflows have no
   retries/continue-on-error; failures remain visible and block release.
9. **Deterministic offline testability.** All harness behavior must remain
   exercisable with fake `file://` assets, stub binaries, stub Docker, and mock
   metadata, with no network/Docker requirement; selector/report/staging
   helpers remain offline-testable and workflow wiring assertions stay valid.
10. **No accidental scope expansion.** The harness remains an execution/evidence
    harness: it does not mutate live state, does not manage Docker containers
    directly beyond image presence/precondition + image declaration in pipeline
    specs, and does not become a qualification report generator (that stays in
    `compat-verified-combinations.sh` and workflows).
11. **Documentation/test anchors.** Existing docs references to script/flag/
    result/case names
    ([compatibility-binary-matrix.md](../contributing/compatibility-binary-matrix.md),
    [compatibility-support-policy.md](../contributing/compatibility-support-policy.md),
    [qualification evidence](../contributing/qualification-evidence.md)) and
    `compat-matrix-test.sh` assertions must either keep working unchanged or be
    updated atomically with a deliberate contract change.

## 7. Proposed incremental component split

The safest target is still shell, because the harness depends on preserving
`set -euo pipefail`/`case_step` capture, environment passing, and bash process
control semantics. Extract **sourced shell libraries** under
`scripts/lib/compat/` behind a thin `scripts/compat-matrix.sh` first; avoid
turning every helper into a subprocess (startup/JSON/process semantics and
self-test runtime). Keep public CLI, output JSON, and existing helper scripts
unchanged in every behavior-preserving batch.

### 7.1 Target components

| Target file | Owns (from current lines) | Must not own | Test seam |
| --- | --- | --- | --- |
| `scripts/compat-matrix.sh` (thin CLI) | Header/usage/flags/defaults (`1-231`), selection orchestration (`254-425`), main flow/ordering (`1447-1495`, scenario calls in order, `2748-2755`), single EXIT trap registration | Case bodies, JSON fragment construction, process/port/HTTP helper implementations | CLI/help/arg/exit/prepare-only/print-selection; full end-to-end unchanged |
| `scripts/lib/compat/common.sh` | `log`, `fail`, common tool/SHA checks, `clean_cli_env`, `run_bounded`, JSON scalar helpers (`67-68`, `414-425`, `508-542`, `888-893`, `1100-1110`) | Domain state or mutation of results | Shell `-n`, JSON escaping/truncation unit probes via stub harness |
| `scripts/lib/compat/results.sh` | Case context/step/metric capture (`827-893`), assertion value/matcher helpers (`1270-1273`, `1437-1445`), `record_case_result`, `case_finish`, `write_results`, result fragment arrays/counters/initial state (`445-477`, `1275-1435`) | Acquiring assets, process lifecycle, scenario logic | Result schema/exit/mismatch/truncation tests; compare self-test output contract |
| `scripts/lib/compat/artifacts.sh` | Fixture readers (`233-253`), `record_asset`, `fail_lifecycle` handoff, `download_file`, `acquire_release` (`544-681`), acquire orchestration helper | Daemon/worker/case work | `--prepare-only` fixed/moving, cache hit/miss, tampered checksum/asset/fixture, missing fixture, URL/file:// downloads |
| `scripts/lib/compat/environment.sh` | Workspace creation/cleanup (`427-506`), port allocator (`685-747`), daemon lifecycle (`749-825`), worker lifecycle/host/HTTP/job polling (`895-1257`), `detect_active_jobs`/`active_job_precondition`, metadata bump, JSON host/job parsers | Scenario assertions/expected outcomes | Process/port/isolation/cleanup/version-mismatch tests using tiny shell/Python stub processes; full self-test lifecycle assertions |
| `scripts/lib/compat/scenarios/cli-daemon.sh` | Sections `1497-1901` (prev CLI->current, current CLI->previous), shared CLI/daemon helpers | Worker/rolling/backup cases | Case inventory + exact expected outcome tests; existing self-test + CLI group fixtures |
| `scripts/lib/compat/scenarios/workers.sh` | Sections `1903-2170` (prev worker->current, current worker->prev, protocol/major refusals) | Rolling fleet multi-worker lifecycle | Worker registration/refusal/execution tests; existing self-test |
| `scripts/lib/compat/scenarios/rolling.sh` | Section `2172-2464` (mixed fleet lifecycle and shared rolling fixtures) | Generic daemon/worker primitives (calls environment) | Rolling registration/drain/cancel/convergence/accounting tests; Docker-absent unsupported path; full self-test |
| `scripts/lib/compat/scenarios/state-backup.sh` | Section `2466-2601` (upgrade state/backup/restore/execute) | Rollback-specific current-state cases | Upgrade state/backup drill tests; move/stops daemons explicitly via environment API |
| `scripts/lib/compat/scenarios/rollback.sh` | Section `2603-2746` (pre-upgrade backup rollback, current-state read-compatible rollback, newer-registry refusal) | Shared fixture creation from state-backup unless passed explicitly | Rollback/refusal/no-mutation tests; synthetic metadata fixture |
| `scripts/lib/compat/scenario-policy.sh` (new, later batch) | Scenario -> case-group/required-case mapping, capability/version predicates, selection plan consumption (`caseGroups`, `backupReleases`, `historicalFixtureReleases`), per-scenario setup/teardown requirements | Executing individual assertions | Moving-scenario matrix tests across fixture pairs with different capabilities; selection-plan integration tests |

Suggested internal interfaces: explicit context variables (or readonly-ish
references) for `WORK`, `PREV_BIN`, `CURR_BIN`, `PREV_ADDR`, `CURR_ADDR`,
`ACTIVE_JOBS_AVAILABLE`, etc.; functions return 0/1 status and write captured
results through the existing `case_step`/`case_finish` API; no library calls
`exit`; lifecycle failures return to a single orchestrator handler that writes
fail JSON and exits 1. Keep `cleanup` installed exactly once in the
orchestrator, with libraries exposing stop functions only.

### 7.2 Incremental batch order

| Batch | Change | Why this order | Entry/exit criteria |
| --- | --- | --- | --- |
| **0. Characterization lock (no split)** | Record current fixed-pair self-test behavior; optionally add focused micro-tests for artifact/cache/selection/result primitives that do not change runtime behavior. | Prevents silent contract drift; full self-test is long (~5m43 recorded) so fast targeted checks are needed per batch. | Existing self-test/selector/report tests pass unchanged; golden checks cover 43 case IDs/outcomes, assets/daemons/workers, schema, cache/tamper. |
| **1. Common + result primitives** | Extract `common.sh` (`log`, `fail`, JSON helpers, env stripper, bounded runner) and `results.sh` (case context, `case_step`, metrics, assertion helpers, fragment recorders, `write_results`) from `:67-68`, `:445-506` init portion, `:508-542`, `:827-893`, `:1270-1273`, `:1275-1445`. Orchestrator sources them and initializes state before use. | Lowest behavioral surface; every later component depends on step capture/result fragments; allows fast schema/exit tests. | `bash -n`; offline selftest result JSON byte-shape/fields and exit codes unchanged; truncation escaping/mismatch tests unchanged; selector tests unchanged; no function exits except `fail` (justified) and finalize. |
| **2. Artifact retrieval** | Extract `artifacts.sh` (`fixture_expected_sha`, `fixture_version_number`, `record_asset`, `fail_lifecycle`, `download_file`, `acquire_release`, maybe `sha256_file` selection) from `:233-253`, `:544-681`, `:414-425`. Orchestrator keeps prepare-only/final exit. | Near-pure seam with strong existing `--prepare-only`/cache/tamper tests; isolates network/download/checksum logic for later moving-window work. | `--prepare-only` fixed/moving plan results unchanged; cache hit/miss fields; tampered asset/checksum/fixture failures produce same failed asset record + status fail + exit 1; no daemon started. |
| **3. Environment/process lifecycle** | Extract `environment.sh` workspace/cleanup, ports, daemon/worker lifecycle, HTTP/host/job polling, active-job detection, metadata bump, `run_cli_step`/`run_local_step` from `:427-506`, `:685-1257`, `:1472-1481` (except payload/case ordering), keeping one orchestrator EXIT trap and explicit globals. | Generic runtime used by all scenario groups; moving it before cases lets scenario files depend on a stable environment API. | Isolation/state/port/version/log lifecycle fragments unchanged; 10 daemons/7 workers/ports not 4242; cleanup removes auto dir, retains explicit/keep-work; Docker absent records precondition unsupported and no container command; version mismatch/port failure writes fail JSON exit 1. |
| **4. Scenario module extraction, behavior-preserving** | Move case blocks into `scenarios/{cli-daemon,workers,rolling,state-backup,rollback}.sh` in current order; extract shared payload setup near their consumers but keep cross-case shared daemons/backups/addresses explicitly passed through orchestrator-owned fixture context (e.g., rolling daemon + worker lifecycle, upgrade/rollback artifacts). | Largest code movement; doing it after primitives means cases only call stable helpers. Preserve current order and shared lifetimes first; do not filter/toggle scenarios in this batch. | All 43 IDs/order/expected outcomes/dimensions/bead values/detail patterns unchanged; `lifecycle.daemons/workers` counts and shared daemon state unchanged; missing Docker path matches; full self-test and contract tests pass. |
| **5. Scenario policy and pair predicates (behavior change)** | Consume selector `caseGroups`/`requiredReleases`/`backupReleases`/`historicalFixtureReleases` (or a unified scenario policy module); run only required groups per scenario (or explicitly document a superset policy); replace hardcoded fixed-pair regex/version/protocol/metadata assumptions with capability/version predicates per [pair-dependent expectations](../contributing/compatibility-support-policy.md); resolve missing historical-backup fixture coverage or explicitly record its unsupported/contract-fixture boundary; decide whether to keep/route duplicate bash fixed-plan emitter through selector. | These change result totals/coverage and can invalidate tests/CI; must be reviewed as behavior, not refactor. Doing after module split makes predicates localized. | New moving-scenario tests over at least two fake asset pairs with different capabilities (e.g. v0.3.62/63 and a pair supporting overrides/capabilities), expectations derived from tags; fixed baseline 43-case result unchanged; selector plan/result/report integration updated atomically; docs/case tables and qualification evidence updated in separate approved doc change. |
| **6. Schema v2 / `bead` migration (separate atomic change)** | Replace `bead` with `caseGroup`/`matrixGroup` in emitter, self-test allowed sets/fixtures, observation schema, docs, allowlist, and policy exception per [support policy section 5.2](../contributing/compatibility-support-policy.md) and [naming policy](../naming-and-archive-policy.md). | Breaking result contract; should not ride on extraction batches. | Version 2 result format validation and observation fixture updated atomically; v1 rejected/migrated per policy; all gates pass. |

Batches 1-4 are mechanical/behavior-preserving; batch 5 is the substantive
moving-scenario correctness work; batch 6 is a separate product evidence schema
migration. Do not combine batches 4-6.

### 7.3 Suggested first-batch mechanics (minimal-risk pattern)

- Keep `scripts/compat-matrix.sh` as the only executable entry point and only
  script that sets `trap cleanup EXIT`; source libraries with
  `source "$repo_root/scripts/lib/compat/..."` after `repo_root` is known.
- Preserve `set -euo pipefail` in the orchestrator; libraries must not toggle
  it or define their own traps. Avoid top-level commands in libraries that
  depend on variables not yet initialized.
- Keep result/output functions operating on existing global bash arrays until
  scenario modules are stable; introduce context passing in a later refactor
  only if tests prove no field/order drift.
- Keep each batch independently revertible and run the focused tests plus the
  existing offline self-tests; no production behavior flags or compatibility
  shims are needed if old functions are removed from the monolith as they move.

## 8. Risks and mitigations

| Risk | Impact | Mitigation |
| --- | --- | --- |
| Shell sourcing changes `set -e`/`pipefail`, trap, or `exit` behavior | Harness aborts early or swallows failures; cleanup skipped; no result JSON | Single orchestrator keeps mode/trap/finalize; libraries return statuses and never `exit` except common `fail`; `bash -n` + lifecycle failure/cleanup tests; preserve `case_step` `|| rc=$?` capture. |
| Hidden global-variable/array coupling between helpers and cases | Moving functions/cases breaks unbound refs under `set -u` or fragments silently missing | Inventory globals (`WORK`, `*_PIDS`, `*_FILES`, `*_INDEX`, `*_BY_INSTANCE`, case metrics, `PREV_*`/`CURR_*`, payload paths); initialize before any function call; add contract test for unset-under-strict mode and exact fragment counts. |
| Cross-case shared fixtures/order (rolling, upgrade, rollback) | Splitting cases into files can reorder/duplicate daemon starts or isolate cases that rely on prior state; result counts change | Keep current call order and shared fixture setup explicit in orchestrator/context; do not parallelize cases; assert exact 10 daemons/7 workers/43 cases and archive/state files in self-test. |
| Pair-dependent assumptions in moving scenarios | Moving run against newly selected N/N-1/N-2 produces mismatches or false passes despite selection success | Move hardcoded regex/literal versions/metadata into predicates in batch 5; add fixture-pair tests with capability differences; keep fixed baseline expectations untouched. |
| Scenario filtering changes totals/CI contract | Strict `check-result` rejects zero total; workflows/report expect each scenario result; docs/observed fixture cite 43 cases | Implement filtering only in batch 5 with explicit required-case inventory; update per-scenario expected totals/tests and docs; baseline stays 43; run report/workflow self-tests. |
| Active-job/Docker contract confusion | Harness records unsupported and exits 0 locally while qualification expects execution; moving code may drop `activeJobsAvailable`/reason or precondition step | Preserve `detect_active_jobs` + `active_job_precondition` + conditional expected outcome; test Docker-absent path locally and strict `check-result` rejection; keep workflow preflight unchanged. |
| Result schema/escaping drift | Breaks `compat-matrix-test.sh`, observed fixture, `compat-verified-combinations.sh`, release notes, docs | Treat schema/JSON escaping/truncation as golden contract; compare parsed JSON and exact field/value invariants; don't alter `bead`/v1 until batch 6; keep stdout pure for `--results -`. |
| Artifact fail-path ordering / workspace not initialized | `fail_lifecycle` calls `write_results` or fragment arrays before state exists, causing `set -u` error and losing failure JSON | Keep workspace/result initialization before selection acquisition; test fixture/download/checksum failures at each point; preserve single `RESULTS_WRITTEN` guard and cleanup. |
| Cleanup regression/orphaned daemons/workers | Ports/work dirs leak, subsequent runs collide, test hangs | Preserve EXIT trap and TERM->wait->KILL sequence; use unique ports/work dirs; test explicit/missing/empty work-dir validation and cleanup with fake processes; keep `--work-dir` retention semantics. |
| Runtime regression from too many subprocesses/libraries | Deterministic gate timeout (10m CI self-test, 20m matrix step) worsens from ~5m43 baseline | Use sourced shell libraries, not per-case subprocess wrappers; avoid extra Python/awk invocations in hot loops; measure focused tests and self-test wall time before/after each batch. |
| Selector duplication drift (bash fixed plan vs selector) | `--print-selection` output differs by path, moving/fixed metadata fields diverge | Keep current output contract tests; in batch 5 unify selection path or add equivalence tests for all modes (including blocked and overrides). |
| `python3` optional fallback assumptions | Extraction assumes Python or removes fallbacks; fixed-baseline hosts without Python fail | Preserve current tool requirements/fallbacks unless explicitly changing prerequisite; add missing-tool test for selection and prepare-only; make host extraction prerequisite explicit in docs if chosen. |
| Historical backup coverage gap | `historical-backup-to-current` passes selection/report without exercising historical fixtures or all backup releases | Track as known gap outside mechanical split; address in batch 5 with fake migration/backup fixtures or record explicitly unsupported per scenario contract and update docs. |
| `run_bounded` absent timeout binary | Refusal case can hang if previous binary hangs and neither `timeout` nor `gtimeout` exists | Preserve `run_bounded`; test absence behavior or explicitly require timeout in qualification; ensure timeout exit 124 remains distinguished from refusal non-zero. |

## 9. Test plan and verification

### 9.1 Tests per batch

- **Every script batch:** `bash -n` on `scripts/compat-matrix.sh` and new
  `scripts/lib/compat/**/*.sh`; existing `scripts/compat-matrix-select-test.sh`,
  `scripts/compat-verified-combinations-test.sh`, and
  `scripts/compat-matrix-test.sh`; no code/test changes are expected to require
  full `./conformance`.
- **Batch 1 (common/results):** focused shell harness feeding controlled step
  outputs and commands to verify `case_step` exit-code capture, JSON escaping of
  quotes/backslashes/tabs/control/non-ASCII, 4096-byte truncation flags,
  mismatch vs matched expected-fail, summary counters, `--results -` stdout-only,
  fail vs pass exit codes; plus saved JSON shape from fixed self-test.
- **Batch 2 (artifacts):** offline `file://` fixture tests for missing fixture,
  wrong format/version/tag/versionNumber, platform absent, malformed checksum,
  label mismatch, published-checksum mismatch, fixture mismatch, cache hit
  reverification, cache tamper rejection, download failure, successful
  `--prepare-only` fixed and moving plans; assert failed asset fragment/error
  and exit 1 with no daemon start.
- **Batch 3 (environment/process):** focused fake binary/process tests for port
  uniqueness/4242 avoidance, daemon readiness timeout and version mismatch,
  env stripping (`SANDMAN_*` absent), per-instance HOME/TMPDIR/log/state paths,
  `--work-dir` non-empty rejection/retention, auto cleanup vs `--keep-work`,
  worker launch/stop/register-wait, Docker absent/allowed precondition and
  `activeJobsAvailable`/reason, `run_bounded` timeout behavior if tool available;
  full self-test lifecycle counts and isolation block.
- **Batch 4 (scenario modules):** existing full 43-case self-test assertions
  unchanged; add/retain case inventory assertion (IDs, order, expected outcomes,
  dimensions, bead values), shared daemon/worker fixture assertions, backup/
  state existence, refusal evidence needles, metrics keys; ensure Docker-absent
  path still records unsupported active cases and convergence case passes.
- **Batch 5 (scenario policy):** new offline fixture-pair matrix tests (at least
  two pairs with different features, e.g. overrides/capabilities present vs
  absent, and differing metadata family versions) proving selection drives case
  groups and capability predicates; test `historical-backup-to-current` backup
  release handling/unsupported boundary; update
  `compat-matrix-select-test.sh`/`compat-matrix-test.sh` expected counts,
  `compat-verified-combinations-test.sh`, workflow config assertions, and docs
  observations atomically.
- **Batch 6 (schema v2):** atomic emitter + self-test + observation fixture +
  allowlist/policy tests; reject v1 as moving qualification evidence per policy;
  update `compat-verified-combinations.sh` version handling and docs links.

### 9.2 Verification for this report

This report is analysis-only; the only checks required and run here are the
documentation guard and Markdown link/anchor verification:

- `scripts/check-markdown-links.sh --root .`: **OK** (scanned 177 Markdown
  files, 4,350 internal links, 553 heading anchors)
- `scripts/check-lifecycle-docs-policy.sh --static-only`: **OK** (internal
  link/anchor guard; terminology guard scanned 187 documents and 498 non-test
  Go product files with 28 allowlist rules; Go sync guards skipped as
  requested)

No Go tests, Docker, network downloads, or `./conformance` were run. No
`__pycache__` or `.pyc` files were present in the worktree after the checks.
