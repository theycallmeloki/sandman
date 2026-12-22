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

# Focused compatibility libraries (sourced; this file owns CLI parsing,
# selection orchestration, the single EXIT trap, and end-to-end case order).
# shellcheck source=scripts/lib/compat/common.sh
source "$repo_root/scripts/lib/compat/common.sh"
# shellcheck source=scripts/lib/compat/results.sh
source "$repo_root/scripts/lib/compat/results.sh"
# shellcheck source=scripts/lib/compat/artifacts.sh
source "$repo_root/scripts/lib/compat/artifacts.sh"
# shellcheck source=scripts/lib/compat/environment.sh
source "$repo_root/scripts/lib/compat/environment.sh"
# shellcheck source=scripts/lib/compat/scenarios/cli-daemon.sh
source "$repo_root/scripts/lib/compat/scenarios/cli-daemon.sh"
# shellcheck source=scripts/lib/compat/scenarios/workers.sh
source "$repo_root/scripts/lib/compat/scenarios/workers.sh"
# shellcheck source=scripts/lib/compat/scenarios/rolling.sh
source "$repo_root/scripts/lib/compat/scenarios/rolling.sh"
# shellcheck source=scripts/lib/compat/scenarios/state-backup.sh
source "$repo_root/scripts/lib/compat/scenarios/state-backup.sh"
# shellcheck source=scripts/lib/compat/scenarios/rollback.sh
source "$repo_root/scripts/lib/compat/scenarios/rollback.sh"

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

require_common_tools

# ---- isolated workspace ---------------------------------------------------

initialize_workspace
trap cleanup EXIT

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

# ---- scenarios (executed in fixed order with shared fixtures) -------------

run_previous_cli_current_daemon_cases
run_current_cli_previous_daemon_cases
run_previous_worker_current_daemon_cases
run_current_worker_previous_daemon_cases
run_rolling_scenarios
run_state_backup_scenarios
run_rollback_scenarios

# ---- finalize -------------------------------------------------------------

if [ "$COUNT_MISMATCH" -gt 0 ]; then
  write_results "fail" "one or more matrix cases did not match their expected outcomes (${COUNT_MISMATCH} mismatch(es))"
  exit 1
fi
write_results "pass" ""
log "OK (${CASE_COUNT} cases: ${COUNT_PASS} pass, ${COUNT_FAIL} expected-fail, ${COUNT_UNSUPPORTED} unsupported; 0 mismatches)"
