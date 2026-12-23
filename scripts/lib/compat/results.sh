#!/usr/bin/env bash
# Reporting primitives for scripts/compat-matrix.sh.
#
# Owns case context/step/metric capture, assertion helpers, result fragments,
# summary counters, and the version-1 result JSON document. Sourced by the
# harness; defines functions and initial result state only (no traps/options).
#
# Each result case carries the behavior `caseGroup` (one of the seven policy
# names) alongside the historical `bead` field. The bead -> caseGroup mapping
# is deterministic so historical bead-only result documents remain readable.
# Version 1 emits both fields; the atomic version 2 migration removes `bead`.
RESULT_SCHEMA_VERSION=1
CASE_GROUPS=(
  previous-cli-current-daemon
  current-cli-previous-daemon
  previous-worker-current-daemon
  current-worker-previous-daemon
  mixed-fleet-rolling-upgrade
  previous-state-backup-current-daemon
  current-state-backup-previous-binary
)
declare -A CASE_GROUP_BY_BEAD=(
  [sandman-xix]=previous-cli-current-daemon
  [sandman-ajr]=current-cli-previous-daemon
  [sandman-4nk]=previous-worker-current-daemon
  [sandman-ihj]=current-worker-previous-daemon
  [sandman-837]=mixed-fleet-rolling-upgrade
  [sandman-z0f]=previous-state-backup-current-daemon
  [sandman-1hh]=current-state-backup-previous-binary
)
CASE_FILES=()
CASE_INDEX=0
CASE_COUNT=0
COUNT_PASS=0
COUNT_FAIL=0
COUNT_UNSUPPORTED=0
COUNT_MISMATCH=0
RESULTS_WRITTEN=0
LIFECYCLE_ERROR=""
declare -A CASE_METRICS=()
CASE_METRIC_KEYS=()

# ---- case/result helpers --------------------------------------------------

case_group_valid() {
  local candidate=$1 group
  for group in "${CASE_GROUPS[@]}"; do
    [ "$candidate" = "$group" ] && return 0
  done
  return 1
}

case_group_for_bead() { # bead
  local bead=$1 group=${CASE_GROUP_BY_BEAD[$1]:-}
  if [ -z "$group" ]; then
    log "unknown compatibility case bead '${bead}'; cannot derive caseGroup"
    return 1
  fi
  printf '%s' "$group"
}

result_case_group() { # caseGroup bead
  local group=${1:-} bead=${2:-} mapped=""
  if [ -n "$group" ] && ! case_group_valid "$group"; then
    log "invalid compatibility caseGroup '${group}'"
    return 1
  fi
  if [ -n "$bead" ]; then
    mapped=$(case_group_for_bead "$bead") || return 1
  fi
  if [ -n "$group" ] && [ -n "$mapped" ] && [ "$group" != "$mapped" ]; then
    log "caseGroup '${group}' does not match historical bead '${bead}' (${mapped})"
    return 1
  fi
  if [ -z "$group" ]; then
    group=$mapped
  fi
  if [ -z "$group" ]; then
    log "case has neither caseGroup nor a mappable historical bead"
    return 1
  fi
  printf '%s' "$group"
}

case_begin() { # id bead dimension from to expected detail [caseGroup]
  CASE_ID=$1
  CASE_BEAD=$2
  CASE_DIM=$3
  CASE_FROM=$4
  CASE_TO=$5
  CASE_EXPECTED=$6
  CASE_DESC=$7
  CASE_EXPLICIT_GROUP=${8:-}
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
  if ! CASE_GROUP=$(result_case_group "$CASE_EXPLICIT_GROUP" "$CASE_BEAD"); then
    fail "cannot determine compatibility caseGroup for case '${CASE_ID}' (bead '${CASE_BEAD}')"
  fi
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
  local group
  if ! group=$(result_case_group "${CASE_GROUP:-}" "$bead"); then
    fail "cannot determine caseGroup for case ${id}"
  fi
  {
    printf '{\n'
    printf '  "id": "%s",\n' "$id"
    printf '  "caseGroup": "%s",\n' "$group"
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
    printf '  "version": %s,\n' "$RESULT_SCHEMA_VERSION"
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
