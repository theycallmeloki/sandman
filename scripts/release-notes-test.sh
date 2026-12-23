#!/usr/bin/env bash
# Deterministic offline fixture tests for scripts/release-notes.sh.
#
# Exercises release-note section layout, deterministic commit classification,
# explicit/trailer overrides, internal terminology filtering and translation,
# false-positive preservation, empty-entry omission, comparison links, and
# verified-combinations/qualification section rendering. Uses a temporary
# fixture git repository and local JSON fixtures only; never contacts the
# network or publishes a release.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$repo_root"

note_script="$repo_root/scripts/release-notes.sh"
compat_script="$repo_root/scripts/compat-verified-combinations.sh"
qual_script="$repo_root/scripts/qualification-release-notes.sh"
registry_check="$repo_root/scripts/check-qualification-registry.sh"
for script in "$note_script" "$compat_script" "$qual_script" "$registry_check"; do
  [ -x "$script" ] || { echo "release-notes-test: missing executable $script" >&2; exit 1; }
done
command -v git >/dev/null 2>&1 || { echo "release-notes-test: git is required" >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "release-notes-test: python3 is required" >&2; exit 1; }

work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-release-notes-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

run_expect() { # name expected_rc cmd...
  local name=$1 expected=$2
  shift 2
  local actual=0
  "$@" > "$work/${name}.out" 2> "$work/${name}.err" || actual=$?
  if [ "$actual" -ne "$expected" ]; then
    echo "release-notes-test: FAIL: ${name} expected rc=${expected}, got rc=${actual}" >&2
    cat "$work/${name}.out" >&2
    cat "$work/${name}.err" >&2
    exit 1
  fi
}

# ---- built-in classifier/renderer self-check ------------------------------
run_expect self_check 0 "$note_script" --self-check
grep -Fq "release-notes: self-check OK" "$work/self_check.out" || {
  echo "release-notes-test: FAIL: self-check output missing OK" >&2
  cat "$work/self_check.out" >&2
  exit 1
}

# ---- fixture git repository ------------------------------------------------
fixture="$work/repo"
mkdir -p "$fixture/scripts"
cp "$note_script" "$fixture/scripts/release-notes.sh"
cp "$compat_script" "$fixture/scripts/compat-verified-combinations.sh"
cp "$qual_script" "$fixture/scripts/qualification-release-notes.sh"
cp "$registry_check" "$fixture/scripts/check-qualification-registry.sh"
chmod +x "$fixture/scripts/"*.sh

git -C "$fixture" init -q
git -C "$fixture" config user.name "Release Fixture"
git -C "$fixture" config user.email "release-fixture@example.invalid"

commit_no=0
commit_file() {
  local subject="$1" body="$2" path="$3" content="$4"
  commit_no=$((commit_no + 1))
  mkdir -p "$fixture/$(dirname "$path")"
  printf '%s\n' "$content" > "$fixture/$path"
  git -C "$fixture" add -- "$path"
  local date=$((1767225600 + commit_no))
  if [ -n "$body" ]; then
    printf '%s\n\n%s\n' "$subject" "$body" | \
      GIT_AUTHOR_DATE="$date +0000" GIT_COMMITTER_DATE="$date +0000" \
      git -C "$fixture" commit -q -F -
  else
    GIT_AUTHOR_DATE="$date +0000" GIT_COMMITTER_DATE="$date +0000" \
      git -C "$fixture" commit -q -m "$subject"
  fi
}

commit_file "chore: initialize fixture repository" "" README.md "# Release notes fixture"
git -C "$fixture" tag v1.0.0

