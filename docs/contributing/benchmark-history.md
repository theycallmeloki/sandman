# Benchmark baseline history

This document describes the release-over-release benchmark baseline history
and comparison tool. It complements:

- [`benchmarks.md`](benchmarks.md): reproducible benchmark harnesses, JSONL
  metrics schema, and absolute regression budgets/qualification.
- [`benchmark-baselines.md`](benchmark-baselines.md): the recorded baselines,
  capture environment, commands, and per-scenario caveats.
- `scripts/benchmark-budgets/{smoke,full,qualification}.yaml` and
  `scripts/check-benchmark-budgets`: absolute policy gates and invariants.
- `scripts/benchmark-history.sh`: record, compare, and report baseline history
  with provenance and explicit percentage tolerances.
- `scripts/benchmark-history-test.sh`: deterministic, self-contained fixture
  tests for the history tool.

The history tool does not run benchmarks, call the network, or modify existing
budget configs. Capture with `scripts/benchmarks.sh` or direct `go test`
commands first, then record or compare the resulting JSONL file.

## Checked-in history

History entries live under `testdata/benchmarks/history/<entry>/`:

```
testdata/benchmarks/history/
  <entry>/provenance.env    # provenance, sources, caveats, checksum
  <entry>/metrics.jsonl     # unmodified JSONL records (copied by record)
  report-v0.3.25.md         # checked-in deterministic report example
  comparison-example-v0.3.25-override.txt
                            # checked-in compare output example (provenance header)
```

Each entry records one profile/label capture set for a release and commit.
`profile` is the metrics `mode` used for filtering and budget matching
(typically `smoke` or `full`). `label` names a capture variant. Canonical
release baselines use `label == profile`; variants such as explicit-size
overrides use a distinct label and are never auto-selected as canonical
baselines.

### v0.3.25 (commit `73b557c`, captured 2026-12-17)

The four checked-in entries were generated with `scripts/benchmark-history.sh
record` from the existing raw artifacts in `testdata/benchmarks/`. No
measurements were synthesized, edited, or re-run.

| Entry | Profile | Label | Records | Source artifacts |
|---|---|---|---:|---|
| `v0.3.25-73b557c-smoke` | `smoke` | `smoke` | 35 | `testdata/benchmarks/smoke-73b557c.jsonl` |
| `v0.3.25-73b557c-full` | `full` | `full` | 37 | `testdata/benchmarks/*-full-73b557c.jsonl` (12 files, concatenated in sorted filename order) |
| `v0.3.25-73b557c-override-publication-recovery-100k` | `smoke` | `override-publication-recovery-100k` | 1 | `testdata/benchmarks/publication-recovery-100k-override-73b557c.jsonl` |
| `v0.3.25-73b557c-override-retention-100k` | `smoke` | `override-retention-100k` | 1 | `testdata/benchmarks/retention-100k-override-73b557c.jsonl` |

Provenance recorded for these entries (also preserved per entry in
`provenance.env` and rendered in `report-v0.3.25.md`):

- **Release/commit:** `v0.3.25` / base HEAD
  `73b557c09ebf494027b2d025b3bd196b109ea2f1`. The capture working tree had
  uncommitted changes at capture time (`backfill_exec.go`,
  `backfill_frozen.go`, `backfill_scaling_bench_test.go`,
  `client/sideeffects.go`, `datum_engine.go`, and documentation files), so the
  benchmark binary represented that working tree rather than bare `73b557c`.
- **Capture time/source:** derived from the `recordedAt` timestamps in the
  JSONL records (2026-12-17T10:24Z to 2026-12-17T10:54Z); each `source=` line
  points at the original artifact(s) under `testdata/benchmarks/`.
- **Host/toolchain:** Linux x86_64, AMD Ryzen Threadripper PRO 5955WX
  (32 logical CPUs), 436 GiB RAM, Go `go1.26.5 linux/amd64`
  (`GOTOOLCHAIN=go1.26.5`). Hostnames are omitted from checked-in provenance;
  `--host` is a free-form hardware/OS/toolchain description.
