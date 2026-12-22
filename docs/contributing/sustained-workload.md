# Sustained workload qualification harness

`scripts/sustained-workload.sh` runs a bounded, resumable multi-day workload
campaign against a real `sandman` binary in an isolated sandbox. Each cycle
exercises the durable control-plane paths that a long-running local deployment
depends on, records measured wall-clock durations, writes schema-versioned
checkpoint state, and produces a report that distinguishes failures,
unsupported operations, and missing evidence. It never contacts Kubernetes,
ArgoCD, production hosts, or external networks.

> **Execution status:** the multi-day campaign was **not** executed as part of
> this change. Only bounded smoke runs were executed locally (fresh one-cycle
> campaign and resume to two cycles, both measured below; plus the deterministic
> self-test covering duration-bound stop, error paths, and temporary-state
> cleanup). Treat a multi-day run as an operator qualification activity on a
> dedicated host.

## Requirements and binary selection

- Bash and `python3` (the script embeds its orchestration/JSON helper in
  Python and checks for `python3` before starting).
- An executable `sandman` binary. The harness never builds a binary itself.
- Linux/macOS-style local host with free loopback TCP ports and enough disk
  space for the isolated state directory, per-cycle repositories, and backup
  archives. No Docker, container runtime, cluster, or network access is
  required; the daemon runs with `-runner process`, `-bind 127.0.0.1`, and
  `-no-mdns`.

Binary lookup precedence:

1. `SANDMAN_BIN` (if set)
2. `SANDMAN_CLI` (if set)
3. `sandman` on `PATH`

If no executable binary is found, the harness exits nonzero with a clear
message naming `SANDMAN_BIN`/`SANDMAN_CLI` and `PATH`.

Every daemon and CLI invocation runs with a sanitized environment
(`PATH`, `HOME`, `TMPDIR`, `LANG=C`, `TZ=UTC`), where `HOME`/`TMPDIR` point
inside the campaign state directory. Inherited `SANDMAN_ADDR`,
`SANDMAN_AUTH_*`, and other user environment variables do not leak into the
sandbox.

## Options

```text
scripts/sustained-workload.sh \
  [--cycles N] [--interval DURATION] [--duration DURATION] \
  [--state-dir DIR] [--checkpoint FILE] [--resume] \
  [--report FILE] [--keep-state] [--help]
```

| Option | Meaning |
| --- | --- |
| `--cycles N` | Total cycle target for the campaign. Defaults to `1` on a new campaign, or to `0` (unbounded) when `--duration` is supplied without `--cycles`. `0` requires `--duration`. On resume this is the total target, not an additional count. |
| `--interval DURATION` | Delay between cycles as a Go-style duration (`0s`, `500ms`, `15m`, `72h`). Default `0s` on a new campaign. Sleep is capped by the remaining duration bound. |
| `--duration DURATION` | Bounded campaign wall-clock limit measured cumulatively from the checkpoint's `startedAt` timestamp (including across resumes). A value of `0s` stops before the first cycle. Both `--cycles` and `--duration` are bounds; whichever is reached first stops the campaign. |
| `--state-dir DIR` | Dedicated campaign state directory (created if missing, kept on exit). It holds `daemon/` (daemon state), `work/`, `backups/`, `home/`, `tmp/`, `logs/`, and by default `checkpoint.json` and `report.json`. Default: a temporary directory that is removed on exit unless `--keep-state` is set. Never point this at an existing live daemon state directory. |
| `--checkpoint FILE` | Checkpoint JSON path. Default: `<state-dir>/checkpoint.json`. `-` is rejected. |
| `--resume` | Load an existing checkpoint and continue it. Fails if the checkpoint is missing. Resuming with the same options on a completed campaign runs no new cycles and still writes a report. |
| `--report FILE` | Report JSON path. Default: `<state-dir>/report.json` when `--state-dir` is supplied, otherwise stdout (a temporary state directory is removed on exit, so its report is not left behind). Use `-` to write the report JSON to stdout explicitly. |
| `--keep-state` | Keep a temporary state directory instead of deleting it on exit (the path is printed to stderr). An explicit `--state-dir` is always kept. |
| `-h`, `--help` | Print usage and exit 0. |

