#!/usr/bin/env bash
# Deterministic offline self-test for scripts/qualification-matrix.sh.
#
# Verifies the committed matrix artifacts regenerate byte-for-byte, stale JSON
# and Markdown artifacts fail the checker, documentation-only registry entries
# are distinguished from implemented features, and overclaiming evidence is
# rejected before any output is written.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
TOOL="$ROOT/scripts/qualification-matrix.sh"
REGISTRY="$ROOT/docs/qualification-registry.json"
JSON_ARTIFACT="$ROOT/docs/qualification-matrix.json"
DOCS_ARTIFACT="$ROOT/docs/contributing/qualification-matrix.md"

[ -x "$TOOL" ] || { echo "qualification-matrix-test: $TOOL is not executable" >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "qualification-matrix-test: python3 is required" >&2; exit 1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-qualification-matrix-test.XXXXXX")"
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
    echo "qualification-matrix-test: FAIL: expected exit $want, got $rc: $*" >&2
    cat "$out" >&2
    exit 1
  fi
}
assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "qualification-matrix-test: FAIL: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}
fail() {
  echo "qualification-matrix-test: FAIL: $*" >&2
  exit 1
}
json_assert() {
  local file="$1" expr="$2"
  python3 - "$file" "$expr" <<'PY' || fail "JSON assertion failed: $expr"
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
if not eval(sys.argv[2], {"doc": doc, "any": any, "all": all, "len": len}):
    raise SystemExit(1)
PY
}

# 1. Committed matrix artifacts are current and pass the checker.
expect_rc 0 "$TOOL" --check
assert_has "qualification-matrix: OK"

# 2. Regenerating into temporary paths is deterministic and byte-identical.
expect_rc 0 "$TOOL" --write --json "$tmp/matrix.json" --docs "$tmp/matrix.md"
assert_has "qualification-matrix: wrote"
cmp -s "$JSON_ARTIFACT" "$tmp/matrix.json" || fail "regenerated JSON differs from committed artifact"
cmp -s "$DOCS_ARTIFACT" "$tmp/matrix.md" || fail "regenerated Markdown differs from committed artifact"
expect_rc 0 "$TOOL" --check --json "$tmp/matrix.json" --docs "$tmp/matrix.md"
assert_has "qualification-matrix: OK"

# 3. Stale JSON and stale Markdown artifacts fail with a regenerate hint.
cp "$tmp/matrix.json" "$tmp/matrix.json.orig"
cp "$tmp/matrix.md" "$tmp/matrix.md.orig"
sed 's/"implemented": true/"implemented": false/' "$tmp/matrix.json" > "$tmp/matrix.json.tweaked"
mv "$tmp/matrix.json.tweaked" "$tmp/matrix.json"
expect_rc 1 "$TOOL" --check --json "$tmp/matrix.json" --docs "$tmp/matrix.md"
assert_has "stale matrix artifact"
assert_has "scripts/qualification-matrix.sh --write"
mv "$tmp/matrix.json.orig" "$tmp/matrix.json"
printf '\nstale hand edit\n' >> "$tmp/matrix.md"
expect_rc 1 "$TOOL" --check --json "$tmp/matrix.json" --docs "$tmp/matrix.md"
assert_has "stale matrix artifact"
mv "$tmp/matrix.md.orig" "$tmp/matrix.md"

# Missing artifact also fails the checker.
expect_rc 1 "$TOOL" --check --json "$tmp/missing.json" --docs "$tmp/matrix.md"
assert_has "is missing"

# Helper to create a registry fixture using the real level definitions.
make_registry() {
  local feature_json="$1" dest="$2"
  python3 - "$REGISTRY" "$dest" "$feature_json" <<'PY'
import json, sys
base = json.load(open(sys.argv[1], encoding="utf-8"))
doc = {
    "schemaVersion": 1,
    "kind": "sandman-qualification-registry",
    "levels": base["levels"],
    "features": [json.loads(sys.argv[3])],
}
with open(sys.argv[2], "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY
}

# 4. Documentation-only L1 feature is distinguished from implemented features.
make_registry '{
  "id": "docs-only-feature",
  "name": "Documentation-only feature",
  "area": "docs",
  "observedLevel": "L1",
  "summary": "A contract exists but no executable evidence is recorded.",
  "evidence": {"L1": [{"kind": "doc", "path": "docs/contributing/qualification-levels.md"}]},
  "gaps": ["L2: no deterministic test evidence is recorded."]
}' "$tmp/docs-only.json"
expect_rc 0 "$TOOL" --write --registry "$tmp/docs-only.json" \
  --json "$tmp/docs-only-matrix.json" --docs "$tmp/docs-only-matrix.md"