- **Smoke caveats:** one-shot `-benchtime=1x -count=1` combined suite in one
  process; `peak_rss_mb=230.83 MB` is a shared process-wide high-water mark;
  fixtures ran on `/tmp` tmpfs; `disk_write_bytes` may be 0 due to writeback
  accounting. Later harness changes (for example `BackfillScaling` chunked
  layout) mean older records must not be compared blindly to newer harnesses.
- **Full caveats:** near-full repository ext4 filesystem (~11-12 GiB free,
  98-99% full) distorted storage-bound scenarios (publication recovery,
  backfill writes, concurrent publication, cold startup). The 1M
  `PublicationRecovery` process completed its operation, verification, and
  JSONL emission but was stopped by an external wrapper timeout during
  fixture cleanup. `HistoricalJobLookup` sub-benchmarks and
  `BackfillScaling` size groups share one process each for `peak_rss_mb`;
  other full scenarios ran isolated. `BackfillScaling` full artifacts from
  `73b557c` predate the chunked harness layout; current budget configs use
  post-chunked medians from `benchmarks.md`.
- **Override caveats:** the 100k publication-recovery and 100k retention
  override records were captured on `/tmp` tmpfs with explicit environment
  overrides under `SANDMAN_BENCH_MODE=smoke`. They are not canonical smoke or
  full baselines and are not directly comparable to full-size ext4 captures.
  Full 1M `RetentionSweep` and full-size `TriggerRecovery` were not captured
  in this set and are not fabricated here.

### Missing current-release capture (v0.3.29 / main 42b3fb4)

Current deployed release `v0.3.29` (tag `ef8345d`) and current `main`
(`42b3fb4`) have **no checked-in benchmark history capture** as of this
writing. There is no `v0.3.29` entry, and none should be inferred from the
`v0.3.25` artifacts. Checking in a new release entry requires a real capture:

```sh
scripts/benchmarks.sh --mode smoke --metrics /tmp/sandman-v0.3.29-smoke.jsonl
scripts/benchmark-history.sh record \
  --release v0.3.29 --commit "$(git rev-parse v0.3.29)" \
  --profile smoke --label smoke \
  --metrics /tmp/sandman-v0.3.29-smoke.jsonl \
  --host "runner description" --toolchain "go version / GOTOOLCHAIN" \
  --purpose "v0.3.29 release qualification baseline" \
  --caveat "capture environment/filesystem caveats here"
```

If a release capture is absent, `report` shows only the actually captured
releases and states that no release-over-release trend is available. Use
`compare --baseline latest` only while accepting that the provenance header
names the baseline release and commit (for example `v0.3.25`) that is being
used; it never claims the baseline is `v0.3.29`.

## Tooling usage

`scripts/benchmark-history.sh` has three modes: `record`, `compare`, and
`report`. Run from the repository root (relative paths are resolved after the
script enters the repository root). Each mode prints help with
`scripts/benchmark-history.sh <mode> --help`.

### Record a baseline entry

```sh
# Canonical smoke or full capture (profile inferred from uniform metrics mode
# when omitted; label defaults to profile; entry defaults to
# RELEASE-SHORTCOMMIT-LABEL).
scripts/benchmark-history.sh record \
  --release v0.3.30 --commit "$(git rev-parse HEAD)" \
  --profile smoke --label smoke \
  --metrics /tmp/sandman-smoke.jsonl \
  --source testdata/benchmarks/smoke-<commit7>.jsonl \
  --host "host/OS/CPU/RAM description" \
  --toolchain "go1.26.5 linux/amd64 (GOTOOLCHAIN=go1.26.5)" \
  --purpose "smoke baseline for v0.3.30" \
  --caveat "tmpfs; one-shot sample; combined process peak_rss_mb" \
  --caveat "see docs/contributing/benchmark-baselines.md for scenario caveats"
```

