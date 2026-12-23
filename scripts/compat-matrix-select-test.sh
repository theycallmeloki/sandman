#!/usr/bin/env bash
# Deterministic offline self-test for release discovery and moving-scenario
# selection (scripts/compat-matrix-select.sh and scripts/compat-matrix.sh
# selection integration). No network, Docker, or daemon startup is used.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
selector="$repo_root/scripts/compat-matrix-select.sh"
harness="$repo_root/scripts/compat-matrix.sh"
[ -x "$selector" ] || { echo "compat-matrix-select-test: missing $selector" >&2; exit 1; }
[ -x "$harness" ] || { echo "compat-matrix-select-test: missing $harness" >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "compat-matrix-select-test: python3 is required" >&2; exit 1; }

work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-compat-select-test.XXXXXX")
trap 'rm -rf "$work"' EXIT
out="$work/out"
rel="$work/releases"
fix="$work/fixtures"
fix_false="$work/fixtures-false"
fixedfix="$work/fixtures-fixed"
fix_missing="$work/fixtures-fixed-missing"
fix_noplat="$work/fixtures-fixed-noplat"
fix_badsha="$work/fixtures-fixed-badsha"
mig="$work/migrations"
meta="$work/meta"
mkdir -p "$out" "$rel" "$fix" "$fix_false" "$fixedfix" "$fix_missing" "$fix_noplat" "$fix_badsha" "$mig" "$meta"

python3 - "$work" <<'PY'
import hashlib
import json
import os
import sys

work = sys.argv[1]
rel = os.path.join(work, "releases")
fix = os.path.join(work, "fixtures")
fix_false = os.path.join(work, "fixtures-false")
fixedfix = os.path.join(work, "fixtures-fixed")
fix_missing = os.path.join(work, "fixtures-fixed-missing")
fix_noplat = os.path.join(work, "fixtures-fixed-noplat")
fix_badsha = os.path.join(work, "fixtures-fixed-badsha")
mig = os.path.join(work, "migrations")
meta = os.path.join(work, "meta")


def sha(path):
    h = hashlib.sha256()
    with open(path, "rb") as fh:
        h.update(fh.read())
    return h.hexdigest()


def make_asset(tag):
    d = os.path.join(rel, tag)
    os.makedirs(d, exist_ok=True)
    binary = os.path.join(d, "sandman-linux-amd64")
    with open(binary, "w", encoding="utf-8") as fh:
        fh.write("#!/bin/sh\nexit 0\n# %s\n" % tag)
    os.chmod(binary, 0o755)
    digest = sha(binary)
    with open(binary + ".sha256", "w", encoding="utf-8") as fh:
        fh.write("%s  sandman-linux-amd64\n" % digest)
    return digest


def make_fixture(directory, tag, digest=None, isolation=None, platform="linux-amd64"):
    os.makedirs(directory, exist_ok=True)
    if digest is None:
        digest = hashlib.sha256(tag.encode()).hexdigest()
    doc = {
        "format": "sandman-release-fixture",
        "version": 1,
        "tag": tag,
        "versionNumber": tag[1:],
        "commit": "0" * 39 + tag[-1],
        "releaseUrl": "file://self-test/%s" % tag,
        "assets": {
            platform: {
                "asset": "sandman-linux-amd64",
                "checksumAsset": "sandman-linux-amd64.sha256",
                "sha256": digest,
            }
        },
    }
    if isolation is not None:
        doc["harnessIsolation"] = isolation
    with open(os.path.join(directory, "release-%s.json" % tag), "w", encoding="utf-8") as fh:
        json.dump(doc, fh, indent=2)


def release_entry(tag, published_at, draft=False, prerelease=False, include_checksum=True, omit_assets=False):
    entry = {
        "tag_name": tag,
        "draft": draft,
        "prerelease": prerelease,
        "published_at": published_at,
    }
    if not omit_assets:
        assets = [{"name": "sandman-linux-amd64"}]
        if include_checksum:
            assets.append({"name": "sandman-linux-amd64.sha256"})
        entry["assets"] = assets
    return entry


tags = ["v0.3.60", "v0.3.61", "v0.3.62", "v0.3.63"]
digests = {tag: make_asset(tag) for tag in tags + ["v0.3.30", "v0.3.31"]}
for tag in tags:
    make_fixture(fix, tag, digests[tag])
