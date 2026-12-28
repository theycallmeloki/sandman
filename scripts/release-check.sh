#!/usr/bin/env bash
# Pre-release gate: the version about to be tagged must already be the
# worker image pin, and a binary built from this tree must report it.
#
# The pin is written twice — the hook ConfigMap's `workerImage` and the
# sync test's `init.image` assertion — so a release that updates one and
# not the other ships a stale or inconsistent worker. The registry is
# compared too (it is part of the image reference), but the actionable
# suffix is reported separately.
#
# Usage: scripts/release-check.sh <version> [--no-build]
#   --no-build  skip the go build/version check (no toolchain, e.g. CI).
#
# Release qualification gates: pin/version checks are followed by bounded,
# deterministic gates (lifecycle/state docs policy, historical-execution
# cross-feature, investigation correctness fixtures (snapshots, predecessor
# attribution, destination lifecycle, focus, reproducible links),
# binary installation and release discovery fixtures,
# promotion-quality qualification (promotion/quality/recovery
# and revision-assessment fixtures plus revision-assessment
# promotion/operator surfaces), deep-check fixtures, backup property/
# fault-injection fixtures, lifecycle models, long-chain workflow invariants,
# local-first offline quickstart smoke, JSON contracts, dataset contract and
# drift fixtures, architecture boundaries, compatibility matrix,
# compatibility harness library self-test (extracted scripts/lib/compat
# components), released-binary compatibility harness self-test, release-note
# generation and
# compatibility publication tests, bounded qualification benchmark profile,
# reference document-intelligence workflow, benchmark history tool tests,
# qualification registry/matrix freshness checks, selected test inventory and
# release-critical guarantee coverage, and
# smoke/full/qualification benchmark budget config validation). The reference
# workflow requires python3. The network/Docker
# released-binary matrix (make test-compatibility-releases / the
# compatibility-releases workflow) is opt-in and is not run here. `--no-build`
# skips only the temp binary build/version check; the gates still run when Go
# is available, and when no toolchain is present the static docs check runs
# and the pin-only check remains available. No full benchmark or docker
# conformance suite runs here; set SANDMAN_RELEASE_QUALIFY_BENCHMARK_SMOKE=1 to
# opt into the bounded smoke benchmark profile.
#
# Benchmark budget qualification: every run validates the machine-readable
# smoke/full budget configs (structure, invariants, comparisons). Routine runs
# never execute the full/10 GiB benchmark suite. To evaluate already-captured
# full-qualification JSONL metrics, set SANDMAN_BENCH_QUALIFY_METRICS to one or
# more comma-separated files (hard violations fail; set
# SANDMAN_BENCH_QUALIFY_FAIL_SOFT=1 to also fail soft budget warnings).
set -euo pipefail

cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

hook_file="deploy/k8s/hook-configmap.yaml"
test_file="deploy/k8s/test/sync.test.js"

usage() {
  cat >&2 <<'EOF'
usage: scripts/release-check.sh <version> [--no-build]

  <version>   release version without the leading v (e.g. 0.2.58)
  --no-build  skip building a temp binary and checking -version
EOF
}

fail() {
  printf 'release-check: %s\n' "$*" >&2
  exit 1
}

run_make_gate() {
  label=$1
  target=$2
  printf 'release-check: gate: %s\n' "$label" >&2
  command -v make >/dev/null 2>&1 || fail "make not found on PATH; cannot run gate: $label"
  make --no-print-directory "$target" || fail "gate failed: $label"
}

version=
build=1
for arg in "$@"; do
  case "$arg" in
    --no-build) build=0 ;;
    -h|--help) usage; exit 0 ;;
    -*) fail "unknown flag: $arg (try --help)" ;;
    *)
      [ -z "$version" ] || fail "unexpected extra argument: $arg"
      version=$arg
      ;;
  esac
done

