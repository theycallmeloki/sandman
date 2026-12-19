#!/usr/bin/env bash
# Deterministic self-test for scripts/qualify-clean-env.sh.
#
# Uses a stub baseline emitting fixture reports to verify structured
# aggregation, deterministic output with pinned metadata, rejection of
# malformed/non-isolated/overclaiming baseline output, and explicit manual/unrun
# limitations. When Go is available it also runs one real isolated baseline
# sample through the runner to verify end-to-end integration.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
RUNNER="$ROOT/scripts/qualify-clean-env.sh"
[ -x "$RUNNER" ] || { echo "qualify-clean-env-test: $RUNNER is not executable" >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "qualify-clean-env-test: python3 is required" >&2; exit 1; }

if [ -d "${HOME}/.local/bin" ]; then
  PATH="${HOME}/.local/bin:${PATH}"
  export PATH
fi
: "${GOTOOLCHAIN:=go1.26.5}"
export GOTOOLCHAIN

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-clean-env-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

out="$tmp/out.txt"
expect_rc() {
  local want="$1"
  shift
  local rc=0
  set +e
  "$@" > "$out" 2>&1
  rc=$?
  set -e
  if [ "$rc" -ne "$want" ]; then
    echo "qualify-clean-env-test: FAIL: expected exit $want, got $rc: $*" >&2
    cat "$out" >&2
    exit 1
  fi
}
assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "qualify-clean-env-test: FAIL: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}
fail() {
  echo "qualify-clean-env-test: FAIL: $*" >&2
  exit 1
}
json_assert() {
  local file="$1" expr="$2"
  python3 - "$file" "$expr" <<'PY' || fail "JSON assertion failed: $expr"
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
if not eval(sys.argv[2], {"doc": doc, "any": any, "all": all, "len": len}):
    raise SystemExit(1)
PY
}

dummy="$tmp/dummy-sandman"
cat > "$dummy" <<'SH'
#!/bin/sh
exit 0
SH
chmod +x "$dummy"

# Deterministic baseline fixture stub: reads fixture.json (or $STUB_FIXTURE),
# optionally increments a counter and adds it to each metric's wall_ms when
# STUB_VARIATION=1, then writes the JSON to --output.
stub="$tmp/fake-baseline.py"
cat > "$stub" <<'PY'
#!/usr/bin/env python3
import copy
import json
import os
import sys

args = sys.argv[1:]
output = None
i = 0
while i < len(args):
    if args[i] == "--bin":
        i += 2
    elif args[i] == "--output":
        output = args[i + 1]
        i += 2
    else:
        print(f"fake-baseline: unexpected argument {args[i]}", file=sys.stderr)
        sys.exit(2)

here = os.path.dirname(os.path.abspath(sys.argv[0]))
fixture_path = os.environ.get("STUB_FIXTURE") or os.path.join(here, "fixture.json")
with open(fixture_path, encoding="utf-8") as fh:
    doc = json.load(fh)

if os.environ.get("STUB_VARIATION") == "1":
    counter_path = os.path.join(here, "counter")
    try:
        count = int(open(counter_path, encoding="utf-8").read().strip())
    except Exception:
        count = 0
    count += 1
    with open(counter_path, "w", encoding="utf-8") as fh:
        fh.write(str(count))
    for metric in doc["metrics"]:
        metric["wall_ms"] = int(metric["wall_ms"]) + count

text = json.dumps(doc, indent=2, sort_keys=True) + "\n"
if output:
    with open(output, "w", encoding="utf-8") as fh:
        fh.write(text)
else:
    sys.stdout.write(text)
PY
chmod +x "$stub"

python3 - "$tmp/fixture.json" <<'PY'
import json, sys

def metric(name, wall, commands, verified):
    return {
        "name": name,
        "wall_ms": wall,
        "command_count": len(commands),
        "commands": commands,
        "verified": verified,
    }

