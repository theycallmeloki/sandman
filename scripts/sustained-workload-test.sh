#!/usr/bin/env bash
# Deterministic smoke test for scripts/sustained-workload.sh.
#
# Builds a temporary sandman binary, runs a bounded one-cycle campaign and a
# resumed two-cycle campaign against isolated state directories, checks the
# duration-bound and error paths, and validates the checkpoint/report schema.
# All temporary files and built binaries live under the test's own temp dir
# and are removed on exit.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
RUNNER="$ROOT/scripts/sustained-workload.sh"
[ -x "$RUNNER" ] || { echo "sustained-workload-test: FAIL: $RUNNER is not executable" >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "sustained-workload-test: FAIL: python3 is required" >&2; exit 1; }
command -v go >/dev/null 2>&1 || { echo "sustained-workload-test: FAIL: go is required to build sandman" >&2; exit 1; }

if [ -d "${HOME}/.local/bin" ]; then
  PATH="${HOME}/.local/bin:${PATH}"
  export PATH
fi
: "${GOTOOLCHAIN:=go1.26.5}"
export GOTOOLCHAIN
unset SANDMAN_ADDR SANDMAN_AUTH_USER SANDMAN_AUTH_PASSWORD SANDMAN_BIN SANDMAN_CLI || true

bash -n "$RUNNER"

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-sustained-workload-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

out="$tmp/out.txt"
fail() {
  echo "sustained-workload-test: FAIL: $*" >&2
  exit 1
}
expect_rc() {
  local want="$1"
  shift
  local rc=0
  set +e
  "$@" >"$out" 2>&1
  rc=$?
  set -e
  if [ "$rc" -ne "$want" ]; then
    echo "sustained-workload-test: FAIL: expected exit $want, got $rc: $*" >&2
    cat "$out" >&2
    exit 1
  fi
}
assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "sustained-workload-test: FAIL: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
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

echo "sustained-workload-test: building temporary sandman binary"
sandman_bin="$tmp/sandman"
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -o "$sandman_bin" .) \
  || fail "go build failed"

# 1. Help and clear missing-binary error.
expect_rc 0 "$RUNNER" --help
assert_has "--cycles"
assert_has "--resume"
assert_has "SANDMAN_BIN"
expect_rc 1 env SANDMAN_BIN="$tmp/no-such-sandman" "$RUNNER" \
  --state-dir "$tmp/missing-bin-state" --cycles 1 --report "$tmp/missing-report.json"
assert_has "sandman binary not found"
assert_has "SANDMAN_BIN"
[ ! -e "$tmp/missing-report.json" ] || fail "missing-binary failure wrote a report"

# 2. Fresh one-cycle bounded campaign.
state1="$tmp/state-one"
report1="$tmp/report-one.json"
expect_rc 0 env SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --state-dir "$state1" --cycles 1 --interval 0s --report "$report1"
cp1="$state1/checkpoint.json"
[ -f "$cp1" ] || fail "checkpoint not written at default state-dir/checkpoint.json"
[ -f "$report1" ] || fail "report not written"

