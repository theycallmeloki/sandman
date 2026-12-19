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
# Network access and binary execution are confined to this script when it is
# run; scripts/compat-matrix-test.sh exercises it offline with fake assets.
# See docs/compatibility-binary-matrix.md.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

usage() {
  cat >&2 <<'EOF'
usage: scripts/compat-matrix.sh [flags]

  --previous TAG              previous release tag (default v0.3.30)
  --current TAG               current release tag (default v0.3.31)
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
  -h, --help                  show this help
EOF
}

log() { printf 'compat-matrix: %s\n' "$*" >&2; }
fail() { log "ERROR: $*"; exit 1; }

PREV_TAG="v0.3.30"
CURR_TAG="v0.3.31"
RELEASE_BASE_URL="https://github.com/theycallmeloki/sandman/releases/download"
FIXTURES_DIR="$repo_root/testdata/compatibility"
PLATFORM=""
CACHE_DIR=""
RESULTS_TARGET="$PWD/compat-matrix-results.json"
WORK_DIR_ARG=""
KEEP_WORK=0
PREPARE_ONLY=0
STARTUP_TIMEOUT=20
OUTPUT_LIMIT=4096

while [ $# -gt 0 ]; do
  case "$1" in
    --previous)
      [ $# -ge 2 ] || fail "--previous needs a value"
      PREV_TAG=$2; shift 2 ;;
    --current)
      [ $# -ge 2 ] || fail "--current needs a value"
      CURR_TAG=$2; shift 2 ;;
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
PREV_TAG=$(normalize_tag "$PREV_TAG")
CURR_TAG=$(normalize_tag "$CURR_TAG")
for tag in "$PREV_TAG" "$CURR_TAG"; do
  printf '%s' "$tag" | grep -Eq '^v[0-9][0-9A-Za-z._-]*$' || fail "invalid release tag: $tag"
done
[ "$PREV_TAG" != "$CURR_TAG" ] || fail "--previous and --current must be different release tags"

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
mkdir -p "$WORK/results/assets" "$WORK/results/daemons" "$WORK/results/cases" "$WORK/cases" "$WORK/backups" "$WORK/logs" "$WORK/state" "$WORK/home" "$WORK/tmp"

DAEMON_PIDS=()
DAEMON_FILES=()
ASSET_FILES=()
CASE_FILES=()
ASSET_INDEX=0
DAEMON_INDEX=0
CASE_INDEX=0
CASE_COUNT=0
COUNT_PASS=0
COUNT_FAIL=0
COUNT_UNSUPPORTED=0
COUNT_MISMATCH=0
RESULTS_WRITTEN=0
LIFECYCLE_ERROR=""

cleanup() {
  set +e
  local pid
  if [ "${#DAEMON_PIDS[@]}" -gt 0 ]; then
    for pid in "${DAEMON_PIDS[@]}"; do
      [ -n "$pid" ] || continue
      kill "$pid" 2>/dev/null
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

start_daemon() { # role tag binary expected_version
  local role=$1 tag=$2 binary=$3 expected_version=$4
  local state="$WORK/state/$role"
  local log_file="$WORK/logs/${role}-daemon.log"
  mkdir -p "$state"
  local port=""
  local attempt
  for attempt in $(seq 1 20); do
    port=$(pick_free_port || true)
    [ -n "$port" ] || break
    if ! port_in_use_list "$port"; then break; fi
    port=""
  done
  [ -n "$port" ] || fail_lifecycle "could not allocate a free loopback port for $role daemon"
  USED_PORTS+=("$port")

  local name="compat-${role}"
  local home="$WORK/home/$role" tmpdir="$WORK/tmp/$role"
  mkdir -p "$home" "$tmpdir"
  env \
    -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_AUTH_PASSWORD_FILE \
    -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC \
    HOME="$home" TMPDIR="$tmpdir" \
    "$binary" daemon -state "$state" -port "$port" -bind 127.0.0.1 -no-mdns -runner process \
    -name "$name" -job-retention 0 -job-view-retention 0 >"$log_file" 2>&1 &
  local pid=$!
  DAEMON_PIDS+=("$pid")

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
    local err="daemon failed to become ready on 127.0.0.1:${port} within ${STARTUP_TIMEOUT}s"
    record_daemon "$role" "$tag" "$binary" "$state" "$port" "" "fail" "$err" "$log_file"
    fail_lifecycle "$err (see daemon log ${log_file})"
  fi
  version_observed=$(printf '%s' "$body" | sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
  if [ "$version_observed" != "$expected_version" ]; then
    local verr="daemon ${role} reported version '${version_observed}', expected '${expected_version}'"
    record_daemon "$role" "$tag" "$binary" "$state" "$port" "$version_observed" "fail" "$verr" "$log_file"
    fail_lifecycle "$verr"
  fi
  record_daemon "$role" "$tag" "$binary" "$state" "$port" "$version_observed" "pass" "" "$log_file"
  log "${role} daemon ${tag} ready on 127.0.0.1:${port} (version ${version_observed})"
  if [ "$role" = "previous" ]; then
    PREV_PORT=$port
    PREV_ADDR="127.0.0.1:${port}"
  else
    CURR_PORT=$port
    CURR_ADDR="127.0.0.1:${port}"
  fi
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
  CASE_STEP_N=0
  STEP_RC=0
  LAST_OUT=""
  LAST_ERR=""
  LAST_CMD=""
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
    printf '  "documentation": "docs/compatibility-binary-matrix.md",\n'
    printf '  "platform": "%s",\n' "$PLATFORM"
    printf '  "previous": "%s",\n' "$PREV_TAG"
    printf '  "current": "%s",\n' "$CURR_TAG"
    printf '  "releaseBaseUrl": "%s",\n' "$(json_escape "$RELEASE_BASE_URL")"
    printf '  "releaseFixturesDir": "%s",\n' "$(json_escape "$FIXTURES_DIR")"
    printf '  "workDir": "%s",\n' "$(json_escape "$WORK")"
    printf '  "workDirRetained": %s,\n' "$(json_bool "$([ "$kept" = true ] && echo 1 || echo 0)")"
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
    printf '    "isolation": {\n'
    printf '      "host": "127.0.0.1",\n'
    printf '      "mdnsDisabled": true,\n'
    printf '      "runner": "process",\n'
    printf '      "retentionDisabled": true,\n'
    printf '      "stateDirsUnderWorkDir": true\n'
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
log "previous=${PREV_TAG} current=${CURR_TAG} platform=${PLATFORM}"

acquire_release previous "$PREV_TAG"
acquire_release current "$CURR_TAG"

if [ "$PREPARE_ONLY" -eq 1 ]; then
  write_results "pass" ""
  exit 0
fi

# ---- start isolated daemons ----------------------------------------------

start_daemon previous "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION"
start_daemon current "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION"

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

case_begin "cur-cli-promotion-override-plan-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "fail" "current CLI promotion override plan is explicitly refused by previous daemon (no silent fallback)"
run_cli_step "$CURR_BIN" "$PREV_ADDR" promote plan promo@master --to promo@target --override-actor ops --override-reason reason
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ]; then
  case_finish "pass" "previous daemon unexpectedly accepted promotion override plan request." "false"
elif combined_contains_fixed "$out" "$err" 'unknown field "override"' && combined_contains_fixed "$out" "$err" "promote plan"; then
  case_finish "fail" "previous daemon explicitly rejected unknown promotion plan field \"override\" (exit ${rc}); current CLI surfaced the error with no fallback." "true"
else
  case_finish "fail" "previous daemon exited ${rc} but error did not identify the unsupported override field." "false"
fi

case_begin "cur-cli-promotion-override-apply-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "fail" "current CLI promotion override apply is explicitly refused by previous daemon before mutation"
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

case_begin "cur-cli-absent-capabilities-endpoint-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "unsupported" "absent /api/v1/capabilities fallback cannot be executed because v0.3.30 already serves the endpoint"
case_step curl -fsS "http://${PREV_ADDR}/api/v1/capabilities"
rc=$STEP_RC; out=$LAST_OUT
if [ "$rc" -eq 0 ] && contains_regex "$out" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${PREV_VERSION}"'"'; then
  case_finish "unsupported" "Previous daemon ${PREV_TAG} already serves /api/v1/capabilities (daemonVersion=${PREV_VERSION}); an absent-endpoint fallback is not exercisable with this release pair. Older pre-capability releases lack -no-mdns/-bind and are not started by this isolated harness; current CLI capability decoding is covered by cur-cli-capabilities-prev-daemon." "true"
else
  case_finish "fail" "precondition failed: previous daemon did not expose the expected /api/v1/capabilities document (rc=${rc})." "false"
fi

# ---- finalize -------------------------------------------------------------

if [ "$COUNT_MISMATCH" -gt 0 ]; then
  write_results "fail" "one or more matrix cases did not match their expected outcomes (${COUNT_MISMATCH} mismatch(es))"
  exit 1
fi
write_results "pass" ""
log "OK (${CASE_COUNT} cases: ${COUNT_PASS} pass, ${COUNT_FAIL} expected-fail, ${COUNT_UNSUPPORTED} unsupported; 0 mismatches)"
