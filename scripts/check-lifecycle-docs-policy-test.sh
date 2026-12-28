#!/usr/bin/env bash
# Deterministic self-test for scripts/check-lifecycle-docs-policy.sh.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RUNNER="$ROOT/scripts/check-lifecycle-docs-policy.sh"
[ -x "$RUNNER" ] || { echo "check-lifecycle-docs-policy-test: $RUNNER is not executable" >&2; exit 1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-lifecycle-docs-policy-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

out="$tmp/out.txt"
case_dir=""
case_no=0

new_case() {
  case_no=$((case_no + 1))
  case_dir="$tmp/case-$case_no"
  mkdir -p "$case_dir"
}

write_file() {
  local rel="$1"
  mkdir -p "$case_dir/$(dirname "$rel")"
  cat > "$case_dir/$rel"
}

write_valid_fixture() {
  write_file "README.md" <<'EOF'
# Sandman fixture
EOF
  write_file "docs/architecture/correctness-invariants.md" <<'EOF'
# Correctness invariants

Current product guarantees: [lifecycle models](lifecycle-models.md),
[state ownership](../operations/state-ownership.md),
[recovery indexes](../operations/recovery-indexes.md), and
[historical execution regressions](../contributing/historical-execution-regressions.md).

See [state ownership section](../operations/state-ownership.md#persistent-state-ownership-and-lifecycle).

The state registry is `internal/stateinventory`, guarded by
`TestStateOwnershipRegistryGuard`.
EOF
  write_file "docs/architecture/lifecycle-models.md" <<'EOF'
# Lifecycle models

Normative guarantees remain [correctness invariants](correctness-invariants.md),
[recovery indexes](../operations/recovery-indexes.md), and durable state
ownership in [state ownership](../operations/state-ownership.md).

## Lifecycle CI profile

Run `make test-lifecycle` for `internal/lifecycle`.
EOF
  write_file "docs/operations/state-ownership.md" <<'EOF'
# Persistent state ownership and lifecycle

Generated from `internal/stateinventory`; verify with
`TestStateOwnershipDocInSync`.

Product guarantees: [correctness invariants](../architecture/correctness-invariants.md)
and [lifecycle models](../architecture/lifecycle-models.md).
EOF
  write_file "docs/operations/recovery-indexes.md" <<'EOF'
# Recovery indexes

Normative guarantees: [correctness invariants](../architecture/correctness-invariants.md).
EOF
  write_file "docs/contributing/historical-execution-regressions.md" <<'EOF'
# Historical execution regressions
EOF
}

expect_rc() {
  local want="$1"
  local rc=0
  set +e
  "$RUNNER" --static-only --root "$case_dir" >"$out" 2>&1
  rc=$?
  set -e
  if [ "$rc" -ne "$want" ]; then
    echo "check-lifecycle-docs-policy-test: FAIL: case $case_no: expected exit $want, got $rc" >&2
    cat "$out" >&2
    exit 1
  fi
}

assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "check-lifecycle-docs-policy-test: FAIL: case $case_no: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}

# Valid documents pass.
new_case
write_valid_fixture
expect_rc 0
assert_has "link-check: OK"
assert_has "lifecycle-docs-policy: OK"

# A stale pre-reorg required path is rejected (old docs/state-ownership.md
#    no longer satisfies the current docs/operations/state-ownership.md path).
new_case
write_valid_fixture
mv "$case_dir/docs/operations/state-ownership.md" "$case_dir/docs/state-ownership.md"
expect_rc 1
assert_has "required lifecycle/state document is missing: docs/operations/state-ownership.md"

# A wording change without prescribed commands or cross-links is valid.
new_case
write_valid_fixture
write_file "docs/architecture/lifecycle-models.md" <<'EOF'
# Lifecycle models

See the [state inventory](../operations/state-ownership.md).
EOF
expect_rc 0

# A stale pre-reorg relative link in a policy document is caught by the
#    link guard.
new_case
write_valid_fixture
cat >> "$case_dir/docs/architecture/correctness-invariants.md" <<'EOF'

[legacy state path](../state-ownership.md)
EOF
expect_rc 1
assert_has "broken relative link '../state-ownership.md'"

# A broken heading anchor in a policy document is caught by the anchor
#    guard.
new_case
write_valid_fixture
cat >> "$case_dir/docs/architecture/correctness-invariants.md" <<'EOF'

[removed section](../operations/state-ownership.md#removed-section)
EOF
expect_rc 1
assert_has "broken heading anchor '#removed-section'"

# The repository's current product guarantee documents pass the static
#    policy gate.
new_case
set +e
"$RUNNER" --static-only --root "$ROOT" >"$out" 2>&1
rc=$?
set -e
if [ "$rc" -ne 0 ]; then
  echo "check-lifecycle-docs-policy-test: FAIL: production repository failed docs policy" >&2
  cat "$out" >&2
  exit 1
fi
assert_has "link-check: OK"
assert_has "lifecycle-docs-policy: OK"

echo "check-lifecycle-docs-policy-test: OK"