- `--metrics FILE` is repeatable. Inputs are validated as schemaVersion 1
  JSONL (numeric `metrics` object, nonempty `benchmark`/`mode`/`recordedAt`),
  concatenated in argument order into `<entry>/metrics.jsonl`, and checked
  again after concatenation.
- `--captured-at` defaults to `min..max` `recordedAt` timestamps from the
  records, so existing artifacts retain their real capture window.
- `--source` defaults to the `--metrics` paths. Use `--source` for original
  artifact paths when the recorded input is a concatenated temporary file.
- `--host` and `--toolchain` default to host/uname/cpu-count and
  `GOTOOLCHAIN` plus `go version`, respectively.
- `--caveat` is repeatable and stored verbatim in `provenance.env`.
- `--label` names variants (for example `override-retention-100k`). Only
  entries with `label == profile` are auto-selected for `--baseline latest`
  or `--baseline <release>`.
- Existing entries are not overwritten unless `--force` is passed. The
  provenance records `artifact_sha256` and `records`; `compare` and `report`
  reject entries whose artifact checksum or record count does not match.

### Compare current metrics and budgets

```sh
# Smoke CI / developer check: compare against the latest canonical smoke
# baseline and also evaluate the absolute smoke budget config.
scripts/benchmarks.sh --mode smoke --metrics /tmp/sandman-smoke.jsonl
scripts/benchmark-history.sh compare \
  --current /tmp/sandman-smoke.jsonl \
  --baseline latest \
  --config scripts/benchmark-budgets/smoke.yaml \
  --report /tmp/sandman-smoke-compare.txt

# Full release qualification: pass all captured sample files; history
# comparisons use medians and absolute budgets are evaluated by the existing
# checker against every file. Use --fail-soft to gate on soft warnings too.
scripts/benchmark-history.sh compare \
  --current /tmp/sandman-full-1.jsonl \
  --current /tmp/sandman-full-2.jsonl \
  --current /tmp/sandman-full-3.jsonl \
  --baseline latest \
  --config scripts/benchmark-budgets/full.yaml \
  --tolerance-pct 25 \
  --report /tmp/sandman-full-compare.txt

# Explicit tolerance overrides and fixture-specific skips.
scripts/benchmark-history.sh compare \
  --current /tmp/sandman-smoke.jsonl \
  --baseline v0.3.25 \
  --tolerance BenchmarkDashboardQueries.op_ms=40 \
  --tolerance "BenchmarkRetentionSweep.*=50" \
  --ignore-metric disk_write_bytes \
  --fail-missing
```

Baseline selection:

- `--baseline latest` (default) selects the newest canonical entry (`label ==
  profile`) matching the comparison profile, ordered by `captured_at` then
  entry id.
- `--baseline v0.3.25` (release label) selects the newest canonical entry for
  that release/profile.
- `--baseline <entry-id>` or a path to an entry directory selects that exact
  entry. Use this for labelled variants such as
  `v0.3.25-73b557c-override-publication-recovery-100k`.
- The comparison profile defaults to the uniform `mode` of `--current`
  records. Mixed modes require `--profile`. The selected baseline's
  provenance `profile` must match; mismatches are rejected rather than
  silently comparing apples to oranges.
- Artifacts are verified against provenance `artifact_sha256` and `records`
  before use. Missing/read-only errors, malformed JSONL, malformed tolerance
  lines, or nonexistent entries exit `2`.

### Report mode and checked-in example

```sh
# Render all entries (or filter by --entry id/release) as deterministic
# Markdown with provenance, inventory, checksums, baseline medians, and an
# honest trend summary.
scripts/benchmark-history.sh report \
  --output testdata/benchmarks/history/report-v0.3.25.md

scripts/benchmark-history.sh report --entry v0.3.25-73b557c-full
```

