#!/usr/bin/env bash
# Shared primitives for scripts/compat-matrix.sh.
#
# Sourced by the compatibility harness and its hermetic self-tests. This file
# defines functions only (plus no shell options and no traps); the harness
# keeps `set -euo pipefail` and owns process cleanup.

log() { printf 'compat-matrix: %s\n' "$*" >&2; }
fail() { log "ERROR: $*"; exit 1; }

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

# ---- required external tools ----------------------------------------------

require_common_tools() {
  local tool
  for tool in curl awk sed grep tr wc; do
    command -v "$tool" >/dev/null 2>&1 || fail "required command not found: $tool"
  done
  if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
    fail "sha256sum or shasum is required"
  fi
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    fail "sha256sum or shasum is required"
  fi
}

# ---- environment and command helpers --------------------------------------

clean_cli_env() {
  env \
    -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_AUTH_PASSWORD_FILE \
    -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC \
    "$@"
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