for tag in ("v0.3.30", "v0.3.31"):
    make_fixture(fixedfix, tag, digests[tag])
make_fixture(fix_missing, "v0.3.30", digests["v0.3.30"])
for tag in ("v0.3.30", "v0.3.31"):
    make_fixture(fix_noplat, tag, digests[tag], platform="darwin-arm64")
make_fixture(fix_badsha, "v0.3.30", "not-a-sha256", isolation=True)
make_fixture(fix_badsha, "v0.3.31", digests["v0.3.31"])
for tag in ("v0.3.19", "v0.3.20", "v0.3.18"):
    make_fixture(fix, tag)
for tag in ("v0.3.60", "v0.3.61", "v0.3.62", "v0.3.63"):
    make_fixture(fix_false, tag, digests[tag], isolation=False if tag == "v0.3.61" else None)

with open(os.path.join(mig, "provenance.json"), "w", encoding="utf-8") as fh:
    json.dump({"format": "sandman-migration-fixtures", "version": 1, "releases": {
        "v0.3.9": {}, "v0.3.18": {}, "v0.3.21": {}
    }}, fh)


def write_meta(name, obj):
    with open(os.path.join(meta, name), "w", encoding="utf-8") as fh:
        json.dump(obj, fh, indent=2)


main = [
    release_entry("v0.3.60", "2026-05-01T00:00:00Z"),
    release_entry("v0.3.62", "2026-05-03T00:00:00Z"),
    release_entry("v0.3.63", "2026-05-04T00:00:00Z"),
    release_entry("v0.3.61", "2026-05-02T00:00:00Z"),
    release_entry("v0.3.64", "2026-05-05T00:00:00Z", draft=True),
    release_entry("v0.3.65", "2026-05-06T00:00:00Z", prerelease=True),
    {"tag_name": "nightly", "draft": False, "prerelease": False, "published_at": "2026-05-07T00:00:00Z"},
]
write_meta("main.json", main)
write_meta("two.json", [
    release_entry("v0.3.62", "2026-05-03T00:00:00Z"),
    release_entry("v0.3.63", "2026-05-04T00:00:00Z"),
    release_entry("v0.3.64", "2026-05-05T00:00:00Z", draft=True),
])
write_meta("one.json", [release_entry("v0.3.63", "2026-05-04T00:00:00Z")])
write_meta("old.json", [
    release_entry("v0.3.18", "2026-04-01T00:00:00Z"),
    release_entry("v0.3.19", "2026-04-02T00:00:00Z"),
    release_entry("v0.3.20", "2026-04-03T00:00:00Z"),
])
write_meta("missing-fixture.json", [
    release_entry("v0.3.62", "2026-05-03T00:00:00Z"),
    release_entry("v0.3.63", "2026-05-04T00:00:00Z"),
    release_entry("v0.3.64", "2026-05-05T00:00:00Z"),
])
write_meta("missing-asset.json", [
    release_entry("v0.3.61", "2026-05-02T00:00:00Z"),
    release_entry("v0.3.62", "2026-05-03T00:00:00Z"),
    release_entry("v0.3.63", "2026-05-04T00:00:00Z", include_checksum=False),
])
write_meta("no-asset-list.json", [
    release_entry("v0.3.61", "2026-05-02T00:00:00Z", omit_assets=True),
    release_entry("v0.3.62", "2026-05-03T00:00:00Z", omit_assets=True),
    release_entry("v0.3.63", "2026-05-04T00:00:00Z", omit_assets=True),
])
write_meta("tags.json", [{"name": "v0.3.63"}, {"name": "v0.3.62"}, {"name": "v0.3.61"}])
# Timestamps define release order: v0.3.61 is newest even though v0.3.63 is semver-highest.
write_meta("order.json", [
    release_entry("v0.3.63", "2026-05-01T00:00:00Z"),
    release_entry("v0.3.62", "2026-05-02T00:00:00Z"),
    release_entry("v0.3.61", "2026-05-03T00:00:00Z"),
])
write_meta("only-drafts.json", [
    release_entry("v0.3.63", "2026-05-04T00:00:00Z", draft=True),
    release_entry("v0.3.64", "2026-05-05T00:00:00Z", prerelease=True),
])
with open(os.path.join(meta, "malformed.json"), "w", encoding="utf-8") as fh:
    fh.write("{not json\n")
