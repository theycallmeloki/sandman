#!/usr/bin/env bash
# Deterministic self-test for scripts/check-terminology.sh.
#
# Proves that development-history terminology in active user docs and product
# CLI/string surfaces fails, while allowed product semantics/versions/false
# positives and narrow allowlisted archive/generated/ADR/regression-map paths
# pass, and that allowlist entries remain scoped to their term class.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RUNNER="$ROOT/scripts/check-terminology.sh"
ALLOWLIST="$ROOT/scripts/terminology-allowlist.txt"
[ -x "$RUNNER" ] || { echo "check-terminology-test: $RUNNER is not executable" >&2; exit 1; }
[ -f "$ALLOWLIST" ] || { echo "check-terminology-test: $ALLOWLIST is missing" >&2; exit 1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-terminology-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

out="$tmp/out.txt"
case_dir=""
case_no=0

# Fixture allowlist using stable policy categories so the self-test does not
# depend on temporary per-document entries that shrink as migrations land.
TEST_ALLOWLIST="$tmp/terminology-allowlist.txt"
cat > "$TEST_ALLOWLIST" <<'EOF'
*	docs/audits/**	Archive and analysis evidence may quote historical terms.	maintainer	Permanent
*	docs/naming-and-archive-policy.md	Policy defines the forbidden terminology examples.	maintainer	Permanent
*	docs/operations/state-ownership.md	Generated document.	maintainer	Permanent
*	testdata/history/report.md	Dated historical capture report.	maintainer	Permanent
audit-round,bead-id,finding-label,milestone-code	docs/adr/*.md	ADR design records pending metadata cleanup.	maintainer	Remove when metadata is rewritten
audit-round,bead-id,finding-label,milestone-code	docs/regression-map.md	Normative regression map pending test/label migration.	maintainer	Remove when tests and labels are renamed
milestone-code	docs/qualification-notes.md	Gate identifiers pending target/job rename.	maintainer	Remove when gates are renamed
EOF

new_case() {
  case_no=$((case_no + 1))
  case_dir="$tmp/case-$case_no"
  mkdir -p "$case_dir"
}

expect_rc_with_allowlist() {
  local want="$1"
  local allowlist="$2"
  local rc=0
  set +e
  "$RUNNER" --root "$case_dir" --allowlist "$allowlist" >"$out" 2>&1
  rc=$?
  set -e
  if [ "$rc" -ne "$want" ]; then
    echo "check-terminology-test: FAIL: expected exit $want, got $rc" >&2
    cat "$out" >&2
    exit 1
  fi
}

expect_rc() {
  expect_rc_with_allowlist "$1" "$TEST_ALLOWLIST"
}

assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "check-terminology-test: FAIL: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}

write_file() {
  local rel="$1"
  mkdir -p "$case_dir/$(dirname "$rel")"
  cat > "$case_dir/$rel"
}

# 1. Product semantics, versions, false positives, and behavior-named contracts pass.
new_case
write_file "README.md" <<'EOF'
# Sandman

Release v0.3.30 exposes /api/v1/jobs with schema version 1.
The mutation audit trail, promotion audit manifest and audited override, security
audit stream, backup-schedule audit, and federation bounded audit are product behavior.
Backblaze B2, Cloudflare R2, P1 and P2 priority tiers, PGM/PPM formats, worktree
checkout, data batching, and job phase are domain terms.
Behavior contracts: TestProducerDeletionCannotBypassPromotionValidation,
TestRevisionChangeNeverServesStaleBytes, BenchmarkOperationsMatrix.
EOF
write_file "docs/getting-started/quickstart.md" <<'EOF'
# Quickstart

The quickstart uses schema version 1 and the disclosed audit trail.
EOF
write_file "internal/cli/command_registry_data.go" <<'EOF'
package cli

// Authoritative CLI command metadata.
var commandRegistryData = withCommandExamples([]CommandMetadata{
	{Path: "sandman", Short: "sandman — versioned data pipelines on machines you own"},
	{Path: "validate", Use: "validate <file>", Short: "validate a declarative project definition (sandman.yaml)"},
})
EOF
expect_rc 0
assert_has "terminology: OK"

# 2. Archive, analysis, policy definition, generated, historical, ADR, and
#    regression-map allowlist paths accept their scoped historical terms.
new_case
write_file "docs/audits/archive/fourth/recheck-2026-12-21.md" <<'EOF'
fourth-audit M11 sandman-4c0g.1.2 Bead: `sandman-xix` Batch B q9y D3 findings B1-B10 TestThirdAuditFixtureB1
EOF
write_file "docs/audits/repository-terminology-inventory.md" <<'EOF'
Inventory quotes fourth-audit, M11, sandman-9j9.3.9, and C1-C8 as evidence.
EOF
write_file "docs/naming-and-archive-policy.md" <<'EOF'
Forbidden examples: second-audit, M1–M14, B1–B10, C1–C12, A1–A11, q9y, Batch B, Bead: `sandman-xix`.
EOF
write_file "docs/operations/state-ownership.md" <<'EOF'
Generated inventory (M11 sample).
EOF
write_file "testdata/history/report.md" <<'EOF'
Dated capture (M6 fourth-audit sample).
EOF
write_file "docs/adr/0001-example.md" <<'EOF'
- Bead: `sandman-xix` (M3 design)
- Findings B1-B10 use TestThirdAuditFixtureB1.
EOF
write_file "docs/regression-map.md" <<'EOF'
# Regression map (M5)
beads `sandman-9j9.1.39`; findings B1-B8; make test-third-audit; TestThirdAudit
EOF
write_file "docs/qualification-notes.md" <<'EOF'
M11 qualification notes.
EOF
expect_rc 0
assert_has "terminology: OK"

# 3. Audit-round ordinals in an active user doc fail.
new_case
write_file "docs/getting-started/quickstart.md" <<'EOF'
This reproduces the fourth-audit checks.
EOF
expect_rc 1
assert_has "docs/getting-started/quickstart.md:1: [audit-round]"
assert_has "fourth-audit"

# 4. Standalone milestone/gate codes fail (uppercase, lowercase, underscore suffix).
new_case
write_file "README.md" <<'EOF'
Run the M11 qualification gate and make qualify-m10; M11_BENCH_TIMEOUT applies.
EOF
expect_rc 1
assert_has "README.md:1: [milestone-code]"

# 5. Curated bead IDs and Bead:/Beads: metadata fail.
new_case
write_file "README.md" <<'EOF'
Tracked by sandman-4c0g.1.2.
Bead: `sandman-xix`
Beads: `sandman-9j9.2.24`
EOF
expect_rc 1
assert_has "README.md:1: [bead-id]"
assert_has "sandman-4c0g.1.2"
assert_has "Beads:"

# 6. Finding labels, ranges, anchors, and finding-labeled filenames fail.
new_case
write_file "docs/getting-started/quickstart.md" <<'EOF'
Reproduction fixtures for findings B1-B10 and C1-C8; see (C1).
See backfill_b4_b6_b7_test.go and [evidence](#finding-resolution-evidence-c1-c12).
EOF
expect_rc 1
assert_has "docs/getting-started/quickstart.md:1: [finding-label]"
assert_has "B1-B10"

# 7. Process, phase, and batch labels fail.
new_case
write_file "README.md" <<'EOF'
Batch B regression tests; q9y helper prefixes; D3 scaffold; crash_harness_p1_test.go; phase P1.
EOF
expect_rc 1
assert_has "README.md:1: [process-label]"
assert_has "Batch B"

# 8. Allowlist entries are scoped by term class: a new process label in a
#    milestone-allowlisted document still fails.
new_case
write_file "docs/qualification-notes.md" <<'EOF'
M11 qualification (allowed pending target rename) but Batch B is not allowlisted.
EOF
expect_rc 1
assert_has "docs/qualification-notes.md:1: [process-label]"
assert_has "Batch B"

# 9. Non-test Go product CLI descriptions are scanned; forbidden terms fail.
new_case
write_file "internal/cli/command_registry_data.go" <<'EOF'
package cli

var commandRegistryData = withCommandExamples([]CommandMetadata{
	{Path: "qualify", Short: "M11 qualification gate"},
})
EOF
expect_rc 1
assert_has "internal/cli/command_registry_data.go:4: [milestone-code]"
assert_has "M11 qualification gate"

# 10. New violation in an ordinary active doc that is not allowlisted fails
#     even when the same term class is allowlisted for a historical fixture map.
new_case
write_file "docs/getting-started/quickstart.md" <<'EOF'
Run TestThirdAuditFixtureB1 from the quickstart.
EOF
expect_rc 1
assert_has "docs/getting-started/quickstart.md:1: [audit-round]"
assert_has "TestThirdAuditFixtureB1"

# 11. The repository's production allowlist is well-formed and accepted.
new_case
expect_rc_with_allowlist 0 "$ALLOWLIST"
assert_has "terminology: OK"

echo "check-terminology-test: OK"
