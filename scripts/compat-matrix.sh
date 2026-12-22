#!/usr/bin/env bash
# Released-binary compatibility matrix harness.
#
# Downloads actual sandman GitHub release assets (plus their .sha256 assets),
# verifies every digest against both the published checksum and the pinned
# fixture in testdata/compatibility/release-<tag>.json, then starts isolated
# previous/current daemons (temp state dirs, loopback-only ports, mDNS off,
# process runner) and runs previous-CLI -> current-daemon and current-CLI ->
# previous-daemon command/error/capability cases. Results are recorded as JSON
# with pass/fail/unsupported outcomes and per-step command output.
#
# The default remains the fixed historical regression pair (v0.3.30 -> v0.3.31).
# Moving scenarios resolve the current/recent support window through
# scripts/compat-matrix-select.sh (GitHub releases/tags metadata or an offline
# metadata file); see docs/contributing/compatibility-support-policy.md.
#
# Network access and binary execution are confined to this script when it is
# run; scripts/compat-matrix-test.sh exercises it offline with fake assets.
# See docs/contributing/compatibility-binary-matrix.md.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

usage() {
  cat >&2 <<'EOF'
usage: scripts/compat-matrix.sh [flags]

  --scenario NAME             select a compatibility scenario:
                              previous-release-to-current,
                              oldest-supported-to-current,
                              current-daemon-previous-worker,
                              previous-daemon-current-worker,
                              historical-backup-to-current, or
                              fixed-historical-regression-pair
  --fixed-baseline            alias for fixed-historical-regression-pair
                              (the default when no tags/scenario are given;
                              validates pinned fixtures offline, never reads
                              release metadata, and refuses retargeting)
  --previous TAG              previous/older release tag override (fixed default v0.3.30)
  --current TAG               current release tag override (fixed default v0.3.31)
  --oldest-supported TAG      oldest-supported release tag override (N-2 role)
  --source SOURCE             release metadata source: releases, tags, or metadata
  --releases-file FILE        offline release metadata JSON for discovery/selection
  --releases-api-url URL      releases metadata API URL (default GitHub releases API)
  --tags-api-url URL          tags metadata API URL (default GitHub tags API)
  --minimum-isolation-tag TAG earliest release with harness isolation flags (default v0.3.30)
  --historical-fixture-tags CSV historical backup fixture releases
                              (default v0.3.9,v0.3.18,v0.3.21)
  --print-selection           resolve and print the selection plan JSON, then exit
  --release-base-url URL      release download base (default GitHub releases download URL);
                              assets are fetched at URL/TAG/sandman-<os>-<arch>[.sha256]
  --release-fixtures-dir DIR  pinned release fixture directory (default testdata/compatibility)
  --platform OS-ARCH          asset platform (default from uname, e.g. linux-amd64)
  --cache-dir DIR             optional asset cache directory (always reverified)
  --results FILE              result JSON path (default ./compat-matrix-results.json; '-' = stdout)
  --work-dir DIR              use and retain a specific isolated work directory
  --keep-work                 retain the auto-created work directory (logs/case outputs)
  --prepare-only              download/verify releases and record lifecycle, skip daemons/cases
  --startup-timeout SECONDS   daemon readiness timeout (default 20)
  --active-job-image IMAGE    local Docker image used by active-job cases
                              (default alpine:latest; active-job cases record
                              unsupported when Docker/the image is unavailable)
  -h, --help                  show this help
EOF
}

log() { printf 'compat-matrix: %s\n' "$*" >&2; }
fail() { log "ERROR: $*"; exit 1; }

PREV_TAG="v0.3.30"
CURR_TAG="v0.3.31"
PREV_TAG_EXPLICIT=0
CURR_TAG_EXPLICIT=0
OLDEST_SUPPORTED_TAG=""
OLDEST_EXPLICIT=0
SCENARIO=""
SCENARIO_FLAG_SET=0
FIXED_BASELINE_FLAG=0
RELEASES_SOURCE=""
RELEASES_FILE=""
RELEASES_API_URL=""
TAGS_API_URL=""
MINIMUM_ISOLATION_TAG=""
HISTORICAL_FIXTURE_TAGS=""
PRINT_SELECTION=0
SELECTION_MODE=""
SELECTION_SOURCE=""
SELECTION_OVERRIDES_PREV="null"
SELECTION_OVERRIDES_CURR="null"
SELECTION_OVERRIDES_OLDEST="null"
SUPPORT_WINDOW_JSON="null"
BASELINE_JSON="null"
SELECTOR_SCRIPT="$repo_root/scripts/compat-matrix-select.sh"
RELEASE_BASE_URL="https://github.com/theycallmeloki/sandman/releases/download"
FIXTURES_DIR="$repo_root/testdata/compatibility"
PLATFORM=""
CACHE_DIR=""
RESULTS_TARGET="$PWD/compat-matrix-results.json"
WORK_DIR_ARG=""
KEEP_WORK=0
PREPARE_ONLY=0
STARTUP_TIMEOUT=20
ACTIVE_JOB_IMAGE="alpine:latest"
OUTPUT_LIMIT=4096

while [ $# -gt 0 ]; do
  case "$1" in
    --scenario)
      [ $# -ge 2 ] || fail "--scenario needs a value"
      SCENARIO=$2; SCENARIO_FLAG_SET=1; shift 2 ;;
    --fixed-baseline)
      FIXED_BASELINE_FLAG=1; shift ;;
    --previous)
      [ $# -ge 2 ] || fail "--previous needs a value"
      PREV_TAG=$2; PREV_TAG_EXPLICIT=1; shift 2 ;;
    --current)
      [ $# -ge 2 ] || fail "--current needs a value"
      CURR_TAG=$2; CURR_TAG_EXPLICIT=1; shift 2 ;;
    --oldest-supported)
      [ $# -ge 2 ] || fail "--oldest-supported needs a value"
      OLDEST_SUPPORTED_TAG=$2; OLDEST_EXPLICIT=1; shift 2 ;;
    --source)
      [ $# -ge 2 ] || fail "--source needs a value"
      RELEASES_SOURCE=$2; shift 2 ;;
    --releases-file)
      [ $# -ge 2 ] || fail "--releases-file needs a value"
      RELEASES_FILE=$2; shift 2 ;;
    --releases-api-url)
      [ $# -ge 2 ] || fail "--releases-api-url needs a value"
      RELEASES_API_URL=$2; shift 2 ;;
    --tags-api-url)
      [ $# -ge 2 ] || fail "--tags-api-url needs a value"
      TAGS_API_URL=$2; shift 2 ;;
    --minimum-isolation-tag)
      [ $# -ge 2 ] || fail "--minimum-isolation-tag needs a value"
      MINIMUM_ISOLATION_TAG=$2; shift 2 ;;
    --historical-fixture-tags)
      [ $# -ge 2 ] || fail "--historical-fixture-tags needs a value"
      HISTORICAL_FIXTURE_TAGS=$2; shift 2 ;;
    --print-selection)
      PRINT_SELECTION=1; shift ;;
    --release-base-url)
      [ $# -ge 2 ] || fail "--release-base-url needs a value"
      RELEASE_BASE_URL=$2; shift 2 ;;
    --release-fixtures-dir)
      [ $# -ge 2 ] || fail "--release-fixtures-dir needs a value"
      FIXTURES_DIR=$2; shift 2 ;;
    --platform)
      [ $# -ge 2 ] || fail "--platform needs a value"
      PLATFORM=$2; shift 2 ;;
    --cache-dir)
      [ $# -ge 2 ] || fail "--cache-dir needs a value"
      CACHE_DIR=$2; shift 2 ;;
    --results)
      [ $# -ge 2 ] || fail "--results needs a value"
      RESULTS_TARGET=$2; shift 2 ;;
    --work-dir)
      [ $# -ge 2 ] || fail "--work-dir needs a value"
      WORK_DIR_ARG=$2; shift 2 ;;
    --keep-work) KEEP_WORK=1; shift ;;
    --prepare-only) PREPARE_ONLY=1; shift ;;
    --startup-timeout)
      [ $# -ge 2 ] || fail "--startup-timeout needs a value"
      STARTUP_TIMEOUT=$2; shift 2 ;;
    --active-job-image)
      [ $# -ge 2 ] || fail "--active-job-image needs a value"
      ACTIVE_JOB_IMAGE=$2; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) fail "unknown argument: $1 (try --help)" ;;
  esac
done

case "$STARTUP_TIMEOUT" in
  ''|*[!0-9]*) fail "--startup-timeout must be a positive integer" ;;
esac
[ "$STARTUP_TIMEOUT" -gt 0 ] || fail "--startup-timeout must be positive"

normalize_tag() {
  local t=$1
  case "$t" in
    v*) ;;
    *) t="v$t" ;;
  esac
  printf '%s' "$t"
}
validate_tag() {
  printf '%s' "$1" | grep -Eq '^v[0-9][0-9A-Za-z._-]*$' || fail "invalid release tag: $1"
}
[ "$PREV_TAG_EXPLICIT" -eq 1 ] && PREV_TAG=$(normalize_tag "$PREV_TAG")
[ "$CURR_TAG_EXPLICIT" -eq 1 ] && CURR_TAG=$(normalize_tag "$CURR_TAG")
[ "$OLDEST_EXPLICIT" -eq 1 ] && OLDEST_SUPPORTED_TAG=$(normalize_tag "$OLDEST_SUPPORTED_TAG")
[ "$PREV_TAG_EXPLICIT" -eq 1 ] && validate_tag "$PREV_TAG"
[ "$CURR_TAG_EXPLICIT" -eq 1 ] && validate_tag "$CURR_TAG"
[ "$OLDEST_EXPLICIT" -eq 1 ] && validate_tag "$OLDEST_SUPPORTED_TAG"
case "$SCENARIO" in
  ''|previous-release-to-current|oldest-supported-to-current|current-daemon-previous-worker|previous-daemon-current-worker|historical-backup-to-current|fixed-historical-regression-pair) ;;
  *) fail "invalid --scenario: $SCENARIO (try --help)" ;;
esac
if [ "$OLDEST_EXPLICIT" -eq 1 ] && [ "$SCENARIO_FLAG_SET" -eq 0 ] && [ "$FIXED_BASELINE_FLAG" -eq 0 ]; then
  fail "--oldest-supported requires --scenario"
fi
if [ "$FIXED_BASELINE_FLAG" -eq 1 ]; then
  if [ -n "$SCENARIO" ] && [ "$SCENARIO" != "fixed-historical-regression-pair" ]; then
    fail "--fixed-baseline conflicts with --scenario $SCENARIO"
  fi
  SCENARIO="fixed-historical-regression-pair"
fi
if [ -n "$RELEASES_SOURCE" ]; then
  case "$RELEASES_SOURCE" in
    releases|tags|metadata) ;;
    *) fail "invalid --source: $RELEASES_SOURCE (expected releases, tags, or metadata)" ;;
  esac
fi

RELEASE_BASE_URL=${RELEASE_BASE_URL%/}

if [ -z "$PLATFORM" ]; then
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case "$os" in
    linux|darwin) ;;
    *) fail "unsupported OS for release assets: $os" ;;
  esac
  arch=$(uname -m)
  case "$arch" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) fail "unsupported architecture for release assets: $arch" ;;
  esac
  PLATFORM="${os}-${arch}"
fi
printf '%s' "$PLATFORM" | grep -Eq '^[a-z0-9]+-[a-z0-9_]+$' || fail "invalid --platform: $PLATFORM"

# ---- release fixture helpers (offline selection + acquisition) ------------

fixture_expected_sha() { # file tag platform
  local f=$1 tag=$2 plat=$3
  [ -f "$f" ] || return 1
  grep -Eq '"format"[[:space:]]*:[[:space:]]*"sandman-release-fixture"' "$f" || return 1
  grep -Eq '"version"[[:space:]]*:[[:space:]]*1([[:space:]]*,|[[:space:]]*$)' "$f" || return 1
  grep -Eq "\"tag\"[[:space:]]*:[[:space:]]*\"${tag}\"" "$f" || return 1
  awk -v plat="$plat" '
    $0 ~ ("^[[:space:]]*\"" plat "\"[[:space:]]*:[[:space:]]*\\{") { inblock=1; next }
    inblock && /"sha256"[[:space:]]*:/ {
      if (match($0, /"[0-9a-f]{64}"/)) { print substr($0, RSTART+1, RLENGTH-2); exit }
    }
    inblock && /^[[:space:]]*}/ { inblock=0 }
  ' "$f"
}

fixture_version_number() {
  sed -n 's/.*"versionNumber"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$1" | head -n 1
}

# ---- scenario/release selection -------------------------------------------

json_opt_tag() { # explicit_flag value
  if [ "$1" -eq 1 ]; then printf '"%s"' "$2"; else printf 'null'; fi
}

emit_bash_selection_plan() { # scenario prev curr mode source baseline window overrides_prev overrides_curr overrides_oldest
  local scenario=$1 prev=$2 curr=$3 mode=$4 source=$5 baseline=$6 window=$7
  local op=$8 oc=$9 oo=${10}
  local groups='["previous-cli-current-daemon","current-cli-previous-daemon","previous-worker-current-daemon","current-worker-previous-daemon","mixed-fleet-rolling-upgrade","previous-state-backup-current-daemon","current-state-backup-previous-binary"]'
  printf '{\n'
  printf '  "format": "sandman-compat-selection",\n'
  printf '  "version": 1,\n'
  printf '  "status": "selected",\n'
  printf '  "scenario": "%s",\n' "$scenario"
  printf '  "selection": {\n'
  printf '    "mode": "%s",\n' "$mode"
  printf '    "source": "%s",\n' "$source"
  printf '    "overrides": {\n'
  printf '      "previous": %s,\n' "$op"
  printf '      "current": %s,\n' "$oc"
  printf '      "oldestSupported": %s\n' "$oo"
  printf '    }\n'
  printf '  },\n'
  printf '  "supportWindow": %s,\n' "$window"
  printf '  "baseline": %s,\n' "$baseline"
  printf '  "roles": {"previous": "%s", "current": "%s"},\n' "$prev" "$curr"
  printf '  "previous": "%s",\n' "$prev"
  printf '  "current": "%s",\n' "$curr"
  printf '  "caseGroups": %s,\n' "$groups"
  printf '  "requiredReleases": ["%s", "%s"],\n' "$prev" "$curr"
  printf '  "backupReleases": [],\n'
  printf '  "historicalFixtureReleases": [],\n'
  printf '  "limitations": []\n'
  printf '}\n'
}

SELECTION_OVERRIDES_PREV=$(json_opt_tag "$PREV_TAG_EXPLICIT" "$PREV_TAG")
SELECTION_OVERRIDES_CURR=$(json_opt_tag "$CURR_TAG_EXPLICIT" "$CURR_TAG")
SELECTION_OVERRIDES_OLDEST=$(json_opt_tag "$OLDEST_EXPLICIT" "$OLDEST_SUPPORTED_TAG")

USE_SELECTOR=1
if [ -z "$SCENARIO" ]; then
  if [ "$PREV_TAG_EXPLICIT" -eq 0 ] && [ "$CURR_TAG_EXPLICIT" -eq 0 ] && [ "$OLDEST_EXPLICIT" -eq 0 ]; then
    SCENARIO="fixed-historical-regression-pair"
    USE_SELECTOR=0
  elif [ "$PREV_TAG" = "v0.3.30" ] && [ "$CURR_TAG" = "v0.3.31" ] && [ "$OLDEST_EXPLICIT" -eq 0 ]; then
    SCENARIO="fixed-historical-regression-pair"
    USE_SELECTOR=0
  else
    SCENARIO="previous-release-to-current"
    USE_SELECTOR=0
  fi
elif [ "$SCENARIO" = "fixed-historical-regression-pair" ]; then
  USE_SELECTOR=0
fi

if [ "$USE_SELECTOR" -eq 0 ]; then
  if [ "$SCENARIO" = "fixed-historical-regression-pair" ]; then
    if [ "$PREV_TAG_EXPLICIT" -eq 1 ] && [ "$PREV_TAG" != "v0.3.30" ]; then
      fail "fixed-historical-regression-pair is pinned to v0.3.30 -> v0.3.31 and cannot be retargeted (--previous $PREV_TAG)"
    fi
    if [ "$CURR_TAG_EXPLICIT" -eq 1 ] && [ "$CURR_TAG" != "v0.3.31" ]; then
      fail "fixed-historical-regression-pair is pinned to v0.3.30 -> v0.3.31 and cannot be retargeted (--current $CURR_TAG)"
    fi
    if [ "$OLDEST_EXPLICIT" -eq 1 ]; then
      fail "fixed-historical-regression-pair does not accept --oldest-supported"
    fi
    PREV_TAG="v0.3.30"
    CURR_TAG="v0.3.31"
    SELECTION_MODE="fixed-baseline"
    SELECTION_SOURCE="fixed-baseline"
    BASELINE_JSON='"fixed-baseline-v0.3.30-v0.3.31"'
    SUPPORT_WINDOW_JSON="null"
    # Fixed baseline fixture checks are offline: the pinned pair must have
    # valid release fixtures for the selected platform, with no metadata
    # discovery or network access.
    for fixed_tag in "$PREV_TAG" "$CURR_TAG"; do
      fixed_fixture="$FIXTURES_DIR/release-${fixed_tag}.json"
      if [ ! -f "$fixed_fixture" ]; then
        fail "missing release fixture: $fixed_fixture (fixed baseline ${PREV_TAG} -> ${CURR_TAG})"
      fi
      fixed_version=$(fixture_version_number "$fixed_fixture")
      if [ -n "$fixed_version" ] && [ "$fixed_version" != "${fixed_tag#v}" ]; then
        fail "release fixture $fixed_fixture versionNumber=$fixed_version does not match tag $fixed_tag"
      fi
      fixed_sha=$(fixture_expected_sha "$fixed_fixture" "$fixed_tag" "$PLATFORM" || true)
      if [ -z "$fixed_sha" ]; then
        fail "release fixture $fixed_fixture has no valid sha256 for platform $PLATFORM (fixed baseline ${PREV_TAG} -> ${CURR_TAG})"
      fi
    done
  else
    # Legacy explicit --previous/--current override behavior (no metadata fetch).
    SELECTION_MODE="explicit-manual"
    SELECTION_SOURCE="explicit"
    BASELINE_JSON="null"
    SUPPORT_WINDOW_JSON="null"
  fi
  if [ "$PRINT_SELECTION" -eq 1 ]; then
    emit_bash_selection_plan "$SCENARIO" "$PREV_TAG" "$CURR_TAG" "$SELECTION_MODE" "$SELECTION_SOURCE" "$BASELINE_JSON" "$SUPPORT_WINDOW_JSON" "$SELECTION_OVERRIDES_PREV" "$SELECTION_OVERRIDES_CURR" "$SELECTION_OVERRIDES_OLDEST"
    exit 0
  fi
