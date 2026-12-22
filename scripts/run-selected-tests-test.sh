#!/usr/bin/env bash
# Deterministic hermetic self-tests for scripts/run-selected-tests.
#
# Builds a tiny fixture module in a temporary directory and verifies that:
#   - a selector matching at least one test executes go test normally;
#   - a selector matching zero tests fails closed before executing tests;
#   - a selector matching one test across multiple packages passes even when
#     another package has no match;
#   - a benchmark selector matching zero benchmarks fails closed;
#   - a matching benchmark selector (with `-run '^$'` test suppression) runs;
#   - flags after the package argument are parsed like go test accepts them.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TOOL="$ROOT/scripts/run-selected-tests"

[ -x "$TOOL" ] || { echo "run-selected-tests-test: $TOOL is not executable" >&2; exit 1; }
command -v go >/dev/null 2>&1 || { echo "run-selected-tests-test: go is required" >&2; exit 1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-selection-guard-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

fixture="$tmp/fixture"
mkdir -p "$fixture/internal/extra"
cat > "$fixture/go.mod" <<'EOF'
module fixture.example/selectionguard

go 1.21
EOF
cat > "$fixture/fixture.go" <<'EOF'
package fixture
EOF
cat > "$fixture/fixture_test.go" <<'EOF'
package fixture

import (
	"os"
	"testing"
)

func TestAlpha(t *testing.T) {
	if err := os.WriteFile("executed-alpha.marker", []byte("ran"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBeta(t *testing.T) {}

func BenchmarkAlpha(b *testing.B) {
	if err := os.WriteFile("executed-bench.marker", []byte("ran"), 0o644); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkBeta(b *testing.B) {}
EOF
cat > "$fixture/internal/extra/extra.go" <<'EOF'
package extra
EOF
cat > "$fixture/internal/extra/extra_test.go" <<'EOF'
package extra

import "testing"

func TestExtra(t *testing.T) {}
EOF

out="$tmp/out.txt"
expect_rc() {
  local want="$1"
  shift
  local got=0
  set +e
  (cd "$fixture" && "$TOOL" "$@") > "$out" 2>&1
  got=$?
  set -e
  if [ "$got" -ne "$want" ]; then
    echo "run-selected-tests-test: FAIL: expected exit $want, got $got: $*" >&2
    cat "$out" >&2
    exit 1
  fi
}
assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "run-selected-tests-test: FAIL: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}
fail() {
  echo "run-selected-tests-test: FAIL: $*" >&2
  exit 1
}

# 1. Non-zero test selection executes the matched test.
rm -f "$fixture/executed-alpha.marker"
expect_rc 0 go test -count=1 -run '^TestAlpha$' .
[ -f "$fixture/executed-alpha.marker" ] || fail "matched test did not execute"

# 2. Zero test selection fails closed before executing any test.
rm -f "$fixture/executed-alpha.marker"
expect_rc 1 go test -count=1 -run '^TestNoSuchGroup$' .
assert_has "selected zero tests"
assert_has "TestNoSuchGroup"
[ ! -e "$fixture/executed-alpha.marker" ] || fail "zero-selection guard still executed tests"

# 3. Matching in any package satisfies the aggregate selection; a package
#    without a match is still valid.
expect_rc 0 go test -count=1 -run '^TestExtra$' . ./internal/extra

# 4. Flags after the package argument are parsed like go test accepts them.
rm -f "$fixture/executed-alpha.marker"
expect_rc 0 go test -count=1 . -run '^TestAlpha$'
[ -f "$fixture/executed-alpha.marker" ] || fail "package-first invocation did not execute test"

# 5. Zero benchmark selection fails closed.
rm -f "$fixture/executed-bench.marker"
expect_rc 1 go test -count=1 -run '^$' -bench '^BenchmarkNoSuch$' -benchtime=1x .
assert_has "selected zero benchmarks"
assert_has "BenchmarkNoSuch"
[ ! -e "$fixture/executed-bench.marker" ] || fail "zero-benchmark guard still executed benchmark"

# 6. Matching benchmark selection with `-run '^$'` test suppression passes.
rm -f "$fixture/executed-bench.marker"
expect_rc 0 go test -count=1 -run '^$' -bench '^BenchmarkAlpha$' -benchtime=1x .
[ -f "$fixture/executed-bench.marker" ] || fail "matched benchmark did not execute"

echo "run-selected-tests-test: OK"