commit_file "feat(cli): add streaming output" "" cli.go "package fixture"
commit_file "fix(store): avoid lost update" "" store.go "package fixture"
commit_file "perf(store): reduce copies" "" store.go "package fixture // reduced copies"
commit_file "ci: add workflow timeout" "" .github/workflows/go.yml "name: fixture"
commit_file "feat!: change schema" "" schema.go "package fixture"
commit_file "fix: migrate old records" "BREAKING CHANGE: state layout changed" x.go "package fixture"
commit_file "fix(compat): refuse newer state" "" compat.go "package fixture"
commit_file "docs: update guide" "" docs/guide.md "# Guide"
docs_sha=$(git -C "$fixture" rev-parse HEAD)
commit_file "test: add fixture" "" x_test.go "package fixture"
test_sha=$(git -C "$fixture" rev-parse HEAD)
commit_file "feat: M11 add bounded stream cache" "" cache.go "package fixture"
commit_file "feat: qualify-m10 aggregate gates" "" gates.go "package fixture"
commit_file "feat: Document sandman-auth and sandman-worker-v0.3.67" "" auth.go "package fixture"
commit_file "feat: Support B2 Backblaze and P1 priority tiers" "" b2.go "package fixture"
commit_file "feat: Preserve M1/M2 fixture payload" "" fixture_payload.go "package fixture"
commit_file "fix: Fix backup restore (sandman-4c0g.14.7)" "" restore.go "package fixture"
commit_file "chore: Update runtime" "" deploy/k8s/x.yaml "kind: ConfigMap"
commit_file "Add widget support" "" widget.go "package fixture"
commit_file "feat: Update fourth-audit qualification evidence docs" "" internal_notes.go "package fixture"
internal_sha=$(git -C "$fixture" rev-parse HEAD)
commit_file "feat: internal change" \
  $'Release-Note-Category: known-limitations\nRelease-Note-Summary: GPU path remains unverified' \
  gpu.go "package fixture"
commit_file "chore: wire runtime flag" "" flag.go "package fixture"
wire_sha=$(git -C "$fixture" rev-parse HEAD)
commit_file "chore: drop temporary flag" "" toggle.go "package fixture"
drop_sha=$(git -C "$fixture" rev-parse HEAD)
commit_file "Remove legacy flag" "" legacy.go "package fixture"
commit_file "fix: note old state unsupported" "" oldstate.go "package fixture"
# Intervening SDK release tag: previous-tag selection must skip sdk-v* and
# still compare against the previous core vX.Y.Z tag.
git -C "$fixture" tag sdk-v0.9.0
git -C "$fixture" tag v1.1.0

# ---- qualification and verified-combinations report fixtures --------------
python3 - "$work" <<'PY'
import json
import os
import sys

work = sys.argv[1]


def level_defs():
    return [
        {
            "id": f"L{i}",
            "name": f"Level {i}",
            "summary": f"Level {i} evidence summary",
            "requiredEvidence": [f"evidence for L{i}"],
        }
        for i in range(1, 7)
    ]


def registry(level):
    evidence = {"L1": [{"kind": "doc", "path": "README.md"}]}
    if level != "L1":
        evidence["L2"] = [{"kind": "script", "path": "scripts/release-notes.sh"}]
    return {
        "schemaVersion": 1,
        "kind": "sandman-qualification-registry",
        "levels": level_defs(),
        "features": [
            {
                "id": "widget-pipeline",
                "name": "Widget pipeline",
                "area": "core",
                "observedLevel": level,
                "summary": "Widget pipeline fixture feature",
                "gaps": ["Synthetic fixture gap"],
                "evidence": evidence,
            }
        ],
    }


with open(os.path.join(work, "qual-previous.json"), "w", encoding="utf-8") as fh:
    json.dump(registry("L1"), fh, indent=2)
with open(os.path.join(work, "qual-current.json"), "w", encoding="utf-8") as fh:
    json.dump(registry("L2"), fh, indent=2)
with open(os.path.join(work, "qual-invalid.json"), "w", encoding="utf-8") as fh:
    json.dump({"schemaVersion": 1, "kind": "wrong", "levels": [], "features": []}, fh, indent=2)