json_assert "$report1" 'doc["schemaVersion"] == 1'
json_assert "$report1" 'doc["kind"] == "sandman-sustained-workload-report"'
json_assert "$report1" 'doc["campaignId"].startswith("sw-") and len(doc["campaignId"]) == 19'
json_assert "$report1" 'doc["campaign"]["status"] == "completed" and doc["campaign"]["stopReason"] == "cycle_target_reached"'
json_assert "$report1" 'doc["campaign"]["createdAt"] and doc["campaign"]["startedAt"] and doc["campaign"]["updatedAt"] and doc["campaign"]["finishedAt"]'
json_assert "$report1" 'doc["campaign"]["binary"]["version"] not in ("", None)'
json_assert "$report1" 'doc["campaign"]["options"]["cycles"] == 1 and doc["campaign"]["options"]["interval"] == "0s"'
json_assert "$report1" 'doc["campaign"]["options"]["duration"] is None and doc["campaign"]["options"]["durationSeconds"] is None'
json_assert "$report1" 'doc["cycleCounts"] == {"target": 1, "total": 1, "completed": 1, "succeeded": 1, "failed": 0}'
json_assert "$report1" 'len(doc["cycles"]) == 1'
json_assert "$report1" 'doc["cycles"][0]["cycle"] == 1 and doc["cycles"][0]["attempt"] == 1 and doc["cycles"][0]["status"] == "succeeded"'
json_assert "$report1" 'doc["cycles"][0]["startedAt"] and doc["cycles"][0]["finishedAt"]'
json_assert "$report1" 'isinstance(doc["cycles"][0]["durationMs"], int) and doc["cycles"][0]["durationMs"] >= 0'
json_assert "$report1" 'set(doc["cycles"][0]["durationsMs"]) == {"sourceRepoCommitMs","pipelineJobMs","qualityCheckMs","daemonRestartMs","retentionMs","backupMs","promotionMs","totalMs"}'
json_assert "$report1" 'all(isinstance(v, int) and v >= 0 for v in doc["cycles"][0]["durationsMs"].values())'
json_assert "$report1" 'doc["cycles"][0]["durationsMs"]["totalMs"] == doc["cycles"][0]["durationMs"]'
json_assert "$report1" 'set(doc["cycles"][0]["checks"]) == {"jobs","daemonRestarts","retention","backups","quality","promotion"}'
json_assert "$report1" 'all(v["status"] == "passed" and v["reason"] is None and isinstance(v["durationMs"], int) and isinstance(v["evidence"], dict) for v in doc["cycles"][0]["checks"].values())'
json_assert "$report1" 'set(doc["checks"]) == {"jobs","daemonRestarts","retention","backups","quality","promotion"}'
json_assert "$report1" 'all(v["status"] == "passed" and v["cyclesPassed"] == 1 for v in doc["checks"].values())'
json_assert "$report1" 'doc["summary"]["status"] == "passed" and doc["summary"]["allChecksPassed"] is True'
json_assert "$report1" 'doc["summary"]["cyclesCompleted"] == 1 and doc["summary"]["cyclesFailed"] == 0'
json_assert "$report1" 'doc["summary"]["failures"] == [] and doc["summary"]["unsupported"] == [] and doc["summary"]["missingEvidence"] == [] and doc["summary"]["notRun"] == []'
json_assert "$report1" 'doc["cycles"][0]["checks"]["jobs"]["evidence"]["pipelineJob"]["jobState"] == "success"'
json_assert "$report1" 'doc["cycles"][0]["checks"]["quality"]["evidence"]["jobQuality"]["state"] == "passed" and doc["cycles"][0]["checks"]["quality"]["evidence"]["jobQuality"]["reportAvailable"] is True'
json_assert "$report1" 'doc["cycles"][0]["checks"]["daemonRestarts"]["evidence"]["daemonRestart"] is True and doc["cycles"][0]["checks"]["daemonRestarts"]["evidence"]["outputFileVerified"] is True'
json_assert "$report1" 'doc["cycles"][0]["checks"]["retention"]["evidence"]["apply"]["applied"] is True'
json_assert "$report1" 'doc["cycles"][0]["checks"]["backups"]["evidence"]["verifyOutput"].startswith("verified ") and doc["cycles"][0]["checks"]["backups"]["evidence"]["archiveBytes"] > 0'
json_assert "$report1" 'doc["cycles"][0]["checks"]["promotion"]["evidence"]["status"] == "completed" and doc["cycles"][0]["checks"]["promotion"]["evidence"]["destinationHead"] == doc["cycles"][0]["checks"]["promotion"]["evidence"]["resultRevision"]'
json_assert "$report1" 'len(doc["runs"]) == 1 and doc["runs"][0]["resumed"] is False and doc["runs"][0]["cyclesExecuted"] == 1 and doc["runs"][0]["cyclesSkipped"] == 0'
json_assert "$report1" 'doc["measurement"]["measured"] and doc["measurement"]["unmeasured"] and doc["limitations"]'

json_assert "$cp1" 'doc["schemaVersion"] == 1 and doc["kind"] == "sandman-sustained-workload-checkpoint"'
json_assert "$cp1" 'doc["campaignId"].startswith("sw-") and doc["status"] == "completed"'
json_assert "$cp1" 'doc["cycleCounts"]["completed"] == 1 and len(doc["cycles"]) == 1'

