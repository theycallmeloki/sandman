#!/usr/bin/env bash
# Hermetic component self-test for the extracted scripts/lib/compat/* seams.
#
# Complements scripts/compat-matrix-lib-test.sh with deeper, still fully
# network-free/Docker-free coverage of each extracted component:
#   - common: JSON escaping/arrays, tool checks, SHA, env stripping, bounded run
#   - artifacts: fixture/checksum/download/cache failure matrix and fail-closed
#     lifecycle result emission
#   - results: truncation boundaries, sanitization, metrics, matched overrides,
#     summary counters, schema fields, idempotent writes, assertion helpers
#   - environment: workspace/cleanup/order, port uniqueness, daemon/worker
#     lifecycle and env isolation with stub processes, HTTP/host/job polling,
#     metadata bump, Docker active-job preflight, CLI/local step capture
#   - scenarios: source/trap/option boundaries, exact 43-case inventory/order,
#     orchestrator source/call order, and libraries' no-side-effect contract
#
# Uses local file:// assets, temporary stub binaries/servers, and a stub Docker
# command only. No real releases, network, Docker daemon, or Go toolchain.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
lib_dir="$repo_root/scripts/lib/compat"
harness="$repo_root/scripts/compat-matrix.sh"

fail_test() {
  echo "compat-matrix-lib-components-test: FAIL: $*" >&2
  exit 1
}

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
  [ -f "$f" ] || fail_test "missing $f"
  bash -n "$f"
done
command -v python3 >/dev/null 2>&1 || fail_test "python3 is required"
command -v curl >/dev/null 2>&1 || fail_test "curl is required"

work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-compat-lib-components-test.XXXXXX")
test_cleanup() { rm -rf "$work"; }
trap test_cleanup EXIT

# ---- shared fixture helpers ----------------------------------------------

# shellcheck source=scripts/lib/compat/common.sh
source "$lib_dir/common.sh"
# shellcheck source=scripts/lib/compat/results.sh
source "$lib_dir/results.sh"
# shellcheck source=scripts/lib/compat/artifacts.sh
source "$lib_dir/artifacts.sh"

# Libraries must not install traps or alter shell mode/options when sourced,
# and sourcing scenario modules must not execute case bodies or touch files.
mkdir -p "$work/source-check-empty"
cat > "$work/source-check.sh" <<'CHECK'
#!/usr/bin/env bash
set -euo pipefail
repo_root=$1 out_dir=$2
lib_dir="$repo_root/scripts/lib/compat"
before_opts=$(set -o)
before_flags=$-
before_traps=$(trap -p)
# shellcheck disable=SC1091
source "$lib_dir/common.sh"
# shellcheck disable=SC1091
source "$lib_dir/results.sh"
# shellcheck disable=SC1091
source "$lib_dir/artifacts.sh"
# shellcheck disable=SC1091
source "$lib_dir/environment.sh"
# shellcheck disable=SC1091
source "$lib_dir/scenarios/cli-daemon.sh"
# shellcheck disable=SC1091
source "$lib_dir/scenarios/workers.sh"
# shellcheck disable=SC1091
source "$lib_dir/scenarios/rolling.sh"
# shellcheck disable=SC1091
source "$lib_dir/scenarios/state-backup.sh"
# shellcheck disable=SC1091
source "$lib_dir/scenarios/rollback.sh"
after_opts=$(set -o)
after_flags=$-
after_traps=$(trap -p)
[ "$before_opts" = "$after_opts" ] || { echo "source-check: shell options changed" >&2; exit 1; }
[ "$before_flags" = "$after_flags" ] || { echo "source-check: shell flags changed" >&2; exit 1; }
[ "$before_traps" = "$after_traps" ] || { echo "source-check: trap installed by library" >&2; exit 1; }
[ -z "$(find "$out_dir" -mindepth 1 -print -quit)" ] || { echo "source-check: library source wrote files" >&2; exit 1; }
CHECK
bash "$work/source-check.sh" "$repo_root" "$work/source-check-empty"

# ---- common primitives ----------------------------------------------------

raw=$(printf 'a"b\td\re\001f\nlast')
escaped=$(json_escape "$raw")
RAW="$raw" ESCAPED="$escaped" python3 - <<'PY'
import json, os
raw = os.environ["RAW"]
escaped = os.environ["ESCAPED"]
decoded = json.loads('{"v":"' + escaped + '"}')["v"]
expected = "".join(c for c in raw if c in "\t\n" or " " <= c <= "~")
assert decoded == expected, (repr(decoded), repr(expected))
PY

[ -z "$(json_escape "")" ] || fail_test "json_escape of empty input was not empty"
[ "$(json_bool 1)" = "true" ] || fail_test "json_bool 1"
[ "$(json_bool 0)" = "false" ] || fail_test "json_bool 0"

printf '{"a":1}\n' > "$work/frag-a.json"
printf '{"b":2}\n' > "$work/frag-b.json"
arr_out=$(emit_json_array "$work/frag-a.json" "$work/missing.json" "$work/frag-b.json")
ARR_OUT="$arr_out" python3 - <<'PY'
import json, os
doc = json.loads("[" + os.environ["ARR_OUT"] + "]")
assert doc == [{"a": 1}, {"b": 2}], doc
PY
[ -z "$(emit_json_array)" ] || fail_test "empty emit_json_array was not empty"

env_out=$(SANDMAN_ADDR=1 SANDMAN_AUTH_USER=u SANDMAN_AUTH_PASSWORD=p \
  SANDMAN_AUTH_PASSWORD_FILE=f SANDMAN_WORKER_TOKEN=t SANDMAN_STATE=s \
  SANDMAN_UPDATE_PATH=up SANDMAN_UPDATE_REEXEC=1 KEEP_MARKER=ok clean_cli_env env)
printf '%s\n' "$env_out" | grep -qx 'KEEP_MARKER=ok' || fail_test "clean_cli_env dropped unrelated marker"
if printf '%s\n' "$env_out" | grep -Eq '^SANDMAN_(ADDR|AUTH_USER|AUTH_PASSWORD|AUTH_PASSWORD_FILE|WORKER_TOKEN|STATE|UPDATE_PATH|UPDATE_REEXEC)='; then
  fail_test "clean_cli_env did not strip all SANDMAN_* variables"
fi

: > "$work/empty.bin"
[ "$(sha256_file "$work/empty.bin")" = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" ] \
  || fail_test "sha256_file empty digest"

rb_rc=0
rb_out=$(run_bounded 5 bash -c 'printf bounded; exit 3' 2>/dev/null) || rb_rc=$?
[ "$rb_rc" -eq 3 ] && [ "$rb_out" = "bounded" ] || fail_test "run_bounded did not preserve exit/output (rc=$rb_rc out=$rb_out)"
if command -v timeout >/dev/null 2>&1 || command -v gtimeout >/dev/null 2>&1; then
  bt_rc=0
  run_bounded 1 sleep 5 >/dev/null 2>&1 || bt_rc=$?
  [ "$bt_rc" -eq 124 ] || fail_test "run_bounded timeout rc=$bt_rc"
fi

bash_bin=$(command -v bash)
rt_rc=0
rt_err=$(env PATH=/nonexistent "$bash_bin" -c 'source "$1"; require_common_tools' _ "$lib_dir/common.sh" 2>&1 >/dev/null) || rt_rc=$?
[ "$rt_rc" -eq 1 ] || fail_test "require_common_tools did not fail without tools (rc=$rt_rc)"
printf '%s' "$rt_err" | grep -Fq 'required command not found: curl' || fail_test "require_common_tools missing curl diagnostic"

log_rc=0
log_err=$("$bash_bin" -c 'source "$1"; log "hello"; fail "boom"' _ "$lib_dir/common.sh" 2>&1 >/dev/null) || log_rc=$?
[ "$log_rc" -eq 1 ] || fail_test "fail did not exit 1 (rc=$log_rc)"
printf '%s' "$log_err" | grep -Fq 'compat-matrix: hello' || fail_test "log output missing"
printf '%s' "$log_err" | grep -Fq 'compat-matrix: ERROR: boom' || fail_test "fail output missing"

# ---- assertion helpers (results) ------------------------------------------

printf 'nonempty' > "$work/helpers-nonempty"
: > "$work/helpers-empty"
file_nonempty "$work/helpers-nonempty" || fail_test "file_nonempty rejected non-empty file"
if file_nonempty "$work/helpers-empty"; then fail_test "file_nonempty accepted empty file"; fi
if file_nonempty "$work/helpers-missing"; then fail_test "file_nonempty accepted missing file"; fi

printf 'first 0123456789abcdef second 1111222233334444\n' > "$work/helpers-commit.txt"
[ "$(extract_first_commit_id "$work/helpers-commit.txt")" = "0123456789abcdef" ] \
  || fail_test "extract_first_commit_id first value"
[ -z "$(extract_first_commit_id "$work/helpers-empty")" ] \
  || fail_test "extract_first_commit_id empty input"

printf '{"base":"abcdef0123456789","other":"9999888877776666"}\n' > "$work/helpers.json"
[ "$(extract_json_field_16hex "$work/helpers.json" base)" = "abcdef0123456789" ] \
  || fail_test "extract_json_field_16hex base"
[ "$(extract_json_field_16hex "$work/helpers.json" other)" = "9999888877776666" ] \
  || fail_test "extract_json_field_16hex other"
[ -z "$(extract_json_field_16hex "$work/helpers.json" missing)" ] \
  || fail_test "extract_json_field_16hex missing field"

printf 'alpha fixed\n' > "$work/helpers-a.txt"
printf 'beta other\n' > "$work/helpers-b.txt"
contains_fixed "$work/helpers-a.txt" "alpha fixed" || fail_test "contains_fixed true"
if contains_fixed "$work/helpers-a.txt" "beta"; then fail_test "contains_fixed false"; fi
contains_regex "$work/helpers-a.txt" 'alpha[[:space:]]+fixed' || fail_test "contains_regex true"
if contains_regex "$work/helpers-a.txt" 'gamma'; then fail_test "contains_regex false"; fi
combined_contains_fixed "$work/helpers-a.txt" "$work/helpers-b.txt" "beta other" || fail_test "combined_contains_fixed"
if combined_contains_fixed "$work/helpers-a.txt" "$work/helpers-b.txt" "zeta"; then fail_test "combined_contains_fixed false"; fi
combined_contains_regex "$work/helpers-a.txt" "$work/helpers-b.txt" 'beta[[:space:]]+other' || fail_test "combined_contains_regex"
if combined_contains_regex "$work/helpers-a.txt" "$work/helpers-b.txt" 'zeta'; then fail_test "combined_contains_regex false"; fi

# ---- artifacts seam -------------------------------------------------------

art="$work/artifacts"
mkdir -p "$art"
asset="sandman-linux-amd64"
tag="v9.9.9"
version="9.9.9"
printf '#!/bin/sh\necho artifact-stub\n' > "$art/$asset"
digest=$(sha256_file "$art/$asset")
printf 'different-content\n' > "$art/other"
other_digest=$(sha256_file "$art/other")
upper_digest=$(printf '%s' "$digest" | tr 'a-f' 'A-F')
zeros_digest=$(printf '%064d' 0)

make_checksum() { # path digest label
  local path=$1 sha=$2 label=$3
  mkdir -p "$(dirname "$path")"
  printf '%s  %s\n' "$sha" "$label" > "$path"
}
make_rel() { # dir checksum_mode
  local dir=$1 mode=${2:-ok} sha=$digest label=$asset
  mkdir -p "$dir/$tag"
  cp "$art/$asset" "$dir/$tag/$asset"
  case "$mode" in
    ok) ;;
    label_star) label="*$asset" ;;
    label_path) label="./$asset" ;;
    label_other) label="wrong-$asset" ;;
    malformed_short) sha="0123456789abcdef" ;;
    malformed_upper) sha=$upper_digest ;;
    malformed_nonhex) sha="g${digest#?}" ;;
    checksum_mismatch) sha=$zeros_digest ;;
    no_checksum) return 0 ;;
    *) fail_test "unknown checksum mode $mode" ;;
  esac
  make_checksum "$dir/$tag/$asset.sha256" "$sha" "$label"
}
write_fixture() { # path tag versionNumber sha format version_field platform
  local path=$1 tag=$2 version_number=$3 sha=$4 format=${5:-sandman-release-fixture}
  local version_field=${6:-1} platform=${7:-linux-amd64}
  mkdir -p "$(dirname "$path")"
  cat > "$path" <<EOF
{
  "format": "$format",
  "version": $version_field,
  "tag": "$tag",
  "versionNumber": "$version_number",
  "assets": {
    "$platform": {
      "asset": "sandman-$platform",
      "checksumAsset": "sandman-$platform.sha256",
      "sha256": "$sha"
    }
  }
}
EOF
}