Invalid durations, negative cycle counts, `--cycles 0` without `--duration`,
or an existing checkpoint without `--resume` fail without starting a daemon
or writing a report.

## What each cycle does

Each cycle uses deterministic per-cycle names (`swin<N>` input repository,
`swp<N>` pipeline/output repository) so cycles do not collide or deduplicate
each other's input datums:

1. **Jobs (`jobs`)** — creates (or reuses on retry) the input/output
   repositories, seeds `swp<N>@production` at a finished base commit, starts
   and finishes a new commit on `swin<N>@master` with a cycle-specific input
   file, creates a pipeline `swp<N>` with an explicit `quality` declaration
   (`minFiles: 2`, `requiredPaths: ["out.txt", "marker.txt"]`), waits for the
   downstream job, runs `flush commit`, verifies the job settles `success`,
   and verifies the published output files are readable with the expected
   marker.
2. **Quality (`quality`)** — re-reads the durable job record and verifies the
   pipeline's quality declaration and the job's quality summary: state
   `passed`, `passed: true`, and `reportAvailable: true`. It never treats a
   missing summary/report as success.
3. **Daemon restarts (`daemonRestarts`)** — stops the daemon gracefully,
   starts a fresh daemon on the same isolated state directory, and verifies
   the input branch head, output branch head, production branch head,
   pipeline definition/quality, durable job record, and published output file
   all survived the restart.
4. **Retention (`retention`)** — runs `retention plan --json` followed by
   `retention apply --yes --json`, validates schema version and required
   fields, and records plan/apply summaries. Apply is scoped to the sandbox
   state directory only.
5. **Backups (`backups`)** — runs `backup <state-dir>/backups/cycle-<N>-attempt-<A>.tar.gz`
   and `backup verify <archive>`, requiring a non-empty archive and a
   `verified ...` manifest line.
6. **Promotion (`promotion`)** — runs `promote plan swp<N>@master --to
   swp<N>@production --json`, checks the plan is applyable with the live
   production head and plan hash, runs `promote apply` with a per-cycle
   idempotency key and the reviewed pins, requires terminal status
   `completed`, and verifies `swp<N>@production` now points at the job's
   output commit.

A cycle is `succeeded` only when all six check groups pass. Any failed,
unsupported, or missing-evidence check stops the campaign after that cycle
(further cycles are not started). Checks that could not run because an
earlier prerequisite failed are recorded as `not_run`.

## Bounded and multi-day usage

Fast local smoke invocation (one cycle, no interval sleep):

```sh
SANDMAN_BIN=/path/to/sandman scripts/sustained-workload.sh \
  --state-dir /tmp/sandman-sw-smoke \
  --cycles 1 --interval 0s \
  --report /tmp/sandman-sw-smoke-report.json
```

Example multi-day campaign (not executed here): a 72-hour campaign with a
15-minute interval between cycles, bounded by both cycle target and wall
clock. The process must stay alive or be restarted later; if interrupted,
the checkpoint lets the next invocation continue without re-running completed
cycles:

```sh
SANDMAN_BIN=/opt/sandman/bin/sandman scripts/sustained-workload.sh \
  --state-dir /var/lib/sandman-sustained-workload \
  --cycles 288 --interval 15m --duration 72h \
  --report /var/lib/sandman-sustained-workload/report.json
```

Resume and extend the same campaign to a higher total cycle target:

```sh
SANDMAN_BIN=/opt/sandman/bin/sandman scripts/sustained-workload.sh \
  --state-dir /var/lib/sandman-sustained-workload \
  --resume --cycles 300 --interval 15m --duration 72h \
  --report /var/lib/sandman-sustained-workload/report.json
```

The campaign does not daemonize itself. Use a process supervisor or an
operator-launched session appropriate for the host; the script's contract is
bounded execution, atomic checkpoints, and safe resume.

## Checkpoint and report schema

Both documents are written atomically as deterministic, key-sorted, indented
JSON with `schemaVersion: 1`.

### Checkpoint (`kind: "sandman-sustained-workload-checkpoint"`)

Default path `<state-dir>/checkpoint.json` (or `--checkpoint FILE`).
Important fields:

- `campaignId` — `sw-` plus the first 16 hex characters of SHA-256 over the
  canonical state-directory path. It is stable for a state directory and is
  validated on resume; a checkpoint from a different state directory is
  rejected.