`report` embeds no generated timestamp and sorts entries by captured_at then
entry id, so repeated runs are byte-identical for unchanged history.
`testdata/benchmarks/history/report-v0.3.25.md` is generated by this command
and is the checked-in report example. It includes the provenance/caveats of
all four `v0.3.25` entries, the baseline metric tables, and the statement that
only one release is captured so no release-over-release trend exists yet.

`testdata/benchmarks/history/comparison-example-v0.3.25-override.txt` is a
checked-in comparison-output example generated by replaying the existing
`publication-recovery-100k-override-73b557c.jsonl` artifact against its
matching override history entry. It is a self-comparison demonstrating the
provenance header, fixture checks, tolerance limits, and pass summary; it is
not a new release measurement or a regression result.

## Comparison semantics

### Aggregation and provenance

For each benchmark and metric, `compare` takes the median across all records
with the comparison profile (matching the existing budget checker's median
budget aggregation). Reports begin with the selected baseline's provenance
(`baseline_release`, `baseline_commit`, `baseline_captured_at`,
`baseline_host`, `baseline_toolchain`, `baseline_purpose`, `baseline_profile`,
`baseline_label`, `baseline_source`, and every `baseline_caveat`), plus
current files, profile, and tolerance configuration. Every result line names
the scenario, metric, current median, baseline median, percentage delta,
effective tolerance, resolved limit, and direction. Failures explain the
class of failure and the next step (inspect recent changes or re-baseline with
fresh evidence).

### Metric direction and tolerances

- **Fixture/invariant metrics** must match the baseline exactly (relative
  `1e-9` for floating representation). This includes `jobs`, `requests`,
  `samples_per_op`, `total_requests`, `iterations`, `revisions`,
  `planned_jobs`, `affected_pipes`, `items`, `projected_full_updates`,
  `repositories`, `commits`, `publishers`, `completed_deliveries`,
  `pending_deliveries`, `journal_files`, `clients`, `files`, `transfers`,
  `transfer_bytes`, `chunk_bytes`, `large_dir_files`, `cas_objects`, `repos`,
  `writers`, `terminal_jobs`, `unresolved_deliveries`, `changes`,
  `ingested_files`, `ingest_bytes`, `remote_bytes`, and `fixture_files`. A
  mismatch is a `[FAIL]` fixture/invariant mismatch because metrics from
  different fixture sizes or shapes are not comparable; fix the fixture or
  capture a matching baseline.
- **Higher-is-better metrics** use a floor:
  `limit = baseline * (1 - tolerance_pct/100)`; a current median below the
  floor is a regression. This covers `throughput_*`, `files_per_second`,
  `archive_mb_s`, `correct_*`, `resolved_deliveries`, `pruned_jobs`, and
  `small_done_before_large_end`.
- **All other numeric metrics** are lower-is-better with ceiling
  `limit = baseline * (1 + tolerance_pct/100)`; a current median above the
  limit is a regression. This covers `op_ms`/`wall_ms`, latency percentiles,
  `peak_rss_mb`, `heap_mb`, `op_alloc_mb`, `cpu_ms`, `cpu_pct`, byte/IO
  counts, allocation/cost metrics, and storage-specific metrics. Derived
  counters such as `cost_usd` are therefore compared lower-is-better as well.
- **Zero baselines:** percentage tolerance around zero leaves limit zero, so
  a baseline of `0` must remain `0` (for example `small_blocked_behind_large`
  is also a budget invariant). Environment-dependent zero metrics such as
  `disk_write_bytes` on tmpfs can be excluded with `--ignore-metric` when
  comparing across filesystems, or kept to catch unexpected writes.
- **Tolerance configuration:** `--tolerance-pct N` sets the default (25%).
  `--tolerances FILE` reads lines `PATTERN=PCT` (comments with `#`, blank
  lines ignored), and `--tolerance SPEC=PCT` adds explicit overrides. Patterns
  are `BENCHMARK.METRIC`, `BENCHMARK.*`, or `*`. Precedence is exact metric,
  then benchmark wildcard, then global `*`, then the default. Later entries
  override earlier ones (`--tolerance` specs are applied after files).
  Malformed lines or negative/non-numeric values exit `2`.