rel_good="$art/rel-good"; make_rel "$rel_good" ok
rel_star="$art/rel-star"; make_rel "$rel_star" label_star
rel_path="$art/rel-path"; make_rel "$rel_path" label_path
rel_label_other="$art/rel-label-other"; make_rel "$rel_label_other" label_other
rel_short="$art/rel-short"; make_rel "$rel_short" malformed_short
rel_upper="$art/rel-upper"; make_rel "$rel_upper" malformed_upper
rel_nonhex="$art/rel-nonhex"; make_rel "$rel_nonhex" malformed_nonhex
rel_mismatch="$art/rel-mismatch"; make_rel "$rel_mismatch" checksum_mismatch
rel_no_checksum="$art/rel-no-checksum"; make_rel "$rel_no_checksum" no_checksum

fix_good="$art/fix-good"
write_fixture "$fix_good/release-$tag.json" "$tag" "$version" "$digest"
fix_wrong_version="$art/fix-wrong-version"
write_fixture "$fix_wrong_version/release-$tag.json" "$tag" "9.9.8" "$digest"
fix_bad_format="$art/fix-bad-format"
write_fixture "$fix_bad_format/release-$tag.json" "$tag" "$version" "$digest" "other-format"
fix_version2="$art/fix-version2"
write_fixture "$fix_version2/release-$tag.json" "$tag" "$version" "$digest" "sandman-release-fixture" 2
fix_wrong_tag="$art/fix-wrong-tag"
write_fixture "$fix_wrong_tag/release-$tag.json" "v0.0.0" "$version" "$digest"
fix_missing_platform="$art/fix-missing-platform"
write_fixture "$fix_missing_platform/release-$tag.json" "$tag" "$version" "$digest" "sandman-release-fixture" 1 "darwin-arm64"
fix_mismatch="$art/fix-mismatch"
write_fixture "$fix_mismatch/release-$tag.json" "$tag" "$version" "$zeros_digest"
fix_empty="$art/fix-empty"; mkdir -p "$fix_empty"

# Fixture reader units.
[ "$(fixture_expected_sha "$fix_good/release-$tag.json" "$tag" "linux-amd64")" = "$digest" ] \
  || fail_test "fixture_expected_sha good"
[ "$(fixture_version_number "$fix_good/release-$tag.json")" = "$version" ] \
  || fail_test "fixture_version_number good"
printf '%s\n' '{"format":"sandman-release-fixture","version":1,"tag":"v9.9.9","assets":{}}' \
  > "$art/no-version-fixture.json"
[ -z "$(fixture_version_number "$art/no-version-fixture.json")" ] \
  || fail_test "fixture_version_number expected empty"
if fixture_expected_sha "$fix_good/release-$tag.json" "v0.0.0" "linux-amd64" >/dev/null 2>&1; then
  fail_test "fixture_expected_sha accepted wrong tag"