window = {"current": "v1.1.0", "previous": "v1.0.0", "oldestSupported": "v0.9.0"}
summary = {"total": 43, "pass": 33, "fail": 8, "unsupported": 2, "matched": 43, "mismatches": 0}
scenarios = [
    ("previous-release-to-current", "pass", {"previous": "v1.0.0", "current": "v1.1.0"}),
    ("oldest-supported-to-current", "pass", {"oldestSupported": "v0.9.0", "current": "v1.1.0"}),
    ("current-daemon-previous-worker", "pass", {"daemon": "v1.1.0", "worker": "v1.0.0"}),
    ("previous-daemon-current-worker", "pass", {"daemon": "v1.0.0", "worker": "v1.1.0"}),
    (
        "historical-backup-to-current",
        "pass",
        {"current": "v1.1.0", "backupReleases": ["v1.0.0", "v0.9.0"]},
    ),
]


def report_doc(status, entries):
    return {
        "format": "sandman-verified-combinations",
        "version": 1,
        "status": status,
        "generatedAt": "2026-12-22T00:00:00Z",
        "releaseTag": "v1.1.0",
        "release": "v1.1.0",
        "supportWindow": dict(window),
        "policy": "docs/contributing/compatibility-support-policy.md",
        "policyReference": "docs/contributing/compatibility-support-policy.md",
        "platform": "linux-amd64",
        "activeJobImage": "alpine:3.21",
        "runReference": "https://example.invalid/actions/runs/42",
        "requiredScenarios": [name for name, _, _ in entries],
        "scenarios": [
            {
                "scenario": name,
                "required": True,
                "status": entry_status,
                "previous": "v1.0.0",
                "current": "v1.1.0",
                "roles": roles,
                "platform": "linux-amd64",
                "activeJobImage": "alpine:3.21",
                "activeJobsAvailable": True,
                "summary": dict(summary),
                "resultArtifact": "compat-results/%s.json" % name,
                "runReference": "https://example.invalid/actions/runs/42",
            }
            for name, entry_status, roles in entries
        ],
        "baseline": {
            "scenario": "fixed-historical-regression-pair",
            "status": "pass",
            "baseline": "fixed-baseline-v0.3.30-v0.3.31",
            "previous": "v0.3.30",
            "current": "v0.3.31",
            "roles": {"current": "v0.3.31", "previous": "v0.3.30"},
            "platform": "linux-amd64",
            "activeJobImage": "alpine:3.21",
            "activeJobsAvailable": True,
            "summary": dict(summary),
            "resultArtifact": "compat-results/fixed-historical-regression-pair.json",
        },
        "baselineRequired": True,
        "missingRequiredScenarios": [],
        "summary": {"required": 6, "present": 6, "passed": 6, "failed": 0, "missing": 0},
    }


with open(os.path.join(work, "report-pass.json"), "w", encoding="utf-8") as fh:
    json.dump(report_doc("pass", scenarios), fh, indent=2)

failing = [
    ("previous-release-to-current", "pass", {"previous": "v1.0.0", "current": "v1.1.0"}),
    ("oldest-supported-to-current", "missing", {"oldestSupported": "v0.9.0", "current": "v1.1.0"}),
    ("current-daemon-previous-worker", "pass", {"daemon": "v1.1.0", "worker": "v1.0.0"}),
    ("previous-daemon-current-worker", "pass", {"daemon": "v1.0.0", "worker": "v1.1.0"}),
    (
        "historical-backup-to-current",
        "fail",
        {"current": "v1.1.0", "backupReleases": ["v1.0.0", "v0.9.0"]},
    ),
]
failed_report = report_doc("fail", failing)
failed_report["missingRequiredScenarios"] = [
    "oldest-supported-to-current",
    "historical-backup-to-current",
]
failed_report["error"] = (
    "compatibility scenario oldest-supported-to-current failed at "
    "/tmp/sandman-fifth-i7/report.json (sandman-4c0g.14.7)"
)
failed_report["summary"] = {"required": 6, "present": 5, "passed": 4, "failed": 1, "missing": 1}
with open(os.path.join(work, "report-fail.json"), "w", encoding="utf-8") as fh:
    json.dump(failed_report, fh, indent=2)

with open(os.path.join(work, "report-bad-format.json"), "w", encoding="utf-8") as fh:
    json.dump({"format": "not-sandman-verified-combinations"}, fh)
with open(os.path.join(work, "report-invalid.json"), "w", encoding="utf-8") as fh:
    fh.write("{not json")
PY

