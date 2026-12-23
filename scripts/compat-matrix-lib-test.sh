#!/usr/bin/env bash
# Hermetic self-test for the extracted scripts/lib/compat/* seams.
#
# Sources the compatibility libraries directly and exercises logging/JSON,
# artifact acquisition and fail-closed verification, case/result capture and
# schema emission, workspace/cleanup/port environment helpers, and scenario
# module entry points. Uses local file:// assets and a stub fixture only: no
# network, Docker, or released binaries are required.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
lib_dir="$repo_root/scripts/lib/compat"
harness="$repo_root/scripts/compat-matrix.sh"

for f in \
  "$harness" \
  "$lib_dir/common.sh" \
  "$lib_dir/results.sh" \
  "$lib_dir/artifacts.sh" \
  "$lib_dir/environment.sh" \
  "$lib_dir/scenarios/cli-daemon.sh" \
  "$lib_dir/scenarios/workers.sh" \
  "$lib_dir/scenarios/rolling.sh" \
  "$lib_dir/scenarios/state-backup.sh" \
  "$lib_dir/scenarios/rollback.sh"; do
  [ -f "$f" ] || { echo "compat-matrix-lib-test: missing $f" >&2; exit 1; }
  bash -n "$f"
done
command -v python3 >/dev/null 2>&1 || { echo "compat-matrix-lib-test: python3 is required" >&2; exit 1; }

work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-compat-lib-test.XXXXXX")
test_cleanup() { rm -rf "$work"; }
trap test_cleanup EXIT

# shellcheck source=scripts/lib/compat/common.sh
source "$lib_dir/common.sh"
# shellcheck source=scripts/lib/compat/results.sh
source "$lib_dir/results.sh"
# shellcheck source=scripts/lib/compat/artifacts.sh
source "$lib_dir/artifacts.sh"
# shellcheck source=scripts/lib/compat/environment.sh
source "$lib_dir/environment.sh"
# shellcheck source=scripts/lib/compat/scenarios/cli-daemon.sh
source "$lib_dir/scenarios/cli-daemon.sh"
# shellcheck source=scripts/lib/compat/scenarios/workers.sh
source "$lib_dir/scenarios/workers.sh"
# shellcheck source=scripts/lib/compat/scenarios/rolling.sh
source "$lib_dir/scenarios/rolling.sh"
# shellcheck source=scripts/lib/compat/scenarios/state-backup.sh
source "$lib_dir/scenarios/state-backup.sh"
# shellcheck source=scripts/lib/compat/scenarios/rollback.sh
source "$lib_dir/scenarios/rollback.sh"

for fn in \
  log fail json_escape_text json_escape json_bool emit_json_array \
  require_common_tools sha256_file clean_cli_env run_bounded \
  case_group_valid case_group_for_bead result_case_group \
  case_begin case_metric now_ms case_step contains_fixed contains_regex \
  combined_contains_fixed combined_contains_regex record_case_result \
  case_finish write_results file_nonempty extract_first_commit_id \
  extract_json_field_16hex fixture_expected_sha fixture_version_number \
  record_asset fail_lifecycle download_file acquire_release \
  initialize_workspace cleanup pick_free_port port_in_use_list record_daemon \
  allocate_port start_daemon_instance start_daemon stop_daemon_instance \
  record_worker start_worker_instance start_worker_if_missing \
  stop_worker_instance host_list_json host_registered \
  wait_for_host_registered wait_for_host_gone worker_record_started \
  http_request_step http_status active_job_precondition host_drain_inflight \
  wait_for_host_lease bump_metadata_family_version detect_active_jobs \
  json_get_host_field jobs_json_to_tsv job_json_state \
  wait_for_pipeline_job_state wait_for_job_state \
  wait_for_pipeline_job_state_excluding pipeline_jobs_tsv \
  run_cli_step run_local_step \
  run_previous_cli_current_daemon_cases run_current_cli_previous_daemon_cases \
  run_previous_worker_current_daemon_cases run_current_worker_previous_daemon_cases \
  run_rolling_scenarios run_state_backup_scenarios run_rollback_scenarios; do
  declare -F "$fn" >/dev/null || { echo "compat-matrix-lib-test: missing function $fn" >&2; exit 1; }
done