fi
for bad_fixture in "$fix_bad_format/release-$tag.json:$tag" \
  "$fix_version2/release-$tag.json:$tag" "$fix_wrong_tag/release-$tag.json:$tag"; do
  f=${bad_fixture%:*}; want_tag=${bad_fixture##*:}
  if fixture_expected_sha "$f" "$want_tag" "linux-amd64" >/dev/null 2>&1; then
    fail_test "fixture_expected_sha accepted invalid fixture $f tag $want_tag"
  fi
done
[ -z "$(fixture_expected_sha "$fix_missing_platform/release-$tag.json" "$tag" "linux-amd64")" ] \
  || fail_test "fixture_expected_sha found absent platform"
if fixture_expected_sha "$fix_empty/missing.json" "$tag" "linux-amd64" >/dev/null 2>&1; then
  fail_test "fixture_expected_sha accepted missing fixture"
fi

cat > "$work/artifact-probe.sh" <<'PROBE'
#!/usr/bin/env bash
set -euo pipefail
repo_root=$1 case_dir=$2 tag=$3 fixtures_dir=$4 base_url=$5 cache_dir=$6
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/common.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/results.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/artifacts.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/environment.sh"
WORK="$case_dir/work"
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
FIXTURES_DIR="$fixtures_dir"
KEEP_WORK=1
AUTO_WORK=0
ACTIVE_JOB_IMAGE="alpine:latest"
ACTIVE_JOBS_AVAILABLE=0
ACTIVE_JOBS_REASON=""
OUTPUT_LIMIT=4096
RESULTS_TARGET="$case_dir/result.json"
CACHE_DIR="$cache_dir"
PREV_BIN=""
CURR_BIN=""
acquire_release previous "$tag"
printf 'PREV_BIN=%s\n' "$PREV_BIN"
PROBE
chmod 755 "$work/artifact-probe.sh"

run_art() { # name tag fixtures base cache expected_rc
  local name=$1 tag_arg=$2 fixtures_dir=$3 base_url=$4 cache_dir=$5 want_rc=$6
  local dir="$art/cases/$name"
  mkdir -p "$dir"
  local rc=0
  bash "$work/artifact-probe.sh" "$repo_root" "$dir" "$tag_arg" "$fixtures_dir" "$base_url" "$cache_dir" \
    >"$dir/stdout" 2>"$dir/stderr" || rc=$?
  if [ "$rc" -ne "$want_rc" ]; then
    echo "--- $name stdout" >&2; cat "$dir/stdout" >&2 || true
    echo "--- $name stderr" >&2; cat "$dir/stderr" >&2 || true
    fail_test "artifact case $name expected rc $want_rc, got $rc"
  fi
  ART_CASE_DIR="$dir"
}

assert_asset_pass() { # name expected_cache_hit expected_downloaded
  local name=$1 want_cache=$2 want_downloaded=$3
  local dir="$art/cases/$name"
  local prev_bin
  prev_bin=$(sed -n 's/^PREV_BIN=//p' "$dir/stdout" | head -n 1)
  [ -n "$prev_bin" ] && [ -x "$prev_bin" ] || fail_test "artifact case $name did not produce executable PREV_BIN"
  python3 - "$dir/work/results/assets/000-previous.json" "$want_cache" "$want_downloaded" "$prev_bin" <<'PY'
import json, os, sys
path, want_cache, want_downloaded, prev_bin = sys.argv[1:5]
doc = json.load(open(path))
assert doc["role"] == "previous" and doc["tag"] == "v9.9.9", doc
assert doc["status"] == "pass" and doc.get("error") is None, doc
assert doc["cacheHit"] is (want_cache == "true"), doc
assert doc["downloaded"] is (want_downloaded == "true"), doc
assert doc["checksumVerified"] is True and doc["fixtureVerified"] is True, doc
assert doc["sha256"] and doc["checksumSha256"] and doc["fixtureSha256"] and doc["computedSha256"], doc
assert doc["asset"] == "sandman-linux-amd64", doc
assert os.path.basename(prev_bin) == "sandman-linux-amd64", prev_bin
PY
    if [ "$(basename "$prev_bin")" != "$asset" ]; then
      fail_test "artifact case $name PREV_BIN basename"
    fi
}

assert_asset_fail() { # name want_error want_checksum_verified want_fixture_verified [want_cache_hit]
  local name=$1 want_error=$2 want_cv=$3 want_fv=$4 want_cache=${5:-any}
  python3 - "$art/cases/$name/result.json" "$want_error" "$want_cv" "$want_fv" "$want_cache" "$name" <<'PY'
import json, sys
path, want_error, want_cv, want_fv, want_cache, name = sys.argv[1:7]
doc = json.load(open(path))
assert doc["format"] == "sandman-binary-compatibility-results" and doc["version"] == 2, doc
assert doc["status"] == "fail", (name, doc.get("status"))
assert want_error in doc.get("error", ""), (name, doc.get("error"), want_error)
assert doc["cases"] == [] and doc["summary"]["total"] == 0, (name, doc["summary"])
assets = doc["lifecycle"]["assets"]
assert len(assets) == 1, (name, assets)
a = assets[0]
assert a["role"] == "previous" and a["tag"] == "v9.9.9", (name, a)
assert a["status"] == "fail", (name, a)
assert want_error in a.get("error", ""), (name, a.get("error"), want_error)
if want_cv != "any":
    assert a["checksumVerified"] is (want_cv == "true"), (name, a)
if want_fv != "any":
    assert a["fixtureVerified"] is (want_fv == "true"), (name, a)
if want_cache != "any":
    assert a["cacheHit"] is (want_cache == "true"), (name, a)
PY
}

run_art good "$tag" "$fix_good" "file://$rel_good" "" 0
assert_asset_pass good false true

# Cache hit: pre-populated verified asset/checksum must reverify and not download.
cache_hit_dir="$art/cache-hit/$tag"
mkdir -p "$cache_hit_dir"
cp "$rel_good/$tag/$asset" "$cache_hit_dir/$asset"
cp "$rel_good/$tag/$asset.sha256" "$cache_hit_dir/$asset.sha256"
run_art cache-hit "$tag" "$fix_good" "file://$rel_good" "$art/cache-hit" 0
assert_asset_pass cache-hit true false

# Leading star and path-prefixed checksum labels are accepted.
run_art label-star "$tag" "$fix_good" "file://$rel_star" "" 0
assert_asset_pass label-star false true
run_art label-path "$tag" "$fix_good" "file://$rel_path" "" 0
assert_asset_pass label-path false true

run_art missing-fixture "$tag" "$fix_empty" "file://$rel_good" "" 1
assert_asset_fail missing-fixture "missing release fixture" false false
run_art fixture-wrong-version "$tag" "$fix_wrong_version" "file://$rel_good" "" 1
assert_asset_fail fixture-wrong-version "does not match tag" false false
run_art fixture-bad-format "$tag" "$fix_bad_format" "file://$rel_good" "" 1
assert_asset_fail fixture-bad-format "has no valid sha256 for platform linux-amd64" false false
run_art fixture-version2 "$tag" "$fix_version2" "file://$rel_good" "" 1
assert_asset_fail fixture-version2 "has no valid sha256 for platform linux-amd64" false false
run_art fixture-wrong-tag "$tag" "$fix_wrong_tag" "file://$rel_good" "" 1
assert_asset_fail fixture-wrong-tag "has no valid sha256 for platform linux-amd64" false false
run_art fixture-missing-platform "$tag" "$fix_missing_platform" "file://$rel_good" "" 1
assert_asset_fail fixture-missing-platform "has no valid sha256 for platform linux-amd64" false false
run_art fixture-mismatch "$tag" "$fix_mismatch" "file://$rel_good" "" 1
assert_asset_fail fixture-mismatch "pinned fixture" true false

run_art checksum-short "$tag" "$fix_good" "file://$rel_short" "" 1
assert_asset_fail checksum-short "expected 64-hex sha256" false false
run_art checksum-upper "$tag" "$fix_good" "file://$rel_upper" "" 1
assert_asset_fail checksum-upper "expected lowercase 64-hex sha256" false false
run_art checksum-nonhex "$tag" "$fix_good" "file://$rel_nonhex" "" 1
assert_asset_fail checksum-nonhex "expected lowercase 64-hex sha256" false false
run_art checksum-label "$tag" "$fix_good" "file://$rel_label_other" "" 1
assert_asset_fail checksum-label "checksum file labels" false false
run_art checksum-mismatch "$tag" "$fix_good" "file://$rel_mismatch" "" 1
assert_asset_fail checksum-mismatch "checksum file ${zeros_digest}" false false
run_art download-failure "$tag" "$fix_good" "file://$art/no-such-release-base" "" 1
assert_asset_fail download-failure "download failed" false false
if find "$art/cases/download-failure/work" -name '*.tmp.*' -print -quit | grep -q .; then
  fail_test "download failure left temporary files"
fi
run_art checksum-download-failure "$tag" "$fix_good" "file://$rel_no_checksum" "" 1
assert_asset_fail checksum-download-failure "checksum download failed" false false
[ -f "$art/cases/checksum-download-failure/work/assets/$tag/$asset" ] \
  || fail_test "checksum download failure did not retain downloaded asset"

cache_tamper_dir="$art/cache-tamper/$tag"
mkdir -p "$cache_tamper_dir"
printf 'tampered cached asset\n' > "$cache_tamper_dir/$asset"
cp "$rel_good/$tag/$asset.sha256" "$cache_tamper_dir/$asset.sha256"
run_art cache-tamper "$tag" "$fix_good" "file://$rel_good" "$art/cache-tamper" 1
assert_asset_fail cache-tamper "sha256 mismatch" false false true

# ---- results seam ---------------------------------------------------------

cat > "$work/results-probe.sh" <<'PROBE'
#!/usr/bin/env bash
set -euo pipefail
repo_root=$1 case_dir=$2 mode=$3
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/common.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/results.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/artifacts.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/environment.sh"
WORK="$case_dir/work"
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
ACTIVE_JOB_IMAGE="alpine:latest"
OUTPUT_LIMIT=8

if [ "$mode" = "extended" ]; then
  KEEP_WORK=1
  AUTO_WORK=0
  ACTIVE_JOBS_AVAILABLE=1
  ACTIVE_JOBS_REASON=""
  RESULTS_TARGET="$case_dir/out.json"

  case_begin "edge" "previous-cli-current-daemon" "dim-edge" "from-edge" "to-edge" "pass" "edge desc"
  case_step bash -c 'printf "12345678"'
  case_step bash -c 'printf "123456789"'
  case_step bash -c 'printf "a\tb\001c\n"'
  for bad in "" -1 1.5 abc; do
    if case_metric bad "$bad"; then
      echo "compat-matrix-lib-components-test: case_metric accepted '$bad'" >&2
      exit 1
    fi
  done
  case_metric zero 0
  case_metric dup 1
  case_metric dup 5
  case_metric ms 12
  case_finish "pass" "edge detail"

  case_begin "unsupported-matched" "current-cli-previous-daemon" "dim-uns" "from-uns" "to-uns" "pass" "expected pass desc"
  case_finish "unsupported" "precondition missing" "true"

  case_begin "forced-mismatch" "previous-worker-current-daemon" "dim-mis" "from-mis" "to-mis" "fail" "expected refusal desc"
  case_finish "fail" "forced false" "false"

  [ "$CASE_COUNT" -eq 3 ]
  [ "$COUNT_PASS" -eq 1 ]
  [ "$COUNT_FAIL" -eq 1 ]
  [ "$COUNT_UNSUPPORTED" -eq 1 ]
  [ "$COUNT_MISMATCH" -eq 1 ]

  write_results "fail" "one mismatch"
  # The single-write guard keeps the first result document.
  write_results "pass" "ignored second write"
else
  KEEP_WORK=0
  AUTO_WORK=1
  ACTIVE_JOBS_AVAILABLE=0
  ACTIVE_JOBS_REASON="Docker image alpine:missing is not available locally"
  RESULTS_TARGET="$case_dir/nested/dir/result.json"
  SELECTION_MODE="moving"
  SELECTION_SOURCE="releases"
  SELECTION_OVERRIDES_PREV='"v0.3.30"'
  SELECTION_OVERRIDES_CURR='"v0.3.31"'
  SELECTION_OVERRIDES_OLDEST="null"
  SUPPORT_WINDOW_JSON='{"current":"v0.3.31","previous":"v0.3.30","oldestSupported":"v0.3.29"}'
  BASELINE_JSON="null"
  write_results "pass" ""
fi
PROBE
chmod 755 "$work/results-probe.sh"

mkdir -p "$work/results-ext"
bash "$work/results-probe.sh" "$repo_root" "$work/results-ext" extended \
  >"$work/results-ext/probe.log" 2>&1
python3 - "$work/results-ext/out.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r["format"] == "sandman-binary-compatibility-results" and r["version"] == 2, r
assert r["status"] == "fail" and r["error"] == "one mismatch", r
cases = r["cases"]
assert [c["id"] for c in cases] == ["edge", "unsupported-matched", "forced-mismatch"], cases
edge = cases[0]
assert edge["outcome"] == "pass" and edge["matched"] is True, edge
assert edge["caseGroup"] == "previous-cli-current-daemon" and "bead" not in edge, edge
assert cases[1]["caseGroup"] == "current-cli-previous-daemon", cases[1]
assert cases[2]["caseGroup"] == "previous-worker-current-daemon", cases[2]
assert list(edge["metrics"].keys()) == ["zero", "dup", "ms"], edge["metrics"]
assert edge["metrics"] == {"zero": 0, "dup": 5, "ms": 12}, edge["metrics"]
steps = edge["steps"]
assert len(steps) == 3, steps
assert steps[0]["exitCode"] == 0 and steps[0]["stdout"] == "12345678", steps[0]
assert steps[0]["stdoutTruncated"] is False, steps[0]
assert steps[1]["stdout"] == "12345678" and steps[1]["stdoutTruncated"] is True, steps[1]
assert steps[1]["stderr"] == "" and steps[1]["stderrTruncated"] is False, steps[1]
assert steps[2]["stdout"] == "a\tbc" and steps[2]["stdoutTruncated"] is False, steps[2]
uns = cases[1]
assert uns["outcome"] == "unsupported" and uns["matched"] is True, uns
assert uns["detail"] == "precondition missing (expected: expected pass desc)", uns["detail"]
mismatch = cases[2]
assert mismatch["outcome"] == "fail" and mismatch["matched"] is False, mismatch
assert mismatch["detail"] == "forced false", mismatch["detail"]
assert r["summary"] == {
    "total": 3, "pass": 1, "fail": 1, "unsupported": 1,
    "matched": 2, "mismatches": 1,
}, r["summary"]
PY

mkdir -p "$work/results-alt"
bash "$work/results-probe.sh" "$repo_root" "$work/results-alt" alt \
  >"$work/results-alt/probe.log" 2>&1
python3 - "$work/results-alt/nested/dir/result.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r["status"] == "pass" and "error" not in r, r
assert r["workDirRetained"] is False, r
assert r["activeJobsAvailable"] is False, r
assert r["activeJobsUnavailableReason"] == "Docker image alpine:missing is not available locally", r
assert r["selection"] == {
    "mode": "moving", "source": "releases",
    "overrides": {"previous": "v0.3.30", "current": "v0.3.31", "oldestSupported": None},
}, r["selection"]
assert r["supportWindow"] == {
    "current": "v0.3.31", "previous": "v0.3.30", "oldestSupported": "v0.3.29",
}, r["supportWindow"]
assert r["baseline"] is None, r
assert r["summary"] == {
    "total": 0, "pass": 0, "fail": 0, "unsupported": 0,
    "matched": 0, "mismatches": 0,
}, r["summary"]
assert r["cases"] == [] and r["lifecycle"]["isolation"]["host"] == "127.0.0.1", r
PY

# ---- environment seam stubs ----------------------------------------------

stubs="$work/stubs"
mkdir -p "$stubs" "$stubs/empty-path"
cat > "$stubs/sandman-stub" <<'PY'
#!/usr/bin/env python3
import json
import os
import sys
import time
from http.server import BaseHTTPRequestHandler, HTTPServer

argv = sys.argv[1:]
record = {
    "pid": os.getpid(),
    "argv": argv,
    "version": os.environ.get("STUB_VERSION", "0.0.0"),
    "sandman_env": {k: v for k, v in os.environ.items() if k.startswith("SANDMAN_")},
    "home": os.environ.get("HOME", ""),
    "tmpdir": os.environ.get("TMPDIR", ""),
}
path = os.environ.get("STUB_ARGV_FILE")
if path:
    with open(path, "a") as f:
        f.write(json.dumps(record) + "\n")
if argv and argv[0] == "daemon":
    mode = os.environ.get("STUB_MODE", "serve")
    if mode == "exit":
        sys.exit(1)
    if mode == "no-serve":
        time.sleep(30)
        sys.exit(0)
    port = 0
    for i, arg in enumerate(argv):
        if arg == "-port" and i + 1 < len(argv):
            port = int(argv[i + 1])
    version = record["version"]

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            if self.path == "/api/v1/version":
                body = json.dumps({"version": version}).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            else:
                self.send_response(404)
                self.end_headers()

    HTTPServer(("127.0.0.1", port), Handler).serve_forever()
else:
    time.sleep(30)
PY
chmod 755 "$stubs/sandman-stub"

cat > "$stubs/worker-stub" <<'PY'
#!/usr/bin/env python3
import json
import os
import sys
import time

record = {
    "pid": os.getpid(),
    "argv": sys.argv[1:],
    "sandman_env": {k: v for k, v in os.environ.items() if k.startswith("SANDMAN_")},
    "home": os.environ.get("HOME", ""),
    "tmpdir": os.environ.get("TMPDIR", ""),
}
path = os.environ.get("STUB_WORKER_ARGV_FILE")
if path:
    with open(path, "a") as f:
        f.write(json.dumps(record) + "\n")
time.sleep(60)
PY
chmod 755 "$stubs/worker-stub"

cat > "$stubs/cli-stub" <<'PY'
#!/usr/bin/env python3
import json
import os
import sys

args = sys.argv[1:]
print(json.dumps({
    "args": args,
    "sandman_env": sorted(k for k in os.environ if k.startswith("SANDMAN_")),
    "keep_me": os.environ.get("KEEP_ME", ""),
}))
if "exit7" in args:
    sys.exit(7)
PY
chmod 755 "$stubs/cli-stub"

cat > "$stubs/docker-stub" <<'SH'
#!/bin/sh
printf '%s\n' "$*" >> "$STUB_DOCKER_LOG"
if [ "$1" = "image" ] && [ "$2" = "inspect" ]; then
  exit "${STUB_DOCKER_IMAGE_RC:-0}"
fi
exit 99
SH
chmod 755 "$stubs/docker-stub"

cat > "$stubs/fake-http-server" <<'PY'
#!/usr/bin/env python3
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

root = sys.argv[1]
port_file = sys.argv[2]


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _handle(self, method):
        length = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(length) if length else b""
        with open(os.path.join(root, "last-request.json"), "w") as f:
            json.dump({"method": method, "path": self.path, "body": body.decode("utf-8", "replace")}, f)
        path_only = self.path.split("?", 1)[0]
        key = path_only.strip("/").replace("/", "_") or "root"
        data_file = os.path.join(root, key + ".json")
        status_file = data_file + ".status"
        if os.path.isfile(data_file):
            data = open(data_file, "rb").read()
            status = int(open(status_file).read().strip()) if os.path.isfile(status_file) else 200
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        else:
            self.send_response(404)
            self.end_headers()

    def do_GET(self):
        self._handle("GET")

    def do_POST(self):
        self._handle("POST")


server = HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w") as f:
    f.write(str(server.server_address[1]))
server.serve_forever()
PY
chmod 755 "$stubs/fake-http-server"

cat > "$stubs/signal-worker" <<'SH'
#!/usr/bin/env bash
trap 'printf "worker\n" >> "$SIGNAL_LOG"; exit 0' TERM
while :; do sleep 0.05; done
SH
cat > "$stubs/signal-daemon" <<'SH'
#!/usr/bin/env bash
trap 'printf "daemon\n" >> "$SIGNAL_LOG"; exit 0' TERM
while :; do sleep 0.05; done
SH
chmod 755 "$stubs/signal-worker" "$stubs/signal-daemon"

cat > "$work/env-probe.sh" <<'PROBE'
#!/usr/bin/env bash
set -euo pipefail
repo_root=$1 case_dir=$2 mode=$3
shift 3
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/common.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/results.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/artifacts.sh"
# shellcheck disable=SC1091
source "$repo_root/scripts/lib/compat/environment.sh"
WORK="$case_dir/work"
mkdir -p "$WORK"/results/{assets,daemons,workers,cases} "$WORK"/{cases,logs,state,home,tmp}
PLATFORM="linux-amd64"
PREV_TAG="v9.9.9"
CURR_TAG="v9.9.10"
PREV_VERSION="9.9.9"
CURR_VERSION="9.9.10"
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
ACTIVE_JOBS_AVAILABLE=0
ACTIVE_JOBS_REASON=""
OUTPUT_LIMIT=4096
RESULTS_TARGET="$case_dir/result.json"
CACHE_DIR=""
PREV_BIN=""
CURR_BIN=""
STARTUP_TIMEOUT=5

die() { echo "env-probe[$mode]: $*" >&2; exit 1; }

case "$mode" in
  ws-nonempty)
    mkdir -p "$case_dir/nonempty"
    printf 'occupied\n' > "$case_dir/nonempty/file"
    WORK_DIR_ARG="$case_dir/nonempty"
    KEEP_WORK=0
    initialize_workspace
    die "non-empty work dir was accepted"
    ;;
  ws-keep-auto)
    TMPDIR="$case_dir/tmpdir-keep"
    mkdir -p "$TMPDIR"
    WORK_DIR_ARG=""
    KEEP_WORK=1
    initialize_workspace
    [ "$AUTO_WORK" -eq 1 ] || die "auto workspace flag"
    mode_bits=$(stat -c '%a' "$WORK" 2>/dev/null || stat -f '%Lp' "$WORK")
    [ "$mode_bits" = "700" ] || die "auto workspace mode $mode_bits"
    [ -d "$WORK/backups" ] && [ -d "$WORK/state" ] && [ -d "$WORK/results/cases" ] || die "workspace tree"
    cleanup
    set -e
    [ -d "$WORK" ] || die "KEEP_WORK auto workspace was removed"
    rm -rf "$WORK"
    ;;
  daemon-ok)
    stub=$1
    export STUB_ARGV_FILE="$case_dir/stub-argv.jsonl"
    : > "$STUB_ARGV_FILE"
    export SANDMAN_ADDR=1 SANDMAN_AUTH_USER=u SANDMAN_AUTH_PASSWORD=p \
      SANDMAN_AUTH_PASSWORD_FILE=f SANDMAN_WORKER_TOKEN=t SANDMAN_STATE=s \
      SANDMAN_UPDATE_PATH=up SANDMAN_UPDATE_REEXEC=1
    export STUB_VERSION=1.2.3
    KEEP_WORK=0
    AUTO_WORK=1
    trap cleanup EXIT
    start_daemon previous "$PREV_TAG" "$stub" "1.2.3"
    prev_pid=${DAEMON_PID_BY_INSTANCE[previous]}
    [ -n "$prev_pid" ] && kill -0 "$prev_pid" 2>/dev/null || die "previous daemon pid"
    [ -n "$PREV_PORT" ] && [ -n "$PREV_ADDR" ] || die "PREV addr/port"
    [ "$PREV_ADDR" = "127.0.0.1:$PREV_PORT" ] || die "PREV_ADDR mismatch"
    [ "$PREV_PORT" != "4242" ] || die "previous daemon used 4242"
    [ -d "$WORK/state/previous" ] && [ -d "$WORK/home/previous" ] && [ -d "$WORK/tmp/previous" ] || die "previous isolated dirs"
    [ -f "$WORK/logs/previous-daemon.log" ] || die "previous daemon log"

    export STUB_VERSION=1.2.4
    start_daemon current "$CURR_TAG" "$stub" "1.2.4"
    curr_pid=${DAEMON_PID_BY_INSTANCE[current]}
    [ -n "$curr_pid" ] && kill -0 "$curr_pid" 2>/dev/null || die "current daemon pid"
    [ "$CURR_ADDR" = "127.0.0.1:$CURR_PORT" ] || die "CURR_ADDR mismatch"
    [ "$CURR_PORT" != "$PREV_PORT" ] && [ "$CURR_PORT" != "4242" ] || die "current port uniqueness"
    [ "${#DAEMON_FILES[@]}" -eq 2 ] || die "daemon fragments count ${#DAEMON_FILES[@]}"

    python3 - "$WORK/results/daemons" "$STUB_ARGV_FILE" "$WORK" "$prev_pid" "$curr_pid" "$PREV_PORT" "$CURR_PORT" <<'PY'