[ -n "$version" ] || { usage; exit 2; }
version=${version#v}
printf '%s\n' "$version" | grep -Eq '^[0-9A-Za-z][0-9A-Za-z._-]*$' \
  || fail "invalid version '$version'"

# Pin lookup. Both files are single-line anchors; if either format changes
# the empty extraction is itself a failure rather than a silent pass.
hook_image=$(sed -n "s/.*const workerImage = '\([^']*\)'.*/\1/p" "$hook_file" | head -n 1)
test_image=$(sed -n "s/.*assert\.strictEqual(init\.image, '\([^']*\)').*/\1/p" "$test_file" | head -n 1)
[ -n "$hook_image" ] || fail "could not find the workerImage pin in $hook_file"
[ -n "$test_image" ] || fail "could not find the init.image pin in $test_file"

# k8s manifests sometimes carry an explicit docker: scheme; the registry
# parsing below only cares about the reference itself.
strip_scheme() {
  printf '%s' "$1" | sed -E 's#^docker(://|:)##'
}
ref_registry() {
  case "$1" in
    */*) printf '%s' "${1%/*}" ;;
    *) printf '' ;;
  esac
}
ref_suffix() {
  printf '%s' "${1##*/}"
}

hook_ref=$(strip_scheme "$hook_image")
test_ref=$(strip_scheme "$test_image")
suffix="sandman:worker-v${version}"
registry=$(ref_registry "$hook_ref")
if [ -n "$registry" ]; then
  expected="${registry}/${suffix}"
else
  expected="$suffix"
fi

mismatch=0
if [ "$hook_ref" != "$expected" ]; then mismatch=1; fi
if [ "$test_ref" != "$expected" ]; then mismatch=1; fi

if [ "$mismatch" -ne 0 ]; then
  echo "release-check: worker image pin does not match release $version" >&2
  echo "  expected: $expected" >&2
  echo "  found:    $hook_ref  ($hook_file)" >&2
  echo "  found:    $test_ref  ($test_file)" >&2
  echo "  expected suffix: $suffix" >&2
  echo "  found suffix:    $(ref_suffix "$hook_ref")  ($hook_file)" >&2
  echo "  found suffix:    $(ref_suffix "$test_ref")  ($test_file)" >&2
  echo "remedy: update both pins together (scripts/rollout-worker.sh ${version} rewrites them;" >&2
  echo "        add --yes to build, push and roll), then re-run make release-check VERSION=${version}." >&2
  exit 1
fi
printf 'release-check: pin matches %s\n' "$expected"

# Public/private boundary and release-hygiene gate. Secret scanning runs in
# CI with the pinned gitleaks binary; the local gate stays dependency-free.
printf 'release-check: gate: public/private release hygiene\n' >&2
./scripts/release-hygiene.sh || fail "gate failed: release hygiene"

# Lifecycle/state docs policy plus bounded deterministic qualification gates.
# The label after "gate failed:" names the failing gate; each underlying make
# target keeps its own -count=1 and -timeout bounds.
budget_checker="./scripts/check-benchmark-budgets"
smoke_budget="./scripts/benchmark-budgets/smoke.yaml"
full_budget="./scripts/benchmark-budgets/full.yaml"
qualification_budget="./scripts/benchmark-budgets/qualification.yaml"

if command -v go >/dev/null 2>&1; then
  printf 'release-check: gate: lifecycle/state docs policy\n' >&2
  ./scripts/check-lifecycle-docs-policy.sh \
    || fail "gate failed: lifecycle/state docs policy"

  # Promotion-quality qualification enters through its aggregate target;
  # consistency component gates are invoked individually here (rather than
  # through qualify-consistency) so each regression reports its own
  # release-check gate label. `make release-qualify` runs the same
  # promotion-quality/consistency set through qualify-promotion-quality and
  # qualify-consistency without duplicating runs.
  run_make_gate "historical-execution cross-feature suite" test-historical-execution
  run_make_gate "investigation correctness fixtures (snapshots, attribution, destination lifecycle, focus, reproducible links)" test-investigation-correctness
  run_make_gate "binary install and release discovery fixtures" test-install-release-discovery
  run_make_gate "promotion-quality qualification suite" qualify-promotion-quality
  run_make_gate "deep-check consistency fixtures" test-deep-check
  run_make_gate "backup property and fault-injection fixtures" test-backup-properties
  run_make_gate "lifecycle model properties" test-lifecycle
  run_make_gate "workflow invariant harness (long-chain, boundary faults, retained revisions)" test-workflow-invariants
  run_make_gate "local-first offline quickstart smoke" test-local-first-smoke
  run_make_gate "JSON output contracts" test-json-contracts
  run_make_gate "dataset contract and drift fixtures" test-contracts
  run_make_gate "architecture boundary tests" test-architecture
  run_make_gate "compatibility matrix" test-compatibility
  run_make_gate "compatibility harness library self-test" test-compatibility-lib
  run_make_gate "released-binary compatibility harness self-test" test-compatibility-binary
  run_make_gate "release-note generation and compatibility publication tests" test-release-notes
  run_make_gate "bounded qualification benchmark profile" benchmark-qualification
  run_make_gate "benchmark history tool tests" test-benchmark-history
  run_make_gate "reference document-intelligence workflow" test-reference-document-intelligence
  run_make_gate "reference examples (local document-intelligence, data-engineering, distributed GPU)" test-reference-examples
  run_make_gate "qualification registry declarations" check-qualification-registry
  run_make_gate "qualification matrix freshness" check-qualification-matrix
  run_make_gate "capability support matrix" check-capability-support-matrix
  run_make_gate "selected test inventory and release-critical guarantee coverage" check-test-inventory

  # Benchmark budgets: validate config structure on every release check. This
  # is non-flaky and needs no benchmark run; captured full metrics are opt-in.
  "$budget_checker" --validate-config \
    --config "$smoke_budget" --config "$full_budget" --config "$qualification_budget" \
    || fail "benchmark budget config validation failed"

  if [ "${SANDMAN_RELEASE_QUALIFY_BENCHMARK_SMOKE:-0}" = "1" ]; then
    run_make_gate "benchmark smoke profile" benchmark-smoke
  fi
