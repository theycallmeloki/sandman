#!/usr/bin/env bash
# Run the reproducible benchmark suites with smoke or full fixtures and
# optionally enforce regression thresholds on any reported metric.
#
# Usage:
#   scripts/benchmarks.sh [--mode smoke|full] [--focused]
#                         [--bench REGEX] [--metrics FILE]
#                         [--thresholds FILE] [--strict-thresholds]
#                         [--transfer-faults]
#
# Modes:
#   smoke  CI/developer defaults: bounded fixtures, seconds to run (default)
#   full   release-review target sizes: 100k jobs/commits/revisions, 1M
#          deliveries/retention dirs, 10k backfill items, 32/64/128
#          publishers, 10 GiB worker input transfer, 100k ingestion files,
#          100 dashboard clients, backup under sustained write load, and the
#          operations provenance/deep-check/connector/event/explorer/usage
#          fixtures
#          (the 100 GiB / 1M-file transfer qualification fixtures are opt-in
#          via --bench and are not auto-selected in full mode)
#
# Focused mode runs only the concurrent publication benchmark at smoke scale
# unless --mode full is also given.
#
# --transfer-faults runs the bounded deterministic transfer qualification
# fault/cancellation/backpressure/fairness/cache/disk-pressure scenarios
# (TestTransferQualification*) instead of the benchmark suite. It requires no
# Docker, network, or large filesystem and cannot be combined with --focused,
# --bench, --metrics, --thresholds, or --strict-thresholds.
#
# --metrics FILE appends each reported benchmark as one JSON line for
# structured baseline capture (same as SANDMAN_BENCH_METRICS_FILE). FILE is
# truncated before the run.
#
# Threshold file format (one per line, # comments allowed):
#   BenchmarkName.metric=MAX_VALUE
# Example:
#   BenchmarkColdDaemonStartup.op_ms=250
#   BenchmarkConcurrentPublication.small_write_after_large_end=0
# Thresholds fail the script when an observed metric is greater than the
# configured maximum. Configured keys that never appear warn (or fail with
# --strict-thresholds). Metric names are the ones printed by the Go
# benchmark output after ns/op (e.g. op_ms, fixture_mb, peak_rss_mb,
# small_write_after_large_end, throughput_ops_per_s).
set -euo pipefail

cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if [ -d "${HOME}/.local/bin" ]; then
  PATH="${HOME}/.local/bin:${PATH}"
  export PATH
fi
: "${GOTOOLCHAIN:=go1.26.5}"
export GOTOOLCHAIN

usage() {
  sed -n '2,42p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//' >&2
}

mode="${SANDMAN_BENCH_MODE:-smoke}"
focused=0
bench_regex=""
metrics="${SANDMAN_BENCH_METRICS_FILE:-}"
thresholds="${SANDMAN_BENCH_THRESHOLDS:-}"
strict=0
transfer_faults=0

while [ $# -gt 0 ]; do
  case "$1" in
    --mode)
      [ $# -ge 2 ] || { echo "benchmarks: --mode needs a value" >&2; exit 2; }
      mode="$2"; shift 2 ;;
    --focused) focused=1; shift ;;
    --bench)
      [ $# -ge 2 ] || { echo "benchmarks: --bench needs a regex" >&2; exit 2; }
      bench_regex="$2"; shift 2 ;;
    --metrics)
      [ $# -ge 2 ] || { echo "benchmarks: --metrics needs a file" >&2; exit 2; }
      metrics="$2"; shift 2 ;;
    --thresholds)
      [ $# -ge 2 ] || { echo "benchmarks: --thresholds needs a file" >&2; exit 2; }
      thresholds="$2"; shift 2 ;;
    --strict-thresholds) strict=1; shift ;;
    --transfer-faults) transfer_faults=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "benchmarks: unknown argument: $1 (try --help)" >&2; exit 2 ;;
  esac
done

case "$mode" in
  smoke|full) ;;
  *) echo "benchmarks: invalid mode '$mode' (want smoke or full)" >&2; exit 2 ;;
esac

if [ "$transfer_faults" -eq 1 ]; then
  if [ "$focused" -eq 1 ] || [ -n "$bench_regex" ] || [ -n "$metrics" ] || [ -n "$thresholds" ] || [ "$strict" -eq 1 ]; then
    echo "benchmarks: --transfer-faults cannot be combined with --focused, --bench, --metrics, --thresholds, or --strict-thresholds" >&2
    exit 2
  fi
  echo "==> transfer fault qualification scenarios (bounded deterministic; mode=$mode)" >&2
  CGO_ENABLED=0 scripts/run-selected-tests go test . -run '^TestTransferQualification' -count=1 -timeout 5m -v
  exit $?