import glob, json, os, sys
frag_dir, argv_file, work, prev_pid, curr_pid, prev_port, curr_port = sys.argv[1:8]
frags = [json.load(open(p)) for p in sorted(glob.glob(frag_dir + "/*.json"))]
assert len(frags) == 2, frags
for frag, role, tag, version, pid, port in (
    (frags[0], "previous", "v9.9.9", "1.2.3", prev_pid, prev_port),
    (frags[1], "current", "v9.9.10", "1.2.4", curr_pid, curr_port),
):
    assert frag["role"] == role and frag["tag"] == tag, frag
    assert frag["status"] == "pass" and "error" not in frag, frag
    assert frag["versionObserved"] == version, frag
    assert frag["host"] == "127.0.0.1" and str(frag["port"]) == port, frag
    assert frag["stateDir"] == os.path.join(work, "state", role), frag
    assert frag["binary"].endswith("/sandman-stub"), frag
    assert frag["log"] == os.path.join(work, "logs", f"{role}-daemon.log"), frag
    assert frag["args"].startswith("daemon -state ") and "-no-mdns -runner process" in frag["args"], frag
    assert f"-name compat-{role} -job-retention 0 -job-view-retention 0" in frag["args"], frag
records = [json.loads(line) for line in open(argv_file) if line.strip()]
assert len(records) == 2, records
for rec, role, version, port in (
    (records[0], "previous", "1.2.3", prev_port),
    (records[1], "current", "1.2.4", curr_port),
):
    argv = rec["argv"]
    assert argv[0] == "daemon" and argv[1] == "-state", argv
    assert argv[2] == os.path.join(work, "state", role), argv
    assert argv[3:5] == ["-port", port], argv
    assert argv[5:] == [
        "-bind", "127.0.0.1", "-no-mdns", "-runner", "process",
        "-name", f"compat-{role}", "-job-retention", "0", "-job-view-retention", "0",
    ], argv
    assert rec["version"] == version, rec
    assert rec["sandman_env"] == {}, rec
    assert rec["home"] == os.path.join(work, "home", role), rec
    assert rec["tmpdir"] == os.path.join(work, "tmp", role), rec
