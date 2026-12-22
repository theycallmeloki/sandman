#!/usr/bin/env bash
# Deterministic lifecycle/state documentation policy gate.
#
# This checks the small, fixed set of lifecycle and state-ownership documents
# the correctness and release-qualification gates depend on:
#   - required docs exist and are non-empty;
#   - relative Markdown links and heading anchors across README, CONTRIBUTING,
#     SECURITY, docs/, deploy/, and examples/ resolve (scripts/check-markdown-links.sh);
#   - required policy anchors are documented (the bounded lifecycle CI profile
#     and the generated state-ownership sync/regeneration command);
#   - the deterministic terminology guard checks current user docs and product
#     strings/CLI descriptions for development-history naming;
#   - unless --static-only is passed, bounded Go sync/alignment guards run to
#     keep the lifecycle models and the generated state-ownership doc in sync
#     with their code.
#
# It intentionally checks only these documents and a few targeted in-process
# Go packages. It never scans the full test suite, runs Docker, or executes
# benchmarks, so unrelated work cannot make the policy flaky.
#
# Usage: scripts/check-lifecycle-docs-policy.sh [--static-only]

set -euo pipefail

cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

static_only=0
for arg in "$@"; do
  case "$arg" in
    --static-only) static_only=1 ;;
    -h|--help)
      sed -n '2,21p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "lifecycle-docs-policy: unknown argument: $arg (try --help)" >&2
      exit 2
      ;;
  esac
done

failures=0
fail() {
  printf 'lifecycle-docs-policy: FAIL: %s\n' "$*" >&2
  failures=1
}

required_docs=(
  "docs/architecture/lifecycle-models.md"
  "docs/operations/state-ownership.md"
  "docs/operations/recovery-indexes.md"
  "docs/architecture/correctness-invariants.md"
)

for doc in "${required_docs[@]}"; do
  if [ ! -f "$doc" ]; then
    fail "required lifecycle/state document is missing: $doc"
    continue
  fi
  if [ ! -s "$doc" ]; then
    fail "required lifecycle/state document is empty: $doc"
  fi
done

require_anchor() {
  doc=$1
  text=$2
  [ -f "$doc" ] || return 0
  if ! grep -Fq -- "$text" "$doc"; then
    fail "$doc no longer documents required policy anchor: $text"
  fi
}

# Lifecycle CI profile and model/alignment suite references.
require_anchor "docs/architecture/lifecycle-models.md" "make test-lifecycle"
require_anchor "docs/architecture/lifecycle-models.md" "internal/lifecycle"
# State-ownership generation and sync-test references.
require_anchor "docs/operations/state-ownership.md" "TestStateOwnershipDocInSync"
require_anchor "docs/operations/state-ownership.md" "internal/stateinventory"
# Correctness index links to the lifecycle and historical-execution policies.
require_anchor "docs/architecture/correctness-invariants.md" "lifecycle-models.md"
require_anchor "docs/architecture/correctness-invariants.md" "historical-execution-regressions.md"

# Link guard: only the fixed lifecycle/state documents above are scanned.
# Fenced code blocks are skipped so shell examples are not mistaken for links.
check_doc_links() {
  doc=$1
  base_dir=$(dirname "$doc")
  links=$(
    awk '
      /^[[:space:]]*```/ { in_fence = !in_fence; next }
      !in_fence { print }
    ' "$doc" | grep -oE '\]\([^)]*\)' || true
  )
  [ -n "$links" ] || return 0

  while IFS= read -r raw; do
    [ -n "$raw" ] || continue
    target=${raw#](}
    target=${target%)}
    if [[ "$target" =~ ^\<([^>]+)\> ]]; then
      target=${BASH_REMATCH[1]}
    else
      target=${target%%[[:space:]]*}
    fi
    case "$target" in
      ""|\#*|http://*|https://*|mailto:*) continue ;;
    esac
    target=${target%%#*}
    [ -n "$target" ] || continue
    if [[ "$target" == /* ]]; then
      resolved=${target#/}
    else
      resolved="$base_dir/$target"
    fi
    if [ ! -e "$resolved" ]; then
      fail "$doc: broken relative link '$target' (resolved as $resolved)"
    fi
  done <<< "$links"
}

for doc in "${required_docs[@]}"; do
  [ -f "$doc" ] && check_doc_links "$doc"
done

echo "lifecycle-docs-policy: running internal Markdown link and anchor guard"
scripts/check-markdown-links.sh \
  || fail "internal Markdown link/anchor check failed (fix broken relative links or heading anchors; see docs/contributing/link-checking.md)"

echo "lifecycle-docs-policy: running terminology guard"
scripts/check-terminology.sh \
  || fail "terminology guard failed (name active product surfaces by behavior/contract/version; see docs/naming-and-archive-policy.md)"

if [ "$static_only" -eq 1 ]; then
  echo "lifecycle-docs-policy: static checks only (--static-only; Go sync guards skipped)"
elif command -v go >/dev/null 2>&1; then
  echo "lifecycle-docs-policy: running state-ownership doc sync guard"
  CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m ./internal/stateinventory \
    -run '^TestStateOwnershipDocInSync$' \
    || fail "state-ownership doc sync guard failed (regenerate docs/operations/state-ownership.md from internal/stateinventory)"

  echo "lifecycle-docs-policy: running state ownership registry guard"
  CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m . \
    -run '^TestStateOwnershipRegistryGuard$' \
    || fail "state ownership registry guard failed"

  echo "lifecycle-docs-policy: running lifecycle model alignment guards"
  CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m ./internal/lifecycle \
    -run '^(TestModelDefinitionsAreConsistentAndCovered|TestDefinitionsAreDeterministicAndStateless|TestBoundariesReferenceExistingCode|TestMachineStatesAlignWithRealConstants)$' \
    || fail "lifecycle model alignment guard failed"
else
  fail "go not found on PATH; cannot run lifecycle/state sync guards (use --static-only for pin-only checks)"
fi

if [ "$failures" -ne 0 ]; then
  echo "lifecycle-docs-policy: FAILED" >&2
  exit 1
fi
echo "lifecycle-docs-policy: OK"
