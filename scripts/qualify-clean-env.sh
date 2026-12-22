#!/usr/bin/env bash
# Reproducible clean-environment operator workflow qualification runner.
#
# Executes the documented operator-experience baseline procedure
# (scripts/operator-experience-baseline.sh) in fresh isolated sandboxes,
# validates every baseline report against the expected metric set and command
# counts, aggregates structured timings and provenance, and records explicit
# manual/unrun limitations and non-claims. It never touches a live daemon,
# fleet, context file, or state directory, and it never promotes features in
# the qualification registry.
#
# Usage:
#   scripts/qualify-clean-env.sh [--bin PATH] [--samples N] [--output FILE]
#       [--captured-at RFC3339] [--baseline-script PATH] [--keep-sandbox]
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

if [ -d "${HOME}/.local/bin" ]; then
  PATH="${HOME}/.local/bin:${PATH}"
  export PATH
fi
: "${GOTOOLCHAIN:=go1.26.5}"
export GOTOOLCHAIN
export TZ=UTC
export LANG=C

usage() {
  cat <<'USAGE'
Usage: scripts/qualify-clean-env.sh [options]

Options:
  --bin PATH              sandman binary to qualify (default: build a temporary
                          binary from the current tree once for all samples)
  --samples N             number of isolated baseline samples (default: 1)
  --output FILE           write the qualification JSON report to FILE instead
                          of stdout
  --captured-at RFC3339   provenance timestamp (default: current UTC time)
  --baseline-script PATH  baseline implementation to invoke (default:
                          scripts/operator-experience-baseline.sh)
  --keep-sandbox          keep the outer temporary sandbox and print its path
  -h, --help              show this help

Every sample is measured by the baseline procedure in its own private sandbox:
sanitized environment, loopback-only daemon (-bind 127.0.0.1 -no-mdns),
temporary state/HOME/TMPDIR, and the process execution backend. The report
distinguishes automated measurements from manual/stopwatch and unrun
limitations and does not change any qualification level in the registry.
USAGE
}

die() {
  echo "qualify-clean-env: FAIL: $*" >&2
  exit 1
}

BIN_ARG=""
SAMPLES=1
OUTPUT=""
CAPTURED_AT=""
BASELINE_SCRIPT="scripts/operator-experience-baseline.sh"
KEEP_SANDBOX=0

while [ "$#" -gt 0 ]; do
  case "$1" in
    --bin)
      [ "$#" -ge 2 ] || die "--bin requires a path"
      BIN_ARG="$2"
      shift 2
      ;;
    --bin=*)
      BIN_ARG="${1#--bin=}"
      shift
      ;;
    --samples)
      [ "$#" -ge 2 ] || die "--samples requires a positive integer"
      SAMPLES="$2"
      shift 2
      ;;
    --samples=*)
      SAMPLES="${1#--samples=}"
      shift
      ;;
    --output)
      [ "$#" -ge 2 ] || die "--output requires a path"
      OUTPUT="$2"
      shift 2
      ;;
    --output=*)
      OUTPUT="${1#--output=}"
      shift
      ;;
    --captured-at)
      [ "$#" -ge 2 ] || die "--captured-at requires a timestamp"
      CAPTURED_AT="$2"
      shift 2
      ;;
    --captured-at=*)
      CAPTURED_AT="${1#--captured-at=}"
      shift
      ;;
    --baseline-script)
      [ "$#" -ge 2 ] || die "--baseline-script requires a path"
      BASELINE_SCRIPT="$2"
      shift 2
      ;;
    --baseline-script=*)
      BASELINE_SCRIPT="${1#--baseline-script=}"
      shift
      ;;
    --keep-sandbox)
      KEEP_SANDBOX=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      die "unknown argument: $1"
      ;;
  esac
done

case "$SAMPLES" in
  ''|*[!0-9]*) die "--samples must be a positive integer" ;;
esac
[ "$SAMPLES" -ge 1 ] || die "--samples must be a positive integer"

for tool in python3 mktemp; do
  command -v "$tool" >/dev/null 2>&1 || die "$tool is required"
done

if [ -z "$CAPTURED_AT" ]; then
  CAPTURED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