assert len({r["pid"] for r in records}) == 2, records
PY

    stop_daemon_instance previous
    if ps -p "$prev_pid" >/dev/null 2>&1; then die "previous daemon still alive"; fi
    [ -z "${DAEMON_PID_BY_INSTANCE[previous]:-}" ] || die "previous pid map not unset"
    [ -n "${DAEMON_PORT_BY_INSTANCE[previous]:-}" ] || die "previous port map lost"
    [ -n "${DAEMON_ADDR_BY_INSTANCE[previous]:-}" ] || die "previous addr map lost"
    stop_daemon_instance previous
    stop_daemon_instance current
    if ps -p "$curr_pid" >/dev/null 2>&1; then die "current daemon still alive"; fi
    cleanup
    set -e
    [ ! -e "$WORK" ] || die "auto workspace not removed by cleanup"
    trap - EXIT
    ;;
  daemon-mismatch)
    stub=$1
    export STUB_ARGV_FILE="$case_dir/stub-argv.jsonl"
    export STUB_VERSION=1.2.3
    KEEP_WORK=1
    AUTO_WORK=1
    trap cleanup EXIT
    start_daemon previous "$PREV_TAG" "$stub" "9.9.9"
    die "version mismatch was accepted"
    ;;
  daemon-unready)
    stub=$1
    export STUB_ARGV_FILE="$case_dir/stub-argv.jsonl"
    export STUB_VERSION=1.2.3
    export STUB_MODE=exit
    STARTUP_TIMEOUT=1
    KEEP_WORK=1
    AUTO_WORK=1
    trap cleanup EXIT
    start_daemon previous "$PREV_TAG" "$stub" "1.2.3"
    die "unready daemon was accepted"
    ;;
  worker)
    daemon_stub=$1
    worker_stub=$2
    export STUB_WORKER_ARGV_FILE="$case_dir/worker-argv.jsonl"
    : > "$STUB_WORKER_ARGV_FILE"
    export SANDMAN_ADDR=1 SANDMAN_AUTH_USER=u SANDMAN_AUTH_PASSWORD=p \
      SANDMAN_AUTH_PASSWORD_FILE=f SANDMAN_WORKER_TOKEN=t SANDMAN_STATE=s \
      SANDMAN_UPDATE_PATH=up SANDMAN_UPDATE_REEXEC=1
    DAEMON_ADDR_BY_INSTANCE[fake-daemon]="127.0.0.1:12345"
    KEEP_WORK=0
    AUTO_WORK=1
    trap cleanup EXIT
    start_worker_instance w1 fake-daemon "127.0.0.1:12345" "$PREV_TAG" "$worker_stub" "host-one" "a,b"
    w1_pid=${WORKER_PID_BY_INSTANCE[w1]}
    [ -n "$w1_pid" ] && kill -0 "$w1_pid" 2>/dev/null || die "w1 pid"
    [ "${#WORKER_PIDS[@]}" -eq 1 ] || die "w1 pid list"
    [ -n "${WORKER_PORT_BY_INSTANCE[w1]}" ] && [ "${WORKER_PORT_BY_INSTANCE[w1]}" != "4242" ] || die "w1 port"
    [ "${WORKER_ADDR_BY_INSTANCE[w1]}" = "127.0.0.1:${WORKER_PORT_BY_INSTANCE[w1]}" ] || die "w1 addr"
    [ "${WORKER_HOSTNAME_BY_INSTANCE[w1]}" = "host-one" ] || die "w1 hostname"
    [ "${WORKER_TAG_BY_INSTANCE[w1]}" = "$PREV_TAG" ] || die "w1 tag"
    [ "${WORKER_BIN_BY_INSTANCE[w1]}" = "$worker_stub" ] || die "w1 binary"
    [ "${WORKER_LABELS_BY_INSTANCE[w1]}" = "a,b" ] || die "w1 labels"
    [ "${WORKER_LOG_BY_INSTANCE[w1]}" = "$WORK/logs/w1-worker.log" ] || die "w1 log path"
    [ -d "$WORK/home/w1" ] && [ -d "$WORK/tmp/w1" ] || die "w1 isolated dirs"
    [ "${#WORKER_FILES[@]}" -eq 0 ] || die "worker fragments recorded before worker_record_started"

    for _ in $(seq 1 40); do
      [ -s "$STUB_WORKER_ARGV_FILE" ] && break
      sleep 0.05
    done
    [ -s "$STUB_WORKER_ARGV_FILE" ] || die "w1 argv not recorded"

    start_worker_if_missing w1 fake-daemon "127.0.0.1:12345" "$PREV_TAG" "$worker_stub" "host-one" "a,b"
    [ "${WORKER_PID_BY_INSTANCE[w1]}" = "$w1_pid" ] || die "start_worker_if_missing restarted w1"
    [ "${#WORKER_PIDS[@]}" -eq 1 ] || die "start_worker_if_missing added pid"
    start_worker_if_missing w2 fake-daemon "127.0.0.1:12345" "$CURR_TAG" "$worker_stub" "host-two" ""
    w2_pid=${WORKER_PID_BY_INSTANCE[w2]}
    [ -n "$w2_pid" ] && [ "$w2_pid" != "$w1_pid" ] || die "w2 pid"
    [ "${#WORKER_PIDS[@]}" -eq 2 ] || die "w2 pid list"
    [ "${WORKER_PORT_BY_INSTANCE[w2]}" != "${WORKER_PORT_BY_INSTANCE[w1]}" ] || die "worker port uniqueness"

    for _ in $(seq 1 40); do
      [ "$(grep -c . "$STUB_WORKER_ARGV_FILE")" -ge 2 ] && break
      sleep 0.05
    done
    [ "$(grep -c . "$STUB_WORKER_ARGV_FILE")" -ge 2 ] || die "w2 argv not recorded"

    worker_record_started w1 "9.0.1" "pass" ""
    worker_record_started w1 "9.0.2" "fail" "ignored duplicate"
    [ "${#WORKER_FILES[@]}" -eq 1 ] || die "worker_record_started duplicate"
    worker_record_started w2 "9.0.3" "fail" "registration failed"
    [ "${#WORKER_FILES[@]}" -eq 2 ] || die "worker_record_started w2"

    python3 - "$STUB_WORKER_ARGV_FILE" "$WORK/results/workers" "$WORK" "$worker_stub" \
      "${WORKER_PORT_BY_INSTANCE[w1]}" "${WORKER_PORT_BY_INSTANCE[w2]}" <<'PY'