metrics = [
    metric("time_to_first_run", 10, [
        "init python-etl python-etl-demo",
        "validate sandman.yaml",
        "dev --once --runner process --port 0 --json",
    ], {
        "init_validate_ok": True,
        "local_dev_job_status": "success",
        "local_dev_cleanup_ok": True,
        "components": {
            "offline_init_validate": {"wall_ms": 5, "command_count": 2},
            "local_dev_once": {"wall_ms": 5, "command_count": 1},
        },
    }),
    metric("queue_diagnosis", 20, [
        "job list --state queued --json",
        "explain pipeline qpipe --json",
    ], {
        "queued_job_identified": True,
        "queued_job_count": 1,
        "running_job_identified": True,
        "blocker_reported": True,
    }),
    metric("failed_datum_identification", 30, [
        "job list --state failure --json",
        "datum list <failed-job-id> --json",
    ], {
        "failed_datums": 1,
        "failed_input": "c.txt",
        "failed_job_identified": True,
    }),
    metric("recovery", 40, [
        "commit finish <open-commit-id>",
        "commit recover <open-commit-id> --expect <moved-head> --json",
    ], {
        "stale_head_detected": True,
        "recovered": True,
        "rebased": True,
        "branch_head_is_recovered_commit": True,
    }),
    metric("promotion", 50, [
        "promote plan promo@staging --to promo@production --json",
        "promote apply promo@staging --to promo@production --expect-head <destination-head> --expect-plan <plan-hash> --idempotency-key operator-baseline-promotion --json",
        "branch inspect promo production",
    ], {
        "status": "completed",
        "branch_moved": True,
        "destination_head_verified": True,
    }),
    metric("restore", 60, [
        "backup <archive>",
        "backup verify <archive>",
        "backup restore-drill <archive> --json",
    ], {
        "backup_created": True,
        "verify_ok": True,
        "restore_drill_status": "success",
        "state_inventory_ok": True,
        "invalid_records": 0,
    }),
]
by_metric = {m["name"]: m["command_count"] for m in metrics}
doc = {
    "schemaVersion": 1,
    "kind": "operator-experience-baseline",
    "binaryVersion": "fixture-1.0",
    "measurement": {
        "isolated": True,
        "network": "loopback-only",
        "mdns": "disabled",
        "runner": "process",
        "environment": "sanitized fixture environment",
        "clock": "fixture clock",
        "command_count": "operator CLI invocations only",
    },
    "metrics": metrics,
    "command_counts": {"total": sum(by_metric.values()), "by_metric": by_metric},
    "limitations": [
        "Fixture limitation one: timings are samples.",
        "Fixture limitation two: process backend only.",
    ],
}
with open(sys.argv[1], "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY

# 1. Two varying samples aggregate deterministically and include provenance/limitations.
STUB_VARIATION=1 expect_rc 0 "$RUNNER" \
  --bin "$dummy" --baseline-script "$stub" --samples 2 \
  --captured-at 2026-01-01T00:00:00Z --output "$tmp/report-var.json"
assert_has "running isolated baseline sample 2/2"
json_assert "$tmp/report-var.json" 'doc["schemaVersion"] == 1 and doc["kind"] == "sandman-clean-environment-qualification"'
json_assert "$tmp/report-var.json" 'doc["binaryVersion"] == "fixture-1.0"'
json_assert "$tmp/report-var.json" 'doc["provenance"]["capturedAt"] == "2026-01-01T00:00:00Z"'
json_assert "$tmp/report-var.json" 'doc["provenance"]["binary"]["origin"] == "provided"'
json_assert "$tmp/report-var.json" 'len(doc["provenance"]["binary"]["sha256"]) == 64'
json_assert "$tmp/report-var.json" 'doc["provenance"]["repository"]["commit"] not in ("", None)'
json_assert "$tmp/report-var.json" 'isinstance(doc["provenance"]["repository"]["worktreeDirty"], (bool, type(None)))'
json_assert "$tmp/report-var.json" 'doc["provenance"]["host"]["os"] and doc["provenance"]["toolchain"]["python"]'
json_assert "$tmp/report-var.json" 'doc["provenance"]["baselineScript"] == "'"$stub"'"'
json_assert "$tmp/report-var.json" 'doc["measurement"]["isolated"] is True and doc["measurement"]["sampleCount"] == 2'
json_assert "$tmp/report-var.json" 'len(doc["samples"]) == 2'
json_assert "$tmp/report-var.json" 'doc["samples"][0]["commandCounts"]["total"] == 15 and doc["samples"][1]["commandCounts"]["total"] == 15'
json_assert "$tmp/report-var.json" 'doc["summary"]["commandCounts"] == doc["expected"]["commandCounts"]'
json_assert "$tmp/report-var.json" 'doc["summary"]["commandCounts"]["total"] == 15'
json_assert "$tmp/report-var.json" 'doc["summary"]["metricSetMatchesExpected"] is True'
json_assert "$tmp/report-var.json" 'doc["summary"]["commandCountsMatchExpected"] is True'
json_assert "$tmp/report-var.json" 'doc["summary"]["allVerificationsPassed"] is True'
json_assert "$tmp/report-var.json" 'doc["summary"]["metrics"][0]["name"] == "time_to_first_run"'
json_assert "$tmp/report-var.json" 'doc["summary"]["metrics"][0]["commandCount"] == 3'
json_assert "$tmp/report-var.json" 'doc["summary"]["metrics"][0]["wallMs"]["samples"] == [11, 12]'
json_assert "$tmp/report-var.json" 'doc["summary"]["metrics"][0]["wallMs"]["min"] == 11 and doc["summary"]["metrics"][0]["wallMs"]["max"] == 12'
json_assert "$tmp/report-var.json" 'doc["summary"]["metrics"][0]["wallMs"]["median"] == 11.5'
json_assert "$tmp/report-var.json" 'doc["summary"]["metrics"][5]["wallMs"]["samples"] == [61, 62]'
json_assert "$tmp/report-var.json" 'len(doc["limitations"]["automated"]) >= 4'
json_assert "$tmp/report-var.json" 'len(doc["limitations"]["manual"]) >= 9 and all(x.get("area") and x.get("reason") and x.get("procedure") for x in doc["limitations"]["manual"])'
json_assert "$tmp/report-var.json" 'len(doc["limitations"]["unrun"]) >= 8 and all(x.get("area") and x.get("reason") for x in doc["limitations"]["unrun"])'
json_assert "$tmp/report-var.json" 'doc["claims"]["l5OperatorQualified"] is False and doc["claims"]["l6ReleaseQualified"] is False and doc["claims"]["qualificationLevelChanged"] is False'
json_assert "$tmp/report-var.json" 'doc["claims"]["note"]'

# 2. With fixed inputs and pinned metadata, output is byte-identical.
expect_rc 0 "$RUNNER" --bin "$dummy" --baseline-script "$stub" --samples 2 \
  --captured-at 2026-01-01T00:00:00Z --output "$tmp/report-a.json"
expect_rc 0 "$RUNNER" --bin "$dummy" --baseline-script "$stub" --samples 2 \
  --captured-at 2026-01-01T00:00:00Z --output "$tmp/report-b.json"
cmp -s "$tmp/report-a.json" "$tmp/report-b.json" || fail "runner output is not deterministic for identical fixture inputs/metadata"
json_assert "$tmp/report-a.json" 'doc["summary"]["metrics"][0]["wallMs"]["samples"] == [10, 10]'

# 3. Invalid invocations fail cleanly.
expect_rc 1 "$RUNNER" --bin "$dummy" --baseline-script "$stub" --samples 0 --output "$tmp/nope.json"
assert_has "positive integer"
expect_rc 1 "$RUNNER" --bin "$dummy" --baseline-script "$stub" --captured-at not-a-time --output "$tmp/nope.json"
assert_has "--captured-at must be an RFC3339 timestamp"

# Helper to mutate the fixture and run the stub baseline.
mutate_fixture() {
  local dest="$1" expression="$2"
  python3 - "$tmp/fixture.json" "$dest" "$expression" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
exec(sys.argv[3], {"doc": doc})
with open(sys.argv[2], "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY
}

run_bad_fixture() {
  local fixture="$1" need="$2"
  rm -f "$tmp/fail.json"
  STUB_FIXTURE="$fixture" expect_rc 1 "$RUNNER" \
    --bin "$dummy" --baseline-script "$stub" --captured-at 2026-01-01T00:00:00Z \
    --output "$tmp/fail.json"
  assert_has "$need"
  [ ! -e "$tmp/fail.json" ] || fail "failed run wrote report for $fixture"
}

# 4. Malformed baseline reports are rejected without writing a report.
mutate_fixture "$tmp/bad-count.json" 'doc["metrics"][1]["command_count"] = 1'
run_bad_fixture "$tmp/bad-count.json" "command_count = 1, want 2"

mutate_fixture "$tmp/bad-total.json" 'doc["command_counts"]["total"] = 14'
run_bad_fixture "$tmp/bad-total.json" "command_counts.total = 14, want 15"

mutate_fixture "$tmp/bad-verify.json" 'doc["metrics"][0]["verified"]["init_validate_ok"] = False'
run_bad_fixture "$tmp/bad-verify.json" "verification failed"

mutate_fixture "$tmp/bad-missing.json" 'doc["metrics"] = doc["metrics"][:-1]'
run_bad_fixture "$tmp/bad-missing.json" "missing expected metric"

mutate_fixture "$tmp/bad-isolation.json" 'doc["measurement"]["isolated"] = False'
run_bad_fixture "$tmp/bad-isolation.json" "isolation check failed"

mutate_fixture "$tmp/bad-mdns.json" 'doc["measurement"]["mdns"] = "enabled"'
run_bad_fixture "$tmp/bad-mdns.json" "isolation check failed"

# 5. Real end-to-end integration when Go is available: one isolated sample.
if command -v go >/dev/null 2>&1; then
  expect_rc 0 "$RUNNER" --samples 1 \
    --captured-at 2026-01-01T00:00:00Z --output "$tmp/real.json"
  json_assert "$tmp/real.json" 'doc["kind"] == "sandman-clean-environment-qualification"'
  json_assert "$tmp/real.json" 'doc["provenance"]["binary"]["origin"] == "temporary-build"'
  json_assert "$tmp/real.json" 'len(doc["provenance"]["binary"]["sha256"]) == 64'
  json_assert "$tmp/real.json" 'doc["provenance"]["binary"]["buildCommand"]'
  json_assert "$tmp/real.json" 'doc["measurement"]["isolated"] is True and doc["measurement"]["sampleCount"] == 1'
  json_assert "$tmp/real.json" 'doc["summary"]["commandCounts"]["total"] == 15'
  json_assert "$tmp/real.json" 'doc["summary"]["metrics"][0]["wallMs"]["samples"] and len(doc["summary"]["metrics"]) == 6'
  json_assert "$tmp/real.json" 'doc["summary"]["allVerificationsPassed"] is True'
  json_assert "$tmp/real.json" 'doc["claims"]["l5OperatorQualified"] is False and doc["claims"]["l6ReleaseQualified"] is False'
  json_assert "$tmp/real.json" 'len(doc["limitations"]["manual"]) >= 9 and len(doc["limitations"]["unrun"]) >= 8'
  echo "qualify-clean-env-test: real integration sample passed"
else
  echo "qualify-clean-env-test: skipping real integration sample (go not found)"
fi

echo "qualify-clean-env-test: OK"