- `status` — `running`, `completed`, `stopped_by_duration`, `failed`, or
  `interrupted`.
- `stopReason` — for example `cycle_target_reached`,
  `duration_bound_reached`, `cycle_failed`, `cycle_missing_evidence`,
  `signal_<n>`, or `harness_error: ...`.
- `createdAt`, `startedAt`, `updatedAt`, `finishedAt` — UTC
  `YYYY-MM-DDTHH:MM:SSZ` timestamps. `startedAt` anchors the cumulative
  duration bound.
- `binary` — `{path, version}` of the binary used for the latest run.
- `options` — effective `cycles`, `interval`, `intervalSeconds`, `duration`
  (`null` when unbounded), and `durationSeconds` (`null` when unbounded).
- `cycleCounts` — `{target, total, completed, succeeded, failed}` across the
  checkpoint's unique cycle records (`completed == succeeded`; `failed` counts
  non-succeeded records).
- `cycles[]` — one latest record per cycle index, sorted by `cycle`:
  - `cycle`, `attempt`, `status` (`succeeded`, `failed`, `unsupported`,
    `missing_evidence`, or `incomplete`), `startedAt`, `finishedAt`,
    `durationMs`;
  - `durationsMs` — measured harness step durations in milliseconds:
    `sourceRepoCommitMs`, `pipelineJobMs`, `qualityCheckMs`,
    `daemonRestartMs`, `retentionMs`, `backupMs`, `promotionMs`, `totalMs`;
  - `checks` — exactly `jobs`, `daemonRestarts`, `retention`, `backups`,
    `quality`, and `promotion`. Each contains `status`, `durationMs`,
    `reason` (`null` on pass), and `evidence` (structured command outcomes,
    job/pipeline identifiers, output/archive/manifest details, promotion
    status/result revision/destination head, and so on).
- `checks` (top level) — aggregated per-check counts (`cyclesPassed`,
  `cyclesFailed`, `cyclesUnsupported`, `cyclesMissingEvidence`,
  `cyclesNotRun`), aggregate `status`, and `lastCycle`.
- `runs[]` — one entry per harness invocation: `run`, `startedAt`,
  `finishedAt`, `resumed`, `cyclesExecuted`, `cyclesSkipped`, `status`,
  `stopReason`.

Check status values are `passed`, `failed`, `unsupported`,
`missing_evidence`, `not_run`, and aggregate-only `incomplete` (mixed passed
and not-run cycles). A status is only `passed` when all required evidence was
observed; missing evidence is never upgraded to success.

### Report (`kind: "sandman-sustained-workload-report"`)

Default path `<state-dir>/report.json` when `--state-dir` is supplied;
with a temporary state directory the report defaults to stdout unless
`--report FILE` or `--report -` is given. The report embeds the checkpoint's
campaign summary and evidence:

- `schemaVersion`, `kind`, `campaignId`, `generatedAt`;
- `campaign` — status, stop reason, timestamps, binary, effective options,
  state directory, and checkpoint path;
- `cycleCounts`, `cycles`, `checks`, and `runs` (same shapes as the
  checkpoint);
- `summary` — `status` (`passed`, `failed`, `bounded_stop`, `incomplete`, or
  `not_run`), `allChecksPassed`, `cyclesCompleted`, `cyclesFailed`, plus
  explicit lists:
  - `failures[]` — `{cycle, check, status, reason}` for failed checks;
  - `unsupported[]` — checks whose command/output indicated an unsupported
    command/operation (for example unknown command, unsupported,
    unimplemented, or unknown flag);
  - `missingEvidence[]` — checks that could not produce required JSON fields,
    files, reports, or archive evidence;
  - `notRun[]` — checks skipped because a prerequisite failed;
- `measurement` — `measured` (the per-cycle duration keys) and `unmeasured`
  fields/activities, plus a clock note;
- `limitations[]` — explicit non-claims.

`summary.status` is `passed` only when the cycle target was reached and every
recorded check passed; `bounded_stop` means the duration bound stopped the
campaign with no failed checks (it may have completed zero cycles);
`failed` covers any failed/unsupported/missing-evidence cycle; `incomplete`
covers interruption.

## Resume semantics