PY

run() { # name command...
  local name=$1; shift
  local rc=0
  "$@" >"$out/$name.json" 2>"$out/$name.err" || rc=$?
  printf '%s\n' "$rc" >"$out/$name.rc"
  return 0
}

run releases_main "$selector" releases \
  --releases-file "$meta/main.json" --platform linux-amd64 --fixtures-dir "$fix"
run releases_order "$selector" releases \
  --releases-file "$meta/order.json" --platform linux-amd64 --fixtures-dir "$fix"

for scenario in previous-release-to-current oldest-supported-to-current \
  current-daemon-previous-worker previous-daemon-current-worker historical-backup-to-current; do
  run "select_${scenario}" "$selector" select --scenario "$scenario" \
    --releases-file "$meta/main.json" --fixtures-dir "$fix" \
    --migration-fixtures-dir "$mig" --platform linux-amd64
done

run select_fixed "$selector" select --fixed-baseline \
  --fixtures-dir "$repo_root/testdata/compatibility" \
  --migration-fixtures-dir "$repo_root/testdata/migrations" --platform linux-amd64
run select_fixed_scenario "$selector" select --scenario fixed-historical-regression-pair \
  --fixtures-dir "$repo_root/testdata/compatibility" \
  --migration-fixtures-dir "$repo_root/testdata/migrations" --platform linux-amd64
run select_fixed_retarget "$selector" select --scenario fixed-historical-regression-pair \
  --previous v0.3.32 --fixtures-dir "$repo_root/testdata/compatibility" \
  --migration-fixtures-dir "$repo_root/testdata/migrations" --platform linux-amd64
run select_fixed_offline "$selector" select --fixed-baseline \
  --releases-file "$work/does-not-exist.json" \
  --releases-api-url "http://127.0.0.1:9/releases" \
  --tags-api-url "http://127.0.0.1:9/tags" \
  --fixtures-dir "$fixedfix" --migration-fixtures-dir "$repo_root/testdata/migrations" \
  --platform linux-amd64
run select_fixed_with_moving_metadata "$selector" select \
  --scenario fixed-historical-regression-pair \
  --releases-file "$meta/main.json" --fixtures-dir "$fixedfix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_fixed_darwin_arm64 "$selector" select --fixed-baseline \
  --fixtures-dir "$repo_root/testdata/compatibility" \
  --migration-fixtures-dir "$repo_root/testdata/migrations" --platform darwin-arm64
run select_fixed_ignores_min_isolation "$selector" select --fixed-baseline \
  --minimum-isolation-tag v9.0.0 --fixtures-dir "$fixedfix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_fixed_retarget_previous "$selector" select --fixed-baseline \
  --previous v0.3.29 --fixtures-dir "$fixedfix" --platform linux-amd64
run select_fixed_retarget_current "$selector" select --fixed-baseline \
  --current v0.3.32 --fixtures-dir "$fixedfix" --platform linux-amd64
run select_fixed_retarget_oldest "$selector" select --fixed-baseline \
  --oldest-supported v0.3.29 --fixtures-dir "$fixedfix" --platform linux-amd64
run select_fixed_conflict "$selector" select --fixed-baseline \
  --scenario previous-release-to-current --fixtures-dir "$fixedfix" --platform linux-amd64
run select_fixed_missing_fixture "$selector" select --fixed-baseline \
  --fixtures-dir "$fix_missing" --platform linux-amd64
run select_fixed_missing_platform "$selector" select --fixed-baseline \
  --fixtures-dir "$fix_noplat" --platform linux-amd64
run select_fixed_bad_sha "$selector" select --fixed-baseline \
  --fixtures-dir "$fix_badsha" --platform linux-amd64

run select_override_meta "$selector" select --scenario previous-release-to-current \
  --previous v0.3.61 --current v0.3.63 --releases-file "$meta/main.json" \
  --fixtures-dir "$fix" --migration-fixtures-dir "$mig" --platform linux-amd64
run select_override_explicit "$selector" select \
  --previous v0.3.62 --current v0.3.63 \
  --fixtures-dir "$fix" --migration-fixtures-dir "$mig" --platform linux-amd64
