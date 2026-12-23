#!/usr/bin/env bash
# Bounded deterministic verification of the data-engineering example under
# examples/data-engineering.
#
# Builds/uses the CLI binary named by SANDMAN_BIN (the Make target passes a
# fresh temporary build) and runs run_example.py end-to-end on a disposable
# loopback process-backend daemon with a deterministic fake PostgreSQL
# protocol server. No network, Docker, PostgreSQL, cloud account, or
# pre-existing daemon state is required. Temporary state is removed on exit
# and generated Python caches under the example tree are cleaned up.
set -euo pipefail

export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0
export TZ=UTC
export LC_ALL=C.UTF-8
export LANG=C.UTF-8
unset SANDMAN_ADDR || true

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DRIVER="$ROOT/examples/data-engineering/run_example.py"

fail() {
  echo "data-engineering-example-test: FAIL: $*" >&2
  exit 1
}

command -v python3 >/dev/null 2>&1 || fail "python3 is required"
[ -f "$DRIVER" ] || fail "missing driver: $DRIVER"

SANDMAN_BIN="${SANDMAN_BIN:-}"
if [ -z "$SANDMAN_BIN" ]; then
  if command -v sandman >/dev/null 2>&1; then
    SANDMAN_BIN="$(command -v sandman)"
  elif [ -x "$ROOT/sandman" ]; then
    SANDMAN_BIN="$ROOT/sandman"
  else
    fail "sandman CLI not found; put it on PATH or set SANDMAN_BIN"
  fi
fi
[ -x "$SANDMAN_BIN" ] || fail "SANDMAN_BIN is not executable: $SANDMAN_BIN"

cleanup_caches() {
  find "$ROOT/examples/data-engineering" -type d -name __pycache__ -prune -exec rm -rf {} + 2>/dev/null || true
}
trap cleanup_caches EXIT INT TERM

python3 "$DRIVER" --sandman "$SANDMAN_BIN" --json "$@"