python3 - "$repo_root/testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json" <<'PY'
import json, sys
expected = {
    "sandman-xix": "previous-cli-current-daemon",
    "sandman-ajr": "current-cli-previous-daemon",
    "sandman-4nk": "previous-worker-current-daemon",
    "sandman-ihj": "current-worker-previous-daemon",
    "sandman-837": "mixed-fleet-rolling-upgrade",
    "sandman-z0f": "previous-state-backup-current-daemon",
    "sandman-1hh": "current-state-backup-previous-binary",
}
doc = json.load(open(sys.argv[1]))
outcomes = doc["outcomes"]
assert len(outcomes) == 43, len(outcomes)
for outcome in outcomes:
    assert outcome["caseGroup"] == expected[outcome["bead"]], outcome
PY

# ---- common primitives ----------------------------------------------------

raw=$(printf 'hello "world" path\ttail\nend\n')
escaped=$(json_escape "$raw")
EXPECTED_RAW="$raw" ESCAPED="$escaped" python3 - <<'PY'
import json, os
value = json.loads('{"v":"' + os.environ["ESCAPED"] + '"}')["v"]
assert value == os.environ["EXPECTED_RAW"], repr(value)
PY
[ "$(json_bool 1)" = "true" ] && [ "$(json_bool 0)" = "false" ]

env_out=$(SANDMAN_ADDR=1 SANDMAN_AUTH_USER=u SANDMAN_WORKER_TOKEN=t SANDMAN_STATE=/tmp/x KEEP_MARKER=ok clean_cli_env env)
printf '%s\n' "$env_out" | grep -qx 'KEEP_MARKER=ok'
if printf '%s\n' "$env_out" | grep -Eq '^(SANDMAN_ADDR|SANDMAN_AUTH_USER|SANDMAN_WORKER_TOKEN|SANDMAN_STATE)='; then
  echo "compat-matrix-lib-test: clean_cli_env did not strip SANDMAN_* variables" >&2
  exit 1
fi