# ---- main fixture release notes -------------------------------------------------
run_expect notes_main 0 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 \
    --repository owner/repo \
    --qualification-current "$work/qual-current.json" \
    --qualification-previous "$work/qual-previous.json" \
    --verified-combinations "$work/report-pass.json" \
    --override "chore: wire runtime flag=correctness-fixes" \
    --override "${drop_sha:0:8}=skip" \
    --output "$work/notes.md"
[ -s "$work/notes.md" ] || { echo "release-notes-test: FAIL: notes output file is empty" >&2; exit 1; }
if [ -s "$work/notes_main.out" ]; then
  echo "release-notes-test: FAIL: --output unexpectedly wrote to stdout" >&2
  cat "$work/notes_main.out" >&2
  exit 1
fi

# Re-running deterministically produces identical output on stdout.
run_expect notes_main_stdout 0 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 \
    --repository owner/repo \
    --qualification-current "$work/qual-current.json" \
    --qualification-previous "$work/qual-previous.json" \
    --verified-combinations "$work/report-pass.json" \
    --override "chore: wire runtime flag=correctness-fixes" \
    --override "${drop_sha:0:8}=skip"
if ! diff -u "$work/notes.md" "$work/notes_main_stdout.out"; then
  echo "release-notes-test: FAIL: release notes are not deterministic" >&2
  exit 1
fi

python3 - "$work/notes.md" "$docs_sha" "$test_sha" "$internal_sha" "$drop_sha" "$wire_sha" <<'PY'
import re
import sys

notes_path, docs_sha, test_sha, internal_sha, drop_sha, wire_sha = sys.argv[1:7]
text = open(notes_path, encoding="utf-8").read()
short = lambda sha: sha[:7]

expected_sections = [
    "New functionality",
    "Correctness fixes",
    "Operational changes",
    "Compatibility/migrations",
    "Known limitations",
    "Verified configurations",
    "Full change history",
]
headings = re.findall(r"^## (.+)$", text, re.M)
assert headings == expected_sections, headings


def section(title):
    marker = f"## {title}\n"
    start = text.index(marker) + len(marker)
    next_heading = text.find("\n## ", start)
    return text[start:] if next_heading == -1 else text[start:next_heading]


new = section("New functionality")
assert "add streaming output" in new, new
assert "add bounded stream cache" in new, new
assert "qualify-promotion-quality aggregate gates" in new, new
assert "Document sandman-auth and sandman-worker-v0.3.67" in new, new
assert "Support B2 Backblaze and P1 priority tiers" in new, new
assert "Preserve M1/M2 fixture payload" in new, new
assert "Add widget support" in new, new
assert "wire runtime flag" not in new, new
assert "M11" not in new and "M10" not in new and "qualify-m10" not in new, new

correctness = section("Correctness fixes")
assert "avoid lost update" in correctness, correctness
assert "Fix backup restore" in correctness, correctness
assert "sandman-4c0g" not in correctness, correctness
assert "wire runtime flag" in correctness, correctness
assert f"https://github.com/owner/repo/commit/{wire_sha}" in correctness, correctness
assert "drop temporary flag" not in correctness, correctness

operational = section("Operational changes")
assert "reduce copies" in operational, operational
assert "add workflow timeout" in operational, operational
assert "Update runtime" in operational, operational
assert "wire runtime flag" not in operational, operational
assert "drop temporary flag" not in operational, operational
assert "update guide" not in operational, operational

compat = section("Compatibility/migrations")
assert "change schema" in compat, compat
assert "migrate old records" in compat, compat
assert "refuse newer state" in compat, compat
assert "Remove legacy flag" in compat, compat
assert "### Feature qualification changes" in compat, compat
assert "| `widget-pipeline` | core | L1 | L2 | raised |" in compat, compat
assert "Current declared levels:" in compat, compat

limitations = section("Known limitations")
assert "GPU path remains unverified" in limitations, limitations
assert "Compatibility verification status is" not in limitations, limitations
assert "No known limitations are recorded for this release." not in limitations, limitations