assert_has "implemented=0"
json_assert "$tmp/docs-only-matrix.json" 'doc["features"][0]["implemented"] is False'
json_assert "$tmp/docs-only-matrix.json" 'doc["features"][0]["implementation"]["status"] == "documented-only"'
json_assert "$tmp/docs-only-matrix.json" 'doc["features"][0]["qualifiedLevel"] == "L1"'
json_assert "$tmp/docs-only-matrix.json" 'doc["summary"]["implemented"] == 0 and doc["summary"]["documentedOnly"] == 1'
grep -Fq "no (documented only)" "$tmp/docs-only-matrix.md" || fail "docs omit documented-only distinction"
expect_rc 0 "$TOOL" --check --registry "$tmp/docs-only.json" \
  --json "$tmp/docs-only-matrix.json" --docs "$tmp/docs-only-matrix.md"

# 5. Claiming L2 with documentation-only evidence is rejected as overclaiming.
make_registry '{
  "id": "doc-only-l2",
  "name": "Overclaimed documented feature",
  "area": "docs",
  "observedLevel": "L2",
  "summary": "Claims L2 without executable evidence.",
  "evidence": {
    "L1": [{"kind": "doc", "path": "docs/contributing/qualification-levels.md"}],
    "L2": [{"kind": "doc", "path": "docs/contributing/qualification-levels.md"}]
  },
  "gaps": ["L3: none."]
}' "$tmp/overclaim-l2.json"
expect_rc 1 "$TOOL" --write --registry "$tmp/overclaim-l2.json" \
  --json "$tmp/overclaim-l2-matrix.json" --docs "$tmp/overclaim-l2-matrix.md"
assert_has "L2 evidence lacks a supporting machine-readable kind"
[ ! -e "$tmp/overclaim-l2-matrix.json" ] || fail "overclaimed matrix JSON was written"
[ ! -e "$tmp/overclaim-l2-matrix.md" ] || fail "overclaimed matrix docs were written"

# 6. Benchmark evidence without command/caveat is rejected for L4.
make_registry '{
  "id": "benchmark-overclaim",
  "name": "Benchmark without provenance",
  "area": "quality",
  "observedLevel": "L4",
  "summary": "Claims L4 with an uncaveated benchmark.",
  "evidence": {
    "L1": [{"kind": "doc", "path": "docs/contributing/qualification-levels.md"}],
    "L2": [{
      "kind": "test",
      "path": "internal/store/checkpoint_test.go",
      "name": "TestCheckpointMatchesResolvedView",
      "command": "go test -count=1 -run ^TestCheckpointMatchesResolvedView$ ./internal/store"
    }],
    "L3": [{
      "kind": "test",
      "path": "internal/store/checkpoint_test.go",
      "name": "TestCheckpointMatchesResolvedView",
      "command": "go test -count=1 -run ^TestCheckpointMatchesResolvedView$ ./internal/store"
    }],
    "L4": [{
      "kind": "benchmark",
      "path": "recovery_bench_test.go",
      "name": "BenchmarkBackupWithCAS",
      "command": "go test . -run ^$ -bench ^BenchmarkBackupWithCAS$ -benchtime=1x"
    }]
  },
  "gaps": ["L5: no clean-environment baseline recorded."]
}' "$tmp/benchmark-uncaveated.json"
expect_rc 1 "$TOOL" --write --registry "$tmp/benchmark-uncaveated.json" \
  --json "$tmp/bench-matrix.json" --docs "$tmp/bench-matrix.md"
assert_has "benchmark is missing caveat"
[ ! -e "$tmp/bench-matrix.json" ] || fail "uncaveated benchmark matrix JSON was written"

echo "qualification-matrix-test: OK"
