#!/usr/bin/env bash
# Opt-in verification of the hardware-backed GPU inference example under
# examples/hardware-gpu-inference.
#
# Uses the CLI binary named by SANDMAN_BIN and runs run_example.py. When a CUDA
# driver/device is unavailable the driver reports a named SKIP diagnostic
# (no_gpu_runtime) and exits 0 unless GPU_INFERENCE_HARDWARE_REQUIRE=1 (or
# --require-gpu is passed), which fails closed instead. No CPU fallback or
# fabricated GPU result is ever emitted. No network, Docker, or third-party
# Python package is used; generated Python caches are cleaned up on exit.
set -euo pipefail

export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0
export TZ=UTC
export LC_ALL=C.UTF-8
export LANG=C.UTF-8
unset SANDMAN_ADDR || true

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DRIVER="$ROOT/examples/hardware-gpu-inference/run_example.py"

fail() {
  echo "hardware-gpu-inference-example-test: FAIL: $*" >&2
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
if [ "${GPU_INFERENCE_HARDWARE_REQUIRE:-}" = "1" ]; then
  extra+=(--require-gpu)
fi

cleanup_caches() {
  find "$ROOT/examples/hardware-gpu-inference" \
    -type d -name __pycache__ -prune -exec rm -rf {} + 2>/dev/null || true
}
trap cleanup_caches EXIT INT TERM

python3 "$DRIVER" --sandman "$SANDMAN_BIN" --json "${extra[@]}" "$@"