verified = section("Verified configurations")
assert "### Verified compatibility combinations" in verified, verified
assert "status: `pass`" in verified, verified
assert "release: `v1.1.0`" in verified, verified
assert (
    "support window: current=`v1.1.0`, previous=`v1.0.0`, oldest-supported=`v0.9.0`"
    in verified
), verified
assert "platform: `linux-amd64`" in verified, verified
assert "active-job image: `alpine:3.21`" in verified, verified
assert "policy: `docs/contributing/compatibility-support-policy.md`" in verified, verified
assert "run reference: `https://example.invalid/actions/runs/42`" in verified, verified
assert "| Scenario | Combinations | Status | Summary | Artifact |" in verified, verified
for scenario in (
    "previous-release-to-current",
    "oldest-supported-to-current",
    "current-daemon-previous-worker",
    "previous-daemon-current-worker",
    "historical-backup-to-current",
    "fixed-historical-regression-pair",
):
    assert f"`{scenario}`" in verified, (scenario, verified)
assert "backupReleases=v1.0.0+v0.9.0" in verified, verified
assert "daemon=v1.1.0, worker=v1.0.0" in verified, verified
assert "compat-results/previous-release-to-current.json" in verified, verified
assert "No verified-configurations report was supplied" not in verified, verified

history = section("Full change history")
assert (
    "Full change history link (compare): "
    "[v1.0.0...v1.1.0](https://github.com/owner/repo/compare/v1.0.0...v1.1.0)"
    in history
), history

# Empty summaries and omitted/docs/test-only commits never render as entries.
for omitted in (short(docs_sha), short(test_sha), short(internal_sha), short(drop_sha)):
    assert omitted not in text, omitted
for forbidden in (
    "M11",
    "M10",
    "M14",
    "fourth-audit",
    "qualification evidence docs",
    "sandman-4c0g",
    "/tmp/sandman",
    "reviewer batch",
    "subagent",
    "worktree",
):
    assert forbidden not in text, forbidden
print("release-notes-test: main fixture notes validated")
PY

# ---- failed verified-combinations report renders limitations plainly ------
run_expect notes_report_fail 0 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 \
    --repository owner/repo --skip-qualification \
    --verified-combinations "$work/report-fail.json" \
    --output "$work/notes-report-fail.md"

python3 - "$work/notes-report-fail.md" <<'PY'
import sys

text = open(sys.argv[1], encoding="utf-8").read()


def section(title):
    marker = f"## {title}\n"
    start = text.index(marker) + len(marker)
    nxt = text.find("\n## ", start)
    return text[start:] if nxt == -1 else text[start:nxt]


limitations = section("Known limitations")
assert "Compatibility verification status is `fail`; see Verified configurations." in limitations, limitations
assert (
    "Required compatibility checks missing: Oldest supported release to current, "
    "Historical backup restored by current release."
    in limitations
), limitations
error_lines = [line for line in limitations.splitlines() if line.startswith("- Compatibility verification error: ")]
assert len(error_lines) == 1, limitations
assert "oldest-supported-to-current" in error_lines[0], error_lines
assert "sandman-4c0g" not in text and "/tmp/sandman" not in text, text

verified = section("Verified configurations")
assert "status: `fail`" in verified, verified
assert "| `oldest-supported-to-current` |" in verified, verified
assert "`missing`" in verified, verified
assert "| `historical-backup-to-current` |" in verified, verified
assert "`fail`" in verified, verified
print("release-notes-test: failed report rendering validated")
PY

# ---- empty release range: empty sections and fallback messages -------------
run_expect notes_empty 0 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.1.0 --current-ref v1.1.0 \
    --repository owner/repo --skip-qualification \
    --output "$work/notes-empty.md"

python3 - "$work/notes-empty.md" <<'PY'
import sys

text = open(sys.argv[1], encoding="utf-8").read()


def section(title):
    marker = f"## {title}\n"
    start = text.index(marker) + len(marker)
    nxt = text.find("\n## ", start)
    return text[start:] if nxt == -1 else text[start:nxt]


for title in (
    "New functionality",
    "Correctness fixes",
    "Operational changes",
    "Compatibility/migrations",
):
    assert "No changes recorded." in section(title), (title, text)