run select_override_current_only "$selector" select --scenario previous-release-to-current \
  --current v0.3.62 --releases-file "$meta/main.json" \
  --fixtures-dir "$fix" --migration-fixtures-dir "$mig" --platform linux-amd64
run select_override_oldest "$selector" select --scenario oldest-supported-to-current \
  --oldest-supported v0.3.60 --current v0.3.63 \
  --fixtures-dir "$fix" --migration-fixtures-dir "$mig" --platform linux-amd64

run select_two "$selector" select --scenario previous-release-to-current \
  --releases-file "$meta/two.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_two_oldest "$selector" select --scenario oldest-supported-to-current \
  --releases-file "$meta/two.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_one "$selector" select --scenario previous-release-to-current \
  --releases-file "$meta/one.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64

run select_missing_fixture "$selector" select --scenario previous-release-to-current \
  --releases-file "$meta/missing-fixture.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_missing_asset "$selector" select --scenario previous-release-to-current \
  --releases-file "$meta/missing-asset.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_no_assets "$selector" select --scenario previous-release-to-current \
  --releases-file "$meta/no-asset-list.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_unsupported_old "$selector" select --scenario previous-release-to-current \
  --releases-file "$meta/old.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_fixture_false "$selector" select --scenario oldest-supported-to-current \
  --releases-file "$meta/main.json" --fixtures-dir "$fix_false" \
  --migration-fixtures-dir "$mig" --platform linux-amd64
run select_tags "$selector" select --scenario previous-release-to-current \
  --source tags --releases-file "$meta/tags.json" \
  --fixtures-dir "$fix" --migration-fixtures-dir "$mig" --platform linux-amd64
run select_order "$selector" select --scenario previous-release-to-current \
  --releases-file "$meta/order.json" --fixtures-dir "$fix" \
  --migration-fixtures-dir "$mig" --platform linux-amd64

run select_missing_file "$selector" releases --releases-file "$work/does-not-exist.json"
run select_malformed "$selector" releases --releases-file "$meta/malformed.json"
run select_no_published "$selector" releases --releases-file "$meta/only-drafts.json"
run select_invalid_scenario "$selector" select --scenario not-a-scenario
run select_invalid_source "$selector" select --source not-a-source

run harness_help "$harness" --help
run harness_print_default "$harness" --print-selection \
  --platform linux-amd64 --release-fixtures-dir "$repo_root/testdata/compatibility"
run harness_print_manual "$harness" --previous v0.3.62 --current v0.3.63 \
  --print-selection --release-fixtures-dir "$fix" --platform linux-amd64
run harness_print_moving "$harness" --scenario previous-release-to-current \
  --releases-file "$meta/main.json" --print-selection \
  --release-fixtures-dir "$fix" --platform linux-amd64
run harness_moving_blocked "$harness" --scenario previous-release-to-current \
  --releases-file "$meta/missing-fixture.json" --print-selection \
  --release-fixtures-dir "$fix" --platform linux-amd64
run harness_fixed_retarget "$harness" --scenario fixed-historical-regression-pair \
  --previous v0.3.32 --print-selection --platform linux-amd64 \
  --release-fixtures-dir "$repo_root/testdata/compatibility"
run harness_print_fixed_flag "$harness" --fixed-baseline --print-selection \
  --releases-file "$work/does-not-exist.json" \
  --releases-api-url "http://127.0.0.1:9/releases" \
  --tags-api-url "http://127.0.0.1:9/tags" \
  --platform linux-amd64 --release-fixtures-dir "$fixedfix"
run harness_print_fixed_scenario "$harness" --scenario fixed-historical-regression-pair \
  --print-selection --platform linux-amd64 --release-fixtures-dir "$fixedfix"
run harness_print_fixed_override_same "$harness" --fixed-baseline \
  --previous v0.3.30 --current v0.3.31 --print-selection \
  --platform linux-amd64 --release-fixtures-dir "$fixedfix"
run harness_fixed_conflict "$harness" --fixed-baseline \
  --scenario previous-release-to-current --print-selection \
  --platform linux-amd64 --release-fixtures-dir "$fixedfix"
run harness_fixed_retarget_current "$harness" --fixed-baseline \
  --current v0.3.32 --print-selection \
  --platform linux-amd64 --release-fixtures-dir "$fixedfix"
run harness_fixed_retarget_oldest "$harness" --fixed-baseline \
  --oldest-supported v0.3.29 --print-selection \
  --platform linux-amd64 --release-fixtures-dir "$fixedfix"