else
  command -v python3 >/dev/null 2>&1 || fail "python3 is required for dynamic release discovery and moving scenario selection"
  [ -x "$SELECTOR_SCRIPT" ] || fail "missing release selection script: $SELECTOR_SCRIPT"
  selector_args=(select --scenario "$SCENARIO" --platform "$PLATFORM" --fixtures-dir "$FIXTURES_DIR")
  [ -n "$RELEASES_SOURCE" ] && selector_args+=(--source "$RELEASES_SOURCE")
  [ -n "$RELEASES_FILE" ] && selector_args+=(--releases-file "$RELEASES_FILE")
  [ -n "$RELEASES_API_URL" ] && selector_args+=(--releases-api-url "$RELEASES_API_URL")
  [ -n "$TAGS_API_URL" ] && selector_args+=(--tags-api-url "$TAGS_API_URL")
  [ -n "$MINIMUM_ISOLATION_TAG" ] && selector_args+=(--minimum-isolation-tag "$MINIMUM_ISOLATION_TAG")
  [ -n "$HISTORICAL_FIXTURE_TAGS" ] && selector_args+=(--historical-fixture-tags "$HISTORICAL_FIXTURE_TAGS")
  [ "$PREV_TAG_EXPLICIT" -eq 1 ] && selector_args+=(--previous "$PREV_TAG")
  [ "$CURR_TAG_EXPLICIT" -eq 1 ] && selector_args+=(--current "$CURR_TAG")
  [ "$OLDEST_EXPLICIT" -eq 1 ] && selector_args+=(--oldest-supported "$OLDEST_SUPPORTED_TAG")
  sel_err=$(mktemp "${TMPDIR:-/tmp}/sandman-compat-select.XXXXXX")
  selection_out=""
  if ! selection_out=$("$SELECTOR_SCRIPT" "${selector_args[@]}" 2>"$sel_err"); then
    err_text=$(cat "$sel_err" 2>/dev/null || true)
    rm -f "$sel_err"
    [ -n "$err_text" ] || err_text="scenario selection failed"
    fail "$err_text"
  fi
  rm -f "$sel_err"
  if [ "$PRINT_SELECTION" -eq 1 ]; then
    printf '%s\n' "$selection_out"
    exit 0
  fi
  mapfile -t plan_lines < <(printf '%s' "$selection_out" | python3 -c '
import json, sys
p = json.load(sys.stdin)
def q(v):
    return json.dumps(v, separators=(",", ":"))
s = p.get("selection") or {}
o = s.get("overrides") or {}
for v in (p.get("scenario", ""), p.get("previous", ""), p.get("current", ""), s.get("mode", ""), s.get("source", "")):
    print(v)
for v in (o.get("previous"), o.get("current"), o.get("oldestSupported"), p.get("supportWindow"), p.get("baseline"), p.get("limitations", [])):
    print(q(v))
')
  [ "${#plan_lines[@]}" -ge 11 ] || fail "could not parse scenario selection plan"
  SCENARIO=${plan_lines[0]}
  PREV_TAG=${plan_lines[1]}
  CURR_TAG=${plan_lines[2]}
  SELECTION_MODE=${plan_lines[3]}
  SELECTION_SOURCE=${plan_lines[4]}
  SELECTION_OVERRIDES_PREV=${plan_lines[5]}
  SELECTION_OVERRIDES_CURR=${plan_lines[6]}
  SELECTION_OVERRIDES_OLDEST=${plan_lines[7]}
  SUPPORT_WINDOW_JSON=${plan_lines[8]}
  BASELINE_JSON=${plan_lines[9]}
  SELECTION_LIMITATIONS_JSON=${plan_lines[10]}
  log "scenario=${SCENARIO} selection=${SELECTION_MODE} source=${SELECTION_SOURCE} previous=${PREV_TAG} current=${CURR_TAG} supportWindow=${SUPPORT_WINDOW_JSON}"
  if [ -n "${SELECTION_LIMITATIONS_JSON:-}" ] && [ "$SELECTION_LIMITATIONS_JSON" != "[]" ]; then
    log "selection limitations: ${SELECTION_LIMITATIONS_JSON}"
  fi
fi

validate_tag "$PREV_TAG"
validate_tag "$CURR_TAG"
[ "$PREV_TAG" != "$CURR_TAG" ] || fail "--previous and --current must be different release tags"

for tool in curl awk sed grep tr wc; do
  command -v "$tool" >/dev/null 2>&1 || fail "required command not found: $tool"
done
if command -v sha256sum >/dev/null 2>&1; then
  sha256_file() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
  sha256_file() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  fail "sha256sum or shasum is required"
fi

# ---- isolated workspace ---------------------------------------------------

AUTO_WORK=0
if [ -n "$WORK_DIR_ARG" ]; then
  if [ -e "$WORK_DIR_ARG" ] && [ -n "$(ls -A "$WORK_DIR_ARG" 2>/dev/null || true)" ]; then
    fail "--work-dir must be new or empty: $WORK_DIR_ARG"
  fi
  mkdir -p "$WORK_DIR_ARG"
  chmod 700 "$WORK_DIR_ARG" 2>/dev/null || true
  WORK=$(cd "$WORK_DIR_ARG" && pwd)
  KEEP_WORK=1
else
  WORK=$(mktemp -d "${TMPDIR:-/tmp}/sandman-compat.XXXXXX")
  chmod 700 "$WORK" 2>/dev/null || true
  AUTO_WORK=1
fi
mkdir -p "$WORK/results/assets" "$WORK/results/daemons" "$WORK/results/workers" "$WORK/results/cases" "$WORK/cases" "$WORK/backups" "$WORK/logs" "$WORK/state" "$WORK/home" "$WORK/tmp"

DAEMON_PIDS=()
DAEMON_FILES=()
WORKER_PIDS=()
WORKER_FILES=()
ASSET_FILES=()
CASE_FILES=()
ASSET_INDEX=0
DAEMON_INDEX=0
WORKER_INDEX=0
CASE_INDEX=0
CASE_COUNT=0
COUNT_PASS=0
COUNT_FAIL=0
COUNT_UNSUPPORTED=0
COUNT_MISMATCH=0
RESULTS_WRITTEN=0
LIFECYCLE_ERROR=""
ACTIVE_JOBS_AVAILABLE=0
ACTIVE_JOBS_REASON=""
declare -A DAEMON_PID_BY_INSTANCE=()
declare -A DAEMON_PORT_BY_INSTANCE=()
declare -A DAEMON_ADDR_BY_INSTANCE=()
declare -A DAEMON_LOG_BY_INSTANCE=()
declare -A WORKER_PID_BY_INSTANCE=()
declare -A WORKER_PORT_BY_INSTANCE=()
declare -A WORKER_ADDR_BY_INSTANCE=()
declare -A WORKER_LOG_BY_INSTANCE=()
declare -A WORKER_DAEMON_BY_INSTANCE=()
declare -A WORKER_HOSTNAME_BY_INSTANCE=()
declare -A WORKER_TAG_BY_INSTANCE=()
declare -A WORKER_BIN_BY_INSTANCE=()
declare -A CASE_METRICS=()
CASE_METRIC_KEYS=()

cleanup() {
  set +e
  local pid
  if [ "${#WORKER_PIDS[@]}" -gt 0 ]; then
    for pid in "${WORKER_PIDS[@]}"; do
      [ -n "$pid" ] || continue
      kill -TERM "$pid" 2>/dev/null
    done
    for pid in "${WORKER_PIDS[@]}"; do
      [ -n "$pid" ] || continue
      wait "$pid" 2>/dev/null
    done
  fi
  if [ "${#DAEMON_PIDS[@]}" -gt 0 ]; then
    for pid in "${DAEMON_PIDS[@]}"; do
      [ -n "$pid" ] || continue
      kill -TERM "$pid" 2>/dev/null
    done
    for pid in "${DAEMON_PIDS[@]}"; do
      [ -n "$pid" ] || continue
      wait "$pid" 2>/dev/null
    done
  fi
  if [ "$AUTO_WORK" -eq 1 ] && [ "$KEEP_WORK" -eq 0 ] && [ -n "${WORK:-}" ]; then
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

# ---- JSON/escaping helpers ------------------------------------------------

# Escapes stdin as the interior of a JSON string (no surrounding quotes).
json_escape_text() {
  LC_ALL=C awk '
    BEGIN { ORS=""; first=1 }
    {
      if (!first) printf "\\n"
      first=0
      gsub(/\\/, "\\\\\\\\")
      gsub(/"/, "\\\"")
      gsub(/\t/, "\\t")
      gsub(/\r/, "")
      gsub(/[[:cntrl:]]/, " ")
      print
    }
  '
}

json_escape() {
  printf '%s' "$1" | LC_ALL=C tr -cd '\11\12\15\40-\176' | json_escape_text
}

json_bool() { if [ "$1" -eq 1 ]; then printf 'true'; else printf 'false'; fi; }

emit_json_array() {
  local first=1 f
  if [ $# -gt 0 ]; then
    for f in "$@"; do
      [ -f "$f" ] || continue
      if [ "$first" -eq 1 ]; then first=0; else printf ',\n'; fi
      cat "$f"
    done
  fi
}

# ---- release fixtures/download/verify ------------------------------------

record_asset() {
  # role tag asset url checksum_url cache_hit downloaded checksum_sha fixture_sha
  # computed checksum_ok fixture_ok status error
  local role=$1 tag=$2 asset=$3 url=$4 checksum_url=$5 cache_hit=$6 downloaded=$7
  local checksum_sha=$8 fixture_sha=$9 computed=${10} checksum_ok=${11} fixture_ok=${12} status=${13} err=${14}
  local frag
  frag="$WORK/results/assets/$(printf '%03d' "$ASSET_INDEX")-${role}.json"
  ASSET_INDEX=$((ASSET_INDEX + 1))
  {
    printf '{"role":"%s","tag":"%s","asset":"%s","url":"%s","checksumUrl":"%s","cacheHit":%s,"downloaded":%s,"sha256":"%s","checksumSha256":"%s","fixtureSha256":"%s","computedSha256":"%s","checksumVerified":%s,"fixtureVerified":%s,"status":"%s"' \
      "$role" "$tag" "$asset" "$(json_escape "$url")" "$(json_escape "$checksum_url")" \
      "$cache_hit" "$downloaded" "$checksum_sha" "$fixture_sha" "$(json_escape "$fixture_sha")" "$computed" \
      "$checksum_ok" "$fixture_ok" "$status"
    if [ -n "$err" ]; then
      printf ',"error":"%s"' "$(json_escape "$err")"
    fi
    printf '}\n'
  } > "$frag"
  ASSET_FILES+=("$frag")
}

fail_lifecycle() {
  local msg=$1
  LIFECYCLE_ERROR=$msg
  log "ERROR: $msg"
  write_results "fail" "$msg" || true
  exit 1
}

download_file() { # url dest stderr_file
  local url=$1 dest=$2 errfile=$3
  local timeout=${DOWNLOAD_TIMEOUT_SECONDS:-300}
  curl -fsSL --retry 3 --retry-delay 1 --connect-timeout 20 --max-time "$timeout" -o "$dest" "$url" 2>"$errfile"
}

acquire_release() { # role tag -> sets PREV_BIN/CURR_BIN
  local role=$1 tag=$2 version=${2#v}
  local fixture="$FIXTURES_DIR/release-${tag}.json"
  local asset="sandman-${PLATFORM}"
  local checksum_asset="${asset}.sha256"
  local url="${RELEASE_BASE_URL}/${tag}/${asset}"
  local checksum_url="${RELEASE_BASE_URL}/${tag}/${checksum_asset}"
  local fixture_sha="" fixture_error="" fixture_version=""
  if [ -f "$fixture" ]; then
    fixture_version=$(fixture_version_number "$fixture")
    fixture_sha=$(fixture_expected_sha "$fixture" "$tag" "$PLATFORM" || true)
    if [ -n "$fixture_version" ] && [ "$fixture_version" != "$version" ]; then
      fixture_error="fixture $fixture versionNumber=$fixture_version does not match tag $tag"
    elif [ -z "$fixture_sha" ]; then
      fixture_error="fixture $fixture has no valid sha256 for platform $PLATFORM"
    fi
  else
    fixture_error="missing release fixture: $fixture"
  fi
  if [ -n "$fixture_error" ]; then
    record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" false false "" "$fixture_sha" "" false false "fail" "$fixture_error"
    fail_lifecycle "$fixture_error"
  fi

  local asset_dir
  if [ -n "$CACHE_DIR" ]; then
    asset_dir="${CACHE_DIR}/${tag}"
  else
    asset_dir="${WORK}/assets/${tag}"
  fi
  mkdir -p "$asset_dir"
  local dest="${asset_dir}/${asset}"
  local chk="${asset_dir}/${checksum_asset}"
  local cache_hit=false downloaded=false

  if [ -f "$dest" ] && [ -f "$chk" ]; then
    cache_hit=true
    log "${role} ${tag}: using cached ${asset} (reverifying)"
  else
    downloaded=true
    log "${role} ${tag}: downloading ${asset}"
    local tmp="${dest}.tmp.$$" tmperr="${WORK}/logs/download-${role}.err"
    if ! download_file "$url" "$tmp" "$tmperr"; then
      local derr
      derr=$(cat "$tmperr" 2>/dev/null || true)
      rm -f "$tmp"
      record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "" "$fixture_sha" "" false false "fail" "download failed: $derr"
      fail_lifecycle "download failed for ${tag}/${asset}: $derr"
    fi
    mv "$tmp" "$dest"
    local chktmp="${chk}.tmp.$$"
    if ! download_file "$checksum_url" "$chktmp" "$tmperr"; then
      local cerr
      cerr=$(cat "$tmperr" 2>/dev/null || true)
      rm -f "$chktmp"
      record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "" "$fixture_sha" "" false false "fail" "checksum download failed: $cerr"
      fail_lifecycle "checksum download failed for ${tag}/${checksum_asset}: $cerr"
    fi
    mv "$chktmp" "$chk"
  fi

  local checksum_sha="" checksum_label=""
  read -r checksum_sha checksum_label < "$chk" || true
  local computed
  computed=$(sha256_file "$dest")
  local checksum_ok=false fixture_ok=false error=""

  case "$checksum_sha" in
    *[!0-9a-f]*) error="malformed checksum file ${chk}: expected lowercase 64-hex sha256" ;;
  esac
  if [ -z "$error" ] && [ "${#checksum_sha}" -ne 64 ]; then
    error="malformed checksum file ${chk}: expected 64-hex sha256"
  fi
  if [ -z "$error" ]; then
    checksum_label=${checksum_label#\*}
    checksum_label=${checksum_label##*/}
    if [ "$checksum_label" != "$asset" ]; then
      error="checksum file labels '${checksum_label}', want '${asset}'"
    elif [ "$computed" != "$checksum_sha" ]; then
      error="sha256 mismatch for ${asset}: computed ${computed}, checksum file ${checksum_sha}"
    else
      checksum_ok=true
    fi
  fi
  if [ -z "$error" ]; then
    if [ "$computed" != "$fixture_sha" ]; then
      error="sha256 mismatch for ${asset}: computed ${computed}, pinned fixture ${fixture_sha}"
    else
      fixture_ok=true
    fi
  fi
  if [ -n "$error" ]; then
    record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "$checksum_sha" "$fixture_sha" "$computed" "$checksum_ok" "$fixture_ok" "fail" "$error"
    fail_lifecycle "$error"
  fi
  chmod +x "$dest" 2>/dev/null || fail_lifecycle "failed to mark ${dest} executable"

  record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "$checksum_sha" "$fixture_sha" "$computed" "$checksum_ok" "$fixture_ok" "pass" ""
  log "${role} ${tag}: verified ${asset} (${computed})"
  if [ "$role" = "previous" ]; then PREV_BIN=$dest; else CURR_BIN=$dest; fi
}

# ---- daemon lifecycle -----------------------------------------------------

pick_free_port() {
  local p=""
  if command -v python3 >/dev/null 2>&1; then
    p=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()' 2>/dev/null || true)
  elif command -v perl >/dev/null 2>&1; then
    p=$(perl -MSocket -e 'socket(S,AF_INET,SOCK_STREAM,0); bind(S,sockaddr_in(0,inet_aton("127.0.0.1"))); print sockport(S); close(S);' 2>/dev/null || true)
  fi
  if [ -z "$p" ]; then
    local i
    for i in $(seq 1 50); do
      p=$((20000 + (RANDOM % 30000)))
      if ! (exec 3<>"/dev/tcp/127.0.0.1/${p}") 2>/dev/null; then
        break
      fi
      p=""
    done
  fi
  [ -n "$p" ] || return 1
  printf '%s' "$p"
}

USED_PORTS=()
port_in_use_list() {
  local candidate=$1 u
  for u in "${USED_PORTS[@]:-}"; do [ -n "$u" ] && [ "$u" = "$candidate" ] && return 0; done
  return 1
}

record_daemon() {
  # role tag binary state_dir port version_observed status error log_file
  local role=$1 tag=$2 binary=$3 state_dir=$4 port=$5 version_observed=$6 status=$7 err=$8 log_file=$9
  local frag
  frag="$WORK/results/daemons/$(printf '%03d' "$DAEMON_INDEX")-${role}.json"
  DAEMON_INDEX=$((DAEMON_INDEX + 1))
  {
    printf '{"role":"%s","tag":"%s","binary":"%s","stateDir":"%s","host":"127.0.0.1","port":%s,"args":"daemon -state %s -port %s -bind 127.0.0.1 -no-mdns -runner process -name compat-%s -job-retention 0 -job-view-retention 0","versionObserved":"%s","status":"%s","log":"%s"' \
      "$role" "$tag" "$(json_escape "$binary")" "$(json_escape "$state_dir")" "$port" \
      "$(json_escape "$state_dir")" "$port" "$role" "$version_observed" "$status" "$(json_escape "$log_file")"
    if [ -n "$err" ]; then
      printf ',"error":"%s"' "$(json_escape "$err")"
    fi
    if [ -f "$log_file" ]; then
      local tail_text
      tail_text=$(tail -c 2048 "$log_file" 2>/dev/null || true)
      printf ',"logTail":"%s"' "$(json_escape "$tail_text")"
    fi
    printf '}\n'
  } > "$frag"
  DAEMON_FILES+=("$frag")
}

allocate_port() {
  local port="" attempt
  for attempt in $(seq 1 20); do
    port=$(pick_free_port || true)
    [ -n "$port" ] || break
    if ! port_in_use_list "$port"; then break; fi
    port=""
  done
  [ -n "$port" ] || return 1
  USED_PORTS+=("$port")
  printf '%s' "$port"
}

start_daemon_instance() { # instance tag binary expected_version state_dir
  local instance=$1 tag=$2 binary=$3 expected_version=$4 state=$5
  local log_file="$WORK/logs/${instance}-daemon.log"
  mkdir -p "$state"
  local port
  port=$(allocate_port) || fail_lifecycle "could not allocate a free loopback port for $instance daemon"

  local name="compat-${instance}"
  local home="$WORK/home/$instance" tmpdir="$WORK/tmp/$instance"
  mkdir -p "$home" "$tmpdir"
  env \
    -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_AUTH_PASSWORD_FILE \
    -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC \
    HOME="$home" TMPDIR="$tmpdir" \
    "$binary" daemon -state "$state" -port "$port" -bind 127.0.0.1 -no-mdns -runner process \
    -name "$name" -job-retention 0 -job-view-retention 0 >"$log_file" 2>&1 &
  local pid=$!
  DAEMON_PIDS+=("$pid")
  DAEMON_PID_BY_INSTANCE[$instance]=$pid
  DAEMON_PORT_BY_INSTANCE[$instance]=$port
  DAEMON_ADDR_BY_INSTANCE[$instance]="127.0.0.1:${port}"
  DAEMON_LOG_BY_INSTANCE[$instance]=$log_file

  local ready=0 body="" version_observed="" i
  local checks=$((STARTUP_TIMEOUT * 10))
  for i in $(seq 1 "$checks"); do
    if body=$(curl -fsS --max-time 1 "http://127.0.0.1:${port}/api/v1/version" 2>/dev/null); then
      ready=1
      break
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      break
    fi
    sleep 0.1
  done
  if [ "$ready" -ne 1 ]; then
    local err="daemon ${instance} failed to become ready on 127.0.0.1:${port} within ${STARTUP_TIMEOUT}s"
    record_daemon "$instance" "$tag" "$binary" "$state" "$port" "" "fail" "$err" "$log_file"
    fail_lifecycle "$err (see daemon log ${log_file})"
  fi
  version_observed=$(printf '%s' "$body" | sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
  if [ "$version_observed" != "$expected_version" ]; then
    local verr="daemon ${instance} reported version '${version_observed}', expected '${expected_version}'"
    record_daemon "$instance" "$tag" "$binary" "$state" "$port" "$version_observed" "fail" "$verr" "$log_file"
    fail_lifecycle "$verr"
  fi
  record_daemon "$instance" "$tag" "$binary" "$state" "$port" "$version_observed" "pass" "" "$log_file"
  log "${instance} daemon ${tag} ready on 127.0.0.1:${port} (version ${version_observed})"
}

start_daemon() { # role tag binary expected_version
  local role=$1 tag=$2 binary=$3 expected_version=$4
  start_daemon_instance "$role" "$tag" "$binary" "$expected_version" "$WORK/state/$role"
  if [ "$role" = "previous" ]; then
    PREV_PORT=${DAEMON_PORT_BY_INSTANCE[$role]}
    PREV_ADDR=${DAEMON_ADDR_BY_INSTANCE[$role]}
  else
    CURR_PORT=${DAEMON_PORT_BY_INSTANCE[$role]}
    CURR_ADDR=${DAEMON_ADDR_BY_INSTANCE[$role]}
  fi
}

stop_daemon_instance() { # instance
  local instance=$1 pid="${DAEMON_PID_BY_INSTANCE[$1]:-}"
  [ -n "$pid" ] || return 0
  kill -TERM "$pid" 2>/dev/null || true
  local i
  for i in $(seq 1 200); do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    sleep 0.1
  done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid" 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || true
  unset "DAEMON_PID_BY_INSTANCE[$instance]"
}

# ---- case/result helpers --------------------------------------------------

case_begin() { # id bead dimension from to expected detail
  CASE_ID=$1
  CASE_BEAD=$2
  CASE_DIM=$3
  CASE_FROM=$4
  CASE_TO=$5
  CASE_EXPECTED=$6
  CASE_DESC=$7
  CASE_DIR="$WORK/cases/$CASE_ID"
  mkdir -p "$CASE_DIR"
  CASE_STEPS=()
  CASE_STEP_CMDS=()
  CASE_METRICS=()
  CASE_METRIC_KEYS=()
  CASE_STEP_N=0
  STEP_RC=0
  LAST_OUT=""
  LAST_ERR=""
  LAST_CMD=""
}

case_metric() { # key value
  local key=$1 value=$2
  case "$value" in
    ''|*[!0-9]*) return 1 ;;
  esac
  if [ -z "${CASE_METRICS[$key]:-}" ]; then
    CASE_METRIC_KEYS+=("$key")
  fi
  CASE_METRICS[$key]=$value
}

now_ms() {
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import time; print(int(time.time()*1000))'
  elif command -v perl >/dev/null 2>&1; then
    perl -MTime::HiRes=time -e 'printf "%d\n", time()*1000'
  else
    echo $(( $(date +%s) * 1000 ))
  fi
}

case_step() {
  CASE_STEP_N=$((CASE_STEP_N + 1))
  local prefix="$CASE_DIR/step-${CASE_STEP_N}"
  local cmd_string
  cmd_string=$(printf '%q ' "$@")
  printf '%s' "${cmd_string% }" > "${prefix}.command"
  CASE_STEPS+=("$prefix")
  local rc=0
  "$@" >"${prefix}.stdout" 2>"${prefix}.stderr" || rc=$?
  printf '%s' "$rc" > "${prefix}.rc"
  STEP_RC=$rc
  LAST_OUT="${prefix}.stdout"
  LAST_ERR="${prefix}.stderr"
  LAST_CMD="${cmd_string% }"
  return 0
}

clean_cli_env() {
  env \
    -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_AUTH_PASSWORD_FILE \
    -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC \
    "$@"
}

# ---- worker lifecycle / host helpers --------------------------------------

record_worker() {
  # instance daemon_instance tag binary control hostname port labels version status error log_file
  local instance=$1 daemon_instance=$2 tag=$3 binary=$4 control=$5 hostname=$6 port=$7 labels=$8 version=$9 status=${10} err=${11} log_file=${12}
  local frag
  frag="$WORK/results/workers/$(printf '%03d' "$WORKER_INDEX")-${instance}.json"
  WORKER_INDEX=$((WORKER_INDEX + 1))
  {
    printf '{"role":"%s","daemon":"%s","tag":"%s","binary":"%s","control":"%s","name":"%s","host":"127.0.0.1","port":%s,"labels":"%s","args":"worker -name %s -control %s -port %s -advertise 127.0.0.1:%s -shutdown-grace 3s -label %s","versionObserved":"%s","status":"%s","log":"%s"' \
      "$instance" "$daemon_instance" "$tag" "$(json_escape "$binary")" "$(json_escape "$control")" "$hostname" "$port" "$(json_escape "$labels")" \
      "$hostname" "$(json_escape "$control")" "$port" "$port" "$(json_escape "$labels")" "$(json_escape "$version")" "$status" "$(json_escape "$log_file")"
    if [ -n "$err" ]; then
      printf ',"error":"%s"' "$(json_escape "$err")"
    fi
    if [ -f "$log_file" ]; then
      local tail_text
      tail_text=$(tail -c 2048 "$log_file" 2>/dev/null || true)
      printf ',"logTail":"%s"' "$(json_escape "$tail_text")"
    fi
    printf '}\n'
  } > "$frag"
  WORKER_FILES+=("$frag")
}

start_worker_instance() { # instance daemon_instance daemon_addr tag binary hostname labels_csv
  local instance=$1 daemon_instance=$2 daemon_addr=$3 tag=$4 binary=$5 hostname=$6 labels_csv=$7
  local port
  port=$(allocate_port) || fail_lifecycle "could not allocate a free loopback port for $instance worker"
  local log_file="$WORK/logs/${instance}-worker.log"
  local home="$WORK/home/$instance" tmpdir="$WORK/tmp/$instance"
  mkdir -p "$home" "$tmpdir"
  local -a label_args=()
  local IFS=','
  local l
  for l in $labels_csv; do
    [ -n "$l" ] && label_args+=("-label" "$l")
  done
  unset IFS
  env \
    -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_AUTH_PASSWORD_FILE \
    -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC \
    HOME="$home" TMPDIR="$tmpdir" \
    "$binary" worker -name "$hostname" -control "http://${daemon_addr}" -port "$port" -advertise "127.0.0.1:${port}" \
    -shutdown-grace 3s "${label_args[@]}" >"$log_file" 2>&1 &
  local pid=$!
  WORKER_PIDS+=("$pid")
  WORKER_PID_BY_INSTANCE[$instance]=$pid
  WORKER_PORT_BY_INSTANCE[$instance]=$port
  WORKER_ADDR_BY_INSTANCE[$instance]="127.0.0.1:${port}"
  WORKER_LOG_BY_INSTANCE[$instance]=$log_file
  WORKER_DAEMON_BY_INSTANCE[$instance]=$daemon_instance
  WORKER_HOSTNAME_BY_INSTANCE[$instance]=$hostname
  WORKER_TAG_BY_INSTANCE[$instance]=$tag
  WORKER_BIN_BY_INSTANCE[$instance]=$binary
  WORKER_LABELS_BY_INSTANCE[$instance]=$labels_csv
}

start_worker_if_missing() { # instance daemon_instance daemon_addr tag binary hostname labels_csv
  local instance=$1
  if [ -n "${WORKER_PID_BY_INSTANCE[$instance]:-}" ]; then return 0; fi
  start_worker_instance "$@"
}

stop_worker_instance() { # instance [grace_seconds]
  local instance=$1 grace=${2:-15} pid="${WORKER_PID_BY_INSTANCE[$1]:-}"
  [ -n "$pid" ] || return 0
  kill -TERM "$pid" 2>/dev/null || true
  local i checks=$((grace * 10))
  for i in $(seq 1 "$checks"); do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    sleep 0.1
  done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid" 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || true
  unset "WORKER_PID_BY_INSTANCE[$instance]"
}

host_list_json() { # daemon_addr
  curl -fsS --max-time 2 "http://$1/api/v1/hosts" 2>/dev/null || true
}

host_registered() { # daemon_addr hostname
  local body
  body=$(host_list_json "$1")
  printf '%s' "$body" | grep -Eq "\"name\"[[:space:]]*:[[:space:]]*\"$2\""
}

wait_for_host_registered() { # daemon_addr hostname [timeout]
  local addr=$1 name=$2 timeout=${3:-$STARTUP_TIMEOUT} i
  local checks=$((timeout * 10))
  for i in $(seq 1 "$checks"); do
    if host_registered "$addr" "$name"; then return 0; fi
    sleep 0.1
  done
  return 1
}

wait_for_host_gone() { # daemon_addr hostname [timeout]
  local addr=$1 name=$2 timeout=${3:-$STARTUP_TIMEOUT} i
  local checks=$((timeout * 10))
  for i in $(seq 1 "$checks"); do
    if ! host_registered "$addr" "$name"; then return 0; fi
    sleep 0.1
  done
  return 1
}

declare -A WORKER_RECORDED=()

worker_record_started() { # instance version status err
  local instance=$1 version=$2 status=$3 err=$4
  if [ -n "${WORKER_RECORDED[$instance]:-}" ]; then return 0; fi
  WORKER_RECORDED[$instance]=1
  local daemon_instance=${WORKER_DAEMON_BY_INSTANCE[$instance]}
  record_worker "$instance" "$daemon_instance" "${WORKER_TAG_BY_INSTANCE[$instance]}" "${WORKER_BIN_BY_INSTANCE[$instance]}" \
    "${DAEMON_ADDR_BY_INSTANCE[$daemon_instance]:-}" "${WORKER_HOSTNAME_BY_INSTANCE[$instance]}" "${WORKER_PORT_BY_INSTANCE[$instance]}" \
    "${WORKER_LABELS_BY_INSTANCE[$instance]:-}" "$version" "$status" "$err" "${WORKER_LOG_BY_INSTANCE[$instance]}"
}

declare -A WORKER_LABELS_BY_INSTANCE=()

http_request_step() { # method url [body] (adds status line to captured stdout)
  local method=$1 url=$2 body=${3:-}
  if [ -n "$body" ]; then
    case_step curl -sS --max-time 10 -X "$method" -H 'Content-Type: application/json' -d "$body" -w '\nHTTP_STATUS:%{http_code}\n' "$url"
  else
    case_step curl -sS --max-time 10 -X "$method" -w '\nHTTP_STATUS:%{http_code}\n' "$url"
  fi
}

http_status() { # output file
  sed -n 's/^HTTP_STATUS:\([0-9][0-9]*\)$/\1/p' "$1" | tail -n 1
}


active_job_precondition() {
  if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then
    printf 'active job execution available: docker image %s is present locally\n' "$ACTIVE_JOB_IMAGE"
    return 0
  fi
  printf 'active job execution unavailable: %s\n' "$ACTIVE_JOBS_REASON"
  return 1
}

host_drain_inflight() { # daemon_addr hostname -> inFlight:leaseCount
  local addr=$1 name=$2
  if command -v python3 >/dev/null 2>&1; then
    curl -fsS --max-time 5 "http://${addr}/api/v1/hosts/drain" 2>/dev/null | python3 -c '
import json, sys
name = sys.argv[1]
try:
    doc = json.load(sys.stdin)
except Exception:
    sys.exit(1)
for h in doc.get("hosts", []):
    if h.get("name") == name:
        print("%s:%s" % (h.get("inFlight", 0), h.get("leaseCount", 0)))
        raise SystemExit(0)
sys.exit(1)
' "$name"
  else
    local body
    body=$(curl -fsS --max-time 5 "http://${addr}/api/v1/hosts/drain" 2>/dev/null || true)
    printf '%s' "$body" | grep -A20 "\"name\"[[:space:]]*:[[:space:]]*\"${name}\"" \
      | sed -n 's/.*"inFlight"[[:space:]]*:[[:space:]]*\([0-9]*\).*"leaseCount"[[:space:]]*:[[:space:]]*\([0-9]*\).*/\1:\2/p' | head -n 1
  fi
}

wait_for_host_lease() { # daemon_addr hostname [timeout]
  local addr=$1 name=$2 timeout=${3:-$STARTUP_TIMEOUT} i val
  local checks=$((timeout * 10))
  for i in $(seq 1 "$checks"); do
    val=$(host_drain_inflight "$addr" "$name" || true)
    case "$val" in
      ''|0:0) ;;
      *) return 0 ;;
    esac
    sleep 0.1
  done
  return 1
}

bump_metadata_family_version() { # file family version
  local file=$1 family=$2 version=$3
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$file" "$family" "$version" <<'PYEOF'
import json, sys
path, family, version = sys.argv[1], sys.argv[2], int(sys.argv[3])
doc = json.load(open(path))
doc.setdefault("families", {}).setdefault(family, {})["version"] = version
with open(path, "w") as f:
    json.dump(doc, f, indent=2, sort_keys=True)
    f.write("\n")
PYEOF
  else
    awk -v fam="$family" -v ver="$version" '
      $0 ~ "\"" fam "\"[[:space:]]*:" { infam=1 }
      infam && /"version"[[:space:]]*:/ { gsub(/"version"[[:space:]]*:[[:space:]]*[0-9]+/, "\"version\": " ver); infam=0 }
      { print }
    ' "$file" > "$file.tmp" && mv "$file.tmp" "$file"
  fi
}
run_bounded() { # seconds command...
  local secs=$1
  shift
  if command -v timeout >/dev/null 2>&1; then
    timeout "$secs" "$@"
  elif command -v gtimeout >/dev/null 2>&1; then
    gtimeout "$secs" "$@"
  else
    "$@"
  fi
}

detect_active_jobs() {
  if ! command -v docker >/dev/null 2>&1; then
    ACTIVE_JOBS_REASON="docker CLI is not available on PATH"
    return 0
  fi
  if ! docker image inspect "$ACTIVE_JOB_IMAGE" >/dev/null 2>&1; then
    ACTIVE_JOBS_REASON="Docker image ${ACTIVE_JOB_IMAGE} is not available locally"
    return 0
  fi
  ACTIVE_JOBS_AVAILABLE=1
  ACTIVE_JOBS_REASON=""
}

json_get_host_field() { # daemon_addr hostname field (uses python3 when present)
  local addr=$1 name=$2 field=$3
  if command -v python3 >/dev/null 2>&1; then
    curl -fsS --max-time 5 "http://${addr}/api/v1/hosts" 2>/dev/null | python3 -c '
import json,sys
name, field = sys.argv[1], sys.argv[2]
try:
    hosts = json.load(sys.stdin)
except Exception:
    sys.exit(1)
for h in hosts:
    if h.get("name") == name:
        v = h.get(field, "")
        if isinstance(v, bool):
            print("true" if v else "false")
        elif v is None:
            print("")
        elif isinstance(v, list):
            print(",".join(str(x) for x in v))
        else:
            print(v)
        raise SystemExit(0)
sys.exit(1)
' "$name" "$field"
  else
    host_list_json "$addr" | sed -n "s/.*\"name\"[[:space:]]*:[[:space:]]*\"${name}\".*//p" >/dev/null
    return 1
  fi
}

jobs_json_to_tsv() {
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import json, sys
try:
    jobs = json.load(sys.stdin)
except Exception:
    sys.exit(0)
for j in jobs if isinstance(jobs, list) else []:
    print("%s\t%s\t%s" % (j.get("id", ""), j.get("pipeline", ""), j.get("state", "")))
'
  else
    awk '
      /^  \{[[:space:]]*$/ { id=""; pipeline=""; state=""; inobj=1; next }
      inobj && /"id"[[:space:]]*:/ && id=="" { line=$0; sub(/^[^:]*:[[:space:]]*"/, "", line); sub(/".*$/, "", line); id=line; next }
      inobj && /"pipeline"[[:space:]]*:/ && pipeline=="" { line=$0; sub(/^[^:]*:[[:space:]]*"/, "", line); sub(/".*$/, "", line); pipeline=line; next }
      inobj && /"state"[[:space:]]*:/ && state=="" { line=$0; sub(/^[^:]*:[[:space:]]*"/, "", line); sub(/".*$/, "", line); state=line; next }
      inobj && /^  \}[,]?[[:space:]]*$/ { print id "\t" pipeline "\t" state; inobj=0 }
    '
  fi
}

job_json_state() { # json_file
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import json, sys
try:
    doc = json.load(open(sys.argv[1]))
except Exception:
    raise SystemExit(1)
print(doc.get("state", ""))
' "$1"
  else
    sed -n 's/.*"state"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$1" | head -n 1
  fi
}

wait_for_pipeline_job_state() { # daemon_addr pipeline states_csv [timeout]
  local addr=$1 pipeline=$2 states_csv=$3 timeout=${4:-$STARTUP_TIMEOUT}
  local i checks=$((timeout * 5)) body line jid state
  for i in $(seq 1 "$checks"); do
    body=$(curl -fsS --max-time 2 "http://${addr}/api/v1/jobs" 2>/dev/null || true)
    while IFS=$'\t' read -r jid pipeline_found state; do
      [ "$pipeline_found" = "$pipeline" ] || continue
      case ",${states_csv}," in
        *",${state},"*)
          printf '%s' "$jid"
          return 0
          ;;
      esac
    done <<< "$(printf '%s' "$body" | jobs_json_to_tsv)"
    sleep 0.2
  done
  return 1
}

wait_for_job_state() { # daemon_addr job_id states_csv [timeout]
  local addr=$1 jid=$2 states_csv=$3 timeout=${4:-$STARTUP_TIMEOUT}
  local i checks=$((timeout * 5)) state tmp
  tmp="$WORK/tmp/job-state-${jid}.json"
  for i in $(seq 1 "$checks"); do
    if curl -fsS --max-time 2 "http://${addr}/api/v1/jobs/${jid}" >"$tmp" 2>/dev/null; then
      state=$(job_json_state "$tmp" || true)
      case ",${states_csv}," in
        *",${state},"*)
          printf '%s' "$state"
          return 0
          ;;
      esac
    fi
    sleep 0.2
  done
  return 1
}


wait_for_pipeline_job_state_excluding() { # daemon_addr pipeline excluded_id states_csv [timeout]
  local addr=$1 pipeline=$2 excluded=$3 states_csv=$4 timeout=${5:-$STARTUP_TIMEOUT}
  local i checks=$((timeout * 5)) body jid pipeline_found state
  for i in $(seq 1 "$checks"); do
    body=$(curl -fsS --max-time 2 "http://${addr}/api/v1/jobs" 2>/dev/null || true)
    while IFS=$'\t' read -r jid pipeline_found state; do
      [ -n "$jid" ] || continue
      [ "$jid" = "$excluded" ] && continue
      [ "$pipeline_found" = "$pipeline" ] || continue
      case ",${states_csv}," in
        *",${state},"*)
          printf '%s' "$jid"
          return 0
          ;;
      esac
    done <<< "$(printf '%s' "$body" | jobs_json_to_tsv)"
    sleep 0.2
  done
  return 1
}
pipeline_jobs_tsv() { # daemon_addr pipeline
  local addr=$1 pipeline=$2 body
  body=$(curl -fsS --max-time 5 "http://${addr}/api/v1/jobs" 2>/dev/null || true)
  printf '%s' "$body" | jobs_json_to_tsv | awk -F '\t' -v p="$pipeline" '$2 == p { print $1 "\t" $3 }'
}


