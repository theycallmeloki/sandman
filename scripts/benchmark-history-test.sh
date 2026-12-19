#!/usr/bin/env bash
# Deterministic self-contained tests for scripts/benchmark-history.sh.
#
# Uses only temporary fixture metrics (no benchmark execution, no network,
# fixed timestamps). Targeted budget-config integration uses the existing
# scripts/check-benchmark-budgets Go checker when Go is available.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
TOOL="$ROOT/scripts/benchmark-history.sh"
CHECKER="$ROOT/scripts/check-benchmark-budgets"

if [ ! -x "$TOOL" ]; then
  echo "benchmark-history-test: $TOOL is not executable" >&2
  exit 1
fi

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-bench-history-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

out="$tmp/out.txt"
expect_rc() {
  local want="$1"
  shift
  local rc=0
  set +e
  "$@" > "$out" 2>&1
  rc=$?
  set -e
  if [ "$rc" -ne "$want" ]; then
    echo "benchmark-history-test: FAIL: expected exit $want, got $rc: $*" >&2
    cat "$out" >&2
    exit 1
  fi
}
assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "benchmark-history-test: FAIL: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}
assert_not_has() {
  if grep -Fq -- "$1" "$out"; then
    echo "benchmark-history-test: FAIL: output unexpectedly contains '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}
fail() {
  echo "benchmark-history-test: FAIL: $*" >&2
  exit 1
}

base="$tmp/base.jsonl"
cat > "$base" <<'EOF'
{"schemaVersion":1,"benchmark":"BenchmarkAlpha","mode":"smoke","recordedAt":"2026-01-01T00:00:00Z","metrics":{"jobs":100,"op_ms":10,"peak_rss_mb":50,"throughput_ops_per_s":1000,"latency_p95_ms":2,"cpu_ms":5,"correct":1}}
{"schemaVersion":1,"benchmark":"BenchmarkBeta/items=100/update_item_write","mode":"smoke","recordedAt":"2026-01-01T00:00:01Z","metrics":{"items":100,"op_ms":4,"op_alloc_mb":2,"write_syscall_bytes":1000}}
EOF

hist="$tmp/history"
commit="0123456789abcdef0123456789abcdef01234567"

# 1. Record baseline entry with provenance.
expect_rc 0 "$TOOL" record --history-dir "$hist" --release v9.9.9 --commit "$commit" \
  --metrics "$base" --captured-at "2026-01-01T00:00:00Z..2026-01-01T00:00:01Z" \
  --source "fixture:base.jsonl" --host "fixture-host" --toolchain "go fixture" \
  --purpose "deterministic unit fixture" --caveat "fixture caveat"
assert_has "recorded entry v9.9.9-0123456-smoke (2 records, profile=smoke, label=smoke)"
prov="$hist/v9.9.9-0123456-smoke/provenance.env"
[ -f "$prov" ] || fail "missing provenance.env"
for needle in \
  "release=v9.9.9" \
  "commit=$commit" \
  "captured_at=2026-01-01T00:00:00Z..2026-01-01T00:00:01Z" \
  "source=fixture:base.jsonl" \
  "host=fixture-host" \
  "toolchain=go fixture" \
  "purpose=deterministic unit fixture" \
  "profile=smoke" \
  "label=smoke" \
  "artifact=metrics.jsonl" \
  "records=2" \
  "caveat=fixture caveat"; do
  grep -Fq -- "$needle" "$prov" || fail "provenance missing '$needle'"
done

# Duplicate entry is refused without --force; malformed metrics are refused.
expect_rc 2 "$TOOL" record --history-dir "$hist" --release v9.9.9 --commit "$commit" --metrics "$base"
assert_has "entry already exists"
printf '%s\n' '{"schemaVersion":1,"benchmark":"Bad","mode":"smoke"}' > "$tmp/bad.jsonl"
expect_rc 2 "$TOOL" record --history-dir "$hist" --release v9.9.9 --commit "$commit" --metrics "$tmp/bad.jsonl" --profile smoke --force

# 2. Compare identical metrics: pass with provenance in the report.
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$base" \
  --report "$tmp/self-report.txt"
assert_has "baseline_release=v9.9.9"
assert_has "baseline_commit=$commit"
assert_has "baseline_caveat=fixture caveat"
assert_has "baseline_source=fixture:base.jsonl"
assert_has "[PASS] BenchmarkAlpha.op_ms: current=10 baseline=10"
assert_has "benchmark-history history: profile=smoke baseline=v9.9.9-0123456-smoke compared="
assert_has "benchmark-history compare: PASS"
[ -s "$tmp/self-report.txt" ] || fail "report file not written"
grep -Fq "baseline_entry=v9.9.9-0123456-smoke" "$tmp/self-report.txt" || fail "report file missing provenance"

# 3. Lower-is-better regression beyond tolerance fails actionably.
sed 's/"op_ms":10/"op_ms":13/' "$base" > "$tmp/regress-op.jsonl"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/regress-op.jsonl"
assert_has "[FAIL] BenchmarkAlpha.op_ms: current=13 baseline=10 delta=+30.00% tolerance=25% limit=12.5 direction=lower-is-better"
assert_has "regression: exceeded tolerance"
assert_has "benchmark-history compare: FAIL"

# 4. Higher-is-better throughput drop below the tolerance floor fails.
sed 's/"throughput_ops_per_s":1000/"throughput_ops_per_s":500/' "$base" > "$tmp/regress-thr.jsonl"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/regress-thr.jsonl"
assert_has "[FAIL] BenchmarkAlpha.throughput_ops_per_s: current=500 baseline=1000"
assert_has "direction=higher-is-better"
assert_has "regression: below floor"

# 5. Within tolerance passes; explicit default/pattern/file/spec overrides apply.
sed 's/"op_ms":10/"op_ms":11/' "$base" > "$tmp/plus10.jsonl"
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/plus10.jsonl"
assert_has "[PASS] BenchmarkAlpha.op_ms: current=11 baseline=10 delta=+10.00% tolerance=25%"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/plus10.jsonl" --tolerance-pct 5
assert_has "[FAIL] BenchmarkAlpha.op_ms"
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/plus10.jsonl" \
  --tolerance-pct 5 --tolerance "BenchmarkAlpha.op_ms=15"
assert_has "tolerance=15%"
printf '# fixture tolerances\nBenchmarkAlpha.*=5\n*=40\n' > "$tmp/tolerances.txt"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/plus10.jsonl" \
  --tolerances "$tmp/tolerances.txt"
assert_has "tolerance=5%"
printf 'BenchmarkAlpha.op_ms=15\n' > "$tmp/tolerances2.txt"
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/plus10.jsonl" \
  --tolerances "$tmp/tolerances2.txt"
printf 'not-a-tolerance\n' > "$tmp/bad-tol.txt"
expect_rc 2 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/plus10.jsonl" \
  --tolerances "$tmp/bad-tol.txt"

# 6. Fixture/invariant mismatch fails instead of comparing different fixtures.
sed 's/"jobs":100/"jobs":101/' "$base" > "$tmp/fixture-mismatch.jsonl"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/fixture-mismatch.jsonl"
assert_has "[FAIL] BenchmarkAlpha.jobs: current=101 baseline=100"
assert_has "fixture/invariant mismatch"

# 7. Missing baseline metric: warning by default, failure with --fail-missing.
sed 's/"cpu_ms":5,//' "$base" > "$tmp/missing-metric.jsonl"
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/missing-metric.jsonl"
assert_has "[MISSING] BenchmarkAlpha.cpu_ms: absent from current metrics"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/missing-metric.jsonl" --fail-missing
assert_has "[FAIL] BenchmarkAlpha.cpu_ms: absent from current metrics"
assert_has "--fail-missing"

# Missing benchmark: warning by default and failure with --fail-missing.
head -n 1 "$base" > "$tmp/missing-benchmark.jsonl"
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/missing-benchmark.jsonl"
assert_has "[MISSING] benchmark BenchmarkBeta/items=100/update_item_write"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/missing-benchmark.jsonl" --fail-missing
assert_has "[FAIL] benchmark BenchmarkBeta/items=100/update_item_write"

# 8. Ignore metric skips its regression.
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/regress-op.jsonl" \
  --ignore-metric "BenchmarkAlpha.op_ms"
assert_has "ignored=1"
assert_not_has "[FAIL]"

# 9. No overlapping metrics fails instead of silently passing.
printf '%s\n' '{"schemaVersion":1,"benchmark":"BenchmarkUnrelated","mode":"smoke","recordedAt":"2026-01-01T00:00:00Z","metrics":{"op_ms":1}}' > "$tmp/unrelated.jsonl"
expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$tmp/unrelated.jsonl"
assert_has "[NEW] benchmark BenchmarkUnrelated"
assert_has "[FAIL] no comparable baseline/current metrics found"

# 10. Latest selection prefers the newest canonical entry; overrides are not
# auto-selected but can be compared explicitly.
expect_rc 0 "$TOOL" record --history-dir "$hist" --release v9.9.10 --commit "1111111111111111111111111111111111111111" \
  --metrics "$base" --captured-at "2026-02-01T00:00:00Z" --host fixture-host --toolchain "go fixture" \
  --purpose newer-baseline --caveat newer-caveat
expect_rc 0 "$TOOL" record --history-dir "$hist" --release v9.9.9 --commit "$commit" \
  --profile smoke --label override-newer --metrics "$base" --captured-at "2026-12-31T00:00:00Z" \
  --host fixture-host --toolchain "go fixture" --purpose override-baseline --caveat override-caveat
expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline latest --current "$base"
assert_has "baseline_entry=v9.9.10-1111111-smoke"
assert_has "baseline_release=v9.9.10"
assert_has "baseline_caveat=newer-caveat"
assert_not_has "override-caveat"
expect_rc 0 "$TOOL" compare --history-dir "$hist" \
  --baseline v9.9.9-0123456-override-newer --current "$base"
assert_has "baseline_caveat=override-caveat"
assert_has "baseline_label=override-newer"

# 11. Existing budget config integration through check-benchmark-budgets.
if command -v go >/dev/null 2>&1; then
  cfg="$tmp/budget.yaml"
  cat > "$cfg" <<'EOF'
schemaVersion: 1
profile: smoke
policy:
  defaultAggregation: median
  softViolations: warn
  failOnMissingRequired: false
rules:
  - benchmark: BenchmarkAlpha
    checks:
      - {metric: op_ms, op: lte, value: 12, severity: hard}
EOF
  expect_rc 0 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 --current "$base" --config "$cfg"
  assert_has "=== budget config: $cfg ==="
  assert_has "benchmark-budgets: PASS"
  expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 \
    --current "$tmp/regress-op.jsonl" --config "$cfg"
  assert_has "[FAIL] hard budget BenchmarkAlpha.op_ms"
  assert_has "benchmark-budgets: FAIL"
  # History regression failure is reported even when the absolute budget passes.
  cfg_pass="$tmp/budget-pass.yaml"
  cat > "$cfg_pass" <<'EOF'
schemaVersion: 1
profile: smoke
rules:
  - benchmark: BenchmarkAlpha
    checks:
      - {metric: op_ms, op: lte, value: 100, severity: hard}
EOF
  expect_rc 1 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 \
    --current "$tmp/regress-op.jsonl" --config "$cfg_pass"
  assert_has "[FAIL] BenchmarkAlpha.op_ms: current=13 baseline=10"
  assert_has "benchmark-budgets: PASS"
  assert_has "benchmark-history compare: FAIL"
  expect_rc 2 "$TOOL" compare --history-dir "$hist" --baseline v9.9.9 \
    --current "$base" --config "$tmp/missing-config.yaml"
  assert_has "budget config not readable"
fi

# 12. Report mode is deterministic and includes provenance, inventory, metrics,
# and honest no-synthesis trend text.
expect_rc 0 "$TOOL" report --history-dir "$hist" --output "$tmp/report1.md"
cp "$out" "$tmp/stdout1.md"
expect_rc 0 "$TOOL" report --history-dir "$hist" --output "$tmp/report2.md"
cmp -s "$tmp/report1.md" "$tmp/report2.md" || fail "report output is not deterministic"
cmp -s "$tmp/stdout1.md" "$tmp/report2.md" || fail "report stdout/file differ"
assert_has "| \`v9.9.9-0123456-smoke\` |"
assert_has "| \`v9.9.10-1111111-smoke\` |"
assert_has "**Release:** \`v9.9.9\`"
assert_has "**Caveats:**"
assert_has "fixture caveat"
assert_has "### Baseline metrics (medians across records)"
assert_has "| \`BenchmarkAlpha\` |"
assert_has "Captured releases in this report: 2"
assert_has "Benchmark/metric pairs captured in more than one release: 11"
assert_has "Use \`scripts/benchmark-history.sh compare --current FILE --baseline latest\`"
expect_rc 0 "$TOOL" report --history-dir "$hist" --entry v9.9.9 --output "$tmp/report-one.md"
assert_has "**Release:** \`v9.9.9\`"
assert_not_has "**Release:** \`v9.9.10\`"
expect_rc 2 "$TOOL" report --history-dir "$hist" --entry no-such-entry
assert_has "no history entries match"

# 13. Tampered artifact is rejected via provenance checksum.
cp -R "$hist/v9.9.9-0123456-smoke" "$tmp/tampered"
printf '\n' >> "$tmp/tampered/metrics.jsonl"
expect_rc 2 "$TOOL" report --history-dir "$tmp" --entry tampered
assert_has "checksum mismatch"

echo "benchmark-history-test: PASS"