elif [ "$build" -eq 0 ]; then
  ./scripts/check-lifecycle-docs-policy.sh --static-only \
    || fail "gate failed: lifecycle/state docs policy (static)"
  ./scripts/check-capability-support-matrix.sh \
    || fail "gate failed: capability support matrix (static)"
  echo "release-check: go test gates skipped (go not found; --no-build pin-only check)"
  echo "release-check: benchmark budget config validation skipped (go not found; --no-build pin-only check)"
else
  fail "go not found on PATH; cannot run release qualification gates (use --no-build to check pins/docs only)"
fi

qualify_metrics="${SANDMAN_BENCH_QUALIFY_METRICS:-}"
if [ -n "$qualify_metrics" ]; then
  command -v go >/dev/null 2>&1 \
    || fail "go not found on PATH; cannot evaluate SANDMAN_BENCH_QUALIFY_METRICS"
  budget_args=(--config "$full_budget")
  IFS=',' read -r -a metric_files <<< "$qualify_metrics"
  for f in "${metric_files[@]}"; do
    [ -n "$f" ] || fail "empty path in SANDMAN_BENCH_QUALIFY_METRICS"
    [ -r "$f" ] || fail "SANDMAN_BENCH_QUALIFY_METRICS file not readable: $f"
    budget_args+=(--metrics "$f")
  done
  if [ "${SANDMAN_BENCH_QUALIFY_FAIL_SOFT:-0}" = "1" ]; then
    budget_args+=(--fail-soft)
  fi
  "$budget_checker" "${budget_args[@]}" \
    || fail "benchmark qualification metrics failed full-profile budgets"
  printf 'release-check: benchmark qualification metrics passed (%s)\n' "$qualify_metrics"
fi

if [ "$build" -eq 0 ]; then
  echo "release-check: binary version check skipped (--no-build)"
else
  command -v go >/dev/null 2>&1 \
    || fail "go not found on PATH; use --no-build to check the pin only"

  tmpdir=$(mktemp -d) || fail "mktemp failed"
  trap 'rm -rf "$tmpdir"' EXIT

  CGO_ENABLED=0 go build -trimpath -ldflags "-X main.Version=${version}" \
    -o "$tmpdir/sandman" . \
    || fail "go build failed"

  # -version also probes the daemon, which may be absent; only the first
  # line is the baked binary version.
  version_out=$("$tmpdir/sandman" -version 2>&1) || fail "sandman -version failed"
  got=$(printf '%s\n' "$version_out" | sed -n '1s/^sandman //p')
  if [ "$got" != "$version" ]; then
    echo "release-check: binary version mismatch" >&2
    echo "  expected: sandman $version" >&2
    echo "  found:    ${version_out%%$'\n'*}" >&2
    exit 1
  fi
  printf 'release-check: sandman -version reports %s\n' "$got"
fi

echo "release-check: OK"
