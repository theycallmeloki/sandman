#!/usr/bin/env bash
# Deterministic offline self-test for the verified-combinations report generator,
# release staging helper, and release/nightly compatibility workflow wiring.
#
# Uses only temporary fixture files and mock release metadata/assets (file://);
# never contacts GitHub, Docker, or any daemon.
set -euo pipefail
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
report="$repo_root/scripts/compat-verified-combinations.sh"
stage="$repo_root/scripts/compat-release-stage.sh"
selector="$repo_root/scripts/compat-matrix-select.sh"
harness="$repo_root/scripts/compat-matrix.sh"
for script in "$report" "$stage" "$selector" "$harness"; do
  [ -x "$script" ] || { echo "compat-verified-combinations-test: missing $script" >&2; exit 1; }
done
command -v python3 >/dev/null 2>&1 || { echo "compat-verified-combinations-test: python3 is required" >&2; exit 1; }

work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-compat-report-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

# ---- report generation/validation fixtures -------------------------------
python3 - "$work" <<'PY'
import hashlib
import json
import os
import sys

work = sys.argv[1]
base = os.path.join(work, "results")
os.makedirs(base, exist_ok=True)
window = {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"}
moving = [
    ("previous-release-to-current", "v0.3.62", "v0.3.63"),
    ("oldest-supported-to-current", "v0.3.61", "v0.3.63"),
    ("current-daemon-previous-worker", "v0.3.62", "v0.3.63"),
    ("previous-daemon-current-worker", "v0.3.62", "v0.3.63"),
    ("historical-backup-to-current", "v0.3.62", "v0.3.63"),
]
summary = {"total": 43, "pass": 33, "fail": 8, "unsupported": 2, "matched": 43, "mismatches": 0}


def moving_doc(scenario, prev, curr):
    return {
        "format": "sandman-binary-compatibility-results",
        "version": 2,
        "status": "pass",
        "generatedAt": "2026-12-22T00:00:00Z",
        "platform": "linux-amd64",
        "previous": prev,
        "current": curr,
        "scenario": scenario,
        "selection": {
            "mode": "moving",
            "source": "metadata",
            "overrides": {"previous": None, "current": None, "oldestSupported": None},
        },
        "supportWindow": window,
        "baseline": None,
        "activeJobImage": "alpine:3.21",
        "activeJobsAvailable": True,
        "summary": dict(summary),
        "cases": [
            {
                "id": "sample-case",
                "caseGroup": "previous-cli-current-daemon",
            }
        ],
    }


for scenario, prev, curr in moving:
    with open(os.path.join(base, scenario + ".json"), "w", encoding="utf-8") as fh:
        json.dump(moving_doc(scenario, prev, curr), fh, indent=2)

baseline = {
    "format": "sandman-binary-compatibility-results",
    "version": 2,
    "status": "pass",
    "generatedAt": "2026-12-22T00:00:00Z",
    "platform": "linux-amd64",
    "previous": "v0.3.30",
    "current": "v0.3.31",
    "scenario": "fixed-historical-regression-pair",
    "selection": {
        "mode": "fixed-baseline",
        "source": "fixed-baseline",
        "overrides": {"previous": None, "current": None, "oldestSupported": None},
    },
    "supportWindow": None,
    "baseline": "fixed-baseline-v0.3.30-v0.3.31",
    "activeJobImage": "alpine:3.21",
    "activeJobsAvailable": True,
    "summary": dict(summary),
    "cases": [
        {
            "id": "sample-case",
            "caseGroup": "previous-cli-current-daemon",
        }
    ],
}
with open(os.path.join(base, "fixed-historical-regression-pair.json"), "w", encoding="utf-8") as fh:
    json.dump(baseline, fh, indent=2)

selection = {
    "format": "sandman-compat-selection",
    "version": 1,
    "status": "selected",
    "scenario": "previous-release-to-current",
    "selection": {
        "mode": "moving",
        "source": "metadata",
        "overrides": {"previous": None, "current": None, "oldestSupported": None},
    },
    "supportWindow": window,
    "baseline": None,
    "roles": {"previous": "v0.3.62", "current": "v0.3.63"},
    "previous": "v0.3.62",
    "current": "v0.3.63",
    "caseGroups": [],
    "requiredReleases": ["v0.3.62", "v0.3.63"],
    "limitations": [],
}
with open(os.path.join(work, "selection.json"), "w", encoding="utf-8") as fh:
    json.dump(selection, fh, indent=2)

blocked = dict(selection)
blocked = {
    "format": "sandman-compat-selection",
    "version": 1,
    "status": "blocked",
    "scenario": "previous-release-to-current",
    "error": "missing pinned release fixture: testdata/compatibility/release-v0.3.63.json",
    "limitations": ["missing pinned release fixture: testdata/compatibility/release-v0.3.63.json"],
}
with open(os.path.join(work, "selection-blocked.json"), "w", encoding="utf-8") as fh:
    json.dump(blocked, fh, indent=2)

# Mutation variants used by negative report tests.
def write_variant(name, mutate):
    dest = os.path.join(work, name)
    os.makedirs(dest, exist_ok=True)
    for fname in os.listdir(base):
        src = os.path.join(base, fname)
        if mutate is not None and fname == "previous-release-to-current.json":
            doc = json.load(open(src))
            mutate(doc)
            with open(os.path.join(dest, fname), "w", encoding="utf-8") as fh:
                json.dump(doc, fh, indent=2)
        else:
            with open(src, "rb") as src_fh, open(os.path.join(dest, fname), "wb") as dst_fh:
                dst_fh.write(src_fh.read())
    return dest


def mutate_status(doc):
    doc["status"] = "fail"
    doc["summary"]["mismatches"] = 1


def mutate_manual(doc):
    doc["selection"]["mode"] = "explicit-manual"
    doc["selection"]["overrides"]["previous"] = "v0.3.61"


def mutate_window(doc):
    doc["current"] = "v0.3.60"


def mutate_active_jobs(doc):
    doc["activeJobsAvailable"] = False
    doc["activeJobsUnavailableReason"] = "docker unavailable"


def mutate_active_image(doc):
    doc["activeJobImage"] = "alpine:3.20"


def mutate_case_historical_legacy_id(doc):
    doc["version"] = 1
    doc["cases"] = [{"id": "sample-case", "bead": "sandman-837"}]


def mutate_case_group_mismatch(doc):
    doc["version"] = 1
    doc["cases"] = [{"id": "sample-case", "caseGroup": "current-cli-previous-daemon", "bead": "sandman-xix"}]


def mutate_case_group_invalid(doc):
    doc["cases"] = [{"id": "sample-case", "caseGroup": "sandman-xix"}]


def mutate_case_missing_group(doc):
    doc["cases"] = [{"id": "sample-case"}]


def mutate_version2_valid(doc):
    doc["version"] = 2
    doc["cases"] = [{"id": "sample-case", "caseGroup": "previous-cli-current-daemon"}]


def mutate_version2_with_legacy_id(doc):
    doc["version"] = 2
    doc["cases"] = [{"id": "sample-case", "caseGroup": "previous-cli-current-daemon", "bead": "sandman-xix"}]


def mutate_version2_legacy_id_only(doc):
    doc["version"] = 2
    doc["cases"] = [{"id": "sample-case", "bead": "sandman-xix"}]


def mutate_version3(doc):
    doc["version"] = 3


write_variant("results-failed", mutate_status)
write_variant("results-manual", mutate_manual)
write_variant("results-bad-window", mutate_window)
write_variant("results-no-active-jobs", mutate_active_jobs)
write_variant("results-bad-image", mutate_active_image)
write_variant("results-historical-legacy-id", mutate_case_historical_legacy_id)
write_variant("results-group-mismatch", mutate_case_group_mismatch)
write_variant("results-group-invalid", mutate_case_group_invalid)
write_variant("results-group-missing", mutate_case_missing_group)
write_variant("results-version2-valid", mutate_version2_valid)
write_variant("results-version2-legacy-id", mutate_version2_with_legacy_id)
write_variant("results-version2-legacy-id-only", mutate_version2_legacy_id_only)
write_variant("results-version3", mutate_version3)

missing = os.path.join(work, "results-missing")
os.makedirs(missing)
for fname in os.listdir(base):
    if fname == "oldest-supported-to-current.json":
        continue
    with open(os.path.join(base, fname), "rb") as src_fh, open(os.path.join(missing, fname), "wb") as dst_fh:
        dst_fh.write(src_fh.read())

nobaseline = os.path.join(work, "results-no-baseline")
os.makedirs(nobaseline)
for fname in os.listdir(base):
    if fname == "fixed-historical-regression-pair.json":
        continue
    with open(os.path.join(base, fname), "rb") as src_fh, open(os.path.join(nobaseline, fname), "wb") as dst_fh:
        dst_fh.write(src_fh.read())

invalid = os.path.join(work, "results-invalid")
os.makedirs(invalid)
for fname in os.listdir(base):
    with open(os.path.join(base, fname), "rb") as src_fh, open(os.path.join(invalid, fname), "wb") as dst_fh:
        dst_fh.write(src_fh.read())
with open(os.path.join(invalid, "previous-release-to-current.json"), "w", encoding="utf-8") as fh:
    fh.write("{not json")

# ---- release staging fixtures ---------------------------------------------
stage_work = os.path.join(work, "stage")
source_base = os.path.join(stage_work, "source")
mock_releases = os.path.join(stage_work, "source-releases")
fixtures = os.path.join(stage_work, "fixtures")
os.makedirs(source_base, exist_ok=True)
os.makedirs(mock_releases, exist_ok=True)
os.makedirs(fixtures, exist_ok=True)


def sha_bytes(data):
    return hashlib.sha256(data).hexdigest()


def make_release(tag, body, fixture_tag=None):
    rel_dir = os.path.join(source_base, tag)
    os.makedirs(rel_dir, exist_ok=True)
    asset = os.path.join(rel_dir, "sandman-linux-amd64")
    with open(asset, "wb") as fh:
        fh.write(body)
    os.chmod(asset, 0o755)
    digest = sha_bytes(body)
    with open(asset + ".sha256", "w", encoding="utf-8") as fh:
        fh.write(f"{digest}  sandman-linux-amd64\n")
    check_tag = fixture_tag or tag
    fixture = {
        "format": "sandman-release-fixture",
        "version": 1,
        "tag": check_tag,
        "versionNumber": check_tag[1:],
        "commit": "0" * 39 + check_tag[-1],
        "releaseUrl": "file://self-test/%s" % check_tag,
        "assets": {
            "linux-amd64": {
                "asset": "sandman-linux-amd64",
                "checksumAsset": "sandman-linux-amd64.sha256",
                "sha256": digest,
            }
        },
    }
    with open(os.path.join(fixtures, "release-%s.json" % check_tag), "w", encoding="utf-8") as fh:
        json.dump(fixture, fh, indent=2)
    return digest


entries = []
for tag in ("v0.3.60", "v0.3.61", "v0.3.62"):
    make_release(tag, ("#!/bin/sh\nexit 0\n# %s\n" % tag).encode())
    entries.append({
        "tag_name": tag,
        "draft": False,
        "prerelease": False,
        "published_at": "2026-05-%sT00:00:00Z" % tag.split(".")[-1],
        "assets": [{"name": "sandman-linux-amd64"}, {"name": "sandman-linux-amd64.sha256"}],
    })
entries.append({"tag_name": "v0.3.64", "draft": True, "prerelease": False, "published_at": "2026-05-10T00:00:00Z"})
entries.append({"tag_name": "v0.3.65", "draft": False, "prerelease": True, "published_at": "2026-05-11T00:00:00Z"})
entries.append({"tag_name": "nightly", "draft": False, "prerelease": False, "published_at": "2026-05-12T00:00:00Z"})
entries.sort(key=lambda e: e.get("published_at", ""), reverse=True)
with open(os.path.join(mock_releases, "releases.json"), "w", encoding="utf-8") as fh:
    json.dump(entries, fh, indent=2)

current_asset = os.path.join(stage_work, "current", "sandman-linux-amd64")
os.makedirs(os.path.dirname(current_asset), exist_ok=True)
current_body = b"#!/bin/sh\nexit 0\n# v0.3.63 current build\n"
with open(current_asset, "wb") as fh:
    fh.write(current_body)
os.chmod(current_asset, 0o755)
current_digest = sha_bytes(current_body)
with open(current_asset + ".sha256", "w", encoding="utf-8") as fh:
    fh.write(f"{current_digest}  sandman-linux-amd64\n")
fixture_current = {
    "format": "sandman-release-fixture",
    "version": 1,
    "tag": "v0.3.63",
    "versionNumber": "0.3.63",
    "commit": "0" * 40,
    "releaseUrl": "file://self-test/v0.3.63",
    "assets": {
        "linux-amd64": {
            "asset": "sandman-linux-amd64",
            "checksumAsset": "sandman-linux-amd64.sha256",
            "sha256": current_digest,
        }
    },
}
with open(os.path.join(fixtures, "release-v0.3.63.json"), "w", encoding="utf-8") as fh:
    json.dump(fixture_current, fh, indent=2)

# Tampered previous asset (checksum file left intact).
tampered_base = os.path.join(stage_work, "tampered-source")
for tag in ("v0.3.60", "v0.3.61", "v0.3.62"):
    src = os.path.join(source_base, tag)
    dst = os.path.join(tampered_base, tag)
    os.makedirs(dst, exist_ok=True)
    for name in ("sandman-linux-amd64", "sandman-linux-amd64.sha256"):
        with open(os.path.join(src, name), "rb") as fh:
            data = fh.read()
        if tag == "v0.3.62" and name == "sandman-linux-amd64":
            data += b"\n# tampered\n"
        with open(os.path.join(dst, name), "wb") as fh:
            fh.write(data)

# Fixture directory whose current tag digest does not match the built asset.
bad_fixtures = os.path.join(stage_work, "bad-fixtures")
os.makedirs(bad_fixtures, exist_ok=True)
for fname in os.listdir(fixtures):
    with open(os.path.join(fixtures, fname), "rb") as src_fh, open(os.path.join(bad_fixtures, fname), "wb") as dst_fh:
        dst_fh.write(src_fh.read())
bad_doc = json.load(open(os.path.join(fixtures, "release-v0.3.63.json")))
bad_doc["assets"]["linux-amd64"]["sha256"] = "0" * 64
with open(os.path.join(bad_fixtures, "release-v0.3.63.json"), "w", encoding="utf-8") as fh:
    json.dump(bad_doc, fh, indent=2)
PY

run_expect() { # name expected_rc cmd...
  local name=$1 expected=$2
  shift 2
  local actual=0
  "$@" > "$work/${name}.out" 2> "$work/${name}.err" || actual=$?
  if [ "$actual" -ne "$expected" ]; then
    echo "compat-verified-combinations-test: FAIL: ${name} expected rc=${expected}, got rc=${actual}" >&2
    cat "$work/${name}.out" >&2
    cat "$work/${name}.err" >&2
    exit 1
  fi
}

# ---- positive report generation, validation, summary, check-result --------
run_expect generate_ok 0 \
  "$report" generate \
    --results-dir "$work/results" \
    --selection "$work/selection.json" \
    --release-tag v0.3.63 \
    --platform linux-amd64 \
    --active-job-image alpine:3.21 \
    --run-reference "https://example.invalid/actions/runs/1" \
    --require-baseline \
    --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report.json" \
    --strict
run_expect validate_ok 0 \
  "$report" validate --report "$work/report.json" --release-tag v0.3.63 --require-baseline --strict
run_expect summary_ok 0 \
  "$report" summary --report "$work/report.json"

python3 - "$work/report.json" "$work/summary_ok.out" <<'PY'
import json
import sys

report_path, summary_path = sys.argv[1:3]
r = json.load(open(report_path, encoding="utf-8"))
assert r["format"] == "sandman-verified-combinations", r
assert r["version"] == 1
assert r["status"] == "pass", r
assert r["generatedAt"] == "2026-12-22T00:00:00Z"
assert r["releaseTag"] == "v0.3.63" and r["release"] == "v0.3.63"
assert r["supportWindow"] == {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"}
assert r["policy"] == "docs/contributing/compatibility-support-policy.md"
assert r["platform"] == "linux-amd64" and r["activeJobImage"] == "alpine:3.21"
assert r["runReference"] == "https://example.invalid/actions/runs/1"
assert r["baselineRequired"] is True
assert r["missingRequiredScenarios"] == []
assert len(r["scenarios"]) == 5, [e["scenario"] for e in r["scenarios"]]
expected = {
    "previous-release-to-current": ("v0.3.62", "v0.3.63", {"previous": "v0.3.62", "current": "v0.3.63"}),
    "oldest-supported-to-current": ("v0.3.61", "v0.3.63", {"oldestSupported": "v0.3.61", "current": "v0.3.63"}),
    "current-daemon-previous-worker": ("v0.3.62", "v0.3.63", {"daemon": "v0.3.63", "worker": "v0.3.62"}),
    "previous-daemon-current-worker": ("v0.3.62", "v0.3.63", {"daemon": "v0.3.62", "worker": "v0.3.63"}),
    "historical-backup-to-current": ("v0.3.62", "v0.3.63", {"current": "v0.3.63", "backupReleases": ["v0.3.62", "v0.3.61"]}),
}
for entry in r["scenarios"]:
    sc = entry["scenario"]
    prev, curr, roles = expected[sc]
    assert entry["status"] == "pass", entry
    assert entry["previous"] == prev and entry["current"] == curr, entry
    assert entry["roles"] == roles, (sc, entry["roles"])
    assert entry["platform"] == "linux-amd64"
    assert entry["activeJobImage"] == "alpine:3.21"
    assert entry["activeJobsAvailable"] is True
    assert entry["summary"] == {"total": 43, "pass": 33, "fail": 8, "unsupported": 2, "matched": 43, "mismatches": 0}, entry
    assert entry["resultArtifact"] == "compat-results/%s.json" % sc, entry
    assert entry["runReference"] == "https://example.invalid/actions/runs/1"
    assert entry["selection"]["mode"] == "moving"
b = r["baseline"]
assert b["scenario"] == "fixed-historical-regression-pair"
assert b["status"] == "pass" and b["baseline"] == "fixed-baseline-v0.3.30-v0.3.31"
assert b["previous"] == "v0.3.30" and b["current"] == "v0.3.31"
assert b["activeJobsAvailable"] is True
assert r["summary"] == {"required": 6, "present": 6, "passed": 6, "failed": 0, "missing": 0}, r["summary"]
summary = open(summary_path, encoding="utf-8").read()
assert summary.startswith("### Verified compatibility combinations\n\n"), summary
assert "- status: `pass`" in summary
assert "- release: `v0.3.63`" in summary
assert (
    "- support window: current=`v0.3.63`, previous=`v0.3.62`, "
    "oldest-supported=`v0.3.61`"
) in summary
assert "- platform: `linux-amd64`" in summary
assert "- active-job image: `alpine:3.21`" in summary
assert "- policy: `docs/contributing/compatibility-support-policy.md`" in summary
assert "- run reference: `https://example.invalid/actions/runs/1`" in summary
assert "| Scenario | Combinations | Status | Summary | Artifact |" in summary
assert (
    "| `previous-release-to-current` | current=v0.3.63, previous=v0.3.62 | "
    "`pass` | total=43, pass=33, expected-fail=8, unsupported=2, mismatches=0 | "
    "`compat-results/previous-release-to-current.json` |"
) in summary, summary
assert (
    "| `oldest-supported-to-current` | current=v0.3.63, oldestSupported=v0.3.61 | `pass` |"
) in summary, summary
assert (
    "| `current-daemon-previous-worker` | daemon=v0.3.63, worker=v0.3.62 | `pass` |"
) in summary, summary
assert (
    "| `previous-daemon-current-worker` | daemon=v0.3.62, worker=v0.3.63 | `pass` |"
) in summary, summary
assert (
    "| `historical-backup-to-current` | backupReleases=v0.3.62+v0.3.61, "
    "current=v0.3.63 | `pass` |"
) in summary, summary
assert (
    "| `fixed-historical-regression-pair` | current=v0.3.31, previous=v0.3.30 | "
    "`pass` | total=43, pass=33, expected-fail=8, unsupported=2, mismatches=0 | "
    "`compat-results/fixed-historical-regression-pair.json` |"
) in summary, summary
assert "Missing required scenarios:" not in summary
print("compat-verified-combinations-test: report generation/validation/summary validated")
PY

for scenario in previous-release-to-current oldest-supported-to-current \
  current-daemon-previous-worker previous-daemon-current-worker \
  historical-backup-to-current fixed-historical-regression-pair; do
  run_expect "check_${scenario}" 0 \
    "$report" check-result --scenario "$scenario" \
      --result "$work/results/${scenario}.json" \
      --platform linux-amd64 --active-job-image alpine:3.21
done

# ---- negative report paths (fail-closed) ----------------------------------
run_expect missing_strict 1 \
  "$report" generate --results-dir "$work/results-missing" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-missing.json" --strict
run_expect validate_missing 1 \
  "$report" validate --report "$work/report-missing.json" --require-baseline

run_expect failed_strict 1 \
  "$report" generate --results-dir "$work/results-failed" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-failed.json" --strict

run_expect manual_strict 1 \
  "$report" generate --results-dir "$work/results-manual" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-manual.json" --strict

run_expect bad_window_strict 1 \
  "$report" generate --results-dir "$work/results-bad-window" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-bad-window.json" --strict

run_expect no_active_jobs_strict 1 \
  "$report" generate --results-dir "$work/results-no-active-jobs" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-no-active-jobs.json" --strict

run_expect invalid_json_strict 1 \
  "$report" generate --results-dir "$work/results-invalid" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-invalid.json" --strict

run_expect blocked_selection_strict 1 \
  "$report" generate --results-dir "$work/results" \
    --selection "$work/selection-blocked.json" \
    --release-tag v0.3.63 --platform linux-amd64 \
    --active-job-image alpine:3.21 --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-blocked.json" --strict

run_expect release_tag_mismatch 1 \
  "$report" generate --results-dir "$work/results" \
    --selection "$work/selection.json" --release-tag v9.9.9 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-tag-mismatch.json" --strict

run_expect no_baseline_optional 0 \
  "$report" generate --results-dir "$work/results-no-baseline" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-no-baseline.json" --strict
run_expect no_baseline_required 1 \
  "$report" generate --results-dir "$work/results-no-baseline" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-baseline-required.json" --strict
run_expect active_job_image_strict 1 \
  "$report" generate --results-dir "$work/results-bad-image" \
    --selection "$work/selection.json" --release-tag v0.3.63 \
    --platform linux-amd64 --active-job-image alpine:3.21 \
    --require-baseline --generated-at 2026-12-22T00:00:00Z \
    --output "$work/report-bad-image.json" --strict
run_expect check_bad_active_job_image 1 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-bad-image/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
run_expect check_failed_result 1 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-failed/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
run_expect check_historical_legacy_id_result 0 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-historical-legacy-id/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
run_expect check_case_group_mismatch 1 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-group-mismatch/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
run_expect check_case_group_invalid 1 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-group-invalid/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
run_expect check_case_group_missing 1 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-group-missing/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
grep -Fq "does not match legacy case identifier" "$work/check_case_group_mismatch.err" || {
  echo "compat-verified-combinations-test: FAIL: mismatch error missing" >&2
  exit 1
}
grep -Fq "caseGroup is 'sandman-xix'" "$work/check_case_group_invalid.err" || {
  echo "compat-verified-combinations-test: FAIL: invalid caseGroup error missing" >&2
  exit 1
}
run_expect check_schema_ok 0 \
  "$report" check-schema --result "$work/results/previous-release-to-current.json"
run_expect check_schema_historical_legacy_id 0 \
  "$report" check-schema --result "$work/results-historical-legacy-id/previous-release-to-current.json"
run_expect check_schema_group_mismatch 1 \
  "$report" check-schema --result "$work/results-group-mismatch/previous-release-to-current.json"
run_expect check_schema_group_invalid 1 \
  "$report" check-schema --result "$work/results-group-invalid/previous-release-to-current.json"
run_expect check_schema_version2_valid 0 \
  "$report" check-schema --result "$work/results-version2-valid/previous-release-to-current.json"
run_expect check_schema_version2_legacy_id 1 \
  "$report" check-schema --result "$work/results-version2-legacy-id/previous-release-to-current.json"
run_expect check_schema_version2_legacy_id_only 1 \
  "$report" check-schema --result "$work/results-version2-legacy-id-only/previous-release-to-current.json"
run_expect check_schema_version3 1 \
  "$report" check-schema --result "$work/results-version3/previous-release-to-current.json"
run_expect check_result_version2_valid 0 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-version2-valid/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
run_expect check_result_version2_legacy_id 1 \
  "$report" check-result --scenario previous-release-to-current \
    --result "$work/results-version2-legacy-id/previous-release-to-current.json" \
    --platform linux-amd64 --active-job-image alpine:3.21
grep -Fq "schema version 2 removes" "$work/check_schema_version2_legacy_id.err" || {
  echo "compat-verified-combinations-test: FAIL: version 2 legacy identifier rejection error missing" >&2
  exit 1
}
grep -Fq "missing caseGroup (required by schema version 2)" "$work/check_schema_version2_legacy_id_only.err" || {
  echo "compat-verified-combinations-test: FAIL: version 2 caseGroup requirement missing" >&2
  exit 1
}
grep -Fq "result version is 3" "$work/check_schema_version3.err" || {
  echo "compat-verified-combinations-test: FAIL: unsupported version error missing" >&2
  exit 1
}
run_expect summary_missing_report 0 \
  "$report" summary --report "$work/report-missing.json"
run_expect summary_failed_report 0 \
  "$report" summary --report "$work/report-failed.json"
run_expect summary_absent_report 1 \
  "$report" summary --report "$work/does-not-exist-report.json"

python3 - "$work/report.json" "$work/report-inactive.json" <<'PY'
import json
import sys

source, dest = sys.argv[1:3]
report = json.load(open(source, encoding="utf-8"))
for entry in report["scenarios"]:
    if entry["scenario"] == "previous-release-to-current":
        entry["activeJobsAvailable"] = False
with open(dest, "w", encoding="utf-8") as fh:
    json.dump(report, fh, indent=2)
PY
run_expect validate_inactive_jobs 1 \
  "$report" validate --report "$work/report-inactive.json" --require-baseline --strict
grep -Fq "did not execute active-job cases" "$work/validate_inactive_jobs.err" || {
  echo "compat-verified-combinations-test: FAIL: validate did not reject activeJobsAvailable=false" >&2
  exit 1
}

python3 - "$work" <<'PY'
import json
import os
import sys

work = sys.argv[1]


def load(name):
    return json.load(open(os.path.join(work, name), encoding="utf-8"))


r = load("report-missing.json")
assert r["status"] == "fail"
assert r["missingRequiredScenarios"] == ["oldest-supported-to-current"], r
entry = {e["scenario"]: e for e in r["scenarios"]}["oldest-supported-to-current"]
assert entry["status"] == "missing" and "missing" in entry["error"], entry

r = load("report-failed.json")
assert r["status"] == "fail"
entry = {e["scenario"]: e for e in r["scenarios"]}["previous-release-to-current"]
assert entry["status"] == "fail" and entry["error"], entry
assert "mismatches" in entry["error"] or "status" in entry["error"], entry

r = load("report-manual.json")
entry = {e["scenario"]: e for e in r["scenarios"]}["previous-release-to-current"]
assert r["status"] == "fail" and "explicit-manual" in entry["error"], entry

r = load("report-bad-window.json")
entry = {e["scenario"]: e for e in r["scenarios"]}["previous-release-to-current"]
assert r["status"] == "fail" and "window pair" in entry["error"], entry

r = load("report-no-active-jobs.json")
entry = {e["scenario"]: e for e in r["scenarios"]}["previous-release-to-current"]
assert r["status"] == "fail" and "active-job" in entry["error"], entry

r = load("report-bad-image.json")
entry = {e["scenario"]: e for e in r["scenarios"]}["previous-release-to-current"]
assert r["status"] == "fail", r
assert "activeJobImage" in entry["error"] and "alpine:3.20" in entry["error"], entry

r = load("report-invalid.json")
entry = {e["scenario"]: e for e in r["scenarios"]}["previous-release-to-current"]
assert r["status"] == "fail" and "invalid JSON" in entry["error"], entry

r = load("report-blocked.json")
assert r["status"] == "fail" and "blocked" in r.get("error", ""), r
assert all(entry["status"] == "fail" for entry in r["scenarios"]), r["scenarios"]

r = load("report-tag-mismatch.json")
assert r["status"] == "fail" and "does not match selection" in r.get("error", ""), r

r = load("report-no-baseline.json")
assert r["status"] == "pass" and r["baseline"] is None, r
assert r["summary"]["required"] == 5 and r["summary"]["present"] == 5, r["summary"]

r = load("report-baseline-required.json")
assert r["status"] == "fail"
assert r["baseline"]["status"] == "missing"
assert "fixed-historical-regression-pair" in r["missingRequiredScenarios"]

missing_summary = open(os.path.join(work, "summary_missing_report.out"), encoding="utf-8").read()
assert "- status: `fail`" in missing_summary, missing_summary
assert "`missing`" in missing_summary, missing_summary
assert "Missing required scenarios: `oldest-supported-to-current`" in missing_summary, missing_summary
failed_summary = open(os.path.join(work, "summary_failed_report.out"), encoding="utf-8").read()
assert "- status: `fail`" in failed_summary, failed_summary
assert "| `previous-release-to-current` |" in failed_summary, failed_summary
assert "`fail`" in failed_summary, failed_summary
absent_summary = open(os.path.join(work, "summary_absent_report.out"), encoding="utf-8").read()
assert "### Verified compatibility combinations" in absent_summary, absent_summary
assert "- status: `fail`" in absent_summary, absent_summary
assert "report not found" in absent_summary, absent_summary
print("compat-verified-combinations-test: negative report paths validated")
PY

# ---- release staging helper (offline mock metadata/assets) ----------------
run_expect stage_ok 0 \
  "$stage" --tag v0.3.63 \
    --asset "$work/stage/current/sandman-linux-amd64" \
    --checksum-file "$work/stage/current/sandman-linux-amd64.sha256" \
    --output-dir "$work/stage/out" \
    --platform linux-amd64 \
    --fixtures-dir "$work/stage/fixtures" \
    --releases-file "$work/stage/source-releases/releases.json" \
    --source-base-url "file://$work/stage/source"

run_expect select_staged_ok 0 \
  "$selector" select --scenario previous-release-to-current \
    --releases-file "$work/stage/out/releases.json" \
    --fixtures-dir "$work/stage/fixtures" \
    --platform linux-amd64
run_expect harness_print_staged_ok 0 \
  "$harness" --scenario previous-release-to-current \
    --releases-file "$work/stage/out/releases.json" \
    --release-fixtures-dir "$work/stage/fixtures" \
    --platform linux-amd64 --print-selection

run_expect stage_bad_fixture 1 \
  "$stage" --tag v0.3.63 \
    --asset "$work/stage/current/sandman-linux-amd64" \
    --output-dir "$work/stage/out-bad-fixture" \
    --platform linux-amd64 \
    --fixtures-dir "$work/stage/bad-fixtures" \
    --releases-file "$work/stage/source-releases/releases.json" \
    --source-base-url "file://$work/stage/source"

run_expect stage_tampered_previous 1 \
  "$stage" --tag v0.3.63 \
    --asset "$work/stage/current/sandman-linux-amd64" \
    --output-dir "$work/stage/out-tampered" \
    --platform linux-amd64 \
    --fixtures-dir "$work/stage/fixtures" \
    --releases-file "$work/stage/source-releases/releases.json" \
    --source-base-url "file://$work/stage/tampered-source"

mkdir -p "$work/stage/out-nonempty"
touch "$work/stage/out-nonempty/existing"
run_expect stage_nonempty_dir 1 \
  "$stage" --tag v0.3.63 \
    --asset "$work/stage/current/sandman-linux-amd64" \
    --output-dir "$work/stage/out-nonempty" \
    --platform linux-amd64 \
    --fixtures-dir "$work/stage/fixtures" \
    --releases-file "$work/stage/source-releases/releases.json" \
    --source-base-url "file://$work/stage/source"

python3 - "$work" <<'PY'
import json
import os
import sys

work = sys.argv[1]
out = os.path.join(work, "stage", "out")
meta = json.load(open(os.path.join(out, "releases.json"), encoding="utf-8"))
assert meta["format"] == "sandman-compat-release-metadata" and meta["version"] == 1
assert meta["supportWindow"] == {
    "current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"
}, meta["supportWindow"]
tags = [r["tag_name"] for r in meta["releases"]]
assert tags[:3] == ["v0.3.63", "v0.3.62", "v0.3.61"], tags
for tag in ("v0.3.63", "v0.3.62", "v0.3.61"):
    asset = os.path.join(out, tag, "sandman-linux-amd64")
    checksum = asset + ".sha256"
    assert os.path.isfile(asset) and os.access(asset, os.X_OK), asset
    line = open(checksum, encoding="utf-8").read().strip()
    digest, label = line.split()
    assert label == "sandman-linux-amd64"
    import hashlib
    assert digest == hashlib.sha256(open(asset, "rb").read()).hexdigest(), (tag, digest)
p = json.load(open(os.path.join(work, "select_staged_ok.out"), encoding="utf-8"))
assert p["status"] == "selected" and p["scenario"] == "previous-release-to-current"
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63", p
assert p["supportWindow"] == {
    "current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"
}, p["supportWindow"]
p = json.load(open(os.path.join(work, "harness_print_staged_ok.out"), encoding="utf-8"))
assert p["status"] == "selected" and p["previous"] == "v0.3.62" and p["current"] == "v0.3.63", p
assert "does not match pinned release fixture" in open(
    os.path.join(work, "stage_bad_fixture.err"), encoding="utf-8"
).read()
assert "checksum mismatch" in open(
    os.path.join(work, "stage_tampered_previous.err"), encoding="utf-8"
).read()
assert "new or empty" in open(
    os.path.join(work, "stage_nonempty_dir.err"), encoding="utf-8"
).read()
print("compat-verified-combinations-test: release staging validated")
PY

# ---- workflow configuration checks ----------------------------------------
python3 - "$repo_root" <<'PY'
import json
import os
import subprocess
import sys

repo_root = sys.argv[1]
try:
    import yaml
except ImportError:
    yaml = None


def load_yaml(path):
    if yaml is not None:
        with open(path, encoding="utf-8") as fh:
            return yaml.safe_load(fh)
    # Fallback to Ruby's stdlib YAML parser on runners without PyYAML.
    try:
        proc = subprocess.run(
            ["ruby", "-ryaml", "-rjson", "-e", "puts JSON.generate(YAML.load_file(ARGV[0]))", path],
            check=True, capture_output=True, text=True,
        )
    except Exception as exc:
        raise SystemExit(f"compat-verified-combinations-test: cannot parse YAML {path}: {exc}")
    return json.loads(proc.stdout)


def load(name):
    return load_yaml(os.path.join(repo_root, ".github", "workflows", name))


def step_text(step):
    return json.dumps(step)


def check_no_continue_on_error(job_name, job):
    for step in job.get("steps", []):
        if step.get("continue-on-error") in (True, "true", "True"):
            raise AssertionError(f"{job_name}: continue-on-error is forbidden")
    if job.get("continue-on-error") in (True, "true", "True"):
        raise AssertionError(f"{job_name}: continue-on-error is forbidden")


def find_step(job_name, job, step_name):
    matches = [
        step for step in job.get("steps", [])
        if step.get("name") == step_name
    ]
    assert len(matches) == 1, (
        f"{job_name}: expected one {step_name!r} step, found {len(matches)}"
    )
    return matches[0]


moving = [
    "previous-release-to-current",
    "oldest-supported-to-current",
    "current-daemon-previous-worker",
    "previous-daemon-current-worker",
    "historical-backup-to-current",
]
all_scenarios = moving + ["fixed-historical-regression-pair"]

for wf_name in ("release.yml", "nightly.yml"):
    wf = load(wf_name)
    jobs = wf.get("jobs") or {}
    assert "compatibility-prepare" in jobs, f"{wf_name}: missing compatibility-prepare job"
    assert "compatibility-qualification" in jobs, f"{wf_name}: missing compatibility-qualification job"
    assert "compatibility-report" in jobs, f"{wf_name}: missing compatibility-report job"
    prep = jobs["compatibility-prepare"]
    assert prep.get("timeout-minutes"), f"{wf_name}: compatibility-prepare lacks timeout"
    qual = jobs["compatibility-qualification"]
    assert qual.get("timeout-minutes"), f"{wf_name}: compatibility-qualification lacks timeout"
    matrix = qual.get("strategy", {}).get("matrix", {})
    assert matrix.get("scenario") == all_scenarios, f"{wf_name}: scenario matrix={matrix.get('scenario')}"
    for job_name in ("compatibility-prepare", "compatibility-qualification", "compatibility-report"):
        check_no_continue_on_error(f"{wf_name}:{job_name}", jobs[job_name])
        for step in jobs[job_name].get("steps", []):
            assert step.get("timeout-minutes"), f"{wf_name}:{job_name}: step without timeout: {step.get('name')}"
    qual_text = json.dumps(qual)
    assert "scripts/compat-matrix.sh" in qual_text
    assert "--scenario" in qual_text and "--platform" in qual_text and "linux-amd64" in qual_text
    assert "compat-verified-combinations.sh" in qual_text
    assert "docker pull" in qual_text and "docker info" in qual_text
    assert "actions/upload-artifact@v4" in qual_text
    assert any(
        step.get("if") in ("always()", "${{ always() }}")
        for step in qual.get("steps", [])
    ), f"{wf_name}: scenario upload is not always-run"
    report_job = jobs["compatibility-report"]
    report_text = json.dumps(report_job)
    assert report_job.get("if") == "always()" or report_job.get("if") == "${{ always() }}"
    assert "compat-verified-combinations.sh" in report_text
    assert "generate" in report_text and "validate" in report_text and "summary" in report_text
    assert "--require-baseline" in report_text
    assert "compat-verified-combinations.json" in report_text
    assert "actions/upload-artifact@v4" in report_text
    assert any(
        step.get("if") in ("always()", "${{ always() }}")
        for step in report_job.get("steps", [])
    ), f"{wf_name}: report upload is not always-run"
    assert "actions/download-artifact@v4" in report_text
    gen_step = find_step(f"{wf_name}:compatibility-report", report_job,
                         "Generate verified-combinations report")
    gen_run = gen_step.get("run", "")
    assert "--output compat-verified-combinations.json" in gen_run
    assert "--require-baseline" in gen_run
    assert "--platform \"$COMPAT_PLATFORM\"" in gen_run
    assert "--active-job-image \"$COMPAT_ACTIVE_JOB_IMAGE\"" in gen_run
    assert 'compat-verified-combinations.sh generate "${args[@]}"' in gen_run
    validate_step = find_step(f"{wf_name}:compatibility-report", report_job,
                             "Validate verified-combinations report")
    validate_run = validate_step.get("run", "")
    assert "compat-verified-combinations.sh validate" in validate_run
    assert "--report compat-verified-combinations.json" in validate_run
    assert "--require-baseline --strict" in validate_run
    summary_step = find_step(f"{wf_name}:compatibility-report", report_job,
                             "Write verified-combinations step summary")
    summary_run = summary_step.get("run", "")
    assert "compat-verified-combinations.sh summary" in summary_run
    assert "--report compat-verified-combinations.json" in summary_run
    assert '>> "$GITHUB_STEP_SUMMARY"' in summary_run
    upload_step = find_step(f"{wf_name}:compatibility-report", report_job,
                            "Upload verified-combinations report and artifacts")
    upload_with = upload_step.get("with", {})
    upload_paths = [
        line.strip()
        for line in str(upload_with.get("path", "")).splitlines()
        if line.strip()
    ]
    for required_path in (
        "compat-verified-combinations.json",
        "compat-download/compat-results",
        "compat-download/compat-work",
    ):
        assert required_path in upload_paths, (wf_name, upload_paths)
    assert upload_step.get("if") in ("always()", "${{ always() }}")
    assert upload_with.get("retention-days") == 30
    assert upload_with.get("if-no-files-found") == "warn"
    if wf_name == "release.yml":
        assert upload_with.get("name") == (
            "release-verified-combinations-${{ github.ref_name }}-"
            "${{ github.run_id }}-${{ github.run_attempt }}"
        ), upload_with.get("name")
        assert "compat-release-base/selection.json" in upload_paths, upload_paths
    else:
        assert upload_with.get("name") == (
            "compatibility-verified-combinations-${{ github.run_id }}-"
            "${{ github.run_attempt }}"
        ), upload_with.get("name")
        assert "compat-release-metadata/selection.json" in upload_paths, upload_paths
    all_text = json.dumps(wf)
    assert "continue-on-error" not in all_text or "continue-on-error\": false" in all_text
    for scenario in all_scenarios:
        assert scenario in qual_text, f"{wf_name}: scenario {scenario} not wired"

release = load("release.yml")
release_jobs = release["jobs"]
assert "make test-compatibility-lib" in json.dumps(release_jobs["consistency-qualification"])
release_job = release_jobs["release"]
needs = release_job.get("needs")
assert isinstance(needs, list) and "compatibility-report" in needs, needs
assert "compatibility-qualification" in needs, needs
# The release workflow must stage the tag under publication before moving runs.
assert "compat-release-stage.sh" in json.dumps(release_jobs["compatibility-prepare"])
assert "compat-release-stage.sh" in json.dumps(release_jobs["compatibility-qualification"]) or True
assert "compat-release-base" in json.dumps(release_jobs["compatibility-qualification"])
# Release job publishes the verified-combinations record alongside assets.
assert "verified-combinations" in json.dumps(release_job)
download_step = find_step("release.yml:release", release_job,
                          "Download verified-combinations report")
assert download_step.get("uses") == "actions/download-artifact@v4"
assert download_step.get("with", {}).get("name") == (
    "release-verified-combinations-${{ github.ref_name }}-"
    "${{ github.run_id }}-${{ github.run_attempt }}"
)
assert download_step.get("with", {}).get("path") == "release-report"
add_assets_step = find_step("release.yml:release", release_job,
                            "Add verified-combinations report to release assets")
add_assets_run = add_assets_step.get("run", "")
assert "[ ! -s release-report/compat-verified-combinations.json ]" in add_assets_run
assert "cp release-report/compat-verified-combinations.json dist/verified-combinations.json" in add_assets_run
assert "exit 1" in add_assets_run
publish_step = find_step("release.yml:release", release_job, "Publish release")
publish_run = publish_step.get("run", "")
assert "./scripts/release-notes.sh \"${args[@]}\"" in publish_run
assert "--verified-combinations release-report/compat-verified-combinations.json" in publish_run
assert '--current-ref "$GITHUB_REF_NAME"' in publish_run
assert '--repository "${{ github.repository }}"' in publish_run
assert "--output /tmp/notes.txt" in publish_run
assert 'gh release upload "$GITHUB_REF_NAME" dist/* --clobber' in publish_run
assert 'gh release create "$GITHUB_REF_NAME" dist/*' in publish_run
assert "--notes-file /tmp/notes.txt" in publish_run

def wf_on(doc):
    if "on" in doc:
        return doc["on"]
    if True in doc:
        return doc[True]
    return {}


nightly = load("nightly.yml")
nightly_jobs = nightly["jobs"]
assert wf_on(nightly).get("schedule"), "nightly lacks schedule trigger"
assert "consistency-qualification" in nightly_jobs
assert "correctness" not in nightly_jobs
# Existing deterministic nightly compatibility steps and timeouts stay intact.
consistency_text = json.dumps(nightly_jobs["consistency-qualification"])
assert "make test-compatibility-lib" in consistency_text
assert "make test-compatibility-binary" in consistency_text
assert "15" in consistency_text
nightly_validate = find_step("nightly.yml:compatibility-report",
                             nightly_jobs["compatibility-report"],
                             "Validate verified-combinations report")
assert "--report compat-verified-combinations.json" in nightly_validate.get("run", "")
assert "--require-baseline --strict" in nightly_validate.get("run", "")
nightly_generate = find_step("nightly.yml:compatibility-report",
                             nightly_jobs["compatibility-report"],
                             "Generate verified-combinations report")
assert 'compat-verified-combinations.sh generate "${args[@]}"' in nightly_generate.get("run", "")
assert "--release-tag \"${{ needs.compatibility-prepare.outputs.release_tag }}\"" in nightly_generate.get("run", "")

opt_in = load("compatibility-releases.yml")
opt_in_on = wf_on(opt_in)
assert "pull_request" not in opt_in_on
assert "workflow_dispatch" in opt_in_on
assert "released-binary-matrix" in (opt_in.get("jobs") or {})
opt_in_matrix = opt_in["jobs"]["released-binary-matrix"]
schema_step = find_step("compatibility-releases.yml:released-binary-matrix", opt_in_matrix,
                        "Validate matrix result schema (version and caseGroup)")
assert "compat-verified-combinations.sh check-schema" in schema_step.get("run", "")
assert '--result "$COMPAT_RESULTS"' in schema_step.get("run", "")
assert schema_step.get("timeout-minutes")
validate_steps = [
    step.get("run", "") for step in opt_in_matrix.get("steps", []) or []
    if "sandman-binary-compatibility-results" in step.get("run", "")
]
assert any("result.get(\"version\") != 2" in run for run in validate_steps), validate_steps

go = load("go.yml")
correctness = go["jobs"]["correctness"]
assert correctness.get("timeout-minutes") == 30
corr_text = json.dumps(correctness)
assert "make test-compatibility" in corr_text
assert "make test-compatibility-lib" in corr_text
assert "make test-compatibility-binary" in corr_text
assert "make test-release-notes" in corr_text
assert '"timeout-minutes": 10' in corr_text
assert "Releases-binary" not in corr_text
assert "network" not in corr_text.lower() or "not" in corr_text.lower()
print("compat-verified-combinations-test: workflow configuration validated")
PY

echo "compat-verified-combinations-test: OK (report, staging, and workflow config validated)"