import glob, json, os, sys
argv_file, frag_dir, work, binary, port1, port2 = sys.argv[1:7]
records = [json.loads(line) for line in open(argv_file) if line.strip()]
assert len(records) == 2, records
first, second = records
argv = first["argv"]
assert argv[:3] == ["worker", "-name", "host-one"], argv
assert argv[3:7] == ["-control", "http://127.0.0.1:12345", "-port", port1], argv
assert argv[7:11] == ["-advertise", f"127.0.0.1:{port1}", "-shutdown-grace", "3s"], argv
assert argv[11:] == ["-label", "a", "-label", "b"], argv
assert first["sandman_env"] == {}, first
assert first["home"] == os.path.join(work, "home", "w1"), first
assert first["tmpdir"] == os.path.join(work, "tmp", "w1"), first
argv2 = second["argv"]
assert argv2[:3] == ["worker", "-name", "host-two"], argv2
assert argv2[3:7] == ["-control", "http://127.0.0.1:12345", "-port", port2], argv2
assert "-label" not in argv2, argv2
assert second["sandman_env"] == {}, second
frags = [json.load(open(p)) for p in sorted(glob.glob(frag_dir + "/*.json"))]
assert len(frags) == 2, frags
f1, f2 = frags
assert os.path.basename(glob.glob(frag_dir + "/000-*")[0]) == "000-w1.json"
assert f1["role"] == "w1" and f1["daemon"] == "fake-daemon", f1
assert f1["tag"] == "v9.9.9" and f1["binary"] == binary, f1
assert f1["control"] == "127.0.0.1:12345" and f1["name"] == "host-one", f1
assert str(f1["port"]) == port1 and f1["host"] == "127.0.0.1", f1
assert f1["labels"] == "a,b" and f1["versionObserved"] == "9.0.1", f1
assert f1["status"] == "pass" and "error" not in f1, f1
assert f1["args"] == (
    f"worker -name host-one -control 127.0.0.1:12345 -port {port1} "
    f"-advertise 127.0.0.1:{port1} -shutdown-grace 3s -label a,b"
), f1
assert f1["log"] == os.path.join(work, "logs", "w1-worker.log"), f1
assert f2["role"] == "w2" and f2["name"] == "host-two", f2
assert f2["status"] == "fail" and f2["error"] == "registration failed", f2
assert f2["versionObserved"] == "9.0.3" and f2["labels"] == "", f2
PY

    stop_worker_instance w1 2
    if ps -p "$w1_pid" >/dev/null 2>&1; then die "w1 worker still alive"; fi
    [ -z "${WORKER_PID_BY_INSTANCE[w1]:-}" ] || die "w1 pid map not unset"
    [ -n "${WORKER_PORT_BY_INSTANCE[w1]:-}" ] || die "w1 port map lost"
    stop_worker_instance w1 1
    stop_worker_instance w2 2
    if ps -p "$w2_pid" >/dev/null 2>&1; then die "w2 worker still alive"; fi
    cleanup
    set -e
    [ ! -e "$WORK" ] || die "worker auto workspace not removed"
    trap - EXIT
    ;;
  http)
    addr=$1
    server_dir=$2
    case_begin "http-case" "previous-cli-current-daemon" "dim-http" "from-http" "to-http" "pass" "http helper exercise"
    host_json=$(host_list_json "$addr")
    printf '%s' "$host_json" | grep -Fq '"name":"h1"' || die "host_list_json h1"
    host_registered "$addr" h1 || die "host_registered h1"
    if host_registered "$addr" nope; then die "host_registered accepted missing host"; fi
    wait_for_host_registered "$addr" h1 2 || die "wait_for_host_registered"
    wait_for_host_gone "$addr" nope 2 || die "wait_for_host_gone"
    [ "$(json_get_host_field "$addr" h1 version)" = "1.2.3" ] || die "json_get_host_field version"
    [ "$(json_get_host_field "$addr" h1 protocol)" = "1" ] || die "json_get_host_field protocol"
    [ "$(json_get_host_field "$addr" h1 streamInputs)" = "true" ] || die "json_get_host_field streamInputs"
    [ "$(json_get_host_field "$addr" h1 compatible)" = "true" ] || die "json_get_host_field compatible"
    [ "$(json_get_host_field "$addr" h1 labels)" = "a,b" ] || die "json_get_host_field labels"
    json_get_host_field "$addr" h1 compatibilityWarning | grep -Fq 'differs from daemon version' || die "json_get_host_field warning"
    [ "$(json_get_host_field "$addr" h2 compatible)" = "false" ] || die "json_get_host_field false boolean"
    if json_get_host_field "$addr" nope version >/dev/null 2>&1; then die "json_get_host_field missing host"; fi

    http_request_step GET "http://$addr/api/v1/hosts"
    [ "$STEP_RC" -eq 0 ] || die "http GET rc"
    grep -Fq 'HTTP_STATUS:200' "$LAST_OUT" || die "http GET status line"
    [ "$(http_status "$LAST_OUT")" = "200" ] || die "http_status 200"
    http_request_step POST "http://$addr/api/v1/submit" '{"hello":"world"}'
    [ "$STEP_RC" -eq 0 ] || die "http POST rc"
    [ "$(http_status "$LAST_OUT")" = "201" ] || die "http_status 201"
    python3 - "$server_dir/last-request.json" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
assert doc["method"] == "POST" and doc["path"] == "/api/v1/submit", doc
assert doc["body"] == '{"hello":"world"}', doc
PY
    http_request_step GET "http://$addr/api/v1/missing"
    [ "$STEP_RC" -eq 0 ] || die "http 404 step rc"
    [ "$(http_status "$LAST_OUT")" = "404" ] || die "http_status 404"

    [ "$(host_drain_inflight "$addr" h1)" = "2:3" ] || die "host_drain_inflight"
    if host_drain_inflight "$addr" nope >/dev/null 2>&1; then die "host_drain_inflight missing host"; fi
    wait_for_host_lease "$addr" h1 2 || die "wait_for_host_lease active"
    if wait_for_host_lease "$addr" h3 1; then die "wait_for_host_lease accepted zero lease"; fi

    jobs_tsv=$(jobs_json_to_tsv < "$server_dir/api_v1_jobs.json")
    [ "$jobs_tsv" = $'j1\tp1\tsuccess\nj2\tp1\tsuccess\nj3\tp2\tqueued' ] || die "jobs_json_to_tsv: $jobs_tsv"
    [ -z "$(printf '{bad' | jobs_json_to_tsv)" ] || die "jobs_json_to_tsv invalid JSON"
    [ -z "$(printf '{}' | jobs_json_to_tsv)" ] || die "jobs_json_to_tsv non-list"
    [ "$(printf '[{}]' | jobs_json_to_tsv)" = $'\t\t' ] || die "jobs_json_to_tsv missing fields"
    [ "$(job_json_state "$server_dir/api_v1_jobs_j1.json")" = "success" ] || die "job_json_state"
    printf '{}' > "$case_dir/empty-job.json"
    [ -z "$(job_json_state "$case_dir/empty-job.json")" ] || die "job_json_state empty object"
    printf 'not-json' > "$case_dir/bad-job.json"
    bad_job_rc=0
    job_json_state "$case_dir/bad-job.json" >/dev/null 2>&1 || bad_job_rc=$?
    [ "$bad_job_rc" -eq 1 ] || die "job_json_state invalid rc=$bad_job_rc"

    [ "$(wait_for_pipeline_job_state "$addr" p1 success 2)" = "j1" ] || die "wait_for_pipeline_job_state p1"
    [ "$(wait_for_pipeline_job_state "$addr" p2 queued 2)" = "j3" ] || die "wait_for_pipeline_job_state p2"
    if wait_for_pipeline_job_state "$addr" nope success 1 >/dev/null 2>&1; then die "wait_for_pipeline_job_state missing pipeline"; fi
    [ "$(wait_for_pipeline_job_state_excluding "$addr" p1 j1 success 2)" = "j2" ] \
      || die "wait_for_pipeline_job_state_excluding"
    [ "$(pipeline_jobs_tsv "$addr" p1)" = $'j1\tsuccess\nj2\tsuccess' ] || die "pipeline_jobs_tsv p1"
    [ -z "$(pipeline_jobs_tsv "$addr" nope)" ] || die "pipeline_jobs_tsv missing pipeline"
    [ "$(wait_for_job_state "$addr" j1 success,queued 2)" = "success" ] || die "wait_for_job_state"
    if wait_for_job_state "$addr" missing success 1 >/dev/null 2>&1; then die "wait_for_job_state missing job"; fi

    meta_dir="$case_dir/meta"
    mkdir -p "$meta_dir"
    printf '%s\n' '{"format":"sandman-metadata","formatVersion":1,"families":{"backfills":{"version":2,"note":"keep"},"other":{"version":1}}}' \
      > "$meta_dir/versions.json"
    bump_metadata_family_version "$meta_dir/versions.json" backfills 3
    bump_metadata_family_version "$meta_dir/versions.json" uploads 7
    python3 - "$meta_dir/versions.json" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
