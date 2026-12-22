# Operator experience metrics and baseline procedure

This document defines the operator experience metrics and
the deterministic baseline procedure ([`scripts/operator-experience-baseline.sh`](../../scripts/operator-experience-baseline.sh)).
It complements [`qualification-levels.md`](qualification-levels.md) and
[`quickstart.md`](../getting-started/quickstart.md): operator experience measurements are the
evidence input for L5 (clean-environment operator qualified) in the
qualification ladder.

The goal is to measure what can be measured deterministically in an isolated
sandbox, while stating plainly which operator steps require a human,
stopwatch, Docker, a real worker fleet, or external infrastructure.

## Metric definitions

All metrics have two primary values:

- **`wall_ms`**: elapsed wall-clock milliseconds for the measured operator
  command sequence, measured with the sandbox clock. It is a single sample,
  not a distribution.
- **`command_count`**: number of `sandman` CLI invocations in the measured
  path. Setup, polling, and teardown commands are excluded. The exact command
  templates are recorded in the JSON result.

"Operator commands" means CLI invocations an operator would type or script;
raw HTTP calls, file edits, and harness polling are not counted.

### 1. Time-to-first-run

**Question:** how long and how many commands from an empty directory to a
successfully executed sample pipeline in an isolated local environment?

Measured sequence (3 commands):

1. `sandman init python-etl python-etl-demo` (offline scaffold)
2. `sandman validate sandman.yaml` (offline validation)
3. `sandman dev --once --runner process --port 0 --json`

The result breaks the time into `offline_init_validate` (2 commands) and
`local_dev_once` (1 command). Verification requires `init` to create
`sandman.yaml`, `validate` to exit `0`, the dev summary `job.state` to be
`success`, and `cleanup.daemonStopped` / `cleanup.workerStopped` to be true.

Deterministic-environment adaptation: the generated `python-etl` template
declares `placement: cpu`. The baseline removes that single line as test
setup so the local daemon's process backend executes the template's
standard-library Python transform without Docker or a container image pull.
The full Docker/container quickstart is covered by
`TestWorkflowE2EEmptyDirToDistributedPipeline` (which asserts the 600-second
ceiling and logs per-phase durations) and by the manual procedure below.
Build/install time and first-time image pull are outside this metric.

### 2. Queue diagnosis

**Question:** how long and how many commands to identify which job is queued
and why it is waiting?

Measured sequence (2 commands) from a state with one running job holding the
pipeline slot (`qpipe`, parallelism 1) and one queued job for the same
pipeline:

1. `sandman job list --state queued --json`
2. `sandman explain pipeline qpipe --json`

Verification requires exactly one queued `qpipe` job in the first result, the
pipeline explain `queuedJobs` list to contain that queued job and the
`runningJobs` list to contain the running blocker, and `waitingReasons` or
queued-job `blockers` to explain why the job is waiting.

Setup uses an artificial 30-second sleeping job to hold the pipeline slot;
setup commands and the sleep itself are excluded from `wall_ms` and command
counts. Diagnosis is measured through JSON output, not human reading or
dashboard interaction.

### 3. Failed datum identification

**Question:** how long and how many commands to find the failed job's failed
datum and its input file?

Measured sequence (2 commands) from a failed job `fpipe` whose input has
three files (`a.txt`, `b.txt`, `c.txt`) and fails only on the datum containing
`BAD-C`:

1. `sandman job list --state failure --json`
2. `sandman datum list <failed-job-id> --json`

Verification requires the failure list to contain the `fpipe` job, exactly
one datum to be in state `failed`, and the failed datum's input files to
include `c.txt`. The scenario measures identification, not transform
debugging, log reading, or repair.

### 4. Recovery

**Question:** how long and how many commands to recover a stale-head open
commit to a finished head?

Setup creates an open commit based on a branch head and then advances the
branch head with another commit. Measured sequence (2 commands):

1. `sandman commit finish <open-commit-id>` (expected nonzero stale-head
   refusal with actionable diagnostic naming the stale branch head)
2. `sandman commit recover <open-commit-id> --expect <moved-head> --json`

Verification requires the `finish` attempt to fail and emit the stale-head
diagnostic, and the `recover` result to report `rebased: true`, a finished
commit, and preservation of the original commit id. The branch head is
verified to be the recovered commit.

This metric covers stale-head commit recovery only. Daemon crash/restart,
transaction crash recovery, failed datum restart, and service recovery have
dedicated tests and are not measured by this timing scenario.

### 5. Promotion

**Question:** how long and how many commands to preview, apply, and verify a
guarded dataset promotion?

Measured sequence (3 commands) from a same-repository `staging` source and
`production` destination:

1. `sandman promote plan promo@staging --to promo@production --json`
2. `sandman promote apply promo@staging --to promo@production --expect-head <destination-head> --expect-plan <plan-hash> --idempotency-key operator-baseline-promotion --json`
3. `sandman branch inspect promo production`

Verification requires the plan to be applyable with the expected destination
head, the apply result status to be `completed` with `branchMoved: true`, and
the inspected destination head to equal the apply result revision. The
setup commits and branch creation are excluded. Blocked validation,
override, rollback, idempotent retry, and downstream job execution have
separate tests and are not timed here.

### 6. Restore

**Question:** how long and how many commands to create a backup, verify it,
and run the safe isolated restore drill?

Measured sequence (3 commands):

1. `sandman backup <archive>`
2. `sandman backup verify <archive>`
3. `sandman backup restore-drill <archive> --json`

Verification requires the archive to be created, `backup verify` to print the
`verified ...` summary, and the restore drill result to report
`status: success`, `stateInventoryOk: true`, no `invalidRecords`, and
`restoredFiles == fileCount`.

The restore drill extracts into an isolated temporary directory and validates
critical records; it never touches live state. The archive is built from the
sandbox daemon's state after the preceding scenarios, so restore timing
depends on the small sandbox state, not on a production-sized dataset. The
live restore procedure (stop daemon, extract into the state directory, start
daemon, check health) and off-host archive copy remain manual/stopwatch
steps documented in [`runbook-operations.md`](../operations/runbook-operations.md).

### 7. Command counts

Command counts are reported per metric and summed under
`command_counts.total` / `command_counts.by_metric`. The deterministic path
currently totals **15** operator CLI invocations:

| Metric | Command count | Commands |
|---|---:|---|
| `time_to_first_run` | 3 | init, validate, dev --once |
| `queue_diagnosis` | 2 | job list queued, explain pipeline |
| `failed_datum_identification` | 2 | job list failure, datum list |
| `recovery` | 2 | commit finish (stale refusal), commit recover |
| `promotion` | 3 | promote plan, promote apply, branch inspect |
| `restore` | 3 | backup, backup verify, backup restore-drill |

Setup, polling, teardown, and shell utilities are excluded from this count.

## Isolation and safety guarantees

`scripts/operator-experience-baseline.sh` never touches a live daemon, fleet
registry, operator context file, or state directory:

- Every sandboxed process runs with a minimal environment built by
  `/usr/bin/env -i` (with `PATH`, temporary `HOME`, temporary `TMPDIR`,
  `LANG=C`, `TZ=UTC`). Inherited `SANDMAN_ADDR`, `SANDMAN_STATE`,
  `SANDMAN_AUTH_*`, `SANDMAN_WORKER_TOKEN`, and context variables cannot
  reach the sandbox.
- The baseline daemon is started only with `-state <sandbox>/state`,
  `-port <ephemeral>`, `-bind 127.0.0.1`, `-no-mdns`, and
  `-runner process`. It does not advertise or browse mDNS and does not use
  the default port or state directory.
- `sandman init`/`validate`/`dev` run in a temporary project directory under
  the sandbox, with `dev --port 0` selecting an ephemeral loopback port.
- The sandbox is removed on exit unless `--keep-sandbox` is passed.
  Without `--bin`, the script builds a temporary binary from the current tree
  into the sandbox; pass `--bin PATH` to measure a specific built binary.

If any scenario fails its verification assertions, the script exits nonzero
and does not write a misleading report.

## Baseline procedure

Prerequisites: Linux or macOS, `bash`, `python3`, and either a prebuilt
`sandman` binary (`--bin PATH`) or Go available to build a temporary binary.
For the default process-backend run, Docker is not required.

```sh
# Build a temporary binary from the current tree and emit JSON on stdout:
scripts/operator-experience-baseline.sh

# Measure a specific built binary and write the report:
scripts/operator-experience-baseline.sh --bin ./sandman --output /tmp/operator-baseline.json

# Keep the private sandbox for inspection/debugging:
scripts/operator-experience-baseline.sh --keep-sandbox
```

The report is one schemaVersion 1 JSON object with:

- `schemaVersion`, `kind` (`operator-experience-baseline`), `binaryVersion`;
- `measurement`: isolation/network/mDNS/runner/environment/clock/command
  conventions;
- `metrics[]`: one object per metric with `name`, `wall_ms`,
  `command_count`, normalized `commands[]`, and `verified` assertions;
- `command_counts`: `total` and `by_metric`;
- `limitations[]`: single-sample clock, process-backend substitution,
  artificial queue holder, and manual-only exclusions.