fi

if [ -n "$bench_regex" ]; then
  regex="$bench_regex"
elif [ "$focused" -eq 1 ]; then
  regex='^BenchmarkConcurrentPublication$'
elif [ "$mode" = "smoke" ]; then
  regex='^Benchmark(ColdDaemonStartup|HistoricalJobLookup|PublicationRecovery|BackfillPlanning|BackfillScaling|RepositoryStartup|TriggerRecovery|BackupWithCAS|BackupUnderLoad|RetentionSweep|ConcurrentPublication|ConcurrentPublicationScale|WorkerInputTransfer|DirectoryIngestion|DashboardQueries|IndexQuery|OperationsMatrix|LargeObjectTransfer|SmallFileTransfer)$'
else
  regex='^Benchmark(ColdDaemonStartup|HistoricalJobLookup|PublicationRecovery|BackfillPlanning|BackfillScaling|RepositoryStartup|TriggerRecovery|BackupWithCAS|BackupUnderLoad|RetentionSweep|ConcurrentPublication|ConcurrentPublicationScale|WorkerInputTransfer|DirectoryIngestion|DashboardQueries|IndexQuery|OperationsMatrix)$'
fi

if [ -n "$thresholds" ] && [ ! -r "$thresholds" ]; then
  echo "benchmarks: threshold file not readable: $thresholds" >&2
  exit 2
fi

if [ -n "$metrics" ]; then
  if ! : > "$metrics" 2>/dev/null; then
    echo "benchmarks: cannot write metrics file: $metrics" >&2
    exit 2
  fi
  export SANDMAN_BENCH_METRICS_FILE="$metrics"
fi

export SANDMAN_BENCH_MODE="$mode"
log=$(mktemp "${TMPDIR:-/tmp}/sandman-bench.XXXXXX")
tmp_root=""
cleanup() {
  rm -f "$log"
  if [ -n "$tmp_root" ]; then
    rm -rf "$tmp_root"
  fi
}
trap cleanup EXIT
if [ "$mode" = "full" ] && [ -z "${SANDMAN_BENCH_TMPDIR:-}" ]; then
  # The 1M-job retention fixture needs ~3M inodes; use the repository's
  # filesystem instead of a possibly small-inode tmpfs /tmp.
  tmp_root=$(mktemp -d "${PWD}/.sandman-bench.XXXXXX")
  export SANDMAN_BENCH_TMPDIR="$tmp_root"
fi

echo "==> mode=$mode regex=$regex${SANDMAN_BENCH_TMPDIR:+ tmpdir=$SANDMAN_BENCH_TMPDIR}${metrics:+ metrics=$metrics}" >&2
if ! scripts/run-selected-tests go test . -run '^$' -bench "$regex" -benchtime=1x -count=1 2>&1 | tee "$log"; then
  exit 1
fi

if [ -z "$thresholds" ]; then
  exit 0
fi

awk -v strict="$strict" '
  function trim(s) { gsub(/^[ \t]+|[ \t]+$/, "", s); return s }
  FNR == NR {
    line = trim($0)
    if (line == "" || substr(line, 1, 1) == "#") next
    eq = index(line, "=")
    if (eq == 0) {
      printf "benchmarks: malformed threshold line: %s\n", line > "/dev/stderr"
      bad_input = 1
      next
    }
    key = trim(substr(line, 1, eq - 1))
    val = trim(substr(line, eq + 1)) + 0
    thresh[key] = val
    configured[key] = 1
    next
  }
  $1 ~ /^Benchmark/ {
    name = $1
    sub(/-[0-9]+$/, "", name)
    for (i = 3; i + 1 <= NF; i += 2) {
      val = $(i) + 0
      metric = $(i + 1)
      key = name "." metric
      seen[key] = 1
      if (key in configured) {
        checked++
        if (val > thresh[key]) {
          failed++
          printf "THRESHOLD FAIL %s = %g > %g\n", key, val, thresh[key] > "/dev/stderr"
          bad = 1
        }
      }
    }
  }
  END {
    if (bad_input) exit 2
    missing = 0
    for (key in configured) {
      if (!(key in seen)) {
        missing++
        printf "benchmarks: threshold key not observed in this run: %s\n", key > "/dev/stderr"
      }
    }
    if (strict && missing > 0) bad = 1
    if (checked == 0) {
      printf "benchmarks: no configured thresholds matched the benchmark output\n" > "/dev/stderr"
      if (strict) bad = 1
    }
    if (bad) exit 1
    printf "==> thresholds: %d metric(s) checked, all within limits\n", checked > "/dev/stderr"
  }
' "$thresholds" "$log"