- **Ignoring metrics:** `--ignore-metric SPEC` accepts `METRIC` (all
  benchmarks), `BENCHMARK.METRIC`, or `BENCHMARK.*`. Ignored metrics are
  counted as `ignored=...` and not compared.

### Missing and new metrics

- A baseline benchmark absent from current metrics is `[MISSING] benchmark
  ...` by default (warning, exit still `0` if everything else passes). With
  `--fail-missing` it is `[FAIL]` and exits `1`.
- A baseline metric absent from a currently present benchmark is
  `[MISSING] ...` by default, or `[FAIL]` with `--fail-missing`. This makes
  partial captures explicit rather than silently dropping coverage.
- A current benchmark or metric with no baseline value is `[NEW] ...` and
  skipped. This is informative, not a regression; add a new baseline entry
  once a new scenario has real measured data.
- If no metric is comparable at all (for example current metrics use
  different benchmark names), `compare` fails with
  `no comparable baseline/current metrics found` instead of passing silently.
- If current metrics contain no records for the selected profile, or the
  baseline artifact contains no records for it, `compare` exits `2`.

### Budget configs and actionable failures

`--config FILE` (repeatable) evaluates the current JSONL files with the
existing `scripts/check-benchmark-budgets` tool unchanged. This preserves the
absolute hard invariants, hard envelopes, soft budgets, `policy` settings,
and `comparisons` in `scripts/benchmark-budgets/smoke.yaml` and
`full.yaml`. `--fail-soft` is forwarded to that checker. Both history
comparisons and budget results are appended to the same report; any history
regression, fixture mismatch, required budget failure, missing failure, or
input/config error makes the overall exit code nonzero. Example actionable
lines:

```text
[FAIL] BenchmarkDashboardQueries.op_ms: current=450 baseline=300 delta=+50.00% tolerance=25% limit=375 direction=lower-is-better (regression: exceeded tolerance; inspect recent changes or update baseline with fresh evidence)
[FAIL] BenchmarkAlpha.jobs: current=101 baseline=100 (fixture/invariant mismatch; metrics must match exactly; fix fixture or capture matching baseline)
[FAIL] hard budget BenchmarkHistoricalJobLookup/list_history_page.op_ms: op=lte observed=... limit=... ... 
```

### Exit codes

`compare` returns:

- `0`: all history comparisons passed and all supplied budget configs passed
  (warnings/soft warnings may be printed).
- `1`: at least one regression/fixture mismatch, budget failure (including
  soft with `--fail-soft`), `--fail-missing` missing result, or no comparable
  metrics.
- `2`: usage error, unreadable/malformed input metrics, missing/unreadable
  baseline entry, artifact checksum/count mismatch, profile mismatch, or
  invalid tolerance/config input.

`record` returns `0` on success and `2` on usage/validation/conflict errors;
`report` returns `0` on success and `2` on missing entries or integrity
errors.

## Provenance and integrity rules

Every entry's `provenance.env` is line-oriented `key=value` (repeatable
`source=`, `caveat=`, and `artifact` fields). Required fields are
`schema_version=1`, `release`, `commit`, `captured_at`, and `profile`;
`entry`, `host`, `toolchain`, `purpose`, `label`, `artifact`,
`artifact_sha256`, `records`, sources, and caveats are recorded by `record`.
`source=`, `host`, `purpose`, and `caveat` values must be single-line;
newlines are rejected. The artifact is kept byte-for-byte as concatenated
JSONL; do not hand-edit metrics in history entries because checksums and
record counts are verified. To correct provenance or re-capture, regenerate
the entry with `record --force` from the original artifact, or add a new
entry.

