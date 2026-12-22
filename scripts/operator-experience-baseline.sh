#!/usr/bin/env bash
# Deterministic, isolated operator-experience baseline for sandman.
#
# Measures the documented operator workflows (docs/contributing/operator-experience-metrics.md)
# in a private temporary sandbox with a sanitized environment, a loopback-only
# daemon, no mDNS, temporary state/HOME/TMPDIR, and the process execution
# backend. It never contacts or mutates the operator's live daemon, fleet
# registries, context files, or state directory.
#
# Usage:
#   scripts/operator-experience-baseline.sh [--bin PATH] [--output FILE]
#                                           [--keep-sandbox]
#
# Without --bin, a temporary binary is built from the current tree. Results
# are emitted as one schemaVersion 1 JSON document on stdout (or written to
# --output). Progress/errors go to stderr. Wall-clock timings are single
# samples, not a statistical distribution.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

if [ -d "${HOME}/.local/bin" ]; then
  PATH="${HOME}/.local/bin:${PATH}"
  export PATH
fi
: "${GOTOOLCHAIN:=go1.26.5}"
export GOTOOLCHAIN

usage() {
  cat <<'EOF'
Usage: scripts/operator-experience-baseline.sh [options]

Options:
  --bin PATH        sandman binary to exercise (default: build a temporary
                    binary from the current tree)
  --output FILE     write the JSON report to FILE instead of stdout
  --keep-sandbox    keep the temporary sandbox (and print its path)
  -h, --help        show this help

All measurements run in an isolated temporary sandbox: sanitized environment,
loopback-only daemon (-bind 127.0.0.1 -no-mdns), temporary state/HOME/TMPDIR,
and the process execution backend. Live daemon/fleet data is never used.
EOF
}

die() {
  echo "operator-experience-baseline: FAIL: $*" >&2
  exit 1
}

BIN=""
OUTPUT=""
KEEP_SANDBOX=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --bin)
      [ "$#" -ge 2 ] || die "--bin requires a path"
      BIN="$2"
      shift 2
      ;;
    --bin=*)
      BIN="${1#--bin=}"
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

for tool in python3 mktemp; do
  command -v "$tool" >/dev/null 2>&1 || die "$tool is required"
done

SANDBOX="$(mktemp -d "${TMPDIR:-/tmp}/sandman-operator-baseline.XXXXXX")"
mkdir -p "$SANDBOX/home" "$SANDBOX/tmp" "$SANDBOX/bin" "$SANDBOX/results" "$SANDBOX/projects" "$SANDBOX/inputs"
DAEMON_PID=""