run_cli_step() { # binary addr args...
  local bin=$1 addr=$2
  shift 2
  case_step clean_cli_env "$bin" -addr "$addr" "$@"
}

run_local_step() { # binary args...
  local bin=$1
  shift
  case_step clean_cli_env "$bin" "$@"
}

contains_fixed() { grep -Fq -- "$2" "$1"; }
contains_regex() { grep -Eq -- "$2" "$1"; }
combined_contains_fixed() { contains_fixed "$1" "$3" || contains_fixed "$2" "$3"; }
combined_contains_regex() { contains_regex "$1" "$3" || contains_regex "$2" "$3"; }

record_case_result() { # id bead dimension from to expected detail actual matched
  local id=$1 bead=$2 dim=$3 from=$4 to=$5 expected=$6 detail=$7 actual=$8 matched=$9
  local frag="$WORK/results/cases/$(printf '%03d' "$CASE_INDEX")-${id}.json"
  CASE_INDEX=$((CASE_INDEX + 1))
  CASE_COUNT=$((CASE_COUNT + 1))
  case "$actual" in
    pass) COUNT_PASS=$((COUNT_PASS + 1)) ;;
    fail) COUNT_FAIL=$((COUNT_FAIL + 1)) ;;
    unsupported) COUNT_UNSUPPORTED=$((COUNT_UNSUPPORTED + 1)) ;;
  esac
  if [ "$matched" != "true" ]; then
    COUNT_MISMATCH=$((COUNT_MISMATCH + 1))
    log "case ${id}: expected outcome ${expected}, got ${actual} (mismatch)"
  fi
  {
    printf '{\n'
    printf '  "id": "%s",\n' "$id"
    printf '  "bead": "%s",\n' "$bead"
    printf '  "dimension": "%s",\n' "$dim"
    printf '  "from": "%s",\n' "$(json_escape "$from")"
    printf '  "to": "%s",\n' "$(json_escape "$to")"
    printf '  "expectedOutcome": "%s",\n' "$expected"
    printf '  "outcome": "%s",\n' "$actual"
    printf '  "matched": %s,\n' "$matched"
    if [ "${#CASE_METRIC_KEYS[@]}" -gt 0 ]; then
      local mk mfirst=1
      printf '  "metrics": {'
      for mk in "${CASE_METRIC_KEYS[@]}"; do
        if [ "$mfirst" -eq 1 ]; then mfirst=0; else printf ','; fi
        printf '"%s": %s' "$(json_escape "$mk")" "${CASE_METRICS[$mk]}"
      done
      printf '},\n'
    fi
    printf '  "detail": "%s",\n' "$(json_escape "$detail")"
    printf '  "steps": ['
    local first=1 prefix rc_file out_file err_file out_size err_size out_trunc err_trunc
    if [ "${#CASE_STEPS[@]}" -gt 0 ]; then
      for prefix in "${CASE_STEPS[@]}"; do
        if [ "$first" -eq 1 ]; then first=0; else printf ','; fi
        out_file="${prefix}.stdout"
        err_file="${prefix}.stderr"
        rc_file="${prefix}.rc"
        out_size=$(LC_ALL=C wc -c < "$out_file" | tr -d ' ')
        err_size=$(LC_ALL=C wc -c < "$err_file" | tr -d ' ')
        out_trunc=false; err_trunc=false
        [ "$out_size" -gt "$OUTPUT_LIMIT" ] && out_trunc=true
        [ "$err_size" -gt "$OUTPUT_LIMIT" ] && err_trunc=true
        printf '\n    {\n'
        printf '      "command": "%s",\n' "$(json_escape "$(cat "${prefix}.command")")"
        printf '      "exitCode": %s,\n' "$(cat "$rc_file")"
        printf '      "stdout": "'
        if [ "$out_size" -gt 0 ]; then
          LC_ALL=C head -c "$OUTPUT_LIMIT" "$out_file" | LC_ALL=C tr -cd '\11\12\15\40-\176' | json_escape_text
        fi
        printf '",\n'
        printf '      "stdoutTruncated": %s,\n' "$out_trunc"
        printf '      "stderr": "'
        if [ "$err_size" -gt 0 ]; then
          LC_ALL=C head -c "$OUTPUT_LIMIT" "$err_file" | LC_ALL=C tr -cd '\11\12\15\40-\176' | json_escape_text
        fi
        printf '",\n'
        printf '      "stderrTruncated": %s\n' "$err_trunc"
        printf '    }'
      done
    fi
    printf '\n  ]\n'
    printf '}\n'
  } > "$frag"
  CASE_FILES+=("$frag")
}