- Without `--resume`, an existing checkpoint path is an error; the harness
  will not overwrite campaign state.
- With `--resume`, the checkpoint must exist, match schema version 1, and
  have the same `campaignId` derived from `--state-dir`.
- Effective options: supplied `--cycles`, `--interval`, or `--duration`
  override the stored values; omitted flags reuse the checkpoint's stored
  options. `--cycles` is always the total campaign target.
- Completed cycles (`status: "succeeded"`) are skipped exactly; their
  checkpoint records (timestamps, checks, durations) are left unchanged. The
  first cycle index without a succeeded record is next. If that index has a
  non-succeeded record from a prior attempt, it is retried with `attempt`
  incremented and its cycle record is replaced, so completed checkpoints are
  never duplicated and no duplicate cycle indices are written.
- `runs[]` records each invocation, including `cyclesSkipped` and
  `cyclesExecuted`.
- A campaign interrupted mid-cycle has no checkpoint record for the
  incomplete cycle; resume replays that cycle, reusing existing repositories
  and pipeline definitions where present.
- `--duration` is cumulative from `startedAt`; if its bound elapsed while
  the harness was not running, a resumed invocation stops with
  `stopped_by_duration` before starting another cycle.
- `--cycles` equal to or below the number of already completed cycles writes
  a `completed` report without executing new cycles.

## Measured vs unmeasured

Measured per cycle (milliseconds, single wall-clock sample per step):

- `sourceRepoCommitMs` — repository setup, production branch seed/check, and
  input commit creation/finish.
- `pipelineJobMs` — pipeline create/extract, job visibility wait, `flush
  commit`, job settlement, and output-file verification.
- `qualityCheckMs` — durable job quality-evidence verification only.
- `daemonRestartMs` — daemon stop, restart readiness, and persistence
  verification.
- `retentionMs` — retention plan and apply.
- `backupMs` — backup archive creation and verification.
- `promotionMs` — promotion plan, apply, and destination head verification.
- `totalMs` — total harness wall time for the cycle.

Not measured / not claimed:

- Quality-gate internal evaluation time (it runs inside the pipeline job and
  is included in `pipelineJobMs`).
- Daemon idle time, scheduling jitter, or real multi-day soak behavior between
  cycles. The harness does not compress time; a 72-hour campaign requires 72
  wall-clock hours.
- Host CPU/memory/disk usage, container-backend behavior, Docker,
  Kubernetes/ArgoCD, fleet/multi-node behavior, or production deployment.
- Operator human time, off-host backup copies, restore drills, and manual
  promotion/rollback procedures.

## Bounded measured smoke results (2026-12-21)

Provenance for the bounded measurement recorded here:

| Field | Value |
| --- | --- |
| Date | 2026-12-21 (UTC) |
| Repository revision | `e9b85f399f6c514eae0f0c45095cf317675c0f8f` |
| Host | `benchmark-host`, Linux `7.3.0-1004-oem` x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs); 436 GiB RAM |
| Filesystem | `/tmp` tmpfs, 219 GiB, 1,048,576 inodes; campaign state and temporary binary under `/tmp` |
| Toolchain | Go `1.26.5` via `GOTOOLCHAIN=go1.26.5`; Python 3.14.4; Bash |
| Binary | Temporary `CGO_ENABLED=0 go build -trimpath` binary (`sandman 0.0.1` build identity) |
| Backend | `-runner process`, loopback-only isolated daemon; explicit temporary `--state-dir` |

Commands:

```sh
GOTOOLCHAIN=go1.26.5 CGO_ENABLED=0 go build -trimpath -o "$tmp/sandman" .
SANDMAN_BIN="$tmp/sandman" scripts/sustained-workload.sh \
  --state-dir "$tmp/state" --cycles 1 --interval 0s \
  --report "$tmp/report-one.json"
SANDMAN_BIN="$tmp/sandman" scripts/sustained-workload.sh \
  --state-dir "$tmp/state" --resume --cycles 2 --interval 0s \
  --report "$tmp/report-two.json"
GOTOOLCHAIN=go1.26.5 scripts/sustained-workload-test.sh
```

Observed results (one wall-clock sample per cycle, milliseconds):

