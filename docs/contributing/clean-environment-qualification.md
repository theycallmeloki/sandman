# Clean-environment workflow qualification

This document describes the reproducible runner
[`scripts/qualify-clean-env.sh`](../../scripts/qualify-clean-env.sh) for
clean-environment operator workflow qualification metrics.
It reuses and extends the deterministic operator-experience baseline procedure
defined in [`operator-experience-metrics.md`](operator-experience-metrics.md)
and produces the measurement/provenance input needed for L5
(clean-environment operator qualified) evidence in
[`qualification-levels.md`](qualification-levels.md).

The runner does not change [`qualification-registry.json`](../qualification-registry.json)
and does not promote any feature to L5 or L6. It records measurements,
provenance, and explicit manual/unrun limitations so a release review can
decide what evidence has actually been earned.

## What the runner measures

`scripts/qualify-clean-env.sh` invokes
[`scripts/operator-experience-baseline.sh`](../../scripts/operator-experience-baseline.sh)
once per sample. Each baseline sample runs in its own private temporary
sandbox and measures the six documented operator workflows with **15 operator
CLI invocations** in total:

| Metric | Operator commands | Measured outcome |
|---|---:|---|
| `time_to_first_run` | 3 (`init`, `validate`, `dev --once`) | `sandman.yaml` created, validate exit 0, dev job `success`, cleanup children stopped |
| `queue_diagnosis` | 2 (`job list --state queued --json`, `explain pipeline ... --json`) | queued job identified, running blocker identified, waiting reason/blocker reported |
| `failed_datum_identification` | 2 (`job list --state failure --json`, `datum list <job> --json`) | failed job identified, exactly one failed datum, failed input `c.txt` identified |
| `recovery` | 2 (`commit finish` stale-head refusal, `commit recover --expect ... --json`) | nonzero stale-head diagnostic, `rebased: true`, finished commit preserves id |
| `promotion` | 3 (`promote plan`, `promote apply`, `branch inspect`) | applyable plan, completed apply with `branchMoved: true`, destination head matches result revision |
| `restore` | 3 (`backup`, `backup verify`, `backup restore-drill --json`) | archive created, verified summary printed, drill success with state inventory OK and no invalid records |

Setup, polling, teardown, and harness file edits are excluded from both
timings and command counts. The JSON report records the normalized command
templates for each metric and validates that every sample has the same
templates and exact documented command counts.

## Running

Prerequisites: Linux or macOS, `bash`, `python3`, and either Go available to
build a temporary binary or a prebuilt `sandman` binary passed with `--bin`.
Docker is not required for the deterministic process-backend run.

```sh
# Build one temporary binary for all samples and emit one sample on stdout:
scripts/qualify-clean-env.sh

# Measure a specific binary, take three isolated samples, and write JSON:
scripts/qualify-clean-env.sh --bin ./sandman --samples 3 \
  --output /tmp/clean-env-qualification.json

# Pin provenance time and keep the outer sandbox for inspection:
scripts/qualify-clean-env.sh --captured-at 2026-01-01T00:00:00Z \
  --keep-sandbox --output /tmp/clean-env.json
```

Options:

| Option | Meaning |
|---|---|
| `--bin PATH` | Exercise a specific built binary. Without it, one temporary binary is built once from the current tree and reused for every sample. |
| `--samples N` | Number of independent isolated baseline samples (default `1`). Each sample gets a fresh sandbox, daemon, temporary state, and results directory. |
| `--output FILE` | Write the schemaVersion 1 qualification JSON report to FILE instead of stdout. Nothing is written on validation failure. |
| `--captured-at RFC3339` | Pin the provenance timestamp (default: current UTC time). Useful for reproducible records and fixture tests. |
| `--baseline-script PATH` | Use an alternate baseline implementation (default `scripts/operator-experience-baseline.sh`); the output must still satisfy the baseline schema and metric/command-count invariants. |
| `--keep-sandbox` | Keep the outer temporary sandbox (including per-sample baseline outputs in `out/`) and print its path to stderr. |
| `-h`, `--help` | Show usage. |

## Isolation and safety

The runner never contacts or mutates a live daemon, fleet registry, operator
context file, or state directory:

- The outer runner creates a private temporary sandbox for metadata, the
  optional binary build, and per-sample baseline output. It is removed on exit
  unless `--keep-sandbox` is passed.