assert doc["format"] == "sandman-metadata" and doc["formatVersion"] == 1, doc
assert doc["families"]["backfills"] == {"version": 3, "note": "keep"}, doc
assert doc["families"]["other"] == {"version": 1}, doc
assert doc["families"]["uploads"] == {"version": 7}, doc
PY
    ;;
  active)
    subcase=$1
    stub_bin_dir=$2
    docker_log=$3
    empty_path_dir=$4
    orig_path=$PATH
    ACTIVE_JOB_IMAGE="alpine:9.9"
    ACTIVE_JOBS_AVAILABLE=0
    ACTIVE_JOBS_REASON=""
    case "$subcase" in
      docker-absent)
        PATH="$empty_path_dir"
        detect_active_jobs
        PATH="$orig_path"
        [ "$ACTIVE_JOBS_AVAILABLE" -eq 0 ] || die "docker-absent availability"
        [ "$ACTIVE_JOBS_REASON" = "docker CLI is not available on PATH" ] || die "docker-absent reason: $ACTIVE_JOBS_REASON"
        p_rc=0
        p_out=$(active_job_precondition 2>/dev/null) || p_rc=$?
        [ "$p_rc" -eq 1 ] || die "docker-absent precondition rc=$p_rc"
        printf '%s' "$p_out" | grep -Fq "active job execution unavailable: docker CLI is not available on PATH" || die "docker-absent precondition output"
        ;;
      image-missing)
        export STUB_DOCKER_LOG="$docker_log"
        export STUB_DOCKER_IMAGE_RC=1
        PATH="$stub_bin_dir:$orig_path"
        detect_active_jobs
        PATH="$orig_path"
        [ "$ACTIVE_JOBS_AVAILABLE" -eq 0 ] || die "image-missing availability"
        [ "$ACTIVE_JOBS_REASON" = "Docker image alpine:9.9 is not available locally" ] || die "image-missing reason: $ACTIVE_JOBS_REASON"
        p_rc=0
        p_out=$(active_job_precondition 2>/dev/null) || p_rc=$?
        [ "$p_rc" -eq 1 ] || die "image-missing precondition rc=$p_rc"
        printf '%s' "$p_out" | grep -Fq "active job execution unavailable: Docker image alpine:9.9 is not available locally" || die "image-missing precondition output"
        [ "$(cat "$docker_log")" = "image inspect alpine:9.9" ] || die "image-missing docker calls: $(cat "$docker_log")"
        ;;
      image-present)
        export STUB_DOCKER_LOG="$docker_log"
        export STUB_DOCKER_IMAGE_RC=0
        PATH="$stub_bin_dir:$orig_path"
        detect_active_jobs
        PATH="$orig_path"
        [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ] || die "image-present availability"
        [ -z "$ACTIVE_JOBS_REASON" ] || die "image-present reason: $ACTIVE_JOBS_REASON"
        p_rc=0
        p_out=$(active_job_precondition 2>/dev/null) || p_rc=$?
        [ "$p_rc" -eq 0 ] || die "image-present precondition rc=$p_rc"
        printf '%s' "$p_out" | grep -Fq "active job execution available: docker image alpine:9.9 is present locally" || die "image-present precondition output"
        [ "$(cat "$docker_log")" = "image inspect alpine:9.9" ] || die "image-present docker calls: $(cat "$docker_log")"
        ;;
      *) die "unknown active subcase $subcase" ;;
    esac
    ;;
  cli)
    cli=$1
    export SANDMAN_ADDR=1 SANDMAN_AUTH_USER=u SANDMAN_AUTH_PASSWORD=p \
      SANDMAN_AUTH_PASSWORD_FILE=f SANDMAN_WORKER_TOKEN=t SANDMAN_STATE=s \
      SANDMAN_UPDATE_PATH=up SANDMAN_UPDATE_REEXEC=1 KEEP_ME=yes
    case_begin "cli-case" "previous-state-backup-current-daemon" "dim-cli" "from-cli" "to-cli" "pass" "cli step exercise"
    run_cli_step "$cli" "127.0.0.1:43210" version --json "two words"
    [ "$STEP_RC" -eq 0 ] || die "run_cli_step rc"
    python3 - "$LAST_OUT" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
assert doc["args"] == ["-addr", "127.0.0.1:43210", "version", "--json", "two words"], doc
assert doc["sandman_env"] == [], doc
assert doc["keep_me"] == "yes", doc
PY
    run_cli_step "$cli" "127.0.0.1:1" exit7
    [ "$STEP_RC" -eq 7 ] || die "run_cli_step exit rc=$STEP_RC"
    run_local_step "$cli" localarg
    [ "$STEP_RC" -eq 0 ] || die "run_local_step rc"
    python3 - "$LAST_OUT" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
assert doc["args"] == ["localarg"], doc
assert doc["sandman_env"] == [], doc
PY
    [ "$(cat "$CASE_DIR/step-1.rc")" = "0" ] || die "step-1 rc file"
    [ "$(cat "$CASE_DIR/step-2.rc")" = "7" ] || die "step-2 rc file"
    [ "$(cat "$CASE_DIR/step-3.rc")" = "0" ] || die "step-3 rc file"
    grep -Fq -- "-addr 127.0.0.1:43210" "$CASE_DIR/step-1.command" || die "step-1 command capture"
    if grep -Fq -- "-addr" "$CASE_DIR/step-3.command"; then die "run_local_step added -addr"; fi
    ;;
  cleanup-order)
    worker_sig=$1
    daemon_sig=$2
    TMPDIR="$case_dir/tmpdir-order"
    mkdir -p "$TMPDIR"
    WORK_DIR_ARG=""
    KEEP_WORK=0
    initialize_workspace
    export SIGNAL_LOG="$case_dir/signals.log"
    : > "$SIGNAL_LOG"
    "$worker_sig" &
    wp=$!
    "$daemon_sig" &
    dp=$!
    WORKER_PIDS+=("$wp")
    DAEMON_PIDS+=("$dp")
    sleep 0.2
    cleanup
    set -e
    [ "$(cat "$SIGNAL_LOG")" = $'worker\ndaemon' ] || die "cleanup order: $(cat "$SIGNAL_LOG")"
    if ps -p "$wp" >/dev/null 2>&1; then die "worker survived cleanup"; fi
    if ps -p "$dp" >/dev/null 2>&1; then die "daemon survived cleanup"; fi
    [ ! -e "$WORK" ] || die "auto workspace survived cleanup"
    ;;
  *) die "unknown mode $mode" ;;
esac
PROBE
chmod 755 "$work/env-probe.sh"

# Workspace helpers beyond the shallow lib test.
rc=0
err=$(bash "$work/env-probe.sh" "$repo_root" "$work/env-ws-nonempty" ws-nonempty 2>&1 >/dev/null) || rc=$?
[ "$rc" -eq 1 ] || fail_test "non-empty work dir expected rc 1, got $rc"
printf '%s' "$err" | grep -Fq -- '--work-dir must be new or empty' || fail_test "non-empty work dir diagnostic"
bash "$work/env-probe.sh" "$repo_root" "$work/env-ws-keep" ws-keep-auto >"$work/env-ws-keep.log" 2>&1 \
  || { cat "$work/env-ws-keep.log" >&2; fail_test "auto keep-work probe failed"; }

# Daemon lifecycle success and env/argv isolation.
bash "$work/env-probe.sh" "$repo_root" "$work/env-daemon-ok" daemon-ok "$stubs/sandman-stub" \
  >"$work/env-daemon-ok.log" 2>&1 \
  || { cat "$work/env-daemon-ok.log" >&2; fail_test "daemon-ok probe failed"; }

# Daemon version mismatch fails closed with a daemon fragment, fail result, and cleanup.
rc=0
bash "$work/env-probe.sh" "$repo_root" "$work/env-daemon-mismatch" daemon-mismatch "$stubs/sandman-stub" \
  >"$work/env-daemon-mismatch.log" 2>&1 || rc=$?
[ "$rc" -eq 1 ] || fail_test "daemon mismatch expected rc 1, got $rc"
python3 - "$work/env-daemon-mismatch/result.json" "$work/env-daemon-mismatch/stub-argv.jsonl" <<'PY'
import json, os, signal, sys
result_path, argv_file = sys.argv[1:3]
r = json.load(open(result_path))
assert r["status"] == "fail" and "reported version '1.2.3', expected '9.9.9'" in r.get("error", ""), r
daemons = r["lifecycle"]["daemons"]
assert len(daemons) == 1, daemons
d = daemons[0]
assert d["status"] == "fail" and d["versionObserved"] == "1.2.3", d
assert "reported version '1.2.3', expected '9.9.9'" in d.get("error", ""), d
assert os.path.isfile(d["log"]), d["log"]
rec = json.loads(open(argv_file).readline())
pid = rec["pid"]
try:
    os.kill(pid, 0)
except ProcessLookupError:
    pass
else:
    raise AssertionError(f"mismatched daemon pid {pid} still alive")
PY

# Daemon readiness failure fails closed quickly with the daemon log retained.
rc=0
bash "$work/env-probe.sh" "$repo_root" "$work/env-daemon-unready" daemon-unready "$stubs/sandman-stub" \
  >"$work/env-daemon-unready.log" 2>&1 || rc=$?
[ "$rc" -eq 1 ] || fail_test "daemon unready expected rc 1, got $rc"
python3 - "$work/env-daemon-unready/result.json" <<'PY'
import json, os, sys
r = json.load(open(sys.argv[1]))
assert r["status"] == "fail" and "failed to become ready on 127.0.0.1:" in r.get("error", ""), r
daemons = r["lifecycle"]["daemons"]
assert len(daemons) == 1, daemons
d = daemons[0]
assert d["status"] == "fail" and d["versionObserved"] == "", d
assert "failed to become ready" in d.get("error", ""), d
assert os.path.isfile(d["log"]), d["log"]
PY

# Worker lifecycle, maps, idempotent start/record, argv/env isolation, cleanup.
bash "$work/env-probe.sh" "$repo_root" "$work/env-worker" worker "$stubs/sandman-stub" "$stubs/worker-stub" \
  >"$work/env-worker.log" 2>&1 \
  || { cat "$work/env-worker.log" >&2; fail_test "worker probe failed"; }

