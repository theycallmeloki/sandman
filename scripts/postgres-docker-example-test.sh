#!/usr/bin/env bash
# Opt-in verification of the PostgreSQL Docker workflow example under
# examples/postgres-docker-workflow.
#
# Uses the CLI binary named by SANDMAN_BIN and runs run_example.py end-to-end
# against a disposable real PostgreSQL container (default postgres:17-alpine)
# plus a disposable loopback process-backend daemon. Docker and the PostgreSQL
# image are the only external prerequisites; when unavailable the driver
# reports a clean skip unless --require-docker (or
# POSTGRES_DOCKER_EXAMPLE_REQUIRE=1) is set. No pre-existing daemon state is
# touched; the container and temporary state are removed on exit.
set -euo pipefail

export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0
export TZ=UTC
export LC_ALL=C.UTF-8
export LANG=C.UTF-8
unset SANDMAN_ADDR || true

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DRIVER="$ROOT/examples/postgres-docker-workflow/run_example.py"

fail() {
  echo "postgres-docker-example-test: FAIL: $*" >&2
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

extra=()
if [ "${POSTGRES_DOCKER_EXAMPLE_REQUIRE:-}" = "1" ]; then
  extra+=(--require-docker)
fi

cleanup_caches() {
  find "$ROOT/examples/postgres-docker-workflow" \
    -type d -name __pycache__ -prune -exec rm -rf {} + 2>/dev/null || true
}
trap cleanup_caches EXIT INT TERM

python3 "$DRIVER" --sandman "$SANDMAN_BIN" --json "${extra[@]}" "$@"