assert "No known limitations are recorded for this release." in section("Known limitations")
assert "No verified-configurations report was supplied for this release." in section("Verified configurations")
history = section("Full change history")
assert (
    "[v1.1.0...v1.1.0](https://github.com/owner/repo/compare/v1.1.0...v1.1.0)" in history
), history
print("release-notes-test: empty range validated")
PY

# ---- default previous-tag selection skips intervening sdk-v* tag --------
run_expect notes_default_prev 0 \
  "$fixture/scripts/release-notes.sh" \
    --current-ref v1.1.0 --repository owner/repo --skip-qualification \
    --output "$work/notes-default-prev.md"
grep -Fq -- "Full change history link (compare): [v1.0.0...v1.1.0](https://github.com/owner/repo/compare/v1.0.0...v1.1.0)" \
  "$work/notes-default-prev.md" || {
  echo "release-notes-test: FAIL: default previous-tag selection did not skip sdk-v tags" >&2
  cat "$work/notes-default-prev.md" >&2
  exit 1
}

# ---- explicit --compare-url override --------------------------------------
run_expect notes_compare_url 0 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.1.0 --current-ref v1.1.0 \
    --repository owner/repo --skip-qualification \
    --compare-url "https://example.invalid/compare/v1.1.0...v1.1.0" \
    --output "$work/notes-compare-url.md"
grep -Fq -- "Full change history link (compare): [v1.1.0...v1.1.0](https://example.invalid/compare/v1.1.0...v1.1.0)" \
  "$work/notes-compare-url.md" || {
  echo "release-notes-test: FAIL: explicit --compare-url was not preserved" >&2
  cat "$work/notes-compare-url.md" >&2
  exit 1
}

# ---- fail-closed invalid inputs -------------------------------------------
run_expect override_unknown_category 1 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 --skip-qualification \
    --override "chore: wire runtime flag=not-a-category"
grep -Fq "unknown release-note category" "$work/override_unknown_category.err" || {
  echo "release-notes-test: FAIL: unknown override category diagnostic missing" >&2
  exit 1
}

run_expect override_no_match 1 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 --skip-qualification \
    --override "no such commit=skip"
grep -Fq "matched no commit" "$work/override_no_match.err" || {
  echo "release-notes-test: FAIL: unmatched override diagnostic missing" >&2
  exit 1
}

run_expect override_malformed 1 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 --skip-qualification \
    --override "no-equals-sign"
grep -Fq "expects TARGET=CATEGORY" "$work/override_malformed.err" || {
  echo "release-notes-test: FAIL: malformed override diagnostic missing" >&2
  exit 1
}

run_expect report_unreadable 1 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 --skip-qualification \
    --verified-combinations "$work/does-not-exist.json"
grep -Fq "verified-combinations report not readable" "$work/report_unreadable.err" || {
  echo "release-notes-test: FAIL: unreadable report diagnostic missing" >&2
  exit 1
}

run_expect report_bad_format 1 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 --skip-qualification \
    --verified-combinations "$work/report-bad-format.json"
grep -Fq "unexpected format" "$work/report_bad_format.err" || {
  echo "release-notes-test: FAIL: bad report format diagnostic missing" >&2
  exit 1
}

run_expect report_invalid_json 1 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 --skip-qualification \
    --verified-combinations "$work/report-invalid.json"
grep -Fq "cannot read verified-combinations report" "$work/report_invalid_json.err" || {
  echo "release-notes-test: FAIL: invalid report JSON diagnostic missing" >&2
  exit 1
}

run_expect invalid_qualification 1 \
  "$fixture/scripts/release-notes.sh" \
    --previous-ref v1.0.0 --current-ref v1.1.0 \
    --qualification-current "$work/qual-invalid.json" \
    --qualification-previous "$work/qual-previous.json"
grep -Fq "qualification release notes generation failed" "$work/invalid_qualification.err" || {
  echo "release-notes-test: FAIL: invalid qualification diagnostic missing" >&2
  exit 1
}

echo "release-notes-test: OK (classification, overrides, filtering, and section rendering validated)"