case_finish() { # actual detail [matched]
  local actual=$1 detail=$2 match=${3:-}
  if [ -z "$match" ]; then
    if [ "$actual" = "$CASE_EXPECTED" ]; then match=true; else match=false; fi
  fi
  if [ -n "$CASE_DESC" ] && [ "$actual" != "$CASE_EXPECTED" ]; then
    detail="${detail} (expected: ${CASE_DESC})"
  fi
  record_case_result "$CASE_ID" "$CASE_BEAD" "$CASE_DIM" "$CASE_FROM" "$CASE_TO" "$CASE_EXPECTED" "$detail" "$actual" "$match"
}

write_results() { # status error_message
  local status=$1 error_msg=${2:-}
  [ "$RESULTS_WRITTEN" -eq 0 ] || return 0
  RESULTS_WRITTEN=1
  local final="$WORK/results/final.json"
  local kept=false
  if [ "$KEEP_WORK" -eq 1 ] || [ "$AUTO_WORK" -eq 0 ]; then kept=true; fi
  {
    printf '{\n'
    printf '  "format": "sandman-binary-compatibility-results",\n'
    printf '  "version": 1,\n'
    printf '  "status": "%s",\n' "$status"
    printf '  "generatedAt": "%s",\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    printf '  "documentation": "docs/contributing/compatibility-binary-matrix.md",\n'
    printf '  "platform": "%s",\n' "$PLATFORM"
    printf '  "previous": "%s",\n' "$PREV_TAG"
    printf '  "current": "%s",\n' "$CURR_TAG"
    printf '  "scenario": "%s",\n' "$SCENARIO"
    printf '  "selection": {\n'
    printf '    "mode": "%s",\n' "$SELECTION_MODE"
    printf '    "source": "%s",\n' "$(json_escape "$SELECTION_SOURCE")"
    printf '    "overrides": {"previous": %s, "current": %s, "oldestSupported": %s}\n' "$SELECTION_OVERRIDES_PREV" "$SELECTION_OVERRIDES_CURR" "$SELECTION_OVERRIDES_OLDEST"
    printf '  },\n'
    printf '  "supportWindow": %s,\n' "$SUPPORT_WINDOW_JSON"
    printf '  "baseline": %s,\n' "$BASELINE_JSON"
    printf '  "releaseBaseUrl": "%s",\n' "$(json_escape "$RELEASE_BASE_URL")"
    printf '  "releaseFixturesDir": "%s",\n' "$(json_escape "$FIXTURES_DIR")"
    printf '  "workDir": "%s",\n' "$(json_escape "$WORK")"
    printf '  "workDirRetained": %s,\n' "$(json_bool "$([ "$kept" = true ] && echo 1 || echo 0)")"
    printf '  "activeJobImage": "%s",\n' "$(json_escape "$ACTIVE_JOB_IMAGE")"
    printf '  "activeJobsAvailable": %s,\n' "$(json_bool "$ACTIVE_JOBS_AVAILABLE")"
    if [ -n "$ACTIVE_JOBS_REASON" ]; then
      printf '  "activeJobsUnavailableReason": "%s",\n' "$(json_escape "$ACTIVE_JOBS_REASON")"
    fi
    if [ -n "$error_msg" ]; then
      printf '  "error": "%s",\n' "$(json_escape "$error_msg")"
    fi
    printf '  "lifecycle": {\n'
    printf '    "assets": [\n'
    emit_json_array "${ASSET_FILES[@]}"
    printf '    ],\n'
    printf '    "daemons": [\n'
    emit_json_array "${DAEMON_FILES[@]}"
    printf '    ],\n'
    printf '    "workers": [\n'
    emit_json_array "${WORKER_FILES[@]}"
    printf '    ],\n'
    printf '    "isolation": {\n'
    printf '      "host": "127.0.0.1",\n'
    printf '      "mdnsDisabled": true,\n'
    printf '      "runner": "process",\n'
    printf '      "retentionDisabled": true,\n'
    printf '      "stateDirsUnderWorkDir": true,\n'
    printf '      "workerPortsLoopback": true,\n'
    printf '      "workerLogsUnderWorkDir": true\n'
    printf '    }\n'
    printf '  },\n'
    printf '  "cases": [\n'
    emit_json_array "${CASE_FILES[@]}"
    printf '  ],\n'
    printf '  "summary": {\n'
    printf '    "total": %s,\n' "$CASE_COUNT"
    printf '    "pass": %s,\n' "$COUNT_PASS"
    printf '    "fail": %s,\n' "$COUNT_FAIL"
    printf '    "unsupported": %s,\n' "$COUNT_UNSUPPORTED"
    printf '    "matched": %s,\n' "$((CASE_COUNT - COUNT_MISMATCH))"
    printf '    "mismatches": %s\n' "$COUNT_MISMATCH"
    printf '  }\n'
    printf '}\n'
  } > "$final"

  if [ "$RESULTS_TARGET" = "-" ]; then
    cat "$final"
  else
    mkdir -p "$(dirname "$RESULTS_TARGET")"
    cp "$final" "$RESULTS_TARGET"
    log "results written to ${RESULTS_TARGET}"
  fi
}

# ---- assertion helpers ----------------------------------------------------

file_nonempty() { [ -f "$1" ] && [ -s "$1" ]; }
extract_first_commit_id() {
  grep -oE '[0-9a-f]{16}' "$1" | head -n 1 || true
}
extract_json_field_16hex() { # file field
  grep -oE "\"$2\"[[:space:]]*:[[:space:]]*\"[0-9a-f]{16}\"" "$1" | sed -E 's/.*"([0-9a-f]{16})"/\1/' | head -n 1 || true
}

# ---- download/verify lifecycle -------------------------------------------

PREV_VERSION="${PREV_TAG#v}"
CURR_VERSION="${CURR_TAG#v}"
PREV_BIN=""
CURR_BIN=""
log "scenario=${SCENARIO} selection=${SELECTION_MODE} previous=${PREV_TAG} current=${CURR_TAG} platform=${PLATFORM}"

acquire_release previous "$PREV_TAG"
acquire_release current "$CURR_TAG"

if [ "$PREPARE_ONLY" -eq 1 ]; then
  write_results "pass" ""
  exit 0
fi

# Promotion override flags/fields were introduced after the fixed v0.3.30
# baseline. The transition-refusal cases apply when the previous release lacks
# them; for moving pairs where both releases already support overrides, those
# preconditions do not apply and the cases record unsupported (matched).
PREV_SUPPORTS_PROMOTION_OVERRIDES=0
if "$PREV_BIN" promote plan --help 2>&1 | grep -Fq -- '--override-actor'; then
  PREV_SUPPORTS_PROMOTION_OVERRIDES=1
fi

# ---- start isolated daemons ----------------------------------------------

start_daemon previous "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION"
start_daemon current "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION"
detect_active_jobs
if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then
  log "active-job cases: docker image ${ACTIVE_JOB_IMAGE} available"
else
  log "active-job cases will record unsupported: ${ACTIVE_JOBS_REASON}"
fi

# Work payloads used by cases.
PAYLOAD_LEGACY="$WORK/cases/prev-payload.txt"
PAYLOAD_CUR="$WORK/cases/cur-payload.txt"
PAYLOAD_BASE="$WORK/cases/base-payload.txt"
PAYLOAD_FEATURE="$WORK/cases/feature-payload.txt"
PAYLOAD_TAG="$WORK/cases/tag-payload.txt"
PAYLOAD_SECRET="$WORK/cases/secret.json"
printf 'legacy-cli-payload\n' > "$PAYLOAD_LEGACY"
printf 'current-cli-payload\n' > "$PAYLOAD_CUR"
printf 'base\n' > "$PAYLOAD_BASE"
printf 'feature\n' > "$PAYLOAD_FEATURE"
printf 'compat-tag-value' > "$PAYLOAD_TAG"
printf '{"value":"compat-secret"}\n' > "$PAYLOAD_SECRET"

# ---- previous CLI -> current daemon (sandman-xix) ------------------------

case_begin "prev-cli-version-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI version reports its own build and the current daemon version"
run_cli_step "$PREV_BIN" "$CURR_ADDR" version
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ] && contains_fixed "$out" "sandman ${PREV_VERSION}" && contains_fixed "$out" "daemon: ${CURR_VERSION} (${CURR_ADDR})"; then
  case_finish "pass" "previous CLI printed sandman ${PREV_VERSION} and reached current daemon ${CURR_VERSION} at ${CURR_ADDR}."
else
  case_finish "fail" "expected previous CLI version banner with current daemon ${CURR_VERSION}; rc=${rc}"
fi

case_begin "prev-cli-capabilities-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI decodes current daemon capability document"
run_cli_step "$PREV_BIN" "$CURR_ADDR" capabilities --json
rc=$STEP_RC; out=$LAST_OUT
if [ "$rc" -eq 0 ] && contains_regex "$out" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${CURR_VERSION}"'"' \
  && contains_regex "$out" '"schemaVersion"[[:space:]]*:[[:space:]]*1' \
  && contains_fixed "$out" '"streamInputs"' && contains_fixed "$out" '"backfillChunking"'; then
  case_finish "pass" "previous CLI decoded /api/v1/capabilities from the current daemon (daemonVersion=${CURR_VERSION}, schemaVersion=1)."
else
  case_finish "fail" "expected previous CLI to decode current capability document; rc=${rc}"
fi

case_begin "prev-cli-repo-commit-file-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI repository/commit/file round-trip against current daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" repo create legacy-repo; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "created repo legacy-repo"; then ok=0; why="repo create rc=${rc1}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" commit start legacy-repo@master; rc2=$STEP_RC; out2=$LAST_OUT
cid=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$cid" ]; then ok=0; why="${why:+$why; }commit start rc=${rc2}"; fi
if [ -n "$cid" ]; then
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file put "legacy-repo@${cid}:hello.txt" "$PAYLOAD_LEGACY"; rc3=$STEP_RC
  if [ "$rc3" -ne 0 ]; then ok=0; why="${why:+$why; }file put rc=${rc3}"; fi
  run_cli_step "$PREV_BIN" "$CURR_ADDR" commit finish "$cid"; rc4=$STEP_RC
  if [ "$rc4" -ne 0 ]; then ok=0; why="${why:+$why; }commit finish rc=${rc4}"; fi
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file get legacy-repo@master:hello.txt; rc5=$STEP_RC; out5=$LAST_OUT
  if [ "$rc5" -ne 0 ] || ! cmp -s "$out5" "$PAYLOAD_LEGACY"; then ok=0; why="${why:+$why; }file get mismatch rc=${rc5}"; fi
  run_cli_step "$PREV_BIN" "$CURR_ADDR" repo list --json; rc6=$STEP_RC; out6=$LAST_OUT
  if [ "$rc6" -ne 0 ] || ! contains_regex "$out6" '"name"[[:space:]]*:[[:space:]]*"legacy-repo"'; then ok=0; why="${why:+$why; }repo list rc=${rc6}"; fi
else
  ok=0; why="${why:+$why; }no commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI created repo/commit, wrote and read hello.txt on current daemon (commit ${cid})."
else
  case_finish "fail" "repository/commit/file round-trip failed: ${why:-unknown}"
fi

case_begin "prev-cli-tag-secret-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI tag and secret commands against current daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" tag put compat-tag "$PAYLOAD_TAG"; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="tag put rc=${rc1}"; }
run_cli_step "$PREV_BIN" "$CURR_ADDR" tag list; rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_fixed "$out2" "compat-tag"; then ok=0; why="${why:+$why; }tag list rc=${rc2}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" tag get compat-tag; rc3=$STEP_RC; out3=$LAST_OUT
if [ "$rc3" -ne 0 ] || ! cmp -s "$out3" "$PAYLOAD_TAG"; then ok=0; why="${why:+$why; }tag get rc=${rc3}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" secret create compat-secret "$PAYLOAD_SECRET"; rc4=$STEP_RC
[ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }secret create rc=${rc4}"; }
run_cli_step "$PREV_BIN" "$CURR_ADDR" secret list; rc5=$STEP_RC; out5=$LAST_OUT
if [ "$rc5" -ne 0 ] || ! contains_fixed "$out5" "compat-secret"; then ok=0; why="${why:+$why; }secret list rc=${rc5}"; fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI tag put/list/get and secret create/list round-tripped against current daemon."
else
  case_finish "fail" "tag/secret contract failed: ${why:-unknown}"
fi

case_begin "prev-cli-status-ps-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI status and ps JSON against current daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" status; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "$CURR_VERSION"; then ok=0; why="status rc=${rc1}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" ps --json; rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_regex "$out2" '^[[:space:]]*\[' || ! contains_regex "$out2" '\]' ; then ok=0; why="${why:+$why; }ps --json rc=${rc2}"; fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI status showed current daemon ${CURR_VERSION} and ps --json decoded job list."
else
  case_finish "fail" "status/ps contract failed: ${why:-unknown}"
fi

case_begin "prev-cli-promotion-plan-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI promotion plan request accepted by current daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" repo create legacy-promo; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="repo create rc=${rc1}"; }
run_cli_step "$PREV_BIN" "$CURR_ADDR" commit start legacy-promo@master; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then ok=0; why="${why:+$why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file put "legacy-promo@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }base file put rc=${rc3}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }base finish rc=${rc4}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" branch create legacy-promo target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { ok=0; why="${why:+$why; }branch create rc=${rc5}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file put legacy-promo@master:feature.txt "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { ok=0; why="${why:+$why; }feature file put rc=${rc6}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" promote plan legacy-promo@master --to legacy-promo@target --json; rc7=$STEP_RC; out7=$LAST_OUT
  if [ "$rc7" -ne 0 ] || ! contains_regex "$out7" '"applyable"[[:space:]]*:[[:space:]]*true' \
    || ! contains_regex "$out7" '"action"[[:space:]]*:[[:space:]]*"promote"' \
    || ! contains_fixed "$out7" '"planHash"'; then
    ok=0; why="${why:+$why; }promote plan rc=${rc7}"
  fi
else
  ok=0; why="${why:+$why; }no base commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI promotion plan was accepted and returned an applyable plan from the current daemon."
else
  case_finish "fail" "previous CLI promotion plan failed: ${why:-unknown}"
fi

case_begin "prev-cli-backup-verify-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI backup from current daemon verifies with current verifier"
archive="$WORK/backups/prev-cli-current-daemon.tar.gz"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" backup "$archive"; rc1=$STEP_RC
if [ "$rc1" -ne 0 ] || ! file_nonempty "$archive"; then ok=0; why="backup rc=${rc1}"; fi
run_local_step "$CURR_BIN" backup verify "$archive"; rc2=$STEP_RC; out2=$LAST_OUT; err2=$LAST_ERR
if [ "$rc2" -ne 0 ] || ! combined_contains_fixed "$out2" "$err2" "verified" || ! combined_contains_fixed "$out2" "$err2" "sandman-backup v1"; then
  ok=0; why="${why:+$why; }verify rc=${rc2}"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI downloaded a current-daemon backup archive; current CLI backup verify accepted it."
else
  case_finish "fail" "backup/verify failed: ${why:-unknown}"
fi

case_begin "prev-cli-missing-repo-error-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "fail" "previous CLI surfaces a readable 404 contract error for a missing repo"
run_cli_step "$PREV_BIN" "$CURR_ADDR" repo inspect missing-repo
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ]; then
  case_finish "pass" "previous CLI unexpectedly succeeded inspecting missing-repo on current daemon." "false"
elif combined_contains_regex "$out" "$err" 'repo "missing-repo" not found' && combined_contains_fixed "$out" "$err" "(404)"; then
  case_finish "fail" "previous CLI received explicit readable 404 for missing repo (exit ${rc})." "true"
elif [ "$rc" -ne 0 ]; then
  case_finish "fail" "previous CLI exited ${rc} but error message did not carry the expected 404 contract wording." "false"
else
  case_finish "fail" "unexpected missing-repo result." "false"
fi

case_begin "prev-cli-missing-job-error-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "fail" "previous CLI surfaces a readable 404 contract error for a missing job"
run_cli_step "$PREV_BIN" "$CURR_ADDR" job inspect missing-job
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ]; then
  case_finish "pass" "previous CLI unexpectedly succeeded inspecting missing-job on current daemon." "false"
elif combined_contains_regex "$out" "$err" 'job "missing-job" not found' && combined_contains_fixed "$out" "$err" "(404)"; then
  case_finish "fail" "previous CLI received explicit readable 404 for missing job (exit ${rc})." "true"
else
  case_finish "fail" "previous CLI exited ${rc} without the expected missing-job 404 contract wording." "false"
fi

case_begin "prev-cli-override-flags-unavailable" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "unsupported" "v0.3.31-only promotion override flags are absent from the previous CLI; post-release request shape cannot be invoked by it"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then
  case_finish "unsupported" "Previous CLI (${PREV_TAG}) already supports --override-actor/--override-reason; the pre-override transition precondition does not apply to ${PREV_TAG}->${CURR_TAG}." "true"
else
  run_cli_step "$PREV_BIN" "$CURR_ADDR" promote plan --help
  rc_help=$STEP_RC; out_help=$LAST_OUT; err_help=$LAST_ERR
  run_cli_step "$PREV_BIN" "$CURR_ADDR" promote plan legacy-promo@master --to legacy-promo@target --override-actor ops --override-reason reason
  rc_flag=$STEP_RC; out_flag=$LAST_OUT; err_flag=$LAST_ERR
  help_no_override=true
  if combined_contains_fixed "$out_help" "$err_help" "--override-actor" || combined_contains_fixed "$out_help" "$err_help" "--override-reason"; then help_no_override=false; fi
  if [ "$rc_flag" -eq 0 ]; then
    case_finish "pass" "previous CLI unexpectedly accepted promotion override flags; unsupported precondition did not hold." "false"
  elif [ "$help_no_override" = true ] && combined_contains_fixed "$out_flag" "$err_flag" "unknown flag: --override-actor"; then
    case_finish "unsupported" "Previous CLI (${PREV_TAG}) has no --override-actor/--override-reason flags and rejects them locally (exit ${rc_flag}); the post-release promotion override cannot be requested by this client." "true"
  else
    case_finish "fail" "override-flag precondition not verified (help has no flags=${help_no_override}, rc=${rc_flag})." "false"
  fi
fi

# ---- current CLI -> previous daemon (sandman-ajr) ------------------------

case_begin "cur-cli-version-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI version reports previous daemon version"
run_cli_step "$CURR_BIN" "$PREV_ADDR" version
rc=$STEP_RC; out=$LAST_OUT
if [ "$rc" -eq 0 ] && contains_fixed "$out" "sandman ${CURR_VERSION}" && contains_fixed "$out" "daemon: ${PREV_VERSION} (${PREV_ADDR})"; then
  case_finish "pass" "current CLI printed sandman ${CURR_VERSION} and reached previous daemon ${PREV_VERSION} at ${PREV_ADDR}."
else
  case_finish "fail" "expected current CLI banner with previous daemon ${PREV_VERSION}; rc=${rc}"
fi

case_begin "cur-cli-capabilities-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI consumes previous daemon capability document in JSON and human modes"
run_cli_step "$CURR_BIN" "$PREV_ADDR" capabilities --json
rc1=$STEP_RC; out1=$LAST_OUT
ok=1; why=""
if [ "$rc1" -ne 0 ] || ! contains_regex "$out1" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${PREV_VERSION}"'"' \
  || ! contains_regex "$out1" '"schemaVersion"[[:space:]]*:[[:space:]]*1' \
  || ! contains_regex "$out1" '"protocol"[[:space:]]*:[[:space:]]*1'; then
  ok=0; why="capabilities --json rc=${rc1}"
fi
for cap in streamInputs inputCache execStream serviceStream hostCacheReport hostDrain workerToken backupSchedules workerDrain backfillChunking; do
  if ! contains_fixed "$out1" "\"${cap}\""; then ok=0; why="${why:+$why; }missing capability ${cap}"; fi
