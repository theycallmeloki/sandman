#!/usr/bin/env bash
# Check the core lifecycle documents, repository Markdown links and anchors,
# generated state inventory, and lifecycle model alignment.
# Usage: scripts/check-lifecycle-docs-policy.sh [--root DIR] [--static-only]
# --static-only skips the Go checks.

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
      sed -n '2,5p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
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

echo "lifecycle-docs-policy: running internal Markdown link and anchor guard"
"$script_dir/check-markdown-links.sh" --root "$root" \
  || fail "internal Markdown link/anchor check failed (fix broken relative links or heading anchors; see docs/contributing/link-checking.md)"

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
  fail "go not found on PATH; cannot run lifecycle/state sync guards (use --static-only for static checks)"
fi

if [ "$failures" -ne 0 ]; then
  echo "lifecycle-docs-policy: FAILED" >&2
  exit 1
fi
echo "lifecycle-docs-policy: OK"