- Each sample invokes the existing baseline script, which runs every sandboxed
  `sandman` process with a minimal environment built by `/usr/bin/env -i`
  (`PATH`, temporary `HOME`, temporary `TMPDIR`, `LANG=C`, `TZ=UTC`).
  Inherited `SANDMAN_ADDR`, `SANDMAN_STATE`, `SANDMAN_AUTH_*`,
  `SANDMAN_WORKER_TOKEN`, and context variables cannot reach the sandbox.
- The sandbox daemon starts only with `-state <sandbox>/state`,
  `-port <ephemeral>`, `-bind 127.0.0.1`, `-no-mdns`, and `-runner process`.
  It does not advertise or browse mDNS and does not use the default port or
  state directory.
- `init`, `validate`, and `dev` run in a temporary project directory under the
  sandbox; `dev --port 0` selects an ephemeral loopback port.
- The baseline removes `placement: cpu` from the generated template as test
  setup so the process backend executes the standard-library Python transform
  without Docker or an image pull. Full container quickstart behavior stays
  covered by `TestWorkflowE2EEmptyDirToDistributedPipeline` and the manual
  procedure.

If any baseline scenario fails its verification assertions, the baseline
exits nonzero, the runner prints the captured baseline stderr and exits
nonzero, and no qualification report is written.

## Report schema

The report is one deterministic-order schemaVersion 1 JSON object with
top-level fields:

| Field | Meaning |
|---|---|
| `schemaVersion` | `1`. |
| `kind` | Always `sandman-clean-environment-qualification`. |
| `binaryVersion` | Version reported by the measured binary. All samples must agree. |
| `source` | Baseline kind/schema, baseline script path, and links to the metric and qualification docs. |
| `provenance` | `capturedAt`, generator, baseline script, repository commit and worktree-dirty flag, host (hostname/OS/arch/kernel), toolchain (Go, Python, bash, `GOTOOLCHAIN`), and binary origin/path/sha256/build command. |
| `measurement` | Isolation properties inherited from the baseline plus sample count and confirmation that samples ran in independent sandboxes. |
| `expected` | Expected metric names and command counts (`total: 15`, `byMetric` per workflow). |
| `samples[]` | One entry per sample with `sample` number, binary version, ordered metrics (wall_ms, command_count, command templates, verified assertions), total metric wall time, and command counts. |
| `summary` | Deterministic validation flags, command counts, and per-metric aggregate timing (`samples`, `min`, `max`, `median`), commands, and verified outcome. |
| `limitations.automated` | Baseline limitations plus runner caveats (single samples per sandbox, no timing threshold, excluded setup/polling/teardown). |
| `limitations.manual` | Explicit manual/stopwatch areas with reason and procedure. |
| `limitations.unrun` | Explicit environments/workflows not executed by this runner. |
| `claims` | `qualificationLevelChanged: false`, `l5OperatorQualified: false`, `l6ReleaseQualified: false`, and an explicit non-promotion note. |

The runner validates every sample before emitting a report:

- baseline `schemaVersion`, `kind`, measurement isolation (`isolated: true`,
  `loopback-only`, `mdns: disabled`, `runner: process`), binary version, and
  limitation list;
- the exact six metric names, no duplicates or extras, exact per-metric
  command counts, command template lengths, and non-empty verified assertions
  with no false/empty verification values;
- `command_counts.total == 15` and `command_counts.by_metric` equal to the
  documented mapping; and
- stable command templates across all samples.

Any violation exits nonzero without writing a report.

## Determinism and provenance

The procedure is deterministic in structure, isolation, metric set, command
templates, command counts, verification assertions, and output ordering.
Timings are single wall-clock samples measured in milliseconds by the sandbox
clock; they naturally vary with host load and are not asserted against timing
thresholds. Use `--samples N` to collect repeated independent samples and
`--captured-at` to pin the provenance timestamp when comparing or recording
runs. Running the same fixture binary and pinned metadata twice produces
byte-identical JSON when the measured inputs are identical (exercised by
`scripts/qualify-clean-env-test.sh` with a deterministic baseline stub).

When recording a qualification result, keep the JSON output with provenance
under the repository's provenance conventions (for example a qualification
results directory) and cite the commit, host, toolchain, binary sha256, and
sample count in the release review. Do not synthesize or edit timings, and do
not infer a missing environment from a passing process-backend sample.

## Manual and unrun limitations

The report's `limitations` section is authoritative and explicit. In summary:

- **Manual/stopwatch:** human discovery and reading time, full Docker/container
  quickstart, interactive `init` prompt, second distributed control plane and
  remote worker, dashboard/web UI diagnosis, live fleet drain and rolling
  upgrade, live restore (stop/extract/start/check) and off-host copy, external
  notification/quota load, and first-time install/build. Each entry records
  the reason it is manual and the documented stopwatch procedure.
- **Unrun by this runner:** full container quickstart, distributed remote
  worker, live Kubernetes fleet operations, live restore/off-host copy,
  external SMTP/webhook and real admission load, real container
  streaming/service/spout workflows (including full 50 GiB / 8 GiB cgroup
  streaming qualification), Python SDK install/first-call, independent
  auth/secret security qualification, and extended promotion/backfill
  workflows beyond the timed baseline scenario.

A three-sample isolated capture is checked in at
[`testdata/qualification/clean-env-2026-12-21-cd3f1a2.json`](../../testdata/qualification/clean-env-2026-12-21-cd3f1a2.json)
(2026-12-21, revision `cd3f1a22…`, `worktreeDirty=false`, binary sha256
`b3809a3a…`, 15/15 operator commands, 6/6 metrics verified; summarized in
[`qualification-evidence.md`](qualification-evidence.md) E18). The runner
itself still does not promote anything and reports
`l5OperatorQualified=false`/`l6ReleaseQualified=false`; the registry records
L5 for the features whose workflows, runbook/stopwatch coverage, and
limitations are satisfied by that capture (local project first-run,
queue/failed-datum diagnostics, stale-head recovery, promotion, and
backup/verify/restore-drill), while L6 remains unearned for every feature
because no feature-level release review/checklist signoff is recorded.
`docs/qualification-matrix.json` reflects those recorded levels and the
remaining gaps.

## Suggested integration

This task owns new files only and does not edit shared wiring. Suggested
wiring for the parent release-qualification work:

- Add bounded static gates such as `make check-qualification-matrix`
  (`scripts/qualification-matrix.sh --check`) and
  `scripts/qualification-matrix-test.sh` to `release-qualify`,
  `scripts/release-check.sh`, and the CI `correctness` job.
- Keep `scripts/qualify-clean-env.sh` as an opt-in qualification/measurement
  command (for example `make operator-qualify-clean-env`), not a per-PR timing
  gate; timings are samples and should not fail ordinary CI on noisy runners.
- Run `scripts/qualify-clean-env-test.sh` in the CI correctness or a dedicated
  qualification self-test step; it exercises the runner offline with a stub
  baseline and runs one real isolated baseline sample when Go is available.
- Record captured qualification JSON with provenance and update feature
  registry evidence/gaps only after the specific feature workflow and manual
  limitations are covered. When L5/L6 evidence is added to the registry,
  run `scripts/qualification-matrix.sh --write` so the matrix and docs stay
  current, and verify with `--check`.

 ## CI/nightly workflow

`.github/workflows/operator-qualification.yml` (job `qualify`) runs
`scripts/qualify-clean-env.sh` weekly (Mondays 04:43 UTC) and on
`workflow_dispatch` with an optional `samples` input. It builds a temporary
binary from the checked-out commit, runs the isolated baseline in private
sandboxes, and uploads `qualification-results/operator-clean-env.json` as an
artifact named `clean-env-operator-qualification-<run_id>-<run_attempt>` for
30 days.

The job hard-fails on structural/integrity validation: schemaVersion 1,
isolated measurement, at least one sample, all samples valid, expected metric
set and commands, exact 15-command total, and non-promotion claims
(`l5OperatorQualified: false`, `l6ReleaseQualified: false`). Timing values are
published in the GitHub step summary per metric (median/max) and are not hard
failures because runner load varies; a median metric above 30000 ms emits an
explicit warning and summary note for review. This workflow is observation and
evidence publication, not a per-PR timing gate and not automatic L5 promotion.
Locally, `make operator-qualify-clean-env` runs the same measurement, while
`make qualify-clean-env-test` runs the deterministic offline/generator tests.

## Related documents

- [`operator-experience-metrics.md`](operator-experience-metrics.md): metric definitions, baseline script, and manual stopwatch table.
- [`qualification-levels.md`](qualification-levels.md): L1-L6 evidence ladder and registry schema.
- [`qualification-matrix.md`](qualification-matrix.md): generated implemented-vs-qualified matrix and overclaim guards.
- [`quickstart.md`](../getting-started/quickstart.md): local-first operator quickstart including Docker; distributed worker deployment is in [`installation.md`](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane).
- [`release-qualification.md`](release-qualification.md): bounded release gates and CI/release-check wiring.