fi
printf '%s' "$CAPTURED_AT" | grep -Eq '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(Z|[+-][0-9]{2}:[0-9]{2})$' \
  || die "--captured-at must be an RFC3339 timestamp (for example 2026-01-01T00:00:00Z)"

BASELINE_EXEC="$(cd "$(dirname "$BASELINE_SCRIPT")" && pwd)/$(basename "$BASELINE_SCRIPT")"
[ -f "$BASELINE_EXEC" ] || die "baseline script not found: $BASELINE_SCRIPT"
[ -x "$BASELINE_EXEC" ] || die "baseline script is not executable: $BASELINE_SCRIPT"

SANDBOX="$(mktemp -d "${TMPDIR:-/tmp}/sandman-clean-env.XXXXXX")"
mkdir -p "$SANDBOX/out" "$SANDBOX/bin"

cleanup() {
  local rc=$?
  if [ "$KEEP_SANDBOX" -eq 1 ]; then
    echo "qualify-clean-env: sandbox kept at $SANDBOX" >&2
  else
    rm -rf "$SANDBOX"
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [ -n "$BIN_ARG" ]; then
  BIN="$(cd "$(dirname "$BIN_ARG")" && pwd)/$(basename "$BIN_ARG")"
  [ -x "$BIN" ] || die "binary is not executable: $BIN_ARG"
  BIN_ORIGIN="provided"
  BIN_PATH="$BIN"
  BUILD_COMMAND=""
else
  command -v go >/dev/null 2>&1 || die "go is required to build a temporary binary (or pass --bin)"
  BIN="$SANDBOX/bin/sandman"
  echo "qualify-clean-env: building temporary sandman binary" >&2
  (cd "$REPO_ROOT" && CGO_ENABLED=0 go build -trimpath -o "$BIN" .) \
    || die "go build failed"
  BIN_ORIGIN="temporary-build"
  BIN_PATH=""
  BUILD_COMMAND="CGO_ENABLED=0 go build -trimpath -o <sandbox>/bin/sandman ."
fi

BIN_SHA256="$(python3 - "$BIN" <<'PY'
import hashlib, sys
h = hashlib.sha256()
with open(sys.argv[1], "rb") as fh:
    for chunk in iter(lambda: fh.read(1024 * 1024), b""):
        h.update(chunk)
print(h.hexdigest())
PY
)"

repo_commit="unknown"
repo_dirty="unknown"
if command -v git >/dev/null 2>&1; then
  if c="$(git -C "$REPO_ROOT" rev-parse HEAD 2>/dev/null)"; then
    repo_commit="$c"
  fi
  if d="$(git -C "$REPO_ROOT" status --porcelain 2>/dev/null)"; then
    if [ -n "$d" ]; then repo_dirty="true"; else repo_dirty="false"; fi
  fi
fi

host_os="$(uname -s 2>/dev/null || echo unknown)"
host_arch="$(uname -m 2>/dev/null || echo unknown)"
host_kernel="$(uname -r 2>/dev/null || echo unknown)"
host_name="$(hostname 2>/dev/null || echo unknown)"
go_version="unknown"
if command -v go >/dev/null 2>&1; then
  go_version="$(go version 2>/dev/null || echo unknown)"
fi
python_version="$(python3 --version 2>&1 || echo unknown)"
bash_version="$(bash --version 2>/dev/null | sed -n '1p' || echo unknown)"

META_FILE="$SANDBOX/meta.json"
META_CAPTURED_AT="$CAPTURED_AT" \
META_BIN_ORIGIN="$BIN_ORIGIN" \
META_BIN_PATH="$BIN_PATH" \
META_BIN_SHA256="$BIN_SHA256" \
META_BUILD_COMMAND="$BUILD_COMMAND" \
META_REPO_COMMIT="$repo_commit" \
META_REPO_DIRTY="$repo_dirty" \
META_HOST_NAME="$host_name" \
META_HOST_OS="$host_os" \
META_HOST_ARCH="$host_arch" \
META_HOST_KERNEL="$host_kernel" \
META_GO_VERSION="$go_version" \
META_PYTHON_VERSION="$python_version" \
META_BASH_VERSION="$bash_version" \
META_GOTOOLCHAIN="$GOTOOLCHAIN" \
META_BASELINE_SCRIPT="$BASELINE_SCRIPT" \
python3 - "$META_FILE" <<'PY'
import json, os, sys

