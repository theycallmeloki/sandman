#!/usr/bin/env bash
# Isolated workspace and process lifecycle helpers for scripts/compat-matrix.sh.
#
# Owns work-directory setup/cleanup, port allocation, daemon and worker
# processes, host/HTTP/job polling, Docker active-job precondition probing,
# and CLI/local step wrappers. Sourced by the harness; defines functions and
# runtime state only. The harness installs the single EXIT trap.

DAEMON_PIDS=()
DAEMON_FILES=()
WORKER_PIDS=()
WORKER_FILES=()
DAEMON_INDEX=0
WORKER_INDEX=0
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

# ---- isolated workspace ---------------------------------------------------

initialize_workspace() {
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
}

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