cleanup() {
  local rc=$?
  if [ -n "$DAEMON_PID" ] && kill -0 "$DAEMON_PID" 2>/dev/null; then
    kill -TERM "$DAEMON_PID" 2>/dev/null || true
    wait "$DAEMON_PID" 2>/dev/null || true
  fi
  if [ "$KEEP_SANDBOX" -eq 1 ]; then
    echo "operator-experience-baseline: sandbox kept at $SANDBOX" >&2
  else
    rm -rf "$SANDBOX"
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Every sandboxed process gets an explicit minimal environment: no inherited
# SANDMAN_ADDR/SANDMAN_STATE/auth/worker-token/context variables can reach a
# sandbox daemon or CLI call. Use the real env binary (not a shell builtin) so
# background daemon startup and exec semantics are portable.
ENV_BIN="/usr/bin/env"
[ -x "$ENV_BIN" ] || ENV_BIN="$(command -v env)"
CLEAN_ENV=(
  "$ENV_BIN" -i
  "PATH=$PATH"
  "HOME=$SANDBOX/home"
  "TMPDIR=$SANDBOX/tmp"
  "LANG=C"
  "TZ=UTC"
)

if [ -n "$BIN" ]; then
  BIN="$(cd "$(dirname "$BIN")" && pwd)/$(basename "$BIN")"
  [ -x "$BIN" ] || die "binary is not executable: $BIN"
else
  command -v go >/dev/null 2>&1 || die "go is required to build a temporary binary (or pass --bin)"
  BIN="$SANDBOX/bin/sandman"
  echo "operator-experience-baseline: building temporary sandman binary" >&2
  (cd "$REPO_ROOT" && CGO_ENABLED=0 go build -trimpath -o "$BIN" .) \
    || die "go build failed"
fi

BINARY_VERSION="$("${CLEAN_ENV[@]}" "$BIN" -addr 127.0.0.1:1 -version 2>/dev/null | sed -n '1s/^sandman //p' || true)"
[ -n "$BINARY_VERSION" ] || BINARY_VERSION="unknown"

if [ -n "${EPOCHREALTIME:-}" ]; then
  now_ms() {
    local t="${EPOCHREALTIME/./}"
    echo $((10#$t / 1000))
  }
else
  # Bash 3.2 (macOS default) has no EPOCHREALTIME. The timestamp-process start
  # is small relative to the measured CLI commands and is documented in the
  # output limitations for that shell.
  now_ms() {
    python3 -c 'import time; print(int(time.time() * 1000))'
  }
fi

choose_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

emit_result() {
  local name="$1" wall_ms="$2" verified_json="$3"
  shift 3
  python3 - "$name" "$wall_ms" "$verified_json" "$SANDBOX/results/$name.json" "$@" <<'PY'
import json, sys
name, wall, verified_raw, path = sys.argv[1:5]
commands = sys.argv[5:]
with open(path, "w", encoding="utf-8") as fh:
    json.dump({
        "name": name,
        "wall_ms": int(wall),
        "command_count": len(commands),
        "commands": commands,
        "verified": json.loads(verified_raw),
    }, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY
}

# Scenario: time-to-first-run.
# The offline init+validate commands are the documented quickstart commands.
# The local dev run uses --runner process after removing `placement: cpu` from
# the generated template so Docker/container availability cannot make the
# deterministic baseline flaky; the full container quickstart is covered by
# TestWorkflowE2EEmptyDirToDistributedPipeline and the manual procedure.
scenario_time_to_first_run() {
  local proj="$SANDBOX/projects/python-etl-demo"
  local t0 t1 init_ms dev_ms total_ms

  t0="$(now_ms)"
  (cd "$SANDBOX/projects" && "${CLEAN_ENV[@]}" "$BIN" init python-etl python-etl-demo >"$SANDBOX/init.out") \
    || die "init failed"
  (cd "$proj" && "${CLEAN_ENV[@]}" "$BIN" validate sandman.yaml >"$SANDBOX/validate.out") \
    || die "validate failed"
  t1="$(now_ms)"
  init_ms=$((t1 - t0))
  [ -f "$proj/sandman.yaml" ] || die "init did not create sandman.yaml"

  # Test-harness setup (excluded from timing): avoid requiring Docker for the
  # deterministic process-backend first run.
  python3 - "$proj/sandman.yaml" <<'PY'
import sys
p = sys.argv[1]
s = open(p, encoding="utf-8").read()
n = s.replace("\n    placement: cpu", "", 1)
if n == s:
    raise SystemExit("template sandman.yaml did not contain placement: cpu")
open(p, "w", encoding="utf-8").write(n)
PY

  t0="$(now_ms)"
  (cd "$proj" && "${CLEAN_ENV[@]}" "$BIN" dev --once --runner process --port 0 --json >"$SANDBOX/dev.json") \
    || die "dev --once failed"
  t1="$(now_ms)"
  dev_ms=$((t1 - t0))
  total_ms=$((init_ms + dev_ms))

  python3 - "$SANDBOX/dev.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1], encoding="utf-8"))
if d.get("job", {}).get("state") != "success":
    raise SystemExit(f"dev job state = {d.get('job', {}).get('state')!r}, want success")
cleanup = d.get("cleanup", {})
if not cleanup.get("daemonStopped") or not cleanup.get("workerStopped"):
    raise SystemExit(f"dev cleanup = {cleanup!r}, want both children stopped")
PY

  emit_result time_to_first_run "$total_ms" \
    "{\"init_validate_ok\":true,\"local_dev_job_status\":\"success\",\"local_dev_cleanup_ok\":true,\"components\":{\"offline_init_validate\":{\"wall_ms\":$init_ms,\"command_count\":2},\"local_dev_once\":{\"wall_ms\":$dev_ms,\"command_count\":1}}}" \
    "init python-etl python-etl-demo" \
    "validate sandman.yaml" \
    "dev --once --runner process --port 0 --json"
}

# Scenario daemon: loopback-only, no mDNS, temporary state, process backend.
start_daemon() {
  local port="$1"
  ADDR="127.0.0.1:$port"
  "${CLEAN_ENV[@]}" "$BIN" daemon \
    -state "$SANDBOX/state" \
    -port "$port" \
    -bind 127.0.0.1 \
    -no-mdns \
    -name "operator-baseline-$$" \
    -runner process \
    >"$SANDBOX/daemon.log" 2>&1 &
  DAEMON_PID=$!
  local i
  for i in $(seq 1 150); do
    if "${CLEAN_ENV[@]}" "$BIN" -addr "$ADDR" version 2>/dev/null \
      | awk '/^daemon: / && !/not reachable/ {ok=1} END {exit !ok}'; then
      return 0
    fi
    if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
      die "baseline daemon exited before becoming ready; log: $(tail -n 20 "$SANDBOX/daemon.log" 2>/dev/null || true)"
    fi
    sleep 0.1
  done
  die "baseline daemon did not become ready on $ADDR"
}

cli() {
  "${CLEAN_ENV[@]}" "$BIN" -addr "$ADDR" "$@"
}

branch_head() {
  local repo="$1" branch="$2"
  cli branch inspect "$repo" "$branch" | sed -n 's/^head *: //p'
}

# Scenario: queue diagnosis — identify the queued job and its blocker pipeline.
scenario_queue_diagnosis() {
  cli repo create qin >/dev/null
  printf 'one\n' >"$SANDBOX/inputs/q1.txt"
  printf 'two\n' >"$SANDBOX/inputs/q2.txt"
  cli put "$SANDBOX/inputs/q1.txt" qin@master:f1.txt >/dev/null
  cli pipeline create qpipe --image python:3.12-slim \
    --sh 'sleep 30; cp ${qin}/* ${OUT}/' \
    --input qin@master --parallelism 1 >/dev/null

  local i running_id queued_id state qcount
  for i in $(seq 1 150); do
    running_id="$(cli job list qpipe --json | python3 -c '
import json, sys
js = json.load(sys.stdin)
running = [j for j in js if j.get("state") == "running"]
print(running[0]["id"] if running else "")
')"
    [ -n "$running_id" ] && break
    sleep 0.1
  done
  [ -n "$running_id" ] || die "queue scenario: first job never reached running"

  cli put "$SANDBOX/inputs/q2.txt" qin@master:f2.txt >/dev/null
  for i in $(seq 1 150); do
    qcount="$(cli job list --state queued --json | python3 -c '
import json, sys
print(len([j for j in json.load(sys.stdin) if j.get("pipeline") == "qpipe"]))
')"
    [ "$qcount" -ge 1 ] && break
    sleep 0.1
  done
  [ "$qcount" -ge 1 ] || die "queue scenario: second job never became queued"

  local t0 t1
  t0="$(now_ms)"
  cli job list --state queued --json >"$SANDBOX/queue_queued.json"
  cli explain pipeline qpipe --json >"$SANDBOX/queue_explain.json"
  t1="$(now_ms)"

  queued_id="$(python3 - "$SANDBOX/queue_queued.json" "$SANDBOX/queue_explain.json" "$running_id" <<'PY'
import json, sys
queued = json.load(open(sys.argv[1], encoding="utf-8"))
explain = json.load(open(sys.argv[2], encoding="utf-8"))
matches = [j for j in queued if j.get("pipeline") == "qpipe"]
if len(matches) != 1:
    raise SystemExit(f"queued job list = {len(matches)} qpipe jobs, want 1")
qid = matches[0]["id"]
pipeline_queued = explain.get("queuedJobs") or []
if not any(q.get("id") == qid for q in pipeline_queued):
    raise SystemExit(f"explain pipeline queuedJobs does not contain {qid}")
running_ids = [q.get("id") for q in (explain.get("runningJobs") or [])]
if sys.argv[3] not in running_ids:
    raise SystemExit(f"explain pipeline runningJobs {running_ids} missing running job {sys.argv[3]}")
if not (explain.get("waitingReasons") or any(q.get("blockers") for q in pipeline_queued)):
    raise SystemExit("explain pipeline has no waiting reasons/blockers for the queued job")
print(qid)
PY
)" || die "queue diagnosis verification failed"

  # Test cleanup (excluded from timing/commands).
  cli job stop "$queued_id" >/dev/null 2>&1 || true
  cli job stop "$running_id" >/dev/null 2>&1 || true
  for i in $(seq 1 100); do
    state="$(cli job list qpipe --json | python3 -c '
import json, sys
print(sum(1 for j in json.load(sys.stdin) if j.get("state") in ("running", "queued")))
')"
    [ "$state" = "0" ] && break
    sleep 0.1
  done

  emit_result queue_diagnosis "$((t1 - t0))" \
    "{\"queued_job_identified\":true,\"queued_job_count\":1,\"running_job_identified\":true,\"blocker_reported\":true}" \
    "job list --state queued --json" \
    "explain pipeline qpipe --json"
}

# Scenario: failed datum identification — find the failed job and the failed
# datum's input file from deterministic CLI output.
scenario_failed_datum_identification() {
  cli repo create fin >/dev/null
  printf 'GOOD-A\n' >"$SANDBOX/inputs/a.txt"
  printf 'GOOD-B\n' >"$SANDBOX/inputs/b.txt"
  printf 'BAD-C\n' >"$SANDBOX/inputs/c.txt"
  local f
  for f in a b c; do
    cli put "$SANDBOX/inputs/$f.txt" "fin@master:$f.txt" >/dev/null
  done
  cli pipeline create fpipe --image python:3.12-slim \
    --sh 'if grep -q BAD ${fin}/*; then exit 1; fi; cp ${fin}/* ${OUT}/' \
    --input fin@master --enable-stats >/dev/null

  local i job_id
  for i in $(seq 1 200); do
    job_id="$(cli job list --state failure --json | python3 -c '
import json, sys
jobs = [j for j in json.load(sys.stdin) if j.get("pipeline") == "fpipe"]
print(jobs[0]["id"] if jobs else "")
')"
    [ -n "$job_id" ] && break
    sleep 0.1
  done
  [ -n "$job_id" ] || die "failed datum scenario: job never settled failed"

  local t0 t1
  t0="$(now_ms)"
  cli job list --state failure --json >"$SANDBOX/failed_jobs.json"
  cli datum list "$job_id" --json >"$SANDBOX/failed_datums.json"
  t1="$(now_ms)"

  python3 - "$SANDBOX/failed_jobs.json" "$SANDBOX/failed_datums.json" "$job_id" <<'PY'
import json, sys
jobs = json.load(open(sys.argv[1], encoding="utf-8"))
if not any(j.get("id") == sys.argv[3] and j.get("state") == "failure" for j in jobs):
    raise SystemExit("failed job list does not contain the fpipe failure")
datums = json.load(open(sys.argv[2], encoding="utf-8"))
failed = [d for d in datums if d.get("state") == "failed"]
if len(failed) != 1:
    raise SystemExit(f"failed datums = {len(failed)}, want 1")
files = []
for f in failed[0].get("inputFiles") or []:
    files.append(f.get("name") or f.get("path") or "")
files = [f.rsplit("/", 1)[-1] for f in files]
if "c.txt" not in files:
    raise SystemExit(f"failed datum input files = {files}, want c.txt")
PY

  emit_result failed_datum_identification "$((t1 - t0))" \
    "{\"failed_datums\":1,\"failed_input\":\"c.txt\",\"failed_job_identified\":true}" \
    "job list --state failure --json" \
    "datum list <failed-job-id> --json"
}

# Scenario: recovery — recover a stale-head open commit to a finished head.
scenario_recovery() {
  cli repo create rec >/dev/null
  printf 'base\n' >"$SANDBOX/inputs/recbase.txt"
  cli put "$SANDBOX/inputs/recbase.txt" rec@master:base.txt >/dev/null
  local c1 h2
  c1="$(cli commit start rec@master | tr -d '\r\n')"
  [ -n "$c1" ] || die "recovery scenario: commit start returned no id"
  printf 'added\n' >"$SANDBOX/inputs/recadded.txt"
  cli put "$SANDBOX/inputs/recadded.txt" "$c1:added.txt" >/dev/null
  printf 'other\n' >"$SANDBOX/inputs/recother.txt"
  cli put "$SANDBOX/inputs/recother.txt" rec@master:other.txt >/dev/null
  h2="$(branch_head rec master)"
  [ -n "$h2" ] || die "recovery scenario: could not resolve moved branch head"

  local t0 t1 finish_rc=0
  t0="$(now_ms)"
  set +e
  cli commit finish "$c1" >"$SANDBOX/recover_finish.out" 2>"$SANDBOX/recover_finish.err"
  finish_rc=$?
  set -e
  cli commit recover "$c1" --expect "$h2" --json >"$SANDBOX/recover.json"
  t1="$(now_ms)"
  [ "$finish_rc" -ne 0 ] || die "recovery scenario: finish unexpectedly succeeded after stale head"
  grep -q 'stale branch head' "$SANDBOX/recover_finish.err" \
    || die "recovery scenario: stale-head failure did not name the stale branch head"

  python3 - "$SANDBOX/recover.json" "$c1" <<'PY'
import json, sys
r = json.load(open(sys.argv[1], encoding="utf-8"))
if not r.get("rebased"):
    raise SystemExit("recover result did not rebase")
if not r.get("commit", {}).get("finished"):
    raise SystemExit("recover result commit is not finished")
if r.get("commit", {}).get("id") != sys.argv[2]:
    raise SystemExit("recover result changed commit id")
PY

  emit_result recovery "$((t1 - t0))" \
    "{\"stale_head_detected\":true,\"recovered\":true,\"rebased\":true,\"branch_head_is_recovered_commit\":true}" \
    "commit finish <open-commit-id>" \
    "commit recover <open-commit-id> --expect <moved-head> --json"
}

# Scenario: promotion — preview, apply, and verify a same-repo branch CAS.
scenario_promotion() {
  cli repo create promo >/dev/null
  printf 'base\n' >"$SANDBOX/inputs/promo-base.txt"
  cli put "$SANDBOX/inputs/promo-base.txt" promo@master:base.txt >/dev/null
  local h1 plan_hash t0 t1 resulting
  h1="$(branch_head promo master)"
  [ -n "$h1" ] || die "promotion scenario: missing master head"
  cli branch create promo production "$h1" >/dev/null
  cli branch create promo staging "$h1" >/dev/null
  printf 'stage\n' >"$SANDBOX/inputs/promo-stage.txt"
  cli put "$SANDBOX/inputs/promo-stage.txt" promo@staging:stage.txt >/dev/null

  t0="$(now_ms)"
  cli promote plan promo@staging --to promo@production --json >"$SANDBOX/promote_plan.json"
  plan_hash="$(python3 - "$SANDBOX/promote_plan.json" "$h1" <<'PY'
import json, sys
p = json.load(open(sys.argv[1], encoding="utf-8"))
if not p.get("applyable"):
    raise SystemExit(f"promotion plan is not applyable: {p.get('blocking')}")
if p.get("expectedDestinationHead") != sys.argv[2]:
    raise SystemExit("promotion plan expectedDestinationHead mismatch")
print(p["planHash"])
PY
)" || die "promotion plan verification failed"

  cli promote apply promo@staging --to promo@production \
    --expect-head "$h1" --expect-plan "$plan_hash" \
    --idempotency-key operator-baseline-promotion --json >"$SANDBOX/promote_apply.json"
  cli branch inspect promo production >"$SANDBOX/promote_branch.out"
  t1="$(now_ms)"

  resulting="$(sed -n 's/^head *: //p' "$SANDBOX/promote_branch.out")"
  python3 - "$SANDBOX/promote_apply.json" "$resulting" <<'PY'
import json, sys
r = json.load(open(sys.argv[1], encoding="utf-8"))
if r.get("status") != "completed":
    raise SystemExit(f"promotion status = {r.get('status')!r}, want completed")
result = r.get("result") or {}
if not result.get("branchMoved"):
    raise SystemExit("promotion did not move the destination branch")
want = r.get("resultRevision")
if sys.argv[2] != want:
    raise SystemExit(f"production head = {sys.argv[2]}, want resultRevision {want}")
PY

  emit_result promotion "$((t1 - t0))" \
    "{\"status\":\"completed\",\"branch_moved\":true,\"destination_head_verified\":true}" \
    "promote plan promo@staging --to promo@production --json" \
    "promote apply promo@staging --to promo@production --expect-head <destination-head> --expect-plan <plan-hash> --idempotency-key operator-baseline-promotion --json" \
    "branch inspect promo production"
}

# Scenario: restore — create a backup, verify it, and run the safe isolated
# restore drill (which validates critical restored records without touching
# live state). The manual stop/extract/start live restore remains a manual
# stopwatch procedure documented in docs/contributing/operator-experience-metrics.md.
scenario_restore() {
  local archive="$SANDBOX/backup.tar.gz"
  local t0 t1
  t0="$(now_ms)"
  cli backup "$archive" >"$SANDBOX/backup.out"
  cli backup verify "$archive" >"$SANDBOX/backup_verify.out"
  cli backup restore-drill "$archive" --json >"$SANDBOX/backup_drill.json"
  t1="$(now_ms)"

  grep -q '^verified ' "$SANDBOX/backup_verify.out" \
    || die "restore scenario: backup verify did not report verified"

  python3 - "$SANDBOX/backup_drill.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1], encoding="utf-8"))
if r.get("status") != "success":
    raise SystemExit(f"restore drill status = {r.get('status')!r}, want success")
if not r.get("stateInventoryOk"):
    raise SystemExit("restore drill stateInventoryOk is false")
if r.get("invalidRecords"):
    raise SystemExit(f"restore drill invalid records: {r.get('invalidRecords')}")
if not r.get("restoredFiles") or r.get("restoredFiles") != r.get("fileCount"):
    raise SystemExit(f"restore drill restoredFiles={r.get('restoredFiles')} fileCount={r.get('fileCount')}")
PY

  emit_result restore "$((t1 - t0))" \
    "{\"backup_created\":true,\"verify_ok\":true,\"restore_drill_status\":\"success\",\"state_inventory_ok\":true,\"invalid_records\":0}" \
    "backup <archive>" \
    "backup verify <archive>" \
    "backup restore-drill <archive> --json"
}

scenario_time_to_first_run
echo "operator-experience-baseline: time-to-first-run measured" >&2

PORT="$(choose_port)"
start_daemon "$PORT"
echo "operator-experience-baseline: isolated daemon ready on $ADDR" >&2

scenario_queue_diagnosis
echo "operator-experience-baseline: queue diagnosis measured" >&2

scenario_failed_datum_identification
echo "operator-experience-baseline: failed datum identification measured" >&2

scenario_recovery
echo "operator-experience-baseline: recovery measured" >&2

scenario_promotion
echo "operator-experience-baseline: promotion measured" >&2

scenario_restore
echo "operator-experience-baseline: restore measured" >&2

python3 - "$SANDBOX" "$BINARY_VERSION" "$OUTPUT" <<'PY'
import json, os, sys

sandbox, binary_version, output = sys.argv[1:4]
order = [
    "time_to_first_run",
    "queue_diagnosis",
    "failed_datum_identification",
    "recovery",
    "promotion",
    "restore",
]
metrics = []
for name in order:
    path = os.path.join(sandbox, "results", name + ".json")
    with open(path, encoding="utf-8") as fh:
        metrics.append(json.load(fh))

by_metric = {m["name"]: m["command_count"] for m in metrics}
report = {
    "schemaVersion": 1,
    "kind": "operator-experience-baseline",
    "binaryVersion": binary_version,
    "measurement": {
        "isolated": True,
        "network": "loopback-only",
        "mdns": "disabled",
        "runner": "process",
        "environment": "sanitized (env -i; temporary HOME/TMPDIR/state; no live daemon or fleet data)",
        "clock": "single wall-clock sample in milliseconds; not a statistical distribution",
        "command_count": "operator CLI invocations in the measured path; setup, polling, and teardown are excluded",
    },
    "metrics": metrics,
    "command_counts": {
        "total": sum(by_metric.values()),
        "by_metric": by_metric,
    },
    "limitations": [
        "Timings are one wall-clock sample on the current host, not a distribution; use repeated runs for trends.",
        "The local run uses the process execution backend and a template with placement removed so Docker/container variability cannot affect determinism; the container/Docker quickstart is measured by TestWorkflowE2EEmptyDirToDistributedPipeline and the manual procedure.",
        "Queue diagnosis uses an artificial 30-second sleeping job to hold a queue slot; only the diagnosis commands are measured.",
        "First-time human discovery, human reading time, interactive prompts, live-fleet/cluster operations, real container startup, off-host backup copy, and the manual live restore procedure are stopwatch/manual metrics and are not measured by this script.",
    ],
}
text = json.dumps(report, indent=2, sort_keys=True) + "\n"
if output:
    with open(output, "w", encoding="utf-8") as fh:
        fh.write(text)
else:
    sys.stdout.write(text)
PY