done
run_cli_step "$CURR_BIN" "$PREV_ADDR" capabilities
rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_fixed "$out2" "daemon: version=${PREV_VERSION}" || ! contains_fixed "$out2" "protocol=1"; then
  ok=0; why="${why:+$why; }capabilities human rc=${rc2}"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI decoded previous daemon ${PREV_VERSION} capability document (daemonVersion, protocol range, all advertised daemon capabilities) without errors."
else
  case_finish "fail" "capability fallback document failed: ${why:-unknown}"
fi

case_begin "cur-cli-repo-commit-file-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI repository/commit/file round-trip against previous daemon"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create cur-repo; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "created repo cur-repo"; then ok=0; why="repo create rc=${rc1}"; fi
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start cur-repo@master; rc2=$STEP_RC; out2=$LAST_OUT
cid=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$cid" ]; then ok=0; why="${why:+$why; }commit start rc=${rc2}"; fi
if [ -n "$cid" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "cur-repo@${cid}:hello.txt" "$PAYLOAD_CUR"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$cid"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }commit finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file get cur-repo@master:hello.txt; rc5=$STEP_RC; out5=$LAST_OUT
  if [ "$rc5" -ne 0 ] || ! cmp -s "$out5" "$PAYLOAD_CUR"; then ok=0; why="${why:+$why; }file get mismatch rc=${rc5}"; fi
  run_cli_step "$CURR_BIN" "$PREV_ADDR" repo list --json; rc6=$STEP_RC; out6=$LAST_OUT
  if [ "$rc6" -ne 0 ] || ! contains_regex "$out6" '"name"[[:space:]]*:[[:space:]]*"cur-repo"'; then ok=0; why="${why:+$why; }repo list rc=${rc6}"; fi
else
  ok=0; why="${why:+$why; }no commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI created repo/commit, wrote and read hello.txt on previous daemon (commit ${cid})."
else
  case_finish "fail" "repository/commit/file round-trip failed: ${why:-unknown}"
fi

case_begin "cur-cli-status-ps-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI status and ps JSON against previous daemon"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" status; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "$PREV_VERSION"; then ok=0; why="status rc=${rc1}"; fi
run_cli_step "$CURR_BIN" "$PREV_ADDR" ps --json; rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_regex "$out2" '^[[:space:]]*\[' || ! contains_regex "$out2" '\]'; then ok=0; why="${why:+$why; }ps --json rc=${rc2}"; fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI status showed previous daemon ${PREV_VERSION} and ps --json decoded the legacy job list."
else
  case_finish "fail" "status/ps contract failed: ${why:-unknown}"
fi

case_begin "cur-cli-promotion-plan-legacy-response-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI decodes previous daemon promotion plan response missing v0.3.31 additive fields"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create cur-promo-plan; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="repo create rc=${rc1}"; }
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start cur-promo-plan@master; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then ok=0; why="${why:+$why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "cur-promo-plan@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }base file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }base finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" branch create cur-promo-plan target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { ok=0; why="${why:+$why; }branch create rc=${rc5}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put cur-promo-plan@master:feature.txt "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { ok=0; why="${why:+$why; }feature file put rc=${rc6}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote plan cur-promo-plan@master --to cur-promo-plan@target --json; rc7=$STEP_RC; out7=$LAST_OUT
  if [ "$rc7" -ne 0 ] || ! contains_regex "$out7" '"applyable"[[:space:]]*:[[:space:]]*true' \
    || ! contains_regex "$out7" '"action"[[:space:]]*:[[:space:]]*"promote"' \
    || ! contains_fixed "$out7" '"planHash"'; then
    ok=0; why="${why:+$why; }promote plan rc=${rc7}"
  fi
else
  ok=0; why="${why:+$why; }no base commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI decoded the previous daemon's legacy promotion plan response and reported an applyable plan."
else
  case_finish "fail" "legacy promotion plan decode failed: ${why:-unknown}"
fi

case_begin "cur-cli-promotion-apply-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI promotion apply existing workflow against previous daemon"
ok=1; why=""; result_head=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create cur-promo-apply; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="repo create rc=${rc1}"; }
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start cur-promo-apply@master; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then ok=0; why="${why:+$why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "cur-promo-apply@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }base file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }base finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" branch create cur-promo-apply target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { ok=0; why="${why:+$why; }branch create rc=${rc5}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put cur-promo-apply@master:feature.txt "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { ok=0; why="${why:+$why; }feature file put rc=${rc6}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote plan cur-promo-apply@master --to cur-promo-apply@target --json; rc7=$STEP_RC; out7=$LAST_OUT
  exp_head=$(extract_json_field_16hex "$out7" "expectedDestinationHead")
  if [ "$rc7" -ne 0 ] || [ -z "$exp_head" ]; then
    ok=0; why="${why:+$why; }plan rc=${rc7} expectedDestinationHead missing"
  else
    run_cli_step "$CURR_BIN" "$PREV_ADDR" promote apply cur-promo-apply@master --to cur-promo-apply@target --expect-head "$exp_head" --idempotency-key 0123456789abcdef0123456789abcdef --json; rc8=$STEP_RC; out8=$LAST_OUT
    result_head=$(extract_json_field_16hex "$out8" "resultingHead")
    if [ "$rc8" -ne 0 ] || ! contains_regex "$out8" '"action"[[:space:]]*:[[:space:]]*"promote"' || [ -z "$result_head" ]; then
      ok=0; why="${why:+$why; }promote apply rc=${rc8}"
    else
      run_cli_step "$CURR_BIN" "$PREV_ADDR" branch list cur-promo-apply; rc9=$STEP_RC; out9=$LAST_OUT
      if [ "$rc9" -ne 0 ] || ! contains_fixed "$out9" "$result_head"; then
        ok=0; why="${why:+$why; }branch list missing resultingHead rc=${rc9}"
      fi
    fi
  fi
else
  ok=0; why="${why:+$why; }no base commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI promotion plan/apply succeeded against the previous daemon; target branch advanced to ${result_head}."
else
  case_finish "fail" "promotion apply against previous daemon failed: ${why:-unknown}"
fi

case_begin "cur-cli-backup-verify-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI backup from previous daemon verifies with current verifier"
archive="$WORK/backups/cur-cli-prev-daemon.tar.gz"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" backup "$archive"; rc1=$STEP_RC
if [ "$rc1" -ne 0 ] || ! file_nonempty "$archive"; then ok=0; why="backup rc=${rc1}"; fi
run_local_step "$CURR_BIN" backup verify "$archive"; rc2=$STEP_RC; out2=$LAST_OUT; err2=$LAST_ERR
if [ "$rc2" -ne 0 ] || ! combined_contains_fixed "$out2" "$err2" "verified" || ! combined_contains_fixed "$out2" "$err2" "sandman-backup v1"; then
  ok=0; why="${why:+$why; }verify rc=${rc2}"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI downloaded a previous-daemon backup archive; current verifier accepted it as sandman-backup v1."
else
  case_finish "fail" "backup/verify failed: ${why:-unknown}"
fi

case_begin "cur-cli-missing-job-error-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "fail" "current CLI surfaces the previous daemon's readable 404 job error"
run_cli_step "$CURR_BIN" "$PREV_ADDR" job inspect missing-job
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ]; then
  case_finish "pass" "current CLI unexpectedly succeeded inspecting missing-job on previous daemon." "false"
elif combined_contains_regex "$out" "$err" 'job "missing-job" not found' && combined_contains_fixed "$out" "$err" "(404)"; then
  case_finish "fail" "current CLI received explicit readable 404 from previous daemon (exit ${rc})." "true"
else
  case_finish "fail" "current CLI exited ${rc} without the expected missing-job 404 wording." "false"
fi

override_expected="fail"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then override_expected="unsupported"; fi
case_begin "cur-cli-promotion-override-plan-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "$override_expected" "current CLI promotion override plan is explicitly refused by previous daemon (no silent fallback)"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then
  case_finish "unsupported" "Previous daemon (${PREV_TAG}) already supports promotion override fields; the unknown-field refusal precondition applies only to older releases." "true"
else
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote plan promo@master --to promo@target --override-actor ops --override-reason reason
  rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
  if [ "$rc" -eq 0 ]; then
    case_finish "pass" "previous daemon unexpectedly accepted promotion override plan request." "false"
  elif combined_contains_fixed "$out" "$err" 'unknown field "override"' && combined_contains_fixed "$out" "$err" "promote plan"; then
    case_finish "fail" "previous daemon explicitly rejected unknown promotion plan field \"override\" (exit ${rc}); current CLI surfaced the error with no fallback." "true"
  else
    case_finish "fail" "previous daemon exited ${rc} but error did not identify the unsupported override field." "false"
  fi
fi

override_expected="fail"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then override_expected="unsupported"; fi
case_begin "cur-cli-promotion-override-apply-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "$override_expected" "current CLI promotion override apply is explicitly refused by previous daemon before mutation"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then
  case_finish "unsupported" "Previous daemon (${PREV_TAG}) already supports promotion override fields; the unknown-field refusal precondition applies only to older releases." "true"
else
override_repo="cur-promo-override"
setup_ok=1; setup_why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create "$override_repo"; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { setup_ok=0; setup_why="repo create rc=${rc1}"; }
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start "${override_repo}@master"; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then setup_ok=0; setup_why="${setup_why:+$setup_why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "${override_repo}@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }base file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }base finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" branch create "$override_repo" target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }branch create rc=${rc5}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "${override_repo}@master:feature.txt" "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }feature file put rc=${rc6}"; }
else
  setup_ok=0; setup_why="${setup_why:+$setup_why; }no base commit id"
fi
if [ "$setup_ok" -ne 1 ]; then
  case_finish "fail" "override apply setup failed: ${setup_why:-unknown}" "false"
else
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote apply "${override_repo}@master" --to "${override_repo}@target" --expect-head "$base" --idempotency-key 0123456789abcdef0123456789abcdef --override-actor ops --override-reason reason
  rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
  if [ "$rc" -eq 0 ]; then
    case_finish "pass" "previous daemon unexpectedly accepted promotion override apply request." "false"
  elif ! combined_contains_fixed "$out" "$err" 'unknown field "override"' || ! combined_contains_fixed "$out" "$err" "promote apply"; then
    case_finish "fail" "previous daemon exited ${rc} but error did not identify the unsupported override field." "false"
  else
    run_cli_step "$CURR_BIN" "$PREV_ADDR" branch list "$override_repo"; rc_after=$STEP_RC; out_after=$LAST_OUT
    if [ "$rc_after" -ne 0 ] || ! contains_regex "$out_after" "^target[[:space:]]+${base}\$"; then
      case_finish "fail" "override apply was rejected (exit ${rc}) but target branch was not preserved at ${base} (branch list rc=${rc_after})." "false"
    else
      case_finish "fail" "previous daemon explicitly rejected unknown promotion apply field \"override\" (exit ${rc}); target branch remained at ${base} (no mutation, no silent fallback)." "true"
    fi
  fi
fi
fi

case_begin "cur-cli-absent-capabilities-endpoint-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "unsupported" "absent /api/v1/capabilities fallback cannot be executed because v0.3.30 already serves the endpoint"
case_step curl -fsS "http://${PREV_ADDR}/api/v1/capabilities"
rc=$STEP_RC; out=$LAST_OUT
if [ "$rc" -eq 0 ] && contains_regex "$out" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${PREV_VERSION}"'"'; then
  case_finish "unsupported" "Previous daemon ${PREV_TAG} already serves /api/v1/capabilities (daemonVersion=${PREV_VERSION}); an absent-endpoint fallback is not exercisable with this release pair. Older pre-capability releases lack -no-mdns/-bind and are not started by this isolated harness; current CLI capability decoding is covered by cur-cli-capabilities-prev-daemon." "true"
else
  case_finish "fail" "precondition failed: previous daemon did not expose the expected /api/v1/capabilities document (rc=${rc})." "false"
fi

# ---- previous worker -> current daemon (sandman-4nk) ----------------------

PAYLOAD_PREVW="$WORK/cases/prev-worker-payload.txt"
printf 'previous-worker-on-current-daemon\n' > "$PAYLOAD_PREVW"
PIPE_PREVW="$WORK/cases/prev-worker-pipeline.json"
cat > "$PIPE_PREVW" <<'JSON'
{"name":"prevw-copy","transform":{},"input":{"name":"in","repo":"prevw-input","glob":"/*"},"placement":"compat-prev"}
JSON

case_begin "prev-worker-current-daemon-register" "sandman-4nk" "previous-worker-current-daemon" "$PREV_TAG/worker" "$CURR_TAG/daemon" "pass" "previous release worker registers with current daemon and negotiates compatible protocol with version-skew warning"
case_step start_worker_instance w-prev-4nk current "$CURR_ADDR" "$PREV_TAG" "$PREV_BIN" "prev-worker" "compat-prev"
case_step wait_for_host_registered "$CURR_ADDR" "prev-worker" "$STARTUP_TIMEOUT"
prevw_reg_rc=$STEP_RC
http_request_step GET "http://${CURR_ADDR}/api/v1/hosts"
hosts_out=$LAST_OUT
case_step json_get_host_field "$CURR_ADDR" "prev-worker" version
ver_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" protocol
proto_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" streamInputs
stream_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" compatible
compat_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" compatibilityWarning
warning_field=$(cat "$LAST_OUT" || true)
if [ "$prevw_reg_rc" -eq 0 ] && contains_regex "$hosts_out" '"name"[[:space:]]*:[[:space:]]*"prev-worker"' \
  && [ "$ver_field" = "$PREV_VERSION" ] && [ "$proto_field" = "1" ] && [ "$stream_field" = "true" ] \
  && [ "$compat_field" = "true" ] && printf '%s' "$warning_field" | grep -Eq '0\.3\.30.*0\.3\.31|differs from daemon version'; then
  worker_record_started "w-prev-4nk" "$ver_field" "pass" ""
  case_finish "pass" "Previous v${PREV_VERSION} worker registered on current v${CURR_VERSION} daemon as version=${ver_field} protocol=${proto_field} streamInputs=${stream_field} compatible=${compat_field} with explicit version-skew warning."
else
  worker_record_started "w-prev-4nk" "$ver_field" "fail" "registration fields incomplete"
  case_finish "fail" "previous worker registration did not negotiate as expected (version='${ver_field}' protocol='${proto_field}' streamInputs='${stream_field}' compatible='${compat_field}' warning='${warning_field}')."
fi