| Measurement | Fresh one-cycle run | Resumed run to `--cycles 2` |
| --- | --- | --- |
| Campaign status / stop reason | `completed` / `cycle_target_reached` | `completed` / `cycle_target_reached` |
| Summary | `passed`, `allChecksPassed=true`, `cyclesCompleted=1`, `cyclesFailed=0` | `passed`, `allChecksPassed=true`, `cyclesCompleted=2`, `cyclesFailed=0` |
| Cycle records | cycle 1 attempt 1 `succeeded`, `totalMs=689` | cycle 1 unchanged; cycle 2 attempt 1 `succeeded`, `totalMs=695` |
| `sourceRepoCommitMs` | 127 | 128 (cycle 2) |
| `pipelineJobMs` | 328 | 329 (cycle 2) |
| `qualityCheckMs` | 10 | 10 (cycle 2) |
| `daemonRestartMs` | 132 | 131 (cycle 2) |
| `retentionMs` | 21 | 23 (cycle 2) |
| `backupMs` | 26 | 29 (cycle 2) |
| `promotionMs` | 45 | 45 (cycle 2) |
| Check statuses | `jobs`, `quality`, `daemonRestarts`, `retention`, `backups`, `promotion` all `passed` | all six checks `passed` for both cycles |
| `runs[]` | run 1 `resumed=false`, `cyclesExecuted=1`, `cyclesSkipped=0` | run 2 `resumed=true`, `cyclesExecuted=1`, `cyclesSkipped=1`; completed cycles `2/2` target |

`scripts/sustained-workload-test.sh` also passed (`sustained-workload-test:
OK`), covering the fresh one-cycle campaign, resume without duplicating cycle
1, `--duration 0s` bounded stop, default temporary-state cleanup, missing
binary/checkpoint validation errors, and invalid duration/zero-cycle errors.

Measured vs unrun:

- **Measured here:** two short loopback/process-backend cycles (~0.7 s each),
  resume/reskip semantics, all six durable control-plane check groups, and the
  deterministic script self-test.
- **Not run:** the 72-hour / 288-cycle or any multi-day campaign, real interval
  sleeps, host CPU/RSS/disk growth over a long campaign, container/cluster
  backends, multi-host fleets, operator human time, off-host backup copies, and
  restore drills. No multi-day throughput, soak, or release-qualification
  result is claimed.

Caveats:

- The two-cycle run is a single sample on an idle development host with
  `--interval 0s`; step timings are observations, not thresholds or a
  statistical distribution.
- The process backend and loopback listeners exclude container placement,
  image pulls, network latency, and multi-node failure behavior.
- An explicit `--state-dir` grows with every cycle (repositories, pipeline
  state, and backup archives); cleanup was manual after measurement.

### Follow-up three-cycle measurement (2026-12-21, revision cd3f1a2)

A second bounded run on the current tree repeated the fresh-2-cycle then
resume-to-3-cycle sequence with a temporary `CGO_ENABLED=0 go build -trimpath`
binary (`sandman 0.0.1`, sha256
`b3809a3a71417f7021f51ff72dd865eaf2b124b3775e465dc4dcc338396e10a5`) on the
same host/tmpfs environment (`benchmark-host`, Go `1.26.5`, 32 logical CPUs).
Commands were the same as above with `--cycles 2` first and `--resume
--cycles 3` second; reports were written under `/tmp/sandman-evidence/`.

| Measurement | Run 1 (fresh 2 cycles) | Run 2 (`--resume --cycles 3`) |
| --- | --- | --- |
| Campaign | `sw-1f08ed06c4ee4ce2` `completed` / `cycle_target_reached` | same campaign `completed` / `cycle_target_reached` |
| Summary | `passed`, `allChecksPassed=true`, `cyclesCompleted=2`, `cyclesFailed=0` | `passed`, `allChecksPassed=true`, `cyclesCompleted=3`, `cyclesFailed=0` |
| Runs | `resumed=false`, executed 2, skipped 0 | `resumed=true`, executed 1, skipped 2 |
| Cycle totals | c1 `805ms`, c2 `816ms` | new c3 `845ms`; c1/c2 unchanged |
| c3 steps | — | `sourceRepoCommitMs=178`, `pipelineJobMs=361`, `qualityCheckMs=12`, `daemonRestartMs=162`, `retentionMs=32`, `backupMs=42`, `promotionMs=59` |
| Checks | all six `passed` for both cycles | all six `passed` for all three cycles; `failures/unsupported/missingEvidence/notRun` empty |
| Wall time | 1.93s | 1.13s |