# HTTP/host/job polling and metadata bump against a local stub server.
srv_dir="$work/http-server"
mkdir -p "$srv_dir"
cat > "$srv_dir/api_v1_hosts.json" <<'JSON'
[{"name":"h1","version":"1.2.3","protocol":1,"streamInputs":true,"compatible":true,"compatibilityWarning":"worker version 9.9.9 differs from daemon version 1.2.3","labels":["a","b"]},{"name":"h2","version":"1.0.0","protocol":1,"streamInputs":false,"compatible":false}]
JSON
cat > "$srv_dir/api_v1_submit.json" <<'JSON'
{"ok":true}
JSON
printf '201\n' > "$srv_dir/api_v1_submit.json.status"
cat > "$srv_dir/api_v1_jobs.json" <<'JSON'
[{"id":"j1","pipeline":"p1","state":"success"},{"id":"j2","pipeline":"p1","state":"success"},{"id":"j3","pipeline":"p2","state":"queued"}]
JSON
cat > "$srv_dir/api_v1_jobs_j1.json" <<'JSON'
{"id":"j1","pipeline":"p1","state":"success"}
JSON
cat > "$srv_dir/api_v1_hdrain.json" <<'JSON'
{}
JSON
cat > "$srv_dir/api_v1_hosts_drain.json" <<'JSON'
{"hosts":[{"name":"h1","inFlight":2,"leaseCount":3},{"name":"h3","inFlight":0,"leaseCount":0}]}
JSON

"$stubs/fake-http-server" "$srv_dir" "$work/http-port" >"$work/http-server.log" 2>&1 &
server_pid=$!
cleanup_server() { kill -TERM "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true; }
trap 'cleanup_server; test_cleanup' EXIT
for _ in $(seq 1 100); do
  [ -s "$work/http-port" ] && break
  sleep 0.05
done
[ -s "$work/http-port" ] || fail_test "stub HTTP server did not report a port"
http_addr="127.0.0.1:$(cat "$work/http-port")"
bash "$work/env-probe.sh" "$repo_root" "$work/env-http" http "$http_addr" "$srv_dir" \
  >"$work/env-http.log" 2>&1 \
  || { cat "$work/env-http.log" >&2; fail_test "http probe failed"; }
cleanup_server
trap test_cleanup EXIT

# Docker active-job preflight: absent CLI, missing image, present image; only
# `docker image inspect` may run (never container start/pull).
mkdir -p "$stubs/docker-bin"
cp "$stubs/docker-stub" "$stubs/docker-bin/docker"
chmod 755 "$stubs/docker-bin/docker"
for subcase in docker-absent image-missing image-present; do
  rm -f "$work/docker-$subcase.log"
  bash "$work/env-probe.sh" "$repo_root" "$work/env-active-$subcase" active \
    "$subcase" "$stubs/docker-bin" "$work/docker-$subcase.log" "$stubs/empty-path" \
    >"$work/env-active-$subcase.log" 2>&1 \
    || { cat "$work/env-active-$subcase.log" >&2; fail_test "active-jobs probe $subcase failed"; }
done
if [ -f "$work/docker-docker-absent.log" ]; then
  fail_test "docker stub ran when docker was absent from PATH"
fi

# CLI/local step wrappers strip SANDMAN_* and capture commands/exit codes.
bash "$work/env-probe.sh" "$repo_root" "$work/env-cli" cli "$stubs/cli-stub" \
  >"$work/env-cli.log" 2>&1 \
  || { cat "$work/env-cli.log" >&2; fail_test "cli probe failed"; }

# Cleanup terminates workers before daemons and removes the auto workspace.
bash "$work/env-probe.sh" "$repo_root" "$work/env-cleanup" cleanup-order \
  "$stubs/signal-worker" "$stubs/signal-daemon" >"$work/env-cleanup.log" 2>&1 \
  || { cat "$work/env-cleanup.log" >&2; fail_test "cleanup-order probe failed"; }

# ---- scenario module and orchestrator seams -------------------------------

python3 - "$lib_dir/scenarios" <<'PY'
import os
import re
import sys

scenario_dir = sys.argv[1]
expected = {
    "cli-daemon.sh": [
        ("prev-cli-version-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-capabilities-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-repo-commit-file-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-tag-secret-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-status-ps-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-promotion-plan-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-backup-verify-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-missing-repo-error-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-missing-job-error-current-daemon", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("prev-cli-override-flags-unavailable", "previous-cli-current-daemon", "previous-cli-current-daemon"),
        ("cur-cli-version-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-capabilities-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-repo-commit-file-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-status-ps-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-promotion-plan-legacy-response-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-promotion-apply-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-backup-verify-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-missing-job-error-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-promotion-override-plan-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-promotion-override-apply-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
        ("cur-cli-absent-capabilities-endpoint-prev-daemon", "current-cli-previous-daemon", "current-cli-previous-daemon"),
    ],
    "workers.sh": [
        ("prev-worker-current-daemon-register", "previous-worker-current-daemon", "previous-worker-current-daemon"),
        ("prev-worker-current-daemon-legacy-registration", "previous-worker-current-daemon", "legacy-worker-registration"),
        ("prev-worker-current-daemon-placement-execution", "previous-worker-current-daemon", "previous-worker-current-daemon"),
        ("prev-worker-current-daemon-cancel-retry", "previous-worker-current-daemon", "previous-worker-current-daemon"),
        ("cur-worker-prev-daemon-register", "current-worker-previous-daemon", "current-worker-previous-daemon"),
        ("cur-worker-prev-daemon-placement-execution", "current-worker-previous-daemon", "current-worker-previous-daemon"),
        ("cur-worker-prev-daemon-refuse-protocol", "current-worker-previous-daemon", "capability-refusal"),
        ("cur-worker-prev-daemon-refuse-major", "current-worker-previous-daemon", "capability-refusal"),
    ],
    "rolling.sh": [
        ("mixed-fleet-registration", "mixed-fleet-rolling-upgrade", "mixed-version-fleet"),
        ("rolling-wait-drain-active-job", "mixed-fleet-rolling-upgrade", "rolling-upgrade"),
        ("rolling-cancel-active-job-retry", "mixed-fleet-rolling-upgrade", "rolling-upgrade"),
        ("rolling-fleet-convergence", "mixed-fleet-rolling-upgrade", "rolling-upgrade"),
        ("rolling-job-accounting-no-loss-duplication", "mixed-fleet-rolling-upgrade", "rolling-upgrade"),
    ],
    "state-backup.sh": [
        ("prev-state-current-migrate-start", "previous-state-backup-current-daemon", "previous-state-current-daemon"),
        ("prev-state-current-execute", "previous-state-backup-current-daemon", "previous-state-current-daemon"),
        ("prev-backup-current-verify-restore-drill", "previous-state-backup-current-daemon", "previous-backup-current-daemon"),
        ("prev-backup-current-restored-execute", "previous-state-backup-current-daemon", "previous-backup-current-daemon"),
    ],
    "rollback.sh": [
        ("supported-rollback-pre-upgrade-backup-prev-binary", "current-state-backup-previous-binary", "rollback"),
        ("current-state-prev-binary-supported-start", "current-state-backup-previous-binary", "current-state-previous-binary"),
        ("current-state-prev-binary-execute", "current-state-backup-previous-binary", "current-state-previous-binary"),
        ("current-backup-prev-binary-verify-restore", "current-state-backup-previous-binary", "current-backup-previous-binary"),
        ("current-state-prev-binary-refuses-newer-registry", "current-state-backup-previous-binary", "current-state-previous-binary"),
    ],
}
expected_functions = {
    "cli-daemon.sh": [
        "run_previous_cli_current_daemon_cases",
        "run_current_cli_previous_daemon_cases",
    ],
    "workers.sh": [
        "run_previous_worker_current_daemon_cases",
        "run_current_worker_previous_daemon_cases",
    ],
    "rolling.sh": ["run_rolling_scenarios"],
    "state-backup.sh": ["run_state_backup_scenarios"],
    "rollback.sh": ["run_rollback_scenarios"],
}
seen = []
for name in expected:
    path = os.path.join(scenario_dir, name)
    text = open(path).read()
    found = re.findall(r'^\s*case_begin\s+"([^"]+)"\s+"([^"]+)"\s+"([^"]+)"', text, re.M)
    assert found == expected[name], (name, found)
    assert not re.search(r'\bsandman-(?:xix|ajr|4nk|ihj|837|z0f|1hh)\b', text), (
        f"{name}: current scenario module carries historical tracker identifier"
    )
    funcs = re.findall(r'^([A-Za-z_][A-Za-z0-9_]*)\(\)\s*\{', text, re.M)
    assert funcs == expected_functions[name], (name, funcs)
    assert "trap " not in text, f"{name}: scenario module installs a trap"
    seen.extend(item[0] for item in found)
assert len(seen) == 43, len(seen)
assert len(set(seen)) == 43, "duplicate case ids across scenario modules"
PY

python3 - "$harness" <<'PY'
import re
import sys
text = open(sys.argv[1]).read()
sources = re.findall(r'^source "\$repo_root/scripts/lib/compat/([^"]+)"$', text, re.M)
assert sources == [
    "common.sh",
    "results.sh",
    "artifacts.sh",
    "environment.sh",
    "scenarios/cli-daemon.sh",
    "scenarios/workers.sh",
    "scenarios/rolling.sh",
    "scenarios/state-backup.sh",
    "scenarios/rollback.sh",
], sources
assert text.count("trap cleanup EXIT") == 1, "orchestrator must own exactly one EXIT trap"
assert 'case_begin "' not in text, "case bodies leaked into orchestrator"
calls = re.findall(
    r'^(run_previous_cli_current_daemon_cases|run_current_cli_previous_daemon_cases|'
    r'run_previous_worker_current_daemon_cases|run_current_worker_previous_daemon_cases|'
    r'run_rolling_scenarios|run_state_backup_scenarios|run_rollback_scenarios)$',
    text,
    re.M,
)
assert calls == [
    "run_previous_cli_current_daemon_cases",
    "run_current_cli_previous_daemon_cases",
    "run_previous_worker_current_daemon_cases",
    "run_current_worker_previous_daemon_cases",
    "run_rolling_scenarios",
    "run_state_backup_scenarios",
    "run_rollback_scenarios",
], calls
PY

echo "compat-matrix-lib-components-test: OK (common, artifacts, results, environment, scenarios)"