case_begin "prev-worker-current-daemon-legacy-registration" "sandman-4nk" "legacy-worker-registration" "legacy registration shape (protocol/version/capabilities omitted)" "$CURR_TAG/daemon" "pass" "legacy host registration shape is accepted with legacyProtocol warning and no fabricated version/protocol"
http_request_step POST "http://${CURR_ADDR}/api/v1/hosts" '{"name":"legacy-registered","addr":"127.0.0.1:59999","labels":["legacy"],"streamInputs":true}'
legacy_post_out=$LAST_OUT; legacy_post_err=$LAST_ERR; legacy_post_rc=$STEP_RC
legacy_status=$(http_status "$legacy_post_out" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" legacyProtocol
legacy_proto_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" compatible
legacy_compat_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" version
legacy_version_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" protocol
legacy_protocol_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" compatibilityWarning
legacy_warning_field=$(cat "$LAST_OUT" || true)
if [ "$legacy_post_rc" -eq 0 ] && [ "$legacy_status" = "200" ] \
  && combined_contains_fixed "$legacy_post_out" "$legacy_post_err" '"legacyProtocol":true' \
  && [ "$legacy_proto_field" = "true" ] && [ "$legacy_compat_field" = "true" ] \
  && [ -z "$legacy_version_field" ] && [ -z "$legacy_protocol_field" ] \
  && printf '%s' "$legacy_warning_field" | grep -Fq "legacy worker protocol"; then
  case_finish "pass" "Legacy-shaped registration (no version/protocol/capabilities) accepted by current daemon with legacyProtocol=true, compatible=true, explicit legacy warning, and empty version/protocol. Actual v${PREV_VERSION} worker sends protocol 1 (verified in prev-worker-current-daemon-register)."
else
  case_finish "fail" "legacy registration precondition failed: status='${legacy_status}' legacyProtocol='${legacy_proto_field}' compatible='${legacy_compat_field}' version='${legacy_version_field}' protocol='${legacy_protocol_field}' warning='${legacy_warning_field}'."
fi

case_begin "prev-worker-current-daemon-placement-execution" "sandman-4nk" "previous-worker-current-daemon" "$PREV_TAG/worker" "$CURR_TAG/daemon" "pass" "current daemon places and executes a job on the previous worker"
run_cli_step "$CURR_BIN" "$CURR_ADDR" repo create prevw-input
step1_rc=$STEP_RC
run_cli_step "$CURR_BIN" "$CURR_ADDR" commit start prevw-input@master
prevw_cid=$(extract_first_commit_id "$LAST_OUT")
step2_rc=$STEP_RC
if [ -n "$prevw_cid" ]; then
  run_cli_step "$CURR_BIN" "$CURR_ADDR" file put "prevw-input@${prevw_cid}:f.txt" "$PAYLOAD_PREVW"
  step3_rc=$STEP_RC
  run_cli_step "$CURR_BIN" "$CURR_ADDR" commit finish "$prevw_cid"
  step4_rc=$STEP_RC
else
  step3_rc=1; step4_rc=1
fi
run_cli_step "$CURR_BIN" "$CURR_ADDR" pipeline create -f "$PIPE_PREVW"
step5_rc=$STEP_RC
case_step wait_for_pipeline_job_state "$CURR_ADDR" prevw-copy "running,queued,success,failure,killed" 30
prevw_jid=$(cat "$LAST_OUT" 2>/dev/null || true)
step6_rc=$STEP_RC
prevw_state=""
if [ -n "$prevw_jid" ]; then
  case_step wait_for_job_state "$CURR_ADDR" "$prevw_jid" "success,failure,killed" 60
  prevw_state=$(cat "$LAST_OUT" 2>/dev/null || true)
fi
run_cli_step "$CURR_BIN" "$CURR_ADDR" file get prevw-copy@master:f.txt
file_out_rc=$STEP_RC
prevw_out_file=$LAST_OUT
http_request_step GET "http://${CURR_ADDR}/api/v1/explain/placement/${prevw_jid:-missing}"
explain_out=$LAST_OUT; explain_err=$LAST_ERR
case_step pipeline_jobs_tsv "$CURR_ADDR" prevw-copy
prevw_jobs_out=$LAST_OUT
prevw_job_count=$(grep -c . "$prevw_jobs_out" || true)
if [ "$step1_rc" -eq 0 ] && [ "$step2_rc" -eq 0 ] && [ "$step3_rc" -eq 0 ] && [ "$step4_rc" -eq 0 ] \
  && [ "$step5_rc" -eq 0 ] && [ "$step6_rc" -eq 0 ] && [ "$prevw_state" = "success" ] \
  && [ "$file_out_rc" -eq 0 ] && cmp -s "$prevw_out_file" "$PAYLOAD_PREVW" \
  && combined_contains_regex "$explain_out" "$explain_err" '"worker"[[:space:]]*:[[:space:]]*"prev-worker"' \
  && [ "$prevw_job_count" -eq 1 ]; then
  case_finish "pass" "Current daemon created pipeline prevw-copy (placement compat-prev), auto-dispatched job ${prevw_jid} to previous v${PREV_VERSION} worker prev-worker, job succeeded with exact output, explain placement named prev-worker (workerKind worker), and exactly 1 job recorded."
else
  case_finish "fail" "previous worker placement/execution failed: state='${prevw_state}' job='${prevw_jid}' jobs=${prevw_job_count} explain_rc=${STEP_RC} output_rc=${file_out_rc} steps=${step1_rc},${step2_rc},${step3_rc},${step4_rc},${step5_rc},${step6_rc}."
fi

PIPE_PREVW_CANCEL="$WORK/cases/prev-worker-cancel-pipeline.json"
PIPE_PREVW_FAST="$WORK/cases/prev-worker-fast-pipeline.json"
cat > "$PIPE_PREVW_CANCEL" <<JSON
{"name":"prevw-cancel","transform":{"image":"${ACTIVE_JOB_IMAGE}","cmd":["sh","-c","sleep 20; cat \\"\$in/f.txt\\" > \\"\$OUT/f.txt\\""]},"input":{"name":"in","repo":"prevw-cancel-input","glob":"/*"},"placement":"compat-prev"}
JSON
cat > "$PIPE_PREVW_FAST" <<'JSON'
{"name":"prevw-cancel","update":true,"transform":{},"input":{"name":"in","repo":"prevw-cancel-input","glob":"/*"},"placement":"compat-prev"}
JSON
if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then prevw_cancel_expected="pass"; else prevw_cancel_expected="unsupported"; fi
case_begin "prev-worker-current-daemon-cancel-retry" "sandman-4nk" "previous-worker-current-daemon" "$PREV_TAG/worker" "$CURR_TAG/daemon" "$prevw_cancel_expected" "active job on previous worker is cancelled by host drain and retried to success after undrain"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "Drain cancellation/retry of an active job on the actual previous worker requires Docker with image ${ACTIVE_JOB_IMAGE}: ${ACTIVE_JOBS_REASON}. Registration, placement, and no-Docker execution are covered by prev-worker-current-daemon-register/placement-execution; cancellation contract is covered by the offline self-test stub." "true"
else
  run_cli_step "$CURR_BIN" "$CURR_ADDR" repo create prevw-cancel-input
  r1=$STEP_RC
  run_cli_step "$CURR_BIN" "$CURR_ADDR" commit start prevw-cancel-input@master
  c1=$(extract_first_commit_id "$LAST_OUT"); r2=$STEP_RC
  if [ -n "$c1" ]; then
    run_cli_step "$CURR_BIN" "$CURR_ADDR" file put "prevw-cancel-input@${c1}:f.txt" "$PAYLOAD_PREVW"
    r3=$STEP_RC
    run_cli_step "$CURR_BIN" "$CURR_ADDR" commit finish "$c1"
    r4=$STEP_RC
  else r3=1; r4=1; fi
  run_cli_step "$CURR_BIN" "$CURR_ADDR" pipeline create -f "$PIPE_PREVW_CANCEL"
  r5=$STEP_RC
  case_step wait_for_pipeline_job_state "$CURR_ADDR" prevw-cancel "running" 30
  cancel_jid=$(cat "$LAST_OUT" 2>/dev/null || true); r6=$STEP_RC
  case_step wait_for_host_lease "$CURR_ADDR" "prev-worker" 15
  r7=$STEP_RC
  t_cancel_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$CURR_ADDR" host drain prev-worker --cancel --reason compat-cancel --json
  drain_rc=$STEP_RC; drain_out=$LAST_OUT; drain_err=$LAST_ERR
  case_step wait_for_job_state "$CURR_ADDR" "${cancel_jid:-missing}" "killed,failure,success" 25
  cancel_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  t_cancel_end=$(now_ms)
  case_metric cancelMs $((t_cancel_end - t_cancel_start))
  http_request_step GET "http://${CURR_ADDR}/api/v1/jobs/${cancel_jid:-missing}"
  cancelled_job_out=$LAST_OUT; cancelled_job_err=$LAST_ERR
  case_step pipeline_jobs_tsv "$CURR_ADDR" prevw-cancel
  cancel_jobs_before=$LAST_OUT
  run_cli_step "$CURR_BIN" "$CURR_ADDR" host undrain prev-worker --json
  undrain_rc=$STEP_RC
  run_cli_step "$CURR_BIN" "$CURR_ADDR" pipeline update -f "$PIPE_PREVW_FAST"
  update_rc=$STEP_RC
  t_retry_start=$(now_ms)
  case_step wait_for_pipeline_job_state_excluding "$CURR_ADDR" prevw-cancel "${cancel_jid:-missing}" "success,failure,killed" 30
  retry_jid=$(cat "$LAST_OUT" 2>/dev/null || true); retry_wait_rc=$STEP_RC
  retry_state=""
  if [ -n "$retry_jid" ]; then
    case_step wait_for_job_state "$CURR_ADDR" "$retry_jid" "success,failure,killed" 30
    retry_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  fi
  t_retry_end=$(now_ms)
  case_metric retryMs $((t_retry_end - t_retry_start))
  run_cli_step "$CURR_BIN" "$CURR_ADDR" file get prevw-cancel@master:f.txt
  cancel_out_rc=$STEP_RC; cancel_out_file=$LAST_OUT
  case_step pipeline_jobs_tsv "$CURR_ADDR" prevw-cancel
  cancel_jobs_after=$LAST_OUT
  after_count=$(grep -c . "$cancel_jobs_after" || true)
  success_count=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$cancel_jobs_after")
  killed_count=$(awk -F '\t' '$2 == "killed" { n++ } END { print n+0 }' "$cancel_jobs_after")
  unique_ids=$(cut -f1 "$cancel_jobs_after" | sort -u | grep -c . || true)
  if [ "$r1" -eq 0 ] && [ "$r2" -eq 0 ] && [ "$r3" -eq 0 ] && [ "$r4" -eq 0 ] && [ "$r5" -eq 0 ] && [ "$r6" -eq 0 ] && [ "$r7" -eq 0 ] \
    && [ "$drain_rc" -eq 0 ] && [ "$undrain_rc" -eq 0 ] && [ "$update_rc" -eq 0 ] && [ "$retry_wait_rc" -eq 0 ] && [ "$retry_state" = "success" ] \
    && [ "$cancel_state" = "killed" ] \
    && combined_contains_regex "$drain_out" "$drain_err" '"cancelPolicy"[[:space:]]*:[[:space:]]*"cancel"' \
    && ( combined_contains_fixed "$drain_out" "$drain_err" "\"cancelledJobs\":[\"${cancel_jid}\"]" || combined_contains_fixed "$drain_out" "$drain_err" "$cancel_jid" ) \
    && combined_contains_fixed "$cancelled_job_out" "$cancelled_job_err" "job cancelled" \
    && [ "$cancel_out_rc" -eq 0 ] && cmp -s "$cancel_out_file" "$PAYLOAD_PREVW" \
    && [ "$after_count" -eq 2 ] && [ "$unique_ids" -eq 2 ] && [ "$killed_count" -eq 1 ] && [ "$success_count" -eq 1 ]; then
    case_finish "pass" "Active job ${cancel_jid} on previous worker was drained with cancel policy, settled killed (reason 'job cancelled') in ${CASE_METRICS[cancelMs]}ms, retried after undrain+pipeline update as job ${retry_jid} (success) in ${CASE_METRICS[retryMs]}ms with exact output; pipeline recorded exactly 2 unique jobs (1 killed, 1 success), no loss/duplication."
  else
    case_finish "fail" "cancel/retry contract failed: cancel_state='${cancel_state}' cancel_jid='${cancel_jid}' retry='${retry_jid}/${retry_state}' counts=${after_count}/${unique_ids} killed=${killed_count} success=${success_count} rc=${r1},${r2},${r3},${r4},${r5},${r6},${r7},${drain_rc},${undrain_rc},${update_rc},${retry_wait_rc} output_rc=${cancel_out_rc}."
  fi
fi

# ---- current worker -> previous daemon (sandman-ihj) ----------------------

case_begin "cur-worker-prev-daemon-register" "sandman-ihj" "current-worker-previous-daemon" "$CURR_TAG/worker" "$PREV_TAG/daemon" "pass" "current release worker registers with previous daemon and negotiates additive compatibility with version-skew warning"
case_step start_worker_instance w-curr-ihj previous "$PREV_ADDR" "$CURR_TAG" "$CURR_BIN" "curr-worker" "compat-curr"
case_step wait_for_host_registered "$PREV_ADDR" "curr-worker" "$STARTUP_TIMEOUT"
ihj_reg_rc=$STEP_RC
http_request_step GET "http://${PREV_ADDR}/api/v1/hosts"
ihj_hosts_out=$LAST_OUT
case_step json_get_host_field "$PREV_ADDR" "curr-worker" version
ihj_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$PREV_ADDR" "curr-worker" protocol
ihj_proto=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$PREV_ADDR" "curr-worker" compatible
ihj_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$PREV_ADDR" "curr-worker" compatibilityWarning
ihj_warning=$(cat "$LAST_OUT" || true)
http_request_step GET "http://${PREV_ADDR}/api/v1/capabilities"
ihj_caps_out=$LAST_OUT; ihj_caps_err=$LAST_ERR
if [ "$ihj_reg_rc" -eq 0 ] && [ "$ihj_ver" = "$CURR_VERSION" ] && [ "$ihj_proto" = "1" ] && [ "$ihj_compat" = "true" ] \
  && printf '%s' "$ihj_warning" | grep -Eq 'differs from daemon version|0\.3\.3[01].*0\.3\.30' \
  && combined_contains_regex "$ihj_caps_out" "$ihj_caps_err" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${PREV_VERSION}"'"'; then
  worker_record_started "w-curr-ihj" "$ihj_ver" "pass" ""
  case_finish "pass" "Current v${CURR_VERSION} worker registered on previous v${PREV_VERSION} daemon as version=${ihj_ver} protocol=${ihj_proto} compatible=${ihj_compat} with explicit version-skew warning; previous daemon capability document served alongside."
else
  worker_record_started "w-curr-ihj" "$ihj_ver" "fail" "registration fields incomplete"
  case_finish "fail" "current worker registration on previous daemon failed verification: version='${ihj_ver}' protocol='${ihj_proto}' compatible='${ihj_compat}' warning='${ihj_warning}'."
fi

PIPE_CURW="$WORK/cases/curr-worker-pipeline.json"
cat > "$PIPE_CURW" <<'JSON'
{"name":"curw-copy","transform":{},"input":{"name":"in","repo":"curw-input","glob":"/*"},"placement":"compat-curr"}
JSON
case_begin "cur-worker-prev-daemon-placement-execution" "sandman-ihj" "current-worker-previous-daemon" "$CURR_TAG/worker" "$PREV_TAG/daemon" "pass" "previous daemon places and executes a job on the current worker (additive protocol compatibility)"
run_cli_step "$PREV_BIN" "$PREV_ADDR" repo create curw-input
q1=$STEP_RC
run_cli_step "$PREV_BIN" "$PREV_ADDR" commit start curw-input@master
curw_cid=$(extract_first_commit_id "$LAST_OUT"); q2=$STEP_RC
if [ -n "$curw_cid" ]; then
  run_cli_step "$PREV_BIN" "$PREV_ADDR" file put "curw-input@${curw_cid}:f.txt" "$PAYLOAD_PREVW"
  q3=$STEP_RC
  run_cli_step "$PREV_BIN" "$PREV_ADDR" commit finish "$curw_cid"
  q4=$STEP_RC
else q3=1; q4=1; fi
run_cli_step "$PREV_BIN" "$PREV_ADDR" pipeline create -f "$PIPE_CURW"
q5=$STEP_RC
case_step wait_for_pipeline_job_state "$PREV_ADDR" curw-copy "running,queued,success,failure,killed" 30
curw_jid=$(cat "$LAST_OUT" 2>/dev/null || true); q6=$STEP_RC
curw_state=""
if [ -n "$curw_jid" ]; then
  case_step wait_for_job_state "$PREV_ADDR" "$curw_jid" "success,failure,killed" 60
  curw_state=$(cat "$LAST_OUT" 2>/dev/null || true)
fi
run_cli_step "$PREV_BIN" "$PREV_ADDR" file get curw-copy@master:f.txt
curw_out_rc=$STEP_RC; curw_out_file=$LAST_OUT
if [ "$q1" -eq 0 ] && [ "$q2" -eq 0 ] && [ "$q3" -eq 0 ] && [ "$q4" -eq 0 ] && [ "$q5" -eq 0 ] && [ "$q6" -eq 0 ] \
  && [ "$curw_state" = "success" ] && [ "$curw_out_rc" -eq 0 ] && cmp -s "$curw_out_file" "$PAYLOAD_PREVW"; then
  case_finish "pass" "Previous v${PREV_VERSION} daemon dispatched job ${curw_jid} to current v${CURR_VERSION} worker (placement compat-curr); job succeeded with exact output."
else
  case_finish "fail" "current worker execution on previous daemon failed: state='${curw_state}' job='${curw_jid}' rc=${q1},${q2},${q3},${q4},${q5},${q6},${curw_out_rc}."
fi

case_begin "cur-worker-prev-daemon-refuse-protocol" "sandman-ihj" "capability-refusal" "incompatible protocol 2 worker declaration" "$PREV_TAG/daemon" "fail" "previous daemon refuses unsupported worker protocol 2 with HTTP 426 before registry mutation"
http_request_step POST "http://${PREV_ADDR}/api/v1/hosts" '{"name":"incompatible-proto","addr":"127.0.0.1:59998","labels":["compat"],"streamInputs":true,"version":"0.3.31","protocol":2,"capabilities":["streamInputs"]}'
proto_refuse_out=$LAST_OUT; proto_refuse_err=$LAST_ERR; proto_refuse_rc=$STEP_RC
proto_status=$(http_status "$proto_refuse_out" || true)
case_step host_registered "$PREV_ADDR" "incompatible-proto"
proto_present_rc=$STEP_RC
if [ "$proto_refuse_rc" -eq 0 ] && [ "$proto_status" = "426" ] \
  && combined_contains_fixed "$proto_refuse_out" "$proto_refuse_err" "incompatible worker protocol" \
  && combined_contains_fixed "$proto_refuse_out" "$proto_refuse_err" "protocol 2" \
  && [ "$proto_present_rc" -ne 0 ]; then
  case_finish "fail" "Previous daemon ${PREV_TAG} refused protocol 2 with HTTP 426 'incompatible worker protocol: worker protocol 2 is not supported...' and did not register the host. Actual v${CURR_VERSION} worker declares protocol 1; explicit refusal is pinned with an incompatible declaration against the actual previous daemon." "true"
else
  case_finish "fail" "protocol refusal had unexpected result: status='${proto_status}' host_present_rc=${proto_present_rc} rc=${proto_refuse_rc}." "false"
fi

case_begin "cur-worker-prev-daemon-refuse-major" "sandman-ihj" "capability-refusal" "major-version 1.0.0 worker declaration" "$PREV_TAG/daemon" "fail" "previous daemon refuses major-version 1.0.0 worker with HTTP 426 before registry mutation"
http_request_step POST "http://${PREV_ADDR}/api/v1/hosts" '{"name":"incompatible-major","addr":"127.0.0.1:59997","labels":["compat"],"streamInputs":true,"version":"1.0.0","protocol":1,"capabilities":["streamInputs"]}'
major_refuse_out=$LAST_OUT; major_refuse_err=$LAST_ERR; major_refuse_rc=$STEP_RC
major_status=$(http_status "$major_refuse_out" || true)
case_step host_registered "$PREV_ADDR" "incompatible-major"
major_present_rc=$STEP_RC
if [ "$major_refuse_rc" -eq 0 ] && [ "$major_status" = "426" ] \
  && combined_contains_fixed "$major_refuse_out" "$major_refuse_err" "incompatible worker protocol" \
  && combined_contains_regex "$major_refuse_out" "$major_refuse_err" 'major 1.*daemon version|has major 1' \
  && [ "$major_present_rc" -ne 0 ]; then
  case_finish "fail" "Previous daemon ${PREV_TAG} refused major-version 1.0.0 worker declaration with HTTP 426 'incompatible worker protocol: ... has major 1 ...' and did not register the host. Actual v${CURR_VERSION} worker shares major 0 and is accepted with a skew warning as recorded in cur-worker-prev-daemon-register." "true"
else
  case_finish "fail" "major-version refusal had unexpected result: status='${major_status}' host_present_rc=${major_present_rc} rc=${major_refuse_rc}." "false"
fi

# ---- mixed-version fleet rolling upgrade (sandman-837) --------------------

PAYLOAD_ROLL="$WORK/cases/rolling-payload.txt"
printf 'rolling-upgrade-payload\n' > "$PAYLOAD_ROLL"
PIPE_ROLL_WAIT="$WORK/cases/roll-wait-pipeline.json"
PIPE_ROLL_CANCEL="$WORK/cases/roll-cancel-pipeline.json"
PIPE_ROLL_CANCEL_FAST="$WORK/cases/roll-cancel-fast-pipeline.json"
cat > "$PIPE_ROLL_WAIT" <<JSON
{"name":"rollwait","transform":{"image":"${ACTIVE_JOB_IMAGE}","cmd":["sh","-c","sleep 2; cat \\"\$in/f.txt\\" > \\"\$OUT/f.txt\\""]},"input":{"name":"in","repo":"rollwait-input","glob":"/*"},"placement":"prevwait"}
JSON
cat > "$PIPE_ROLL_CANCEL" <<JSON
{"name":"rollcancel","transform":{"image":"${ACTIVE_JOB_IMAGE}","cmd":["sh","-c","sleep 20; cat \\"\$in/f.txt\\" > \\"\$OUT/f.txt\\""]},"input":{"name":"in","repo":"rollcancel-input","glob":"/*"},"placement":"prevcancel"}
JSON
cat > "$PIPE_ROLL_CANCEL_FAST" <<'JSON'
{"name":"rollcancel","update":true,"transform":{},"input":{"name":"in","repo":"rollcancel-input","glob":"/*"},"placement":"prevcancel"}
JSON

case_begin "mixed-fleet-registration" "sandman-837" "mixed-version-fleet" "$PREV_TAG+$CURR_TAG/workers" "$CURR_TAG/daemon" "pass" "mixed-version previous and current workers register compatibly on current daemon"
case_step start_daemon_instance "roll-current" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/roll-current"
ROLL_ADDR=${DAEMON_ADDR_BY_INSTANCE[roll-current]}
case_step start_worker_instance w-roll-prev-a roll-current "$ROLL_ADDR" "$PREV_TAG" "$PREV_BIN" "roll-prev-a" "roll,prevwait"
case_step start_worker_instance w-roll-prev-b roll-current "$ROLL_ADDR" "$PREV_TAG" "$PREV_BIN" "roll-prev-b" "roll,prevcancel"
case_step start_worker_instance w-roll-curr roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-curr" "roll,curronly"
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-a" "$STARTUP_TIMEOUT"
rpa_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-b" "$STARTUP_TIMEOUT"
rpb_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-curr" "$STARTUP_TIMEOUT"
rc_rc=$STEP_RC
http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts"
roll_hosts_out=$LAST_OUT
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a" version
rpa_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b" version
rpb_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" version
rc_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a" compatible
rpa_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b" compatible
rpb_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" compatible
rc_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a" compatibilityWarning
rpa_warn=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" compatibilityWarning
rc_warn=$(cat "$LAST_OUT" || true)
if [ "$rpa_rc" -eq 0 ] && [ "$rpb_rc" -eq 0 ] && [ "$rc_rc" -eq 0 ] \
  && [ "$rpa_ver" = "$PREV_VERSION" ] && [ "$rpb_ver" = "$PREV_VERSION" ] && [ "$rc_ver" = "$CURR_VERSION" ] \
  && [ "$rpa_compat" = "true" ] && [ "$rpb_compat" = "true" ] && [ "$rc_compat" = "true" ] \
  && printf '%s' "$rpa_warn" | grep -Eq 'differs from daemon version|0\.3\.3[01].*0\.3\.31' \
  && [ -z "$rc_warn" ] \
  && contains_regex "$roll_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-a"' \
  && contains_regex "$roll_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-b"' \
  && contains_regex "$roll_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-curr"'; then
  worker_record_started "w-roll-prev-a" "$rpa_ver" "pass" ""
  worker_record_started "w-roll-prev-b" "$rpb_ver" "pass" ""
  worker_record_started "w-roll-curr" "$rc_ver" "pass" ""
  case_finish "pass" "Mixed fleet registered on current v${CURR_VERSION} daemon: roll-prev-a and roll-prev-b are v${PREV_VERSION} compatible=true with explicit skew warning; roll-curr is v${CURR_VERSION} compatible=true with no warning."
else
  case_finish "fail" "mixed-fleet registration failed: prev-a='${rpa_ver}/${rpa_compat}' prev-b='${rpb_ver}/${rpb_compat}' curr='${rc_ver}/${rc_compat}' currWarning='${rc_warn}' rc=${rpa_rc},${rpb_rc},${rc_rc}."
fi

if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then roll_wait_expected="pass"; else roll_wait_expected="unsupported"; fi
case_begin "rolling-wait-drain-active-job" "sandman-837" "rolling-upgrade" "$PREV_TAG/worker(active job)" "$CURR_TAG/worker replacement" "$roll_wait_expected" "drain old worker with wait policy during an active job; job completes once and replacement current worker converges"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "Active-job rolling drain fixture requires Docker with image ${ACTIVE_JOB_IMAGE}: ${ACTIVE_JOBS_REASON}. Worker registration/replacement convergence is still exercised by rolling-fleet-convergence; active-job drain/cancel/retry is covered by the offline self-test stub." "true"
else
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" repo create rollwait-input
  w1=$STEP_RC
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit start rollwait-input@master
  wcid=$(extract_first_commit_id "$LAST_OUT"); w2=$STEP_RC
  if [ -n "$wcid" ]; then
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" file put "rollwait-input@${wcid}:f.txt" "$PAYLOAD_ROLL"
    w3=$STEP_RC
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit finish "$wcid"
    w4=$STEP_RC
  else w3=1; w4=1; fi
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline create -f "$PIPE_ROLL_WAIT"
  w5=$STEP_RC
  case_step wait_for_pipeline_job_state "$ROLL_ADDR" rollwait "running" 30
  wait_jid=$(cat "$LAST_OUT" 2>/dev/null || true); w6=$STEP_RC
  case_step wait_for_host_lease "$ROLL_ADDR" "roll-prev-a" 15
  w7=$STEP_RC
  http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts/drain"
  wait_pre_drain=$LAST_OUT; wait_pre_drain_err=$LAST_ERR
  t_drain_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" host drain roll-prev-a --timeout 15s --cancel-policy wait --wait --wait-timeout 25s --reason rolling-upgrade --json
  wait_drain_rc=$STEP_RC; wait_drain_out=$LAST_OUT; wait_drain_err=$LAST_ERR
  t_drain_end=$(now_ms)
  case_metric drainWaitMs $((t_drain_end - t_drain_start))
  case_step wait_for_job_state "$ROLL_ADDR" "${wait_jid:-missing}" "success,failure,killed" 30
  wait_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" file get rollwait@master:f.txt
  wait_out_rc=$STEP_RC; wait_out_file=$LAST_OUT
  http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts/drain"
  wait_post_drain=$LAST_OUT; wait_post_drain_err=$LAST_ERR
  case_step stop_worker_instance w-roll-prev-a 15
  case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-a" 15
  t_reg_start=$(now_ms)
  case_step start_worker_if_missing w-roll-prev-a-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-a-v2" "roll,prevwait"
  case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-a-v2" "$STARTUP_TIMEOUT"
  t_reg_end=$(now_ms)
  wreg_ok=$STEP_RC
  case_metric registerMs $((t_reg_end - t_reg_start))
  case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a-v2" version
  repl_ver=$(cat "$LAST_OUT" || true)
  worker_record_started "w-roll-prev-a-v2" "$repl_ver" "pass" ""
  t_rerun_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline run rollwait --wait
  wait_rerun_rc=$STEP_RC; wait_rerun_out=$LAST_OUT; wait_rerun_err=$LAST_ERR
  t_rerun_end=$(now_ms)
  case_metric rerunMs $((t_rerun_end - t_rerun_start))
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" file get rollwait@master:f.txt
  rerun_out_rc=$STEP_RC; rerun_out_file=$LAST_OUT
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollwait
  wait_jobs_out=$LAST_OUT
  wait_job_count=$(grep -c . "$wait_jobs_out" || true)
  wait_unique=$(cut -f1 "$wait_jobs_out" | sort -u | grep -c . || true)
  wait_success=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$wait_jobs_out")
  rerun_jid=$(sed -n 's/^job \([^ ]*\) started.*/\1/p' "$wait_rerun_out" | head -n 1)
  http_request_step GET "http://${ROLL_ADDR}/api/v1/explain/placement/${rerun_jid:-missing}"
  wait_explain_out=$LAST_OUT; wait_explain_err=$LAST_ERR
  if [ "$w1" -eq 0 ] && [ "$w2" -eq 0 ] && [ "$w3" -eq 0 ] && [ "$w4" -eq 0 ] && [ "$w5" -eq 0 ] && [ "$w6" -eq 0 ] && [ "$w7" -eq 0 ] \
    && [ "$wait_drain_rc" -eq 0 ] && [ "$wait_state" = "success" ] && [ "$wait_rerun_rc" -eq 0 ] \
    && combined_contains_regex "$wait_pre_drain" "$wait_pre_drain_err" '"inFlight"[[:space:]]*:[[:space:]]*[1-9]' \
    && combined_contains_regex "$wait_drain_out" "$wait_drain_err" '"cancelPolicy"[[:space:]]*:[[:space:]]*"wait"' \
    && combined_contains_regex "$wait_drain_out" "$wait_drain_err" '"inFlight"[[:space:]]*:[[:space:]]*0' \
    && [ "$wait_out_rc" -eq 0 ] && cmp -s "$wait_out_file" "$PAYLOAD_ROLL" \
    && [ "$rerun_out_rc" -eq 0 ] && cmp -s "$rerun_out_file" "$PAYLOAD_ROLL" \
    && [ "$wreg_ok" -eq 0 ] && [ "$repl_ver" = "$CURR_VERSION" ] \
    && [ "$wait_job_count" -eq 2 ] && [ "$wait_unique" -eq 2 ] && [ "$wait_success" -eq 2 ] \
    && combined_contains_regex "$wait_explain_out" "$wait_explain_err" '"worker"[[:space:]]*:[[:space:]]*"roll-prev-a-v2"'; then
    case_finish "pass" "Active job ${wait_jid} on old worker roll-prev-a completed successfully during wait-policy drain in ${CASE_METRICS[drainWaitMs]}ms (no cancellation, in-flight converged to 0); old worker was replaced by current v${CURR_VERSION} worker roll-prev-a-v2 in ${CASE_METRICS[registerMs]}ms; rerun succeeded in ${CASE_METRICS[rerunMs]}ms; exactly 2 unique jobs, both success, output preserved (no loss/duplication)."
  else
    case_finish "fail" "rolling wait-drain failed: state='${wait_state}' job='${wait_jid}' counts=${wait_job_count}/${wait_unique}/${wait_success} repl='${repl_ver}' wreg=${wreg_ok} rc=${w1},${w2},${w3},${w4},${w5},${w6},${w7},${wait_drain_rc},${wait_rerun_rc},${wait_out_rc},${rerun_out_rc}."
  fi
fi

if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then roll_cancel_expected="pass"; else roll_cancel_expected="unsupported"; fi
case_begin "rolling-cancel-active-job-retry" "sandman-837" "rolling-upgrade" "$PREV_TAG/worker(active job)" "$CURR_TAG/worker replacement" "$roll_cancel_expected" "drain old worker with cancel policy during an active job; job is cancelled and retried to success on replacement current worker with no loss/duplication"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "Active-job cancellation/retry rolling fixture requires Docker with image ${ACTIVE_JOB_IMAGE}: ${ACTIVE_JOBS_REASON}. Convergence without active jobs is still exercised by rolling-fleet-convergence; active cancellation/retry semantics are covered by the offline self-test stub." "true"
else
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" repo create rollcancel-input
  c1=$STEP_RC
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit start rollcancel-input@master
  ccid=$(extract_first_commit_id "$LAST_OUT"); c2=$STEP_RC
  if [ -n "$ccid" ]; then
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" file put "rollcancel-input@${ccid}:f.txt" "$PAYLOAD_ROLL"
    c3=$STEP_RC
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit finish "$ccid"
    c4=$STEP_RC
  else c3=1; c4=1; fi
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline create -f "$PIPE_ROLL_CANCEL"
  c5=$STEP_RC
  case_step wait_for_pipeline_job_state "$ROLL_ADDR" rollcancel "running" 30
  rcancel_jid=$(cat "$LAST_OUT" 2>/dev/null || true); c6=$STEP_RC
  case_step wait_for_host_lease "$ROLL_ADDR" "roll-prev-b" 15
  c7=$STEP_RC
  t_cancel_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" host drain roll-prev-b --cancel --reason rolling-cancel --json
  rcancel_drain_rc=$STEP_RC; rcancel_drain_out=$LAST_OUT; rcancel_drain_err=$LAST_ERR
  case_step wait_for_job_state "$ROLL_ADDR" "${rcancel_jid:-missing}" "killed,failure,success" 25
  rcancel_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  t_cancel_end=$(now_ms)
  case_metric cancelMs $((t_cancel_end - t_cancel_start))
  http_request_step GET "http://${ROLL_ADDR}/api/v1/jobs/${rcancel_jid:-missing}"
  rcancel_job_out=$LAST_OUT; rcancel_job_err=$LAST_ERR
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollcancel
  rcancel_before=$LAST_OUT
  case_step stop_worker_instance w-roll-prev-b 15
  case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-b" 15
  t_rb_reg_start=$(now_ms)
  case_step start_worker_if_missing w-roll-prev-b-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-b-v2" "roll,prevcancel"
  case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-b-v2" "$STARTUP_TIMEOUT"
  rbrepl_ok=$STEP_RC
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline update -f "$PIPE_ROLL_CANCEL_FAST"
  rcancel_update_rc=$STEP_RC
  t_retry_start=$(now_ms)
  case_step wait_for_pipeline_job_state_excluding "$ROLL_ADDR" rollcancel "${rcancel_jid:-missing}" "success,failure,killed" 30
  rcancel_retry_jid=$(cat "$LAST_OUT" 2>/dev/null || true); rcancel_retry_wait=$STEP_RC
  rcancel_retry_state=""
  if [ -n "$rcancel_retry_jid" ]; then
    case_step wait_for_job_state "$ROLL_ADDR" "$rcancel_retry_jid" "success,failure,killed" 30
    rcancel_retry_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  fi
  t_retry_end=$(now_ms)
  case_metric retryMs $((t_retry_end - t_retry_start))
  case_metric replacementRegisterMs $((t_retry_end - t_rb_reg_start))
  case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b-v2" version
  rbrepl_ver=$(cat "$LAST_OUT" || true)
  worker_record_started "w-roll-prev-b-v2" "$rbrepl_ver" "pass" ""
  http_request_step GET "http://${ROLL_ADDR}/api/v1/explain/placement/${rcancel_retry_jid:-missing}"
  rcancel_explain_out=$LAST_OUT; rcancel_explain_err=$LAST_ERR
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" file get rollcancel@master:f.txt
  rcancel_out_rc=$STEP_RC; rcancel_out_file=$LAST_OUT
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollcancel
  rcancel_after=$LAST_OUT
  rcancel_count=$(grep -c . "$rcancel_after" || true)
  rcancel_unique=$(cut -f1 "$rcancel_after" | sort -u | grep -c . || true)
  rcancel_killed=$(awk -F '\t' '$2 == "killed" { n++ } END { print n+0 }' "$rcancel_after")
  rcancel_success=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$rcancel_after")
  if [ "$c1" -eq 0 ] && [ "$c2" -eq 0 ] && [ "$c3" -eq 0 ] && [ "$c4" -eq 0 ] && [ "$c5" -eq 0 ] && [ "$c6" -eq 0 ] && [ "$c7" -eq 0 ] \
    && [ "$rcancel_drain_rc" -eq 0 ] && [ "$rcancel_state" = "killed" ] && [ "$rcancel_update_rc" -eq 0 ] && [ "$rcancel_retry_wait" -eq 0 ] && [ "$rcancel_retry_state" = "success" ] \
    && combined_contains_regex "$rcancel_drain_out" "$rcancel_drain_err" '"cancelPolicy"[[:space:]]*:[[:space:]]*"cancel"' \
    && combined_contains_fixed "$rcancel_job_out" "$rcancel_job_err" "job cancelled" \
    && [ "$rbrepl_ok" -eq 0 ] && [ "$rbrepl_ver" = "$CURR_VERSION" ] \
    && combined_contains_regex "$rcancel_explain_out" "$rcancel_explain_err" '"worker"[[:space:]]*:[[:space:]]*"roll-prev-b-v2"' \
    && [ "$rcancel_out_rc" -eq 0 ] && cmp -s "$rcancel_out_file" "$PAYLOAD_ROLL" \
    && [ "$rcancel_count" -eq 2 ] && [ "$rcancel_unique" -eq 2 ] && [ "$rcancel_killed" -eq 1 ] && [ "$rcancel_success" -eq 1 ]; then
    case_finish "pass" "Active job ${rcancel_jid} on old worker roll-prev-b was cancelled by drain in ${CASE_METRICS[cancelMs]}ms (state killed, reason 'job cancelled'); old worker was replaced by current v${CURR_VERSION} worker roll-prev-b-v2 (registered within ${CASE_METRICS[replacementRegisterMs]}ms); pipeline update triggered retry job ${rcancel_retry_jid} placed on roll-prev-b-v2 and succeeded in ${CASE_METRICS[retryMs]}ms with exact output; exactly 2 unique jobs (1 killed, 1 success), no loss/duplication."
  else
    case_finish "fail" "rolling cancel/retry failed: state='${rcancel_state}' job='${rcancel_jid}' retry='${rcancel_retry_jid}/${rcancel_retry_state}' counts=${rcancel_count}/${rcancel_unique}/${rcancel_killed}/${rcancel_success} repl='${rbrepl_ver}' rbrepl=${rbrepl_ok} rc=${c1},${c2},${c3},${c4},${c5},${c6},${c7},${rcancel_drain_rc},${rcancel_update_rc},${rcancel_retry_wait},${rcancel_out_rc}."
  fi
fi

case_begin "rolling-fleet-convergence" "sandman-837" "rolling-upgrade" "mixed $PREV_TAG/$CURR_TAG workers" "$CURR_TAG fleet" "pass" "rolling replacement converges fleet to current-version workers with no incompatible/stale hosts and records convergence timing"
t_converge_start=$(now_ms)
case_step stop_worker_instance w-roll-prev-a 15
case_step stop_worker_instance w-roll-prev-b 15
case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-a" 15
case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-b" 15
case_step start_worker_if_missing w-roll-prev-a-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-a-v2" "roll,prevwait"
case_step start_worker_if_missing w-roll-prev-b-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-b-v2" "roll,prevcancel"
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-a-v2" "$STARTUP_TIMEOUT"
conv_a_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-b-v2" "$STARTUP_TIMEOUT"
conv_b_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-curr" "$STARTUP_TIMEOUT"
conv_c_rc=$STEP_RC
t_converge_end=$(now_ms)
case_metric convergeMs $((t_converge_end - t_converge_start))
http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts"
conv_hosts_out=$LAST_OUT
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a-v2" version
conv_a_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b-v2" version
conv_b_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" version
conv_c_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a-v2" compatibilityWarning
conv_a_warn=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b-v2" compatibilityWarning
conv_b_warn=$(cat "$LAST_OUT" || true)
worker_record_started "w-roll-prev-a-v2" "$conv_a_ver" "pass" ""
worker_record_started "w-roll-prev-b-v2" "$conv_b_ver" "pass" ""
old_a_present=0; old_b_present=0
if contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-a"'; then old_a_present=1; fi
if contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-b"'; then old_b_present=1; fi
if [ "$conv_a_rc" -eq 0 ] && [ "$conv_b_rc" -eq 0 ] && [ "$conv_c_rc" -eq 0 ] \
  && [ "$conv_a_ver" = "$CURR_VERSION" ] && [ "$conv_b_ver" = "$CURR_VERSION" ] && [ "$conv_c_ver" = "$CURR_VERSION" ] \
  && [ -z "$conv_a_warn" ] && [ -z "$conv_b_warn" ] \
  && [ "$old_a_present" -eq 0 ] && [ "$old_b_present" -eq 0 ] \
  && contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-a-v2"' \
  && contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-b-v2"'; then
  case_finish "pass" "Fleet converged to current v${CURR_VERSION} workers roll-prev-a-v2, roll-prev-b-v2, roll-curr with compatible=true and no compatibility warnings; previous-version host names absent; convergence observed in ${CASE_METRICS[convergeMs]}ms (all workers verified registered)."
else
  case_finish "fail" "fleet did not converge as expected: versions='${conv_a_ver}','${conv_b_ver}','${conv_c_ver}' warnings='${conv_a_warn}','${conv_b_warn}' old_present=${old_a_present},${old_b_present} rc=${conv_a_rc},${conv_b_rc},${conv_c_rc}."
fi

if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then roll_acct_expected="pass"; else roll_acct_expected="unsupported"; fi
case_begin "rolling-job-accounting-no-loss-duplication" "sandman-837" "rolling-upgrade" "$PREV_TAG+$CURR_TAG/jobs" "$CURR_TAG/daemon" "$roll_acct_expected" "rolling-upgrade fixtures record every job exactly once with expected terminal outcomes and no duplicate/lost jobs"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "No active-job fixtures were executed because Docker/image ${ACTIVE_JOB_IMAGE} is unavailable (${ACTIVE_JOBS_REASON}); job accounting for active rolling upgrades is not applicable. Offline self-test stub exercises this accounting path." "true"
else
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollwait
  acct_wait=$LAST_OUT
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollcancel
  acct_cancel=$LAST_OUT
  http_request_step GET "http://${ROLL_ADDR}/api/v1/jobs"
  acct_all_out=$LAST_OUT; acct_all_err=$LAST_ERR
  wait_n=$(grep -c . "$acct_wait" || true)
  wait_u=$(cut -f1 "$acct_wait" | sort -u | grep -c . || true)
  wait_success_n=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$acct_wait")
  cancel_n=$(grep -c . "$acct_cancel" || true)
  cancel_u=$(cut -f1 "$acct_cancel" | sort -u | grep -c . || true)
  cancel_killed_n=$(awk -F '\t' '$2 == "killed" { n++ } END { print n+0 }' "$acct_cancel")
  cancel_success_n=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$acct_cancel")
  overlap=$(comm -12 <(cut -f1 "$acct_wait" | sort) <(cut -f1 "$acct_cancel" | sort) | grep -c . || true)
  if [ "$wait_n" -eq 2 ] && [ "$wait_u" -eq 2 ] && [ "$wait_success_n" -eq 2 ] \
    && [ "$cancel_n" -eq 2 ] && [ "$cancel_u" -eq 2 ] && [ "$cancel_killed_n" -eq 1 ] && [ "$cancel_success_n" -eq 1 ] \
    && [ "$overlap" -eq 0 ] \
    && combined_contains_regex "$acct_all_out" "$acct_all_err" '"pipeline"[[:space:]]*:[[:space:]]*"rollwait"' \
    && combined_contains_regex "$acct_all_out" "$acct_all_err" '"pipeline"[[:space:]]*:[[:space:]]*"rollcancel"'; then
    case_finish "pass" "Job accounting across the rolling fixture: rollwait has 2 unique ids (2 success), rollcancel has 2 unique ids (1 killed, 1 success), zero id overlap, all durable job records present (2+2=4 total) with no loss or duplication."
  else
    case_finish "fail" "job accounting mismatch: rollwait=${wait_n}/${wait_u}/${wait_success_n} rollcancel=${cancel_n}/${cancel_u}/${cancel_killed_n}/${cancel_success_n} overlap=${overlap}."
  fi
fi

# ---- previous state/backup -> current daemon (sandman-z0f) ----------------

PAYLOAD_UPGRADE="$WORK/cases/upgrade-prev-payload.txt"
printf 'previous-release-state-payload\n' > "$PAYLOAD_UPGRADE"
PAYLOAD_CURRENT_STATE="$WORK/cases/downgrade-current-payload.txt"
printf 'current-release-state-payload\n' > "$PAYLOAD_CURRENT_STATE"
PIPE_UPCOPY="$WORK/cases/upcopy-pipeline.json"
cat > "$PIPE_UPCOPY" <<'JSON'
{"name":"upcopy","transform":{},"input":{"name":"in","repo":"uprepo","glob":"/*"}}
JSON
PIPE_CURCOPY="$WORK/cases/curcopy-pipeline.json"
cat > "$PIPE_CURCOPY" <<'JSON'
{"name":"curcopy","transform":{},"input":{"name":"in","repo":"currepo","glob":"/*"}}
JSON
UPGRADE_BACKUP="$WORK/backups/upgrade-prev.tar.gz"
DOWNGRADE_BACKUP="$WORK/backups/current-pre-downgrade.tar.gz"

case_begin "prev-state-current-migrate-start" "sandman-z0f" "previous-state-current-daemon" "$PREV_TAG/state" "$CURR_TAG/daemon" "pass" "state created by previous daemon loads and starts under current daemon with metadata preserved"
case_step start_daemon_instance "upgrade-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/upgrade-prev"
UP_PREV_ADDR=${DAEMON_ADDR_BY_INSTANCE[upgrade-prev]}
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" repo create uprepo
z1=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" commit start uprepo@master
up_cid=$(extract_first_commit_id "$LAST_OUT"); z2=$STEP_RC
if [ -n "$up_cid" ]; then
  run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" file put "uprepo@${up_cid}:f.txt" "$PAYLOAD_UPGRADE"
  z3=$STEP_RC
  run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" commit finish "$up_cid"
  z4=$STEP_RC
else z3=1; z4=1; fi
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" tag put up-tag "$PAYLOAD_UPGRADE"
z5=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" pipeline create -f "$PIPE_UPCOPY"
z6=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" pipeline run upcopy --wait
z7=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" job list --json
prev_jobs_before=$LAST_OUT
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" backup "$UPGRADE_BACKUP"
z8=$STEP_RC
run_local_step "$PREV_BIN" backup verify "$UPGRADE_BACKUP"
z9=$STEP_RC
case_step stop_daemon_instance "upgrade-prev"
z10=$STEP_RC
case_step start_daemon_instance "upgrade-current" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/upgrade-prev"
z11=$STEP_RC
UP_CURR_ADDR=${DAEMON_ADDR_BY_INSTANCE[upgrade-current]}
case_step grep -E 'sandmand|metadata migration' "$WORK/logs/upgrade-current-daemon.log"
curr_start_log=$LAST_OUT
case_step cat "$WORK/state/upgrade-prev/metadata/versions.json"
meta_out=$LAST_OUT
case_step test ! -e "$WORK/state/upgrade-prev/metadata/migration.json"
z12=$STEP_RC
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" repo list --json
z13=$STEP_RC; up_repos_out=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" file get uprepo@master:f.txt
z14=$STEP_RC; up_file_out=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" job list --json
z15=$STEP_RC; up_jobs_out=$LAST_OUT
if [ "$z1" -eq 0 ] && [ "$z2" -eq 0 ] && [ "$z3" -eq 0 ] && [ "$z4" -eq 0 ] && [ "$z5" -eq 0 ] && [ "$z6" -eq 0 ] && [ "$z7" -eq 0 ] \
  && [ "$z8" -eq 0 ] && [ "$z9" -eq 0 ] && [ "$z10" -eq 0 ] && [ "$z11" -eq 0 ] && [ "$z12" -eq 0 ] && [ "$z13" -eq 0 ] && [ "$z14" -eq 0 ] && [ "$z15" -eq 0 ] \
  && file_nonempty "$UPGRADE_BACKUP" \
  && contains_fixed "$meta_out" '"format": "sandman-metadata"' \
  && contains_fixed "$meta_out" '"formatVersion": 1' \
  && contains_fixed "$meta_out" '"backfills"' \
  && contains_regex "$up_repos_out" '"name"[[:space:]]*:[[:space:]]*"uprepo"' \
  && cmp -s "$up_file_out" "$PAYLOAD_UPGRADE" \
  && contains_regex "$up_jobs_out" '"state"[[:space:]]*:[[:space:]]*"success"'; then
  case_finish "pass" "Previous v${PREV_VERSION} daemon created repo/commit/tag/pipeline and executed job on its state; current v${CURR_VERSION} daemon started on that state, preserved metadata/versions.json (format sandman-metadata, backfills family present), left no migration.json, and served repo/file/job data. Previous fresh-state log applied startup migration steps; between v${PREV_VERSION} and v${CURR_VERSION} the registry family versions are identical, so the current startup migration pass was an observed no-op (no pending steps; contract fixtures cover older 0->N paths)."
else
  case_finish "fail" "previous state upgrade failed: rc=${z1},${z2},${z3},${z4},${z5},${z6},${z7},${z8},${z9},${z10},${z11},${z12},${z13},${z14},${z15} metadata_ok=$(contains_fixed "$meta_out" '"format": "sandman-metadata"' && echo true || echo false)."
fi

case_begin "prev-state-current-execute" "sandman-z0f" "previous-state-current-daemon" "$PREV_TAG/state" "$CURR_TAG/daemon" "pass" "current daemon executes a new job on state created by previous daemon"
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" pipeline run upcopy --wait
exec1=$STEP_RC; exec_out=$LAST_OUT; exec_err=$LAST_ERR
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" file get upcopy@master:f.txt
exec2=$STEP_RC; exec_file=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" job list --json
exec_jobs=$LAST_OUT
if [ "$exec1" -eq 0 ] && [ "$exec2" -eq 0 ] && combined_contains_fixed "$exec_out" "$exec_err" ": success" \
  && cmp -s "$exec_file" "$PAYLOAD_UPGRADE" \
  && contains_regex "$exec_jobs" '"pipeline"[[:space:]]*:[[:space:]]*"upcopy"' \
  && contains_regex "$exec_jobs" '"state"[[:space:]]*:[[:space:]]*"success"'; then
  case_finish "pass" "Current daemon executed pipeline upcopy on upgraded previous state and produced exact output."
else
  case_finish "fail" "execution on upgraded previous state failed: rc=${exec1},${exec2} output_rc=${exec2}."
fi

case_begin "prev-backup-current-verify-restore-drill" "sandman-z0f" "previous-backup-current-daemon" "$PREV_TAG/backup" "$CURR_TAG/verify+restore" "pass" "current daemon verifies/restore-drills previous backup and starts on extracted restored state"
run_local_step "$CURR_BIN" backup verify "$UPGRADE_BACKUP"
b1=$STEP_RC; verify_out=$LAST_OUT; verify_err=$LAST_ERR
drill_dir="$WORK/tmp/drill-upgrade-prev"
case_step clean_cli_env env TMPDIR="$WORK/tmp" HOME="$WORK/home" "$CURR_BIN" backup restore-drill "$UPGRADE_BACKUP" --json --target "$drill_dir"
drill_rc=$STEP_RC; drill_out=$LAST_OUT; drill_err=$LAST_ERR
case_step mkdir -p "$WORK/state/upgrade-restored"
case_step tar -xzf "$UPGRADE_BACKUP" -C "$WORK/state/upgrade-restored"
restore_rc=$STEP_RC
case_step start_daemon_instance "upgrade-restored" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/upgrade-restored"
UP_REST_ADDR=${DAEMON_ADDR_BY_INSTANCE[upgrade-restored]}
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" repo list --json
up_rest_repos=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" file get uprepo@master:f.txt
up_rest_file_rc=$STEP_RC; up_rest_file=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" job list --json
up_rest_jobs=$LAST_OUT
case_step cat "$WORK/state/upgrade-restored/metadata/versions.json"
up_rest_meta=$LAST_OUT
case_step test ! -e "$WORK/state/upgrade-restored/metadata/migration.json"
up_rest_nomig=$STEP_RC
if [ "$b1" -eq 0 ] && combined_contains_fixed "$verify_out" "$verify_err" "verified" \
  && combined_contains_fixed "$verify_out" "$verify_err" "sandman-backup v1" \
  && [ "$drill_rc" -eq 0 ] \
  && combined_contains_fixed "$drill_out" "$drill_err" '"status": "success"' \
  && combined_contains_fixed "$drill_out" "$drill_err" '"stateInventoryOk": true' \
  && [ "$restore_rc" -eq 0 ] && [ "$up_rest_file_rc" -eq 0 ] && [ "$up_rest_nomig" -eq 0 ] \
  && cmp -s "$up_rest_file" "$PAYLOAD_UPGRADE" \
  && contains_regex "$up_rest_repos" '"name"[[:space:]]*:[[:space:]]*"uprepo"' \
  && contains_regex "$up_rest_jobs" '"state"[[:space:]]*:[[:space:]]*"success"' \
  && contains_fixed "$up_rest_meta" '"format": "sandman-metadata"'; then
  case_finish "pass" "Current daemon verified previous v${PREV_VERSION} backup (sandman-backup v1), restore-drill succeeded with stateInventoryOk=true, extracted backup into stopped state dir, started as v${CURR_VERSION}, preserved metadata/repo/file/jobs, and left no migration journal."
else
  case_finish "fail" "previous backup verify/restore/drill failed: verify=${b1} drill=${drill_rc} restore=${restore_rc} file=${up_rest_file_rc} nomig=${up_rest_nomig}."
fi

case_begin "prev-backup-current-restored-execute" "sandman-z0f" "previous-backup-current-daemon" "$PREV_TAG/backup" "$CURR_TAG/daemon" "pass" "current daemon executes a job on state restored from previous backup"
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" pipeline run upcopy --wait
re1=$STEP_RC; re_out=$LAST_OUT; re_err=$LAST_ERR
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" file get upcopy@master:f.txt
re2=$STEP_RC; re_file=$LAST_OUT
if [ "$re1" -eq 0 ] && [ "$re2" -eq 0 ] && combined_contains_fixed "$re_out" "$re_err" ": success" \
  && cmp -s "$re_file" "$PAYLOAD_UPGRADE"; then
  case_finish "pass" "Current daemon executed pipeline upcopy on state restored from previous v${PREV_VERSION} backup with exact output."
else
  case_finish "fail" "execution on state restored from previous backup failed: rc=${re1},${re2}."
fi

# ---- current state -> previous binary / rollback (sandman-1hh) ------------

case_begin "supported-rollback-pre-upgrade-backup-prev-binary" "sandman-1hh" "rollback" "pre-upgrade $PREV_TAG backup" "$PREV_TAG binary" "pass" "supported rollback: restore verified pre-upgrade backup into stopped state dir and start previous binary"
case_step mkdir -p "$WORK/state/rollback-prev"
case_step tar -xzf "$UPGRADE_BACKUP" -C "$WORK/state/rollback-prev"
rb_tar_rc=$STEP_RC
case_step start_daemon_instance "rollback-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/rollback-prev"
RB_ADDR=${DAEMON_ADDR_BY_INSTANCE[rollback-prev]}
run_cli_step "$PREV_BIN" "$RB_ADDR" repo list --json
rb_repos=$LAST_OUT
run_cli_step "$PREV_BIN" "$RB_ADDR" file get uprepo@master:f.txt
rb_file_rc=$STEP_RC; rb_file=$LAST_OUT
run_cli_step "$PREV_BIN" "$RB_ADDR" job list --json
rb_jobs=$LAST_OUT
run_cli_step "$PREV_BIN" "$RB_ADDR" pipeline run upcopy --wait
rb_exec=$STEP_RC; rb_exec_out=$LAST_OUT; rb_exec_err=$LAST_ERR
run_cli_step "$PREV_BIN" "$RB_ADDR" file get upcopy@master:f.txt
rb_exec_file_rc=$STEP_RC; rb_exec_file=$LAST_OUT
if [ "$rb_tar_rc" -eq 0 ] && [ "$rb_file_rc" -eq 0 ] && [ "$rb_exec" -eq 0 ] && [ "$rb_exec_file_rc" -eq 0 ] \
  && cmp -s "$rb_file" "$PAYLOAD_UPGRADE" && cmp -s "$rb_exec_file" "$PAYLOAD_UPGRADE" \
  && contains_regex "$rb_repos" '"name"[[:space:]]*:[[:space:]]*"uprepo"' \
  && contains_regex "$rb_jobs" '"state"[[:space:]]*:[[:space:]]*"success"' \
  && combined_contains_fixed "$rb_exec_out" "$rb_exec_err" ": success"; then
  case_finish "pass" "Pre-upgrade v${PREV_VERSION} backup restored into a stopped empty state dir; previous v${PREV_VERSION} binary started, preserved repo/file/jobs, and executed a new job with exact output."
else
  case_finish "fail" "supported rollback path failed: tar=${rb_tar_rc} file=${rb_file_rc} exec=${rb_exec} execfile=${rb_exec_file_rc}."
fi

case_begin "current-state-prev-binary-supported-start" "sandman-1hh" "current-state-previous-binary" "$CURR_TAG/state" "$PREV_TAG/daemon" "pass" "current daemon state is accepted by previous binary for this release pair (observed supported read-compatible rollback)"
case_step start_daemon_instance "downgrade-seed" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/downgrade-seed"
DOWN_SEED_ADDR=${DAEMON_ADDR_BY_INSTANCE[downgrade-seed]}
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" repo create currepo
d1=$STEP_RC
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" commit start currepo@master
cur_cid=$(extract_first_commit_id "$LAST_OUT"); d2=$STEP_RC
if [ -n "$cur_cid" ]; then
  run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" file put "currepo@${cur_cid}:f.txt" "$PAYLOAD_CURRENT_STATE"
  d3=$STEP_RC
  run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" commit finish "$cur_cid"
  d4=$STEP_RC
else d3=1; d4=1; fi
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" pipeline create -f "$PIPE_CURCOPY"
d5=$STEP_RC
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" pipeline run curcopy --wait
d6=$STEP_RC
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" backup "$DOWNGRADE_BACKUP"
d7=$STEP_RC
case_step stop_daemon_instance "downgrade-seed"
d8=$STEP_RC
case_step cp -R "$WORK/state/downgrade-seed" "$WORK/state/downgrade-inplace"
d9=$STEP_RC
case_step start_daemon_instance "downgrade-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/downgrade-inplace"
DOWN_PREV_ADDR=${DAEMON_ADDR_BY_INSTANCE[downgrade-prev]}
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" version
down_ver_out=$LAST_OUT
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" repo list --json
down_repos=$LAST_OUT
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" file get currepo@master:f.txt
down_file_rc=$STEP_RC; down_file=$LAST_OUT
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" job list --json
down_jobs=$LAST_OUT
case_step cat "$WORK/state/downgrade-inplace/metadata/versions.json"
down_meta=$LAST_OUT
if [ "$d1" -eq 0 ] && [ "$d2" -eq 0 ] && [ "$d3" -eq 0 ] && [ "$d4" -eq 0 ] && [ "$d5" -eq 0 ] && [ "$d6" -eq 0 ] && [ "$d7" -eq 0 ] && [ "$d8" -eq 0 ] && [ "$d9" -eq 0 ] \
  && file_nonempty "$DOWNGRADE_BACKUP" \
  && contains_fixed "$down_ver_out" "daemon: ${PREV_VERSION}" \
  && contains_regex "$down_repos" '"name"[[:space:]]*:[[:space:]]*"currepo"' \
  && [ "$down_file_rc" -eq 0 ] && cmp -s "$down_file" "$PAYLOAD_CURRENT_STATE" \
  && contains_regex "$down_jobs" '"state"[[:space:]]*:[[:space:]]*"success"' \
  && contains_fixed "$down_meta" '"format": "sandman-metadata"'; then
  case_finish "pass" "Previous v${PREV_VERSION} binary started directly on current v${CURR_VERSION} daemon state and served repo/file/jobs with metadata preserved. Between v${PREV_VERSION} and v${CURR_VERSION} no migration family version advanced, so in-place rollback is observed read-compatible rather than refused; explicit newer-state refusal is pinned separately by current-state-prev-binary-refuses-newer-registry."
else
  case_finish "fail" "current state did not start under previous binary as expected: rc=${d1},${d2},${d3},${d4},${d5},${d6},${d7},${d8},${d9} file=${down_file_rc} version='${down_ver_out}'."
fi

case_begin "current-state-prev-binary-execute" "sandman-1hh" "current-state-previous-binary" "$CURR_TAG/state" "$PREV_TAG/daemon" "pass" "previous binary executes a new job on state produced by current daemon"
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" pipeline run curcopy --wait
de1=$STEP_RC; de_out=$LAST_OUT; de_err=$LAST_ERR
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" file get curcopy@master:f.txt
de2=$STEP_RC; de_file=$LAST_OUT
if [ "$de1" -eq 0 ] && [ "$de2" -eq 0 ] && combined_contains_fixed "$de_out" "$de_err" ": success" \
  && cmp -s "$de_file" "$PAYLOAD_CURRENT_STATE"; then
  case_finish "pass" "Previous v${PREV_VERSION} binary executed pipeline curcopy on current-state copy and produced exact output."
else
  case_finish "fail" "previous binary execution on current state failed: rc=${de1},${de2}."
fi

case_begin "current-backup-prev-binary-verify-restore" "sandman-1hh" "current-backup-previous-binary" "$CURR_TAG/backup" "$PREV_TAG/verify+restore" "pass" "previous binary verifies/restore-drills current backup and starts on extracted restored state"
run_local_step "$PREV_BIN" backup verify "$DOWNGRADE_BACKUP"
cb1=$STEP_RC; cb_verify_out=$LAST_OUT; cb_verify_err=$LAST_ERR
drill_prev_dir="$WORK/tmp/drill-current-backup-prev"
case_step clean_cli_env env TMPDIR="$WORK/tmp" HOME="$WORK/home" "$PREV_BIN" backup restore-drill "$DOWNGRADE_BACKUP" --json --target "$drill_prev_dir"
cb2=$STEP_RC; cb_drill_out=$LAST_OUT; cb_drill_err=$LAST_ERR
case_step mkdir -p "$WORK/state/current-backup-restored-prev"
case_step tar -xzf "$DOWNGRADE_BACKUP" -C "$WORK/state/current-backup-restored-prev"
cb3=$STEP_RC
case_step start_daemon_instance "current-restored-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/current-backup-restored-prev"
CUR_REST_PREV_ADDR=${DAEMON_ADDR_BY_INSTANCE[current-restored-prev]}
run_cli_step "$PREV_BIN" "$CUR_REST_PREV_ADDR" repo list --json
cb_repos=$LAST_OUT
run_cli_step "$PREV_BIN" "$CUR_REST_PREV_ADDR" file get currepo@master:f.txt
cb_file_rc=$STEP_RC; cb_file=$LAST_OUT
run_cli_step "$PREV_BIN" "$CUR_REST_PREV_ADDR" job list --json
cb_jobs=$LAST_OUT
if [ "$cb1" -eq 0 ] && combined_contains_fixed "$cb_verify_out" "$cb_verify_err" "verified" \
  && [ "$cb2" -eq 0 ] && combined_contains_fixed "$cb_drill_out" "$cb_drill_err" '"status": "success"' \
  && [ "$cb3" -eq 0 ] && [ "$cb_file_rc" -eq 0 ] && cmp -s "$cb_file" "$PAYLOAD_CURRENT_STATE" \
  && contains_regex "$cb_repos" '"name"[[:space:]]*:[[:space:]]*"currepo"' \
  && contains_regex "$cb_jobs" '"state"[[:space:]]*:[[:space:]]*"success"'; then
  case_finish "pass" "Previous v${PREV_VERSION} binary verified current v${CURR_VERSION} backup (sandman-backup v1), restore-drill succeeded, extracted backup started under previous daemon, and repo/file/jobs were preserved."
else
  case_finish "fail" "current backup compatibility with previous binary failed: verify=${cb1} drill=${cb2} extract=${cb3} file=${cb_file_rc}."
fi

case_begin "current-state-prev-binary-refuses-newer-registry" "sandman-1hh" "current-state-previous-binary" "current-state copy with newer metadata family version" "$PREV_TAG/daemon" "fail" "previous binary safely refuses state whose metadata family version exceeds its supported version, before serving and without rewriting state"
case_step cp -R "$WORK/state/downgrade-seed" "$WORK/state/newer-registry"
nr_copy=$STEP_RC
case_step bump_metadata_family_version "$WORK/state/newer-registry/metadata/versions.json" backfills 3
nr_bump=$STEP_RC
case_step sha256_file "$WORK/state/newer-registry/metadata/versions.json"
nr_before=$(cat "$LAST_OUT" 2>/dev/null || true)
nr_port=$(allocate_port)
mkdir -p "$WORK/home/refuse" "$WORK/tmp/refuse"
case_step run_bounded "$STARTUP_TIMEOUT" env \
  -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_AUTH_PASSWORD_FILE \
  -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC \
  HOME="$WORK/home/refuse" TMPDIR="$WORK/tmp/refuse" \
  "$PREV_BIN" daemon -state "$WORK/state/newer-registry" -port "$nr_port" -bind 127.0.0.1 -no-mdns \
  -runner process -name compat-refuse -job-retention 0 -job-view-retention 0
nr_rc=$STEP_RC; nr_out=$LAST_OUT; nr_err=$LAST_ERR
case_step sha256_file "$WORK/state/newer-registry/metadata/versions.json"
nr_after=$(cat "$LAST_OUT" 2>/dev/null || true)
case_step test ! -e "$WORK/state/newer-registry/metadata/migration.json"
nr_nomig=$STEP_RC
if [ "$nr_copy" -eq 0 ] && [ "$nr_bump" -eq 0 ] && [ "$nr_rc" -ne 0 ] && [ "$nr_rc" -ne 124 ] \
  && combined_contains_fixed "$nr_out" "$nr_err" "metadata migration" \
  && combined_contains_fixed "$nr_out" "$nr_err" "newer sandman release" \
  && combined_contains_fixed "$nr_out" "$nr_err" '"backfills"' \
  && combined_contains_fixed "$nr_out" "$nr_err" "newer than supported version 2" \
  && [ -n "$nr_before" ] && [ "$nr_before" = "$nr_after" ] && [ "$nr_nomig" -eq 0 ]; then
  case_finish "fail" "Actual previous v${PREV_VERSION} binary refused a current-state copy whose metadata family backfills version was bumped to 3 (higher than previous supported version 2): exited ${nr_rc} before serving with 'metadata migration: metadata written by a newer sandman release: metadata family \"backfills\" version 3 is newer than supported version 2'; versions.json bytes unchanged and no migration journal written. The fixture is a synthetic newer-registry copy because actual current v${CURR_VERSION} state is read-compatible and accepted (see current-state-prev-binary-supported-start)." "true"
else
  case_finish "fail" "newer-registry refusal precondition failed: rc=${nr_rc} unchanged=$([ "$nr_before" = "$nr_after" ] && echo true || echo false) nomig=${nr_nomig}." "false"
fi

# ---- finalize -------------------------------------------------------------

if [ "$COUNT_MISMATCH" -gt 0 ]; then
  write_results "fail" "one or more matrix cases did not match their expected outcomes (${COUNT_MISMATCH} mismatch(es))"
  exit 1
fi
write_results "pass" ""
log "OK (${CASE_COUNT} cases: ${COUNT_PASS} pass, ${COUNT_FAIL} expected-fail, ${COUNT_UNSUPPORTED} unsupported; 0 mismatches)"