Prefer recording at least three runs on a clean qualification host and keeping
the raw JSON files with provenance (binary revision/version, host, OS,
filesystem, Go/Python versions, and whether `--bin` or a temporary build was
used), following the provenance style in
[`benchmark-history.md`](benchmark-history.md) and
[`benchmarks.md`](benchmarks.md). A three-sample isolated capture is checked
in at
[`testdata/qualification/clean-env-2026-12-21-cd3f1a2.json`](../../testdata/qualification/clean-env-2026-12-21-cd3f1a2.json)
with commit/worktree/binary/host/toolchain provenance and 15/15 operator
commands verified (summarized in
[`qualification-evidence.md`](qualification-evidence.md) E18). The registry
records L5 only for the workflows covered by that capture and their documented
runbook/stopwatch coverage; L6 remains unearned for every feature until a
feature-level release review/checklist signoff is recorded.

## Manual and stopwatch metrics

The following operator experience dimensions cannot be measured
deterministically by the sandbox script. They use a manual stopwatch or
review procedure and are explicitly excluded from the JSON result:

| Area | Why manual/stopwatch | Suggested procedure |
|---|---|---|
| Human discovery and reading time | Depends on operator familiarity and terminal/dashboard interaction; not reproducible. | Record screen/task start-to-comprehension time and command count in a separate manual run; note the operator and prior familiarity. |
| Full Docker/container quickstart | Container startup, image cache, and Docker daemon behavior are environment-dependent. | Use `TestWorkflowE2EEmptyDirToDistributedPipeline` as the deterministic offline harness (fake docker shim, 600s ceiling, per-phase log) and a separate real-Docker stopwatch run with the image pre-pulled and network disabled. |
| Interactive `init` prompt | PTY interaction and human selection time. | Exercise the prompt manually with a stopwatch; automated tests cover prompt behavior and exit codes. |
| Second distributed control plane and remote worker | Requires a second daemon/worker process and real network timing. | Follow the quickstart distributed steps in a clean temp environment; record phase times for context setup, plan/apply, remote job, logs/status checks. |
| Dashboard/web UI diagnosis | Browser rendering, layout reading, and visual attention time. | Perform the documented queue/failed-datum scenarios through the dashboard with a stopwatch; compare against the JSON CLI baseline. |
| Live fleet drain and rolling upgrade | Real Kubernetes scheduling, pod readiness, hook ConfigMap convergence, and drain waits dominate. | Use `scripts/rollout-rollback-drill.sh` for deterministic scripted drill evidence; record a separate maintenance-window stopwatch run on the live fleet, including excluded nodes. |
| Live restore (stop/extract/start/check) and off-host copy | Requires a real state directory and off-host transfer throughput. | Use `backup restore-drill` for deterministic safety evidence; for a real restore, record backup transfer time, extraction time, startup/check time, and any secret re-attachment on a non-production restored copy. The bounded same-host offline extract/startup/validation drill is recorded as E19 in [`qualification-evidence.md`](qualification-evidence.md); off-host transfer remains manual. |
| Live crash/restart recovery | Arbitrary process crashes, failed-state preservation, and real-state verification are operator-timed; deterministic crash fixtures cover boundaries in-process. | On a non-production state copy, interrupt the daemon mid-workload, preserve diagnostics, restart (or restore via `upgrade-recovery.md`), and stopwatch recovery before `check --json`, `check --deep --json`, and `doctor --json`. |
| Promotion rollback and downstream recompute/restore | Depends on production-sized branches, downstream evidence, and worker capacity; rollback semantics are covered by deterministic tests. | On a non-production repo copy, follow [`rollback-runbook.md`](../operations/rollback-runbook.md): `promote rollback --dry-run`, apply with reviewed pins, and stopwatch plan/apply verification of destination/downstream heads and audit output. |
| Multi-day sustained workload soak | Requires dedicated wall-clock time and host resource observation; bounded cycles cover harness semantics only. | Run `scripts/sustained-workload.sh` with `--cycles`, `--interval`, and `--duration` under a supervisor on a dedicated host; record revision/host, per-cycle timings, resource growth, failures, and resume runs. |
| External notifications/quota refusal under real load | Depends on external SMTP/webhook latency and real admission traffic. | Stopwatch a controlled test endpoint run; automated tests cover retry/redaction/quota semantics. |
| First-time install/build | Host toolchain and package-manager caching dominate. | Record build and install duration separately on a clean host; do not fold into time-to-first-run. |

## Integration and recording

- `scripts/check-qualification-registry.sh` is part of the bounded
  release-qualification gate set (`make check-qualification-registry`), and it
  is static/offline and fast.
- Keep `scripts/operator-experience-baseline.sh` as an opt-in qualification
  measurement command, not a per-PR timing gate: timings are single samples and
  should not fail ordinary CI on noisy runners.
- Record captured baseline JSON with sanitized provenance before raising any
  feature to L5 in [`qualification-registry.json`](../qualification-registry.json).