run harness_fixed_missing_fixture "$harness" --fixed-baseline --print-selection \
  --platform linux-amd64 --release-fixtures-dir "$fix_missing"

run harness_prepare_moving "$harness" --scenario previous-release-to-current \
  --releases-file "$meta/main.json" --release-base-url "file://$rel" \
  --release-fixtures-dir "$fix" --platform linux-amd64 --prepare-only \
  --results "$out/harness_moving_results.json" --work-dir "$work/run-moving"
run harness_prepare_fixed "$harness" --release-base-url "file://$rel" \
  --release-fixtures-dir "$fixedfix" --platform linux-amd64 --prepare-only \
  --results "$out/harness_fixed_results.json" --work-dir "$work/run-fixed"
run harness_prepare_fixed_offline "$harness" --fixed-baseline \
  --releases-file "$work/does-not-exist.json" \
  --releases-api-url "http://127.0.0.1:9/releases" \
  --tags-api-url "http://127.0.0.1:9/tags" \
  --release-base-url "file://$rel" \
  --release-fixtures-dir "$fixedfix" --platform linux-amd64 --prepare-only \
  --results "$out/harness_fixed_offline_results.json" --work-dir "$work/run-fixed-offline"

python3 - "$out" <<'PY'
import json
import os
import sys

out = sys.argv[1]


def rc(name):
    return int(open(os.path.join(out, name + ".rc")).read().strip())


def load(name):
    with open(os.path.join(out, name + ".json"), encoding="utf-8") as fh:
        return json.load(fh)


def err(name):
    return open(os.path.join(out, name + ".err"), encoding="utf-8").read()


ALL_GROUPS = [
    "previous-cli-current-daemon",
    "current-cli-previous-daemon",
    "previous-worker-current-daemon",
    "current-worker-previous-daemon",
    "mixed-fleet-rolling-upgrade",
    "previous-state-backup-current-daemon",
    "current-state-backup-previous-binary",
]

# Discovery filters drafts/prereleases/non-version tags and sorts by release order.
assert rc("releases_main") == 0, err("releases_main")
r = load("releases_main")
assert r["format"] == "sandman-release-discovery" and r["version"] == 1 and r["status"] == "ok", r
assert r["source"] == "metadata"
assert r["published"] == ["v0.3.63", "v0.3.62", "v0.3.61", "v0.3.60"], r
assert rc("releases_order") == 0, err("releases_order")
assert load("releases_order")["published"] == ["v0.3.61", "v0.3.62", "v0.3.63"]