Historical entries from earlier captures may carry caveats that make direct
comparisons invalid (uncommitted working-tree changes, near-full ext4, tmpfs
vs ext4, changed harness layout, single samples). Those caveats are part of the provenance
header of each comparison and the checked-in report. Treat a baseline as
evidence for the fixture/environment it actually describes; create a new
release entry from fresh captured metrics on the qualification runner when
tolerances or the host class change.

## Tests and targeted validation

```sh
scripts/benchmark-history-test.sh
```

The deterministic test script uses temporary fixture JSONL records with fixed
`recordedAt` timestamps and covers:

- `record` provenance, record-count/artifact writing, duplicate refusal, and
  malformed-input rejection.
- Self-comparison pass and provenance in the report; lower-is-better and
  higher-is-better regressions with actionable failure lines; within-tolerance
  pass; default, pattern, file, and CLI tolerance precedence; malformed
  tolerance input; fixture mismatch; missing metric/benchmark warning versus
  `--fail-missing`; ignored metric; unrelated-only failure; latest canonical
  selection with override exclusion and explicit override selection.
- Existing budget config integration through `scripts/check-benchmark-budgets`
  when Go is available: passing config, hard budget failure, history
  regression with a passing absolute budget, and unreadable config error.
- Deterministic `report` output, entry/release filtering, trend text, and
  artifact checksum rejection.

Targeted validation used for the checked-in entries and report (no full
benchmark suite runs):

```sh
scripts/benchmark-history-test.sh
scripts/benchmark-history.sh compare \
  --baseline latest --current testdata/benchmarks/smoke-73b557c.jsonl
scripts/benchmark-history.sh compare \
  --baseline latest \
  --current testdata/benchmarks/history/v0.3.25-73b557c-full/metrics.jsonl
scripts/benchmark-history.sh compare \
  --baseline v0.3.25-73b557c-override-publication-recovery-100k \
  --current testdata/benchmarks/publication-recovery-100k-override-73b557c.jsonl \
  --report testdata/benchmarks/history/comparison-example-v0.3.25-override.txt
scripts/benchmark-history.sh report \
  --output testdata/benchmarks/history/report-v0.3.25.md
```

## Release qualification and CI usage notes

- **Deterministic tool self-test:** `make test-benchmark-history`
  (`scripts/benchmark-history-test.sh`) exercises record/compare/report,
  provenance/tamper rejection, and budget integration without running the
  benchmark suite. It is wired into `make release-qualify`,
  `scripts/release-check.sh` (gate label `benchmark history tool tests`), CI
  `correctness`, and the nightly and release `consistency-qualification` jobs; a
  regression fails the gate with a non-zero exit. It does not replace the
  opt-in full-metrics comparison below.
- **Smoke CI:** after `scripts/benchmarks.sh --mode smoke --metrics FILE`,
  run `scripts/benchmark-history.sh compare --current FILE --baseline latest
  --config scripts/benchmark-budgets/smoke.yaml`. This combines absolute
  smoke budgets with history regression checks against the newest canonical
  smoke entry. Missing/overridden baselines are explicit in the provenance
  header and exit codes.
- **Full release qualification:** after capturing full metrics (one or more
  JSONL files), run `compare` with repeated `--current` flags, the full budget
  config, `--report FILE`, and optionally `--fail-soft` or
  `--tolerance-pct`. Existing release-check opt-in via
  `SANDMAN_BENCH_QUALIFY_METRICS` continues to evaluate absolute full budgets;
  history comparison is an additive step and does not alter existing budget
  configs or release-check behavior. Record a new entry only from reviewed,
  real captured metrics; never copy an older entry forward or fabricate a
  current-release capture.
- **No trend is honest:** if the current release has not been captured, the
  history report shows the releases that exist and comparison headers name the
  actual baseline release/commit. An absent `v0.3.29` capture is reported as
  missing, not inferred from `v0.3.25`.
