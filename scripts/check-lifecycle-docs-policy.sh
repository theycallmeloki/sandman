#!/usr/bin/env bash
# Deterministic lifecycle/state documentation policy gate.
#
# This checks the small, fixed set of lifecycle and state-ownership documents
# the correctness and release-qualification gates depend on:
#   - required product documents exist and are non-empty
#     (correctness-invariants.md, lifecycle-models.md, state-ownership.md,
#     recovery-indexes.md);
#   - required product guarantee anchors and cross-links are documented (the
#     bounded lifecycle CI profile, the generated state-ownership registry
#     sync/regeneration command, and the normative guarantees/state registry
#     cross-references);
#   - relative Markdown links in the required docs resolve to repository files;
#   - the internal Markdown link/anchor guard resolves relative links and
#     heading anchors across README, CONTRIBUTING, SECURITY, docs/, deploy/,
#     and examples/ (scripts/check-markdown-links.sh);
#   - the deterministic terminology guard checks current user docs and product
#     strings/CLI descriptions for development-history naming;
#   - unless --static-only is passed, bounded Go sync/alignment guards run to
#     keep the lifecycle models, state registry, state-ownership doc, and
#     operator doc links in sync with their code.
#
# It intentionally checks only these documents and a few targeted in-process
# Go packages. It never scans the full test suite, runs Docker, or executes
# benchmarks, so unrelated work cannot make the policy flaky.
#
# Usage: scripts/check-lifecycle-docs-policy.sh [--root DIR] [--static-only]

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$script_dir/.." && pwd)"

static_only=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --static-only)
      static_only=1
      shift
      ;;
    --root)
      [ "$#" -ge 2 ] || { echo "lifecycle-docs-policy: --root requires a path (try --help)" >&2; exit 2; }
      root=$2
      shift 2
      ;;
    --root=*)
      root=${1#--root=}
      shift
      ;;
    -h|--help)
      sed -n '2,27p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "lifecycle-docs-policy: unknown argument: $1 (try --help)" >&2
      exit 2
      ;;
  esac
done

if [ ! -d "$root" ]; then
  echo "lifecycle-docs-policy: root is not a directory: $root" >&2
  exit 2
fi
root="$(cd "$root" && pwd)"
cd "$root"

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

require_link() {
  doc=$1
  target=$2
  [ -f "$doc" ] || return 0
  if ! grep -Fq -- "]($target)" "$doc"; then
    fail "$doc no longer links required product policy document: $target"
  fi
}

# Lifecycle CI profile, model/alignment suite, and normative contract links.
require_anchor "docs/architecture/lifecycle-models.md" "make test-lifecycle"
require_anchor "docs/architecture/lifecycle-models.md" "internal/lifecycle"
require_link "docs/architecture/lifecycle-models.md" "correctness-invariants.md"
require_link "docs/architecture/lifecycle-models.md" "../operations/recovery-indexes.md"
require_link "docs/architecture/lifecycle-models.md" "../operations/state-ownership.md"

# State-ownership generation/sync references and product guarantee links.
require_anchor "docs/operations/state-ownership.md" "TestStateOwnershipDocInSync"
require_anchor "docs/operations/state-ownership.md" "internal/stateinventory"
require_link "docs/operations/state-ownership.md" "../architecture/correctness-invariants.md"
require_link "docs/operations/state-ownership.md" "../architecture/lifecycle-models.md"

# Correctness index links to the lifecycle, state-ownership, recovery, and
# historical-execution policies plus the state-registry guards.
require_anchor "docs/architecture/correctness-invariants.md" "lifecycle-models.md"
require_anchor "docs/architecture/correctness-invariants.md" "historical-execution-regressions.md"
require_anchor "docs/architecture/correctness-invariants.md" "internal/stateinventory"
require_anchor "docs/architecture/correctness-invariants.md" "TestStateOwnershipRegistryGuard"
require_link "docs/architecture/correctness-invariants.md" "lifecycle-models.md"
require_link "docs/architecture/correctness-invariants.md" "../operations/state-ownership.md"
require_link "docs/architecture/correctness-invariants.md" "../operations/recovery-indexes.md"
require_link "docs/architecture/correctness-invariants.md" "../contributing/historical-execution-regressions.md"

# Recovery/index contract links back to the normative correctness contract.
require_link "docs/operations/recovery-indexes.md" "../architecture/correctness-invariants.md"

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

for checker in check-markdown-links.sh check-terminology.sh; do
  if [ ! -x "$script_dir/$checker" ]; then
    fail "required policy checker is missing or not executable: $script_dir/$checker"
  fi
done

echo "lifecycle-docs-policy: running internal Markdown link and anchor guard"
"$script_dir/check-markdown-links.sh" --root "$root" \
  || fail "internal Markdown link/anchor check failed (fix broken relative links or heading anchors; see docs/contributing/link-checking.md)"

echo "lifecycle-docs-policy: running terminology guard"
"$script_dir/check-terminology.sh" --root "$root" \
  || fail "terminology guard failed (name active product surfaces by behavior/contract/version; see docs/documentation-conventions.md)"

if [ "$static_only" -eq 1 ]; then
  echo "lifecycle-docs-policy: static checks only (--static-only; Go sync guards skipped)"
elif command -v go >/dev/null 2>&1; then
  echo "lifecycle-docs-policy: running state-ownership doc sync guard"
  CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m ./internal/stateinventory \
    -run '^TestStateOwnershipDocInSync$' \
    || fail "state-ownership doc sync guard failed (regenerate docs/operations/state-ownership.md from internal/stateinventory)"

  echo "lifecycle-docs-policy: running state ownership registry guard"
  CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m . \
    -run '^(TestStateOwnershipRegistryGuard|TestStateOwnershipOperatorDocLinks)$' \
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