printf 'abc' > "$work/abc.bin"
[ "$(sha256_file "$work/abc.bin")" = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" ]

# ---- artifact retrieval seam ---------------------------------------------

rel="$work/releases"
fix="$work/fixtures"
tag="v9.9.9"
version="9.9.9"
asset="sandman-linux-amd64"
mkdir -p "$rel/$tag" "$fix"
printf '#!/bin/sh\nexit 0\n' > "$rel/$tag/$asset"
digest=$(sha256_file "$rel/$tag/$asset")
printf '%s  %s\n' "$digest" "$asset" > "$rel/$tag/$asset.sha256"
cat > "$fix/release-$tag.json" <<EOF
{
  "format": "sandman-release-fixture",
  "version": 1,
  "tag": "$tag",
  "versionNumber": "$version",
  "assets": {
    "linux-amd64": {
      "asset": "$asset",
      "checksumAsset": "$asset.sha256",
      "sha256": "$digest"
    }
  }
}
EOF

[ "$(fixture_expected_sha "$fix/release-$tag.json" "$tag" "linux-amd64")" = "$digest" ]
[ "$(fixture_version_number "$fix/release-$tag.json")" = "$version" ]
if fixture_expected_sha "$fix/release-$tag.json" "v0.0.0" "linux-amd64" >/dev/null 2>&1; then
  echo "compat-matrix-lib-test: fixture tag check accepted wrong tag" >&2
  exit 1
fi

artifact_work="$work/artifact-work"
mkdir -p "$artifact_work"/{results/assets,results/daemons,results/workers,results/cases,cases,logs,state,home,tmp}
WORK="$artifact_work"
FIXTURES_DIR="$fix"
RELEASE_BASE_URL="file://$rel"
PLATFORM="linux-amd64"
CACHE_DIR="$work/cache"
PREV_BIN=""
CURR_BIN=""

acquire_release previous "$tag"
[ "$PREV_BIN" = "$CACHE_DIR/$tag/$asset" ]
[ -x "$PREV_BIN" ]
acquire_release current "$tag"
[ "$CURR_BIN" = "$CACHE_DIR/$tag/$asset" ]
[ -x "$CURR_BIN" ]

python3 - "$WORK/results/assets" <<'PY'
import glob, json, sys
frags = [json.load(open(p)) for p in sorted(glob.glob(sys.argv[1] + "/*.json"))]
assert len(frags) == 2, frags
first, second = frags
assert first["role"] == "previous" and first["status"] == "pass", first
assert first["cacheHit"] is False and first["downloaded"] is True, first
assert first["checksumVerified"] is True and first["fixtureVerified"] is True, first
assert second["role"] == "current" and second["status"] == "pass", second
assert second["cacheHit"] is True and second["downloaded"] is False, second
assert second["checksumVerified"] is True and second["fixtureVerified"] is True, second
PY

# Tampered asset must fail closed through the artifact/result seam.
bad_rel="$work/bad-releases"
cp -R "$rel" "$bad_rel"
printf '\n# tampered\n' >> "$bad_rel/$tag/$asset"
cat > "$work/tamper-probe.sh" <<'PROBE'
#!/usr/bin/env bash
set -euo pipefail
repo_root=$1 work=$2 fix=$3 base_url=$4 tag=$5
source "$repo_root/scripts/lib/compat/common.sh"
source "$repo_root/scripts/lib/compat/results.sh"
source "$repo_root/scripts/lib/compat/artifacts.sh"
source "$repo_root/scripts/lib/compat/environment.sh"
WORK="$work"
mkdir -p "$WORK"/results/{assets,daemons,workers,cases} "$WORK"/{cases,logs,state,home,tmp}
PLATFORM="linux-amd64"
PREV_TAG="$tag"
CURR_TAG="v9.9.10"
SCENARIO="fixed-historical-regression-pair"
SELECTION_MODE="fixed-baseline"
SELECTION_SOURCE="fixed-baseline"
SELECTION_OVERRIDES_PREV="null"
SELECTION_OVERRIDES_CURR="null"
SELECTION_OVERRIDES_OLDEST="null"
SUPPORT_WINDOW_JSON="null"
BASELINE_JSON='"fixed-baseline-v0.3.30-v0.3.31"'
RELEASE_BASE_URL="$base_url"
FIXTURES_DIR="$fix"
KEEP_WORK=0
AUTO_WORK=1
ACTIVE_JOB_IMAGE="alpine:latest"
ACTIVE_JOBS_AVAILABLE=0
ACTIVE_JOBS_REASON=""
OUTPUT_LIMIT=4096
RESULTS_TARGET="$(dirname "$work")/bad-results.json"
CACHE_DIR=""
PREV_BIN=""
CURR_BIN=""
acquire_release previous "$tag"
PROBE
chmod 755 "$work/tamper-probe.sh"
bad_rc=0
bash "$work/tamper-probe.sh" "$repo_root" "$work/tamper-work" "$fix" "file://$bad_rel" "$tag" \
  >"$work/tamper.stdout" 2>"$work/tamper.stderr" || bad_rc=$?
if [ "$bad_rc" -eq 0 ]; then
  echo "compat-matrix-lib-test: tampered asset was not rejected" >&2
  exit 1
fi
python3 - "$work/bad-results.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r["format"] == "sandman-binary-compatibility-results" and r["version"] == 1, r
assert r["status"] == "fail" and "sha256 mismatch" in r.get("error", ""), r
assets = r["lifecycle"]["assets"]
assert len(assets) == 1, assets
a = assets[0]
assert a["role"] == "previous" and a["status"] == "fail", a
assert a["checksumVerified"] is False and a["fixtureVerified"] is False, a
assert "sha256 mismatch" in a.get("error", ""), a
assert r["cases"] == [] and r["summary"]["total"] == 0, r
PY

# ---- reporting/result capture seam ---------------------------------------

cat > "$work/results-probe.sh" <<'PROBE'
#!/usr/bin/env bash
set -euo pipefail
repo_root=$1 work=$2
source "$repo_root/scripts/lib/compat/common.sh"
source "$repo_root/scripts/lib/compat/results.sh"
source "$repo_root/scripts/lib/compat/artifacts.sh"
source "$repo_root/scripts/lib/compat/environment.sh"
WORK="$work/run"
mkdir -p "$WORK"/results/{assets,daemons,workers,cases} "$WORK"/{cases,logs,state,home,tmp}
PLATFORM="linux-amd64"
PREV_TAG="v9.9.9"
CURR_TAG="v9.9.10"
SCENARIO="fixed-historical-regression-pair"
SELECTION_MODE="fixed-baseline"
SELECTION_SOURCE="fixed-baseline"
SELECTION_OVERRIDES_PREV="null"
SELECTION_OVERRIDES_CURR="null"
SELECTION_OVERRIDES_OLDEST="null"
SUPPORT_WINDOW_JSON="null"
BASELINE_JSON='"fixed-baseline-v0.3.30-v0.3.31"'
RELEASE_BASE_URL="file:///fixtures"
FIXTURES_DIR="/fixtures"
KEEP_WORK=1
AUTO_WORK=0
ACTIVE_JOB_IMAGE="alpine:latest"
ACTIVE_JOBS_AVAILABLE=1
ACTIVE_JOBS_REASON=""
OUTPUT_LIMIT=16
RESULTS_TARGET="$work/out.json"

step_fail() { printf 'step-out\n'; printf 'step-err\n' >&2; return 7; }

[ "$(case_group_for_bead sandman-xix)" = "previous-cli-current-daemon" ]
[ "$(case_group_for_bead sandman-837)" = "mixed-fleet-rolling-upgrade" ]
[ "$(result_case_group "" sandman-1hh)" = "current-state-backup-previous-binary" ]
[ "$(result_case_group mixed-fleet-rolling-upgrade sandman-837)" = "mixed-fleet-rolling-upgrade" ]
if result_case_group previous-cli-current-daemon sandman-837 >/dev/null 2>&1; then
  echo "result_case_group accepted a mismatched caseGroup/bead pair" >&2
  exit 1
fi
if case_group_for_bead sandman-unknown >/dev/null 2>&1; then
  echo "case_group_for_bead accepted an unknown bead" >&2
  exit 1
fi
case_begin "case-pass" "sandman-xix" "dim-a" "from-a" "to-a" "pass" "pass detail" "previous-cli-current-daemon"
case_step printf 'short\n'
[ "$STEP_RC" -eq 0 ]
case_step bash -c 'printf "%040d\n" 0'
[ "$STEP_RC" -eq 0 ]
case_step step_fail
[ "$STEP_RC" -eq 7 ]
if case_metric bad -1; then echo "metric accepted negative" >&2; exit 1; fi
case_metric goodms 15
case_finish "pass" "ok"

case_begin "case-expected-fail" "sandman-ajr" "dim-b" "from-b" "to-b" "fail" "expected refusal"
case_step step_fail
case_finish "fail" "explicit refusal observed"

case_begin "case-mismatch" "sandman-4nk" "dim-c" "from-c" "to-c" "pass" "expected pass"
case_step printf 'x\n'
case_finish "fail" "unexpected refusal"

[ "$CASE_COUNT" -eq 3 ]
[ "$COUNT_PASS" -eq 1 ]
[ "$COUNT_FAIL" -eq 2 ]
[ "$COUNT_UNSUPPORTED" -eq 0 ]
[ "$COUNT_MISMATCH" -eq 1 ]

write_results "fail" "one mismatch"

# --results - emits only JSON on stdout.
RESULTS_WRITTEN=0
RESULTS_TARGET="-"
write_results "pass" "" >"$work/stdout.json" 2>"$work/stdout.err"
[ ! -s "$work/stdout.err" ]
PROBE
chmod 755 "$work/results-probe.sh"
bash "$work/results-probe.sh" "$repo_root" "$work" >"$work/results-probe.log" 2>&1
python3 - "$work/out.json" "$work/stdout.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r["format"] == "sandman-binary-compatibility-results" and r["version"] == 1, r
assert r["status"] == "fail" and r["error"] == "one mismatch", r
assert r["previous"] == "v9.9.9" and r["current"] == "v9.9.10", r
assert r["scenario"] == "fixed-historical-regression-pair", r
assert r["selection"] == {
    "mode": "fixed-baseline", "source": "fixed-baseline",
    "overrides": {"previous": None, "current": None, "oldestSupported": None},
}, r["selection"]
assert r["workDirRetained"] is True and r["activeJobsAvailable"] is True, r
assert r["lifecycle"]["assets"] == [] and r["lifecycle"]["daemons"] == [] and r["lifecycle"]["workers"] == [], r
assert r["lifecycle"]["isolation"] == {
    "host": "127.0.0.1", "mdnsDisabled": True, "runner": "process",
    "retentionDisabled": True, "stateDirsUnderWorkDir": True,
    "workerPortsLoopback": True, "workerLogsUnderWorkDir": True,
}, r["lifecycle"]["isolation"]
cases = {c["id"]: c for c in r["cases"]}
assert len(cases) == 3, cases
pass_case = cases["case-pass"]
assert pass_case["outcome"] == "pass" and pass_case["matched"] is True, pass_case
assert pass_case["caseGroup"] == "previous-cli-current-daemon", pass_case
assert pass_case["bead"] == "sandman-xix" and pass_case["metrics"] == {"goodms": 15}, pass_case
assert r["version"] == 1, r
assert cases["case-expected-fail"]["caseGroup"] == "current-cli-previous-daemon", cases["case-expected-fail"]
assert cases["case-mismatch"]["caseGroup"] == "previous-worker-current-daemon", cases["case-mismatch"]
assert len(pass_case["steps"]) == 3, pass_case["steps"]
assert pass_case["steps"][0]["exitCode"] == 0 and pass_case["steps"][0]["stdout"] == "short", pass_case["steps"][0]
assert pass_case["steps"][1]["stdoutTruncated"] is True and len(pass_case["steps"][1]["stdout"]) <= 16, pass_case["steps"][1]
assert pass_case["steps"][2]["exitCode"] == 7 and pass_case["steps"][2]["stderr"] == "step-err", pass_case["steps"][2]
expected_fail = cases["case-expected-fail"]
assert expected_fail["outcome"] == "fail" and expected_fail["matched"] is True, expected_fail
assert "expected refusal" not in expected_fail["detail"], expected_fail
mismatch = cases["case-mismatch"]
assert mismatch["outcome"] == "fail" and mismatch["matched"] is False, mismatch
assert "(expected: expected pass)" in mismatch["detail"], mismatch
assert r["summary"] == {
    "total": 3, "pass": 1, "fail": 2, "unsupported": 0,
    "matched": 2, "mismatches": 1,
}, r["summary"]
stdout_doc = json.load(open(sys.argv[2]))
assert stdout_doc["status"] == "pass" and stdout_doc["cases"] == r["cases"], stdout_doc.get("status")
PY

# ---- environment seam -----------------------------------------------------

p1=$(allocate_port)
p2=$(allocate_port)
case "$p1" in ''|*[!0-9]*) echo "compat-matrix-lib-test: invalid port $p1" >&2; exit 1 ;; esac
[ "$p1" != "$p2" ] && [ "$p1" != "4242" ] && [ "$p2" != "4242" ]