def e(name):
    return os.environ[name]

meta = {
    "capturedAt": e("META_CAPTURED_AT"),
    "generator": "scripts/qualify-clean-env.sh",
    "baselineScript": e("META_BASELINE_SCRIPT"),
    "repository": {
        "commit": e("META_REPO_COMMIT"),
        "worktreeDirty": (
            True if e("META_REPO_DIRTY") == "true"
            else False if e("META_REPO_DIRTY") == "false"
            else None
        ),
    },
    "host": {
        "hostname": e("META_HOST_NAME"),
        "os": e("META_HOST_OS"),
        "arch": e("META_HOST_ARCH"),
        "kernel": e("META_HOST_KERNEL"),
    },
    "toolchain": {
        "go": e("META_GO_VERSION"),
        "python": e("META_PYTHON_VERSION"),
        "bash": e("META_BASH_VERSION"),
        "gotoolchain": e("META_GOTOOLCHAIN"),
    },
    "binary": {
        "origin": e("META_BIN_ORIGIN"),
        "path": e("META_BIN_PATH") or None,
        "sha256": e("META_BIN_SHA256"),
        "buildCommand": e("META_BUILD_COMMAND") or None,
    },
}
with open(sys.argv[1], "w", encoding="utf-8") as fh:
    json.dump(meta, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY

sample=1
while [ "$sample" -le "$SAMPLES" ]; do
  echo "qualify-clean-env: running isolated baseline sample $sample/$SAMPLES" >&2
  sample_out="$SANDBOX/out/sample-$sample.json"
  sample_log="$SANDBOX/out/sample-$sample.stderr"
  if ! "$BASELINE_EXEC" --bin "$BIN" --output "$sample_out" 2>"$sample_log"; then
    if [ -s "$sample_log" ]; then
      sed 's/^/qualify-clean-env: baseline: /' "$sample_log" >&2
    fi
    die "baseline sample $sample failed"
  fi
  sample=$((sample + 1))
done

python3 - "$SANDBOX" "$META_FILE" "$OUTPUT" "$SAMPLES" <<'PY'
import json
import os
import statistics
import sys

sandbox, meta_path, output, samples_raw = sys.argv[1:5]
samples_count = int(samples_raw)
EXPECTED = [
    ("time_to_first_run", 3),
    ("queue_diagnosis", 2),
    ("failed_datum_identification", 2),
    ("recovery", 2),
    ("promotion", 3),
    ("restore", 3),
]
EXPECTED_ORDER = [name for name, _ in EXPECTED]
EXPECTED_COUNTS = dict(EXPECTED)
EXPECTED_TOTAL = sum(EXPECTED_COUNTS.values())


def fail(msg):
    print(f"qualify-clean-env: FAIL: {msg}", file=sys.stderr)
    sys.exit(1)


def verification_ok(value):
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return value >= 0
    if isinstance(value, str):
        return bool(value.strip())
    if isinstance(value, dict):
        return bool(value) and all(verification_ok(v) for v in value.values())
    if isinstance(value, list):
        return bool(value) and all(verification_ok(v) for v in value)
    return value is not None


with open(meta_path, encoding="utf-8") as fh:
    meta = json.load(fh)

sample_reports = []
ordered_by_sample = []
all_limitations = []
for idx in range(1, samples_count + 1):
    path = os.path.join(sandbox, "out", f"sample-{idx}.json")
    if not os.path.isfile(path):
        fail(f"sample {idx}: baseline did not write {path}")
    try:
        with open(path, encoding="utf-8") as fh:
            report = json.load(fh)
    except Exception as exc:
        fail(f"sample {idx}: baseline output is not valid JSON: {exc}")
    if not isinstance(report, dict):
        fail(f"sample {idx}: baseline output must be a JSON object")
    if report.get("schemaVersion") != 1:
        fail(f"sample {idx}: schemaVersion = {report.get('schemaVersion')!r}, want 1")
    if report.get("kind") != "operator-experience-baseline":
        fail(f"sample {idx}: kind = {report.get('kind')!r}, want 'operator-experience-baseline'")
    measurement = report.get("measurement")
    if not isinstance(measurement, dict):
        fail(f"sample {idx}: missing measurement object")
    if measurement.get("isolated") is not True:
        fail(f"sample {idx}: isolation check failed (measurement.isolated must be true)")
    if measurement.get("network") != "loopback-only":
        fail(f"sample {idx}: isolation check failed (network must be loopback-only)")
    if measurement.get("mdns") != "disabled":
        fail(f"sample {idx}: isolation check failed (mdns must be disabled)")
    if measurement.get("runner") != "process":
        fail(f"sample {idx}: runner must be the process backend")
    for field in ("environment", "clock", "command_count"):
        if not isinstance(measurement.get(field), str) or not measurement[field].strip():
            fail(f"sample {idx}: measurement.{field} must be a non-empty string")
    version = report.get("binaryVersion")
    if not isinstance(version, str) or not version.strip():
        fail(f"sample {idx}: missing binaryVersion")
    limitations = report.get("limitations")
    if (
        not isinstance(limitations, list)
        or not limitations
        or not all(isinstance(x, str) and x.strip() for x in limitations)
    ):
        fail(f"sample {idx}: limitations must be a non-empty string list")
    for limitation in limitations:
        if limitation not in all_limitations:
            all_limitations.append(limitation)
    metrics = report.get("metrics")
    if not isinstance(metrics, list):
        fail(f"sample {idx}: metrics must be a list")
    seen = {}
    for metric in metrics:
        if not isinstance(metric, dict):
            fail(f"sample {idx}: metric entry must be an object")
        name = metric.get("name")
        if name not in EXPECTED_COUNTS:
            fail(f"sample {idx}: unexpected metric {name!r}")
        if name in seen:
            fail(f"sample {idx}: duplicate metric {name!r}")
        wall = metric.get("wall_ms")
        if isinstance(wall, bool) or not isinstance(wall, int) or wall < 0:
            fail(f"sample {idx} metric {name}: wall_ms must be a non-negative integer")
        count = metric.get("command_count")
        want = EXPECTED_COUNTS[name]
        if isinstance(count, bool) or not isinstance(count, int):
            fail(f"sample {idx} metric {name}: command_count must be an integer")
        if count != want:
            fail(
                f"sample {idx} metric {name}: command_count = {count}, want {want} "
                "(command count is a qualification invariant)"
            )
        commands = metric.get("commands")
        if (
            not isinstance(commands, list)
            or len(commands) != count
            or not all(isinstance(c, str) and c.strip() for c in commands)
        ):
            fail(f"sample {idx} metric {name}: commands must list exactly {count} non-empty command templates")
        verified = metric.get("verified")
        if not isinstance(verified, dict) or not verified:
            fail(f"sample {idx} metric {name}: verified must be a non-empty object")
        for key, value in verified.items():
            if not verification_ok(value):
                fail(f"sample {idx} metric {name}: verification failed for {key!r}")
        seen[name] = metric
    missing = [name for name in EXPECTED_ORDER if name not in seen]
    if missing:
        fail(f"sample {idx}: missing expected metric(s): {', '.join(missing)}")
    ordered = [seen[name] for name in EXPECTED_ORDER]
    counts = report.get("command_counts")
    if not isinstance(counts, dict):
        fail(f"sample {idx}: missing command_counts object")
    by_metric = counts.get("by_metric")
    if not isinstance(by_metric, dict) or by_metric != EXPECTED_COUNTS:
        fail(f"sample {idx}: command_counts.by_metric = {by_metric!r}, want {EXPECTED_COUNTS!r}")
    if counts.get("total") != EXPECTED_TOTAL:
        fail(f"sample {idx}: command_counts.total = {counts.get('total')!r}, want {EXPECTED_TOTAL}")
    sample_reports.append(report)
    ordered_by_sample.append(ordered)

versions = {r.get("binaryVersion") for r in sample_reports}
if len(versions) != 1:
    fail(f"samples reported inconsistent binaryVersion values: {sorted(versions)}")
binary_version = next(iter(versions))

# Command templates must be stable across samples so command counts and
# recorded commands describe one deterministic procedure.
for name in EXPECTED_ORDER:
    templates = [
        next(m["commands"] for m in ordered if m["name"] == name)
        for ordered in ordered_by_sample
    ]
    if any(t != templates[0] for t in templates[1:]):
        fail(f"metric {name}: command templates differ across samples")

summary_metrics = []
for name in EXPECTED_ORDER:
    wall_values = []
    verified_first = None
    commands = None
    for ordered in ordered_by_sample:
        metric = next(m for m in ordered if m["name"] == name)
        wall_values.append(metric["wall_ms"])
        if verified_first is None:
            verified_first = metric["verified"]
            commands = metric["commands"]
    median = statistics.median(wall_values)
    if isinstance(median, float) and median.is_integer():
        median = int(median)
    summary_metrics.append(
        {
            "name": name,
            "commandCount": EXPECTED_COUNTS[name],
            "commands": commands,
            "wallMs": {
                "samples": wall_values,
                "min": min(wall_values),
                "max": max(wall_values),
                "median": median,
            },
            "verified": True,
            "verification": verified_first,
        }
    )

first_measurement = sample_reports[0]["measurement"]
report = {
    "schemaVersion": 1,
    "kind": "sandman-clean-environment-qualification",
    "binaryVersion": binary_version,
    "source": {
        "baselineKind": "operator-experience-baseline",
        "baselineSchemaVersion": 1,
        "baselineScript": meta["baselineScript"],
        "metricsDocument": "docs/contributing/operator-experience-metrics.md",
        "qualificationDocument": "docs/contributing/clean-environment-qualification.md",
    },
    "provenance": meta,
    "measurement": {
        "isolated": True,
        "network": first_measurement["network"],
        "mdns": first_measurement["mdns"],
        "runner": first_measurement["runner"],
        "environment": first_measurement["environment"],
        "clock": first_measurement["clock"],
        "commandCount": first_measurement["command_count"],
        "sampleCount": samples_count,
        "samplesAreIndependentSandboxes": True,
    },
    "expected": {
        "metricNames": EXPECTED_ORDER,
        "commandCounts": {
            "total": EXPECTED_TOTAL,
            "byMetric": EXPECTED_COUNTS,
        },
    },
    "samples": [
        {
            "sample": idx + 1,
            "binaryVersion": structured["binaryVersion"],
            "metrics": ordered_by_sample[idx],
            "metricsWallMsTotal": sum(m["wall_ms"] for m in ordered_by_sample[idx]),
            "commandCounts": structured["command_counts"],
        }
        for idx, structured in enumerate(sample_reports)
    ],
    "summary": {
        "sampleCount": samples_count,
        "allSamplesValid": True,
        "metricSetMatchesExpected": True,
        "commandCountsMatchExpected": True,
        "allVerificationsPassed": True,
        "commandCounts": {
            "total": EXPECTED_TOTAL,
            "byMetric": EXPECTED_COUNTS,
        },
        "metrics": summary_metrics,
    },
    "limitations": {
        "automated": all_limitations + [
            "Each sample is one wall-clock measurement in a fresh private sandbox; repeated samples are independent observations, not a statistical guarantee.",
            "The runner validates structure, expected metric names, verified outcomes, and fixed command counts; it does not assert timing thresholds.",
            "Setup, polling, and teardown are excluded from operator command counts; command templates use placeholders for runtime IDs.",
        ],
        "manual": [
            {
                "area": "human_discovery_and_reading",
                "reason": "Depends on operator familiarity and terminal/dashboard interaction; not reproducible.",
                "procedure": "Record screen/task start-to-comprehension time and command count in a separate manual run; note the operator and prior familiarity.",
            },
            {
                "area": "full_docker_container_quickstart",
                "reason": "Container startup, image cache, and Docker daemon behavior are environment-dependent.",
                "procedure": "Use TestWorkflowE2EEmptyDirToDistributedPipeline as the deterministic offline harness (fake docker shim, 600s ceiling, per-phase log) and a separate real-Docker stopwatch run with the image pre-pulled and network disabled.",
            },
            {
                "area": "interactive_init_prompt",
                "reason": "PTY interaction and human selection time.",
                "procedure": "Exercise the prompt manually with a stopwatch; automated tests cover prompt behavior and exit codes.",
            },
            {
                "area": "second_distributed_control_plane_and_remote_worker",
                "reason": "Requires a second daemon/worker process and real network timing.",
                "procedure": "Follow the quickstart distributed steps in a clean temp environment; record phase times for context setup, plan/apply, remote job, logs/status checks.",
            },
            {
                "area": "dashboard_web_ui_diagnosis",
                "reason": "Browser rendering, layout reading, and visual attention time.",
                "procedure": "Perform the documented queue/failed-datum scenarios through the dashboard with a stopwatch; compare against the JSON CLI baseline.",
            },
            {
                "area": "live_fleet_drain_and_rolling_upgrade",
                "reason": "Real Kubernetes scheduling, pod readiness, hook ConfigMap convergence, and drain waits dominate.",
                "procedure": "Use scripts/rollout-rollback-drill.sh for deterministic scripted drill evidence; record a separate maintenance-window stopwatch run on the live fleet, including excluded nodes.",
            },
            {
                "area": "live_restore_and_off_host_copy",
                "reason": "Requires a real state directory and off-host transfer throughput.",
                "procedure": "Use backup restore-drill for deterministic safety evidence; for a real restore, record backup transfer time, extraction time, startup/check time, and any secret re-attachment on a non-production restored copy.",
            },
            {
                "area": "external_notifications_and_quota_refusal_under_real_load",
                "reason": "Depends on external SMTP/webhook latency and real admission traffic.",
                "procedure": "Stopwatch a controlled test endpoint run; automated tests cover retry/redaction/quota semantics.",
            },
            {
                "area": "first_time_install_and_build",
                "reason": "Host toolchain and package-manager caching dominate.",
                "procedure": "Record build and install duration separately on a clean host; do not fold into time-to-first-run.",
            },
        ],
        "unrun": [
            {
                "area": "full_docker_container_quickstart",
                "reason": "The deterministic baseline substitutes the process backend and removes placement: cpu so Docker/image variability cannot affect reproducibility.",
            },
            {
                "area": "second_distributed_control_plane_and_remote_worker",
                "reason": "Only the local single-daemon process-backend workflows are measured.",
            },
            {
                "area": "live_kubernetes_fleet_drain_and_rolling_upgrade",
                "reason": "No live cluster or fleet is contacted; scripted rollout/rollback drills are separate evidence.",
            },
            {
                "area": "live_restore_and_off_host_archive_copy",
                "reason": "Only the isolated backup/verify/restore-drill sequence is measured; the archives are sandbox-sized and never replace live state.",
            },
            {
                "area": "external_smtp_webhook_notifications_and_real_quota_load",
                "reason": "No external network endpoints or admission load are exercised.",
            },
            {
                "area": "real_container_streaming_service_and_spout_workflows",
                "reason": "Container streaming/service/spout workflows and the full 50 GiB / 8 GiB cgroup streaming qualification remain unrun here.",
            },
            {
                "area": "sdk_install_and_first_call",
                "reason": "The Python SDK install/first-call workflow is not part of this Go CLI baseline.",
            },
            {
                "area": "independent_auth_and_secret_security_qualification",
                "reason": "No independent security audit, fuzz harness, or secret rotation drill is executed by this runner.",
            },
            {
                "area": "integrated_promotion_and_backfill_extended_workflows",
                "reason": "Only the documented baseline promotion scenario is timed; blocked validation, override, rollback, and backfill plan/cancel/status workflows are not timed.",
            },
        ],
    },
    "claims": {
        "qualificationLevelChanged": False,
        "l5OperatorQualified": False,
        "l6ReleaseQualified": False,
        "note": "This report records clean-environment measurement evidence only. It does not promote any feature in docs/qualification-registry.json to L5 or L6; manual stopwatch steps and unrun environments remain listed under limitations and in the registry gaps.",
    },
}

text = json.dumps(report, indent=2, sort_keys=True) + "\n"
if output:
    parent = os.path.dirname(os.path.abspath(output))
    if parent and not os.path.isdir(parent):
        os.makedirs(parent, exist_ok=True)
    with open(output, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(text)
else:
    sys.stdout.write(text)
PY