This remains bounded smoke/soak-lite evidence only: `--interval 0s`, one host,
process backend, small loopback sandbox, and a state directory removed after
measurement. The 72-hour/288-cycle campaign, host resource growth, container
or cluster backends, and off-host/restore drills remain unrun as documented
above; see [`qualification-evidence.md`](qualification-evidence.md) E15 for the
coupled qualification record.

## Prerequisites, limits, and non-claims

- Use a dedicated `--state-dir`. Each successful cycle creates new
  repositories/pipelines and a backup archive under that directory; the
  state directory grows with the campaign unless cleaned up by the operator.
- The harness starts a real daemon per cycle-restart, using loopback only and
  the process runner. It does not test container images, placement, or
  multi-host fleets.
- `retention apply --yes` and `backup` operate only on the isolated daemon
  state under `--state-dir`. Never reuse a live daemon's state directory.
- Unsupported-operation detection is conservative and based on CLI command
  errors (unknown/unsupported/unimplemented/unknown flag). Any other
  nonzero command is reported as `failed`, and missing expected fields/files
  are reported as `missing_evidence`.
- A passing bounded smoke campaign is smoke evidence only. It is not a
  multi-day campaign result and does not establish release or production
  qualification.

## Follow-up architecture choices (not implemented here)

These are candidate directions for future multi-day qualification work; none
changes the current harness contract or turns the bounded smoke run into a
multi-day result.

- **Keep orchestration external and resumable.** The harness stays
  non-daemonizing with atomic checkpoint/report files and cumulative
  `startedAt` duration bounds. A multi-day campaign should run under an
  operator process supervisor, with periodic copies of the checkpoint/report
  and log rotation for the growing state directory. Exercise supervisor
  restarts and graceful signals on a dedicated host before claiming soak
  evidence.
- **Plan for linear state growth.** Each successful cycle adds repositories,
  pipelines, and a backup archive under `--state-dir`. If multi-day campaigns
  become routine, add an explicit opt-in compaction/export mode or document a
  measured footprint from a longer bounded run; do not delete completed cycle
  evidence by default because it backs resume and the report.
- **Separate control-plane soak from environment qualification.** Keep this
  harness focused on durable control-plane cycles with the process runner and
  loopback network. Container images, placement, host resource pressure,
  network faults, and fleet behavior belong in separate qualification
  harnesses rather than weakening or overloading these six checks.
- **Export trend data without new smoke thresholds.** Add an optional
  benchmark-history-compatible JSONL export and per-cycle host CPU/memory/disk
  observations if multi-day trend analysis is needed; re-baseline thresholds
  only from recorded dedicated-host campaigns, never from this two-cycle
  sample.
- **Preserve strict evidence semantics.** Keep `passed` limited to observed
  evidence and continue reporting `unsupported`, `missing_evidence`, and
  `not_run` separately. New checks should add structured evidence rather than
  inferring success from human-readable CLI output.

## Smoke test

`scripts/sustained-workload-test.sh` is self-contained and builds a
temporary `sandman` binary with `GOTOOLCHAIN` (default `go1.26.5`), then:

- runs a fresh one-cycle campaign (`--cycles 1 --interval 0s`) and validates
  checkpoint/report schema, campaign ID, six check statuses, measured
  durations, evidence, and summary;
- resumes the same state directory with `--cycles 2`, asserting cycle 1 is
  byte-for-byte unchanged (no duplicate completed checkpoint) and cycle 2
  completes;
- verifies a `--duration 0s` bound stops before any cycle with
  `stopped_by_duration` / `bounded_stop`;
- verifies temporary state directory cleanup, missing-binary errors, existing
  checkpoint protection, missing-checkpoint resume, and invalid duration /
  zero-cycle validation errors.

Run it from the repository root:

```sh
export PATH="$HOME/.local/bin:$PATH" GOTOOLCHAIN=go1.26.5
scripts/sustained-workload-test.sh
```

The test removes its temporary binary, reports, and state directories on
exit.