# 3. Resume extends the target without duplicating completed cycle 1.
cp1_before="$tmp/checkpoint-before-resume.json"
cp "$cp1" "$cp1_before"
report2="$tmp/report-two.json"
expect_rc 0 env SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --state-dir "$state1" --resume --cycles 2 --interval 0s --report "$report2"
json_assert "$cp1" '[c["cycle"] for c in doc["cycles"]] == [1, 2]'
json_assert "$cp1" 'len({c["cycle"] for c in doc["cycles"]}) == 2'
json_assert "$cp1" 'doc["cycleCounts"]["completed"] == 2 and doc["cycleCounts"]["target"] == 2'
json_assert "$cp1" 'len(doc["runs"]) == 2 and doc["runs"][1]["resumed"] is True and doc["runs"][1]["cyclesSkipped"] == 1 and doc["runs"][1]["cyclesExecuted"] == 1'
python3 - "$cp1_before" "$cp1" <<'PY' || fail "resume rewrote completed cycle 1 checkpoint"
import json, sys
before = json.load(open(sys.argv[1], encoding="utf-8"))
after = json.load(open(sys.argv[2], encoding="utf-8"))
c1b = before["cycles"][0]
c1a = after["cycles"][0]
if c1b["startedAt"] != c1a["startedAt"] or c1b["finishedAt"] != c1a["finishedAt"] or c1b["checks"] != c1a["checks"]:
    raise SystemExit("cycle 1 record changed across resume")
PY
json_assert "$report2" 'doc["campaignId"] == '"$(python3 -c 'import json,sys; print(json.dumps(json.load(open(sys.argv[1]))["campaignId"]))' "$report1")"
json_assert "$report2" 'doc["summary"]["status"] == "passed" and doc["summary"]["cyclesCompleted"] == 2 and doc["summary"]["allChecksPassed"] is True'
json_assert "$report2" 'len(doc["cycles"]) == 2 and all(c["status"] == "succeeded" for c in doc["cycles"])'
json_assert "$report2" 'len(doc["runs"]) == 2 and doc["runs"][0]["resumed"] is False and doc["runs"][1]["resumed"] is True'

# 4. Duration-bound stop before any cycle.
state_dur="$tmp/state-duration"
report_dur="$tmp/report-duration.json"
expect_rc 0 env SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --state-dir "$state_dur" --cycles 5 --duration 0s --interval 0s --report "$report_dur"
json_assert "$report_dur" 'doc["campaign"]["status"] == "stopped_by_duration" and doc["campaign"]["stopReason"] == "duration_bound_reached"'
json_assert "$report_dur" 'doc["cycles"] == [] and doc["cycleCounts"]["target"] == 5 and doc["cycleCounts"]["completed"] == 0'
json_assert "$report_dur" 'doc["summary"]["status"] == "bounded_stop" and doc["summary"]["allChecksPassed"] is False'
json_assert "$report_dur" 'all(v["status"] == "not_run" for v in doc["checks"].values())'

# 5. Default temporary state directory is removed on exit.
harness_tmp="$tmp/harness-tmpdir"
mkdir -p "$harness_tmp"
report_tmpdir="$tmp/report-tmpdir.json"
expect_rc 0 env TMPDIR="$harness_tmp" SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --cycles 5 --duration 0s --report "$report_tmpdir"
if [ -n "$(ls -A "$harness_tmp")" ]; then
  fail "default temporary state dir was not cleaned up: $(ls -A "$harness_tmp")"
fi
[ -f "$report_tmpdir" ] || fail "explicit --report was not written when using a temporary state dir"

# 6. Checkpoint protection and validation errors.
expect_rc 1 env SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --state-dir "$state1" --cycles 1 --report "$tmp/overwrite-report.json"
assert_has "checkpoint already exists"
expect_rc 1 env SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --state-dir "$tmp/no-checkpoint-state" --resume --cycles 1 --report "$tmp/no-checkpoint-report.json"
assert_has "checkpoint not found"
expect_rc 1 env SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --state-dir "$tmp/bad-duration-state" --cycles 1 --duration nonsense --report "$tmp/bad-duration-report.json"
assert_has "must be a non-negative Go-style duration"
expect_rc 1 env SANDMAN_BIN="$sandman_bin" "$RUNNER" \
  --state-dir "$tmp/zero-cycles-state" --cycles 0 --report "$tmp/zero-cycles-report.json"
assert_has "requires --duration"

echo "sustained-workload-test: OK"