cat > "$work/env-probe.sh" <<'PROBE'
#!/usr/bin/env bash
set -euo pipefail
repo_root=$1 work=$2 mode=$3
source "$repo_root/scripts/lib/compat/common.sh"
source "$repo_root/scripts/lib/compat/results.sh"
source "$repo_root/scripts/lib/compat/artifacts.sh"
source "$repo_root/scripts/lib/compat/environment.sh"
TMPDIR="$work/tmpdir"
mkdir -p "$TMPDIR"
trap cleanup EXIT
if [ "$mode" = "explicit" ]; then
  WORK_DIR_ARG="$work/explicit-work"
  KEEP_WORK=0
else
  WORK_DIR_ARG=""
  KEEP_WORK=0
fi
initialize_workspace
[ -d "$WORK/results/assets" ] && [ -d "$WORK/backups" ] && [ -d "$WORK/state" ]
printf '%s' "$WORK" > "$work/$mode-path"
PROBE
chmod 755 "$work/env-probe.sh"
bash "$work/env-probe.sh" "$repo_root" "$work" explicit
explicit_path=$(cat "$work/explicit-path")
[ -d "$explicit_path" ] || { echo "compat-matrix-lib-test: explicit work dir was removed" >&2; exit 1; }
[ "$(stat -c '%a' "$explicit_path" 2>/dev/null || stat -f '%Lp' "$explicit_path")" = "700" ]
bash "$work/env-probe.sh" "$repo_root" "$work" auto
auto_path=$(cat "$work/auto-path")
if [ -e "$auto_path" ]; then
  echo "compat-matrix-lib-test: auto work dir was not cleaned up" >&2
  exit 1
fi

echo "compat-matrix-lib-test: OK (common, artifacts, results, environment, scenarios)"