# previous-release-to-current
assert rc("select_previous-release-to-current") == 0, err("select_previous-release-to-current")
p = load("select_previous-release-to-current")
assert p["status"] == "selected" and p["scenario"] == "previous-release-to-current"
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63", p
assert p["supportWindow"] == {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"}, p
assert p["selection"]["mode"] == "moving" and p["selection"]["source"] == "metadata", p
assert p["selection"]["overrides"] == {"previous": None, "current": None, "oldestSupported": None}
assert p["baseline"] is None
assert p["caseGroups"] == ALL_GROUPS
assert p["requiredReleases"] == ["v0.3.62", "v0.3.63"]
assert p["limitations"] == []

# oldest-supported-to-current
assert rc("select_oldest-supported-to-current") == 0, err("select_oldest-supported-to-current")
p = load("select_oldest-supported-to-current")
assert p["previous"] == "v0.3.61" and p["current"] == "v0.3.63", p
assert p["roles"] == {"oldestSupported": "v0.3.61", "current": "v0.3.63"}
assert p["requiredReleases"] == ["v0.3.61", "v0.3.63"]
assert p["supportWindow"] == {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"}
assert p["caseGroups"] == ALL_GROUPS

# current-daemon-previous-worker
assert rc("select_current-daemon-previous-worker") == 0, err("select_current-daemon-previous-worker")
p = load("select_current-daemon-previous-worker")
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63", p
assert p["roles"] == {"daemon": "v0.3.63", "worker": "v0.3.62"}, p
assert p["caseGroups"] == ["previous-worker-current-daemon"]

# previous-daemon-current-worker
assert rc("select_previous-daemon-current-worker") == 0, err("select_previous-daemon-current-worker")
p = load("select_previous-daemon-current-worker")
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63", p
assert p["roles"] == {"daemon": "v0.3.62", "worker": "v0.3.63"} or p["roles"] == {"daemon": "v0.3.60", "worker": "v0.3.63"}, p
assert p["roles"] == {"daemon": "v0.3.62", "worker": "v0.3.63"}, p
assert p["caseGroups"] == ["current-worker-previous-daemon"]

# historical-backup-to-current
assert rc("select_historical-backup-to-current") == 0, err("select_historical-backup-to-current")
p = load("select_historical-backup-to-current")
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63", p
assert p["backupReleases"] == ["v0.3.62", "v0.3.61"], p
assert p["historicalFixtureReleases"] == ["v0.3.9", "v0.3.18", "v0.3.21"]
assert p["caseGroups"] == ["previous-state-backup-current-daemon"]

# fixed baseline and retarget refusal
assert rc("select_fixed") == 0, err("select_fixed")
p = load("select_fixed")
assert p["scenario"] == "fixed-historical-regression-pair"
assert p["previous"] == "v0.3.30" and p["current"] == "v0.3.31"
assert p["selection"]["mode"] == "fixed-baseline" and p["selection"]["source"] == "fixed-baseline"
assert p["supportWindow"] is None and p["baseline"] == "fixed-baseline-v0.3.30-v0.3.31"
assert p["caseGroups"] == ALL_GROUPS
assert rc("select_fixed_scenario") == 0, err("select_fixed_scenario")
assert load("select_fixed_scenario")["baseline"] == "fixed-baseline-v0.3.30-v0.3.31"
assert rc("select_fixed_retarget") == 1, err("select_fixed_retarget")
p = load("select_fixed_retarget")
assert p["status"] == "blocked" and "pinned" in p["error"], p

# The fixed historical baseline is permanent and independent of discovery,
# network, moving-window configuration, and moving-scenario selection.
fixed_plan = load("select_fixed")
for name in (
    "select_fixed_offline",
    "select_fixed_with_moving_metadata",
    "select_fixed_darwin_arm64",
    "select_fixed_ignores_min_isolation",
):
    assert rc(name) == 0, (name, err(name))
    assert load(name) == fixed_plan, (name, load(name))
    p = load(name)
    assert p["limitations"] == [], (name, p)
    assert p["selection"]["mode"] == "fixed-baseline"
    assert p["selection"]["source"] == "fixed-baseline"

for name, needle in (
    ("select_fixed_retarget_previous", "cannot be retargeted"),
    ("select_fixed_retarget_current", "cannot be retargeted"),
    ("select_fixed_retarget_oldest", "cannot be retargeted"),
    ("select_fixed_missing_fixture", "missing pinned release fixture"),
    ("select_fixed_missing_platform", "has no asset entry for platform linux-amd64"),
    ("select_fixed_bad_sha", "no valid sha256 for platform linux-amd64"),
):
    assert rc(name) == 1, (name, rc(name), err(name))
    p = load(name)
    assert p["status"] == "blocked", (name, p)
    assert needle in p["error"], (name, needle, p["error"])
assert rc("select_fixed_conflict") == 2, err("select_fixed_conflict")
assert "conflicts with --scenario previous-release-to-current" in err("select_fixed_conflict")

# explicit overrides (metadata-resolved and fully explicit offline)
assert rc("select_override_meta") == 0, err("select_override_meta")
p = load("select_override_meta")
assert p["previous"] == "v0.3.61" and p["current"] == "v0.3.63"
assert p["selection"]["mode"] == "explicit-manual"
assert p["selection"]["overrides"] == {"previous": "v0.3.61", "current": "v0.3.63", "oldestSupported": None}
assert p["supportWindow"] == {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"}

assert rc("select_override_explicit") == 0, err("select_override_explicit")
p = load("select_override_explicit")
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63"
assert p["selection"]["mode"] == "explicit-manual" and p["selection"]["source"] == "explicit"
assert p["supportWindow"] is None and p["baseline"] is None
assert any("asset metadata not checked" in item for item in p["limitations"]), p

assert rc("select_override_current_only") == 0, err("select_override_current_only")
p = load("select_override_current_only")
assert p["previous"] == "v0.3.61" and p["current"] == "v0.3.62", p
assert p["selection"]["mode"] == "explicit-manual"
assert p["selection"]["overrides"]["current"] == "v0.3.62" and p["selection"]["overrides"]["previous"] is None

assert rc("select_override_oldest") == 0, err("select_override_oldest")
p = load("select_override_oldest")
assert p["previous"] == "v0.3.60" and p["current"] == "v0.3.63", p
assert p["roles"] == {"oldestSupported": "v0.3.60", "current": "v0.3.63"}
assert p["selection"]["mode"] == "explicit-manual" and p["supportWindow"] is None

# fewer than three releases
assert rc("select_two") == 0, err("select_two")
p = load("select_two")
assert p["supportWindow"] == {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.62"}, p
assert rc("select_two_oldest") == 0, err("select_two_oldest")
p = load("select_two_oldest")
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63"
assert p["supportWindow"]["oldestSupported"] == "v0.3.62"
assert rc("select_one") == 1, err("select_one")
p = load("select_one")
assert p["status"] == "blocked" and "requires both" in p["error"], p

# fail-closed limitations
for name, needle in (
    ("select_missing_fixture", "missing pinned release fixture"),
    ("select_missing_asset", "lacks required asset"),
    ("select_no_assets", "has no asset list"),
    ("select_unsupported_old", "predates harness isolation flags"),
    ("select_fixture_false", "harnessIsolation=false"),
):
    assert rc(name) == 1, (name, rc(name), err(name))
    p = load(name)
    assert p["status"] == "blocked", (name, p)
    assert needle in p["error"], (name, needle, p["error"])
assert "sandman-linux-amd64.sha256" in load("select_missing_asset")["error"]

# tags source and release-order-over-semver
assert rc("select_tags") == 0, err("select_tags")
p = load("select_tags")
assert p["selection"]["source"] == "tags"
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63"
assert p["requiredReleases"] == ["v0.3.62", "v0.3.63"]
assert any("tag source has no asset list" in item for item in p["limitations"]), p

assert rc("select_order") == 0, err("select_order")
p = load("select_order")
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.61", p
assert p["supportWindow"] == {"current": "v0.3.61", "previous": "v0.3.62", "oldestSupported": "v0.3.63"}, p
assert p["requiredReleases"] == ["v0.3.62", "v0.3.61"]

# discovery/config failures
assert rc("select_missing_file") == 1 and "could not read release metadata" in err("select_missing_file")
assert rc("select_malformed") == 1 and "could not parse release metadata" in err("select_malformed")
assert rc("select_no_published") == 1 and "no published" in err("select_no_published")
assert rc("select_invalid_scenario") == 2 and "invalid --scenario" in err("select_invalid_scenario")
assert rc("select_invalid_source") == 2 and "invalid --source" in err("select_invalid_source")

# harness help and selection plans
assert rc("harness_help") == 0, err("harness_help")
help_text = open(os.path.join(out, "harness_help.err"), encoding="utf-8").read()
for flag in ("--scenario", "--fixed-baseline", "--releases-file", "--print-selection"):
    assert flag in help_text, flag

assert rc("harness_print_default") == 0, err("harness_print_default")
p = load("harness_print_default")
assert p["scenario"] == "fixed-historical-regression-pair"
assert p["previous"] == "v0.3.30" and p["current"] == "v0.3.31"
assert p["baseline"] == "fixed-baseline-v0.3.30-v0.3.31" and p["supportWindow"] is None
assert p == fixed_plan
assert rc("harness_print_fixed_flag") == 0, err("harness_print_fixed_flag")
assert load("harness_print_fixed_flag") == fixed_plan
assert rc("harness_print_fixed_scenario") == 0, err("harness_print_fixed_scenario")
assert load("harness_print_fixed_scenario") == fixed_plan
assert rc("harness_print_fixed_override_same") == 0, err("harness_print_fixed_override_same")
p = load("harness_print_fixed_override_same")
assert p["scenario"] == "fixed-historical-regression-pair"
assert p["selection"]["mode"] == "fixed-baseline"
assert p["selection"]["overrides"] == {
    "previous": "v0.3.30", "current": "v0.3.31", "oldestSupported": None,
}, p
assert p["baseline"] == "fixed-baseline-v0.3.30-v0.3.31" and p["supportWindow"] is None

assert rc("harness_print_manual") == 0, err("harness_print_manual")
p = load("harness_print_manual")
assert p["scenario"] == "previous-release-to-current"
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63"
assert p["selection"]["mode"] == "explicit-manual" and p["supportWindow"] is None and p["baseline"] is None

assert rc("harness_print_moving") == 0, err("harness_print_moving")
p = load("harness_print_moving")
assert p["scenario"] == "previous-release-to-current"
assert p["previous"] == "v0.3.62" and p["current"] == "v0.3.63"
assert p["selection"]["mode"] == "moving"
assert p["supportWindow"] == {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"}
assert load("select_previous-release-to-current") == p

assert rc("harness_moving_blocked") == 1, err("harness_moving_blocked")
assert "missing pinned release fixture" in err("harness_moving_blocked")
assert rc("harness_fixed_retarget") == 1, err("harness_fixed_retarget")
assert "pinned" in err("harness_fixed_retarget")
assert rc("harness_fixed_conflict") == 1, err("harness_fixed_conflict")
assert "conflicts with --scenario previous-release-to-current" in err("harness_fixed_conflict")
assert rc("harness_fixed_retarget_current") == 1, err("harness_fixed_retarget_current")
assert "pinned" in err("harness_fixed_retarget_current")
assert rc("harness_fixed_retarget_oldest") == 1, err("harness_fixed_retarget_oldest")
assert "does not accept --oldest-supported" in err("harness_fixed_retarget_oldest")
assert rc("harness_fixed_missing_fixture") == 1, err("harness_fixed_missing_fixture")
assert "missing release fixture" in err("harness_fixed_missing_fixture")

# prepare-only end-to-end result schema (version 1, caseGroup additive + bead still intact)
assert rc("harness_prepare_moving") == 0, err("harness_prepare_moving")
with open(os.path.join(out, "harness_moving_results.json"), encoding="utf-8") as fh:
    r = json.load(fh)
assert r["format"] == "sandman-binary-compatibility-results" and r["version"] == 1
assert r["status"] == "pass", r.get("error")
assert r["scenario"] == "previous-release-to-current"
assert r["selection"]["mode"] == "moving" and r["selection"]["source"] == "metadata"
assert r["supportWindow"] == {"current": "v0.3.63", "previous": "v0.3.62", "oldestSupported": "v0.3.61"}
assert r["baseline"] is None
assert r["previous"] == "v0.3.62" and r["current"] == "v0.3.63"
assert r["cases"] == [] and r["summary"]["total"] == 0
assert len(r["lifecycle"]["assets"]) == 2
assert all(a["status"] == "pass" and a["checksumVerified"] and a["fixtureVerified"] for a in r["lifecycle"]["assets"])

assert rc("harness_prepare_fixed") == 0, err("harness_prepare_fixed")
with open(os.path.join(out, "harness_fixed_results.json"), encoding="utf-8") as fh:
    r = json.load(fh)
assert r["status"] == "pass", r.get("error")
assert r["scenario"] == "fixed-historical-regression-pair"
assert r["selection"]["mode"] == "fixed-baseline"
assert r["supportWindow"] is None
assert r["baseline"] == "fixed-baseline-v0.3.30-v0.3.31"
assert r["previous"] == "v0.3.30" and r["current"] == "v0.3.31"
assert len(r["lifecycle"]["assets"]) == 2
assert all(a["status"] == "pass" for a in r["lifecycle"]["assets"])

assert rc("harness_prepare_fixed_offline") == 0, err("harness_prepare_fixed_offline")
with open(os.path.join(out, "harness_fixed_offline_results.json"), encoding="utf-8") as fh:
    r = json.load(fh)
assert r["status"] == "pass", r.get("error")
assert r["scenario"] == "fixed-historical-regression-pair"
assert r["selection"]["mode"] == "fixed-baseline"
assert r["supportWindow"] is None
assert r["baseline"] == "fixed-baseline-v0.3.30-v0.3.31"
assert r["previous"] == "v0.3.30" and r["current"] == "v0.3.31"
assert len(r["lifecycle"]["assets"]) == 2
assert all(a["status"] == "pass" and a["checksumVerified"] and a["fixtureVerified"] for a in r["lifecycle"]["assets"])

print("compat-matrix-select-test: OK (discovery, scenarios, fixed baseline, overrides, failures, harness integration)")
PY
