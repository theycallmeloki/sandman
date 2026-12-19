#!/usr/bin/env bash
# Deterministic bounded validation/execution for the document-intelligence
# reference project (bead sandman-6au).
#
# Runs:
#   1. fixture + expected-output checksum verification;
#   2. offline `sandman validate` of the committed project definition;
#   3. deterministic fixture ingestion for raw-1/raw-2/raw-3/degraded and
#      comparison against committed tree digests;
#   4. deterministic project-local extraction (two byte-identical runs) and
#      exact comparison against committed golden outputs;
#   5. degraded-fixture failure reasons and low-confidence quality failure;
#   6. sandbox daemon placement-plan check for declared CPU/GPU placement and
#      resources.requests (no GPU execution is fabricated);
#   7. sandbox daemon process-backend execution of the CPU extract pipeline
#      using a test-only overlay that removes `placement: cpu` (the process
#      backend only executes unplaced work), comparing the published
#      extract@candidate tree byte-for-byte with the committed goldens.
#
# No network, Docker, Kubernetes, or real GPU is required. Temp state is
# cleaned up on exit. Set SANDMAN_BIN to override the CLI binary.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROJECT="$ROOT/examples/document-intelligence"
FIXTURES="$PROJECT/fixtures"
SCRIPTS="$PROJECT/scripts"
EXPECTED="$PROJECT/expected"

fail() {
  echo "document-intelligence-reference-test: FAIL: $*" >&2
  exit 1
}

pass() {
  echo "document-intelligence-reference-test: $*"
}

command -v python3 >/dev/null 2>&1 || fail "python3 is required"

SANDMAN_BIN="${SANDMAN_BIN:-}"
if [ -z "$SANDMAN_BIN" ]; then
  if command -v sandman >/dev/null 2>&1; then
    SANDMAN_BIN="$(command -v sandman)"
  elif [ -x "$ROOT/sandman" ]; then
    SANDMAN_BIN="$ROOT/sandman"
  elif [ -x "$HOME/.local/bin/sandman" ]; then
    SANDMAN_BIN="$HOME/.local/bin/sandman"
  else
    fail "sandman CLI not found; put it on PATH or set SANDMAN_BIN"
  fi
fi
[ -x "$SANDMAN_BIN" ] || fail "SANDMAN_BIN is not executable: $SANDMAN_BIN"

CLEAN_ENV=(env -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD \
  -u SANDMAN_AUTH_PASSWORD_FILE -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE \
  -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC -u SANDMAN_DEV_DIR -u SANDMAN_DEV_SESSION)
DET_ENV=(env PYTHONHASHSEED=0 TZ=UTC LC_ALL=C.UTF-8 LANG=C.UTF-8)

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-doc-ref-test.XXXXXX")"
DAEMON_PID=""
DAEMON_NAME=""
DAEMON_ADDR=""

stop_daemon() {
  if [ -n "$DAEMON_PID" ]; then
    kill -TERM "$DAEMON_PID" 2>/dev/null || true
    local i
    for i in $(seq 1 200); do
      if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
        break
      fi
      sleep 0.05
    done
    if kill -0 "$DAEMON_PID" 2>/dev/null; then
      kill -KILL "$DAEMON_PID" 2>/dev/null || true
    fi
    wait "$DAEMON_PID" 2>/dev/null || true
    DAEMON_PID=""
    DAEMON_NAME=""
    DAEMON_ADDR=""
  fi
}

cleanup() {
  stop_daemon
  rm -rf "$tmp"
}
trap cleanup EXIT INT TERM

free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

sandman_cli() {
  local addr="$1"
  shift
  "${CLEAN_ENV[@]}" "$SANDMAN_BIN" -addr "$addr" "$@"
}

start_daemon() {
  local tag="$1"
  local state="$tmp/state-$tag"
  local log="$tmp/daemon-$tag.log"
  local port
  port="$(free_port)"
  mkdir -p "$state"
  DAEMON_NAME="doc-intel-${tag}-$$"
  "${CLEAN_ENV[@]}" "$SANDMAN_BIN" daemon \
    -state "$state" \
    -port "$port" \
    -bind 127.0.0.1 \
    -no-mdns \
    -name "$DAEMON_NAME" \
    -runner process \
    -job-retention 0 \
    -job-view-retention 0 >"$log" 2>&1 &
  DAEMON_PID=$!
  local addr="127.0.0.1:$port"
  local i
  for i in $(seq 1 200); do
    if sandman_cli "$addr" version >/dev/null 2>&1; then
      DAEMON_ADDR="$addr"
      return 0
    fi
    if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
      fail "daemon $tag exited before becoming ready; log: $(tail -n 20 "$log" 2>/dev/null || true)"
    fi
    sleep 0.05
  done
  fail "daemon $tag did not become ready; log: $(tail -n 20 "$log" 2>/dev/null || true)"
}

# ---------------------------------------------------------------------------
# 1. Fixture and golden checksums.
# ---------------------------------------------------------------------------
[ -f "$PROJECT/sandman.yaml" ] || fail "missing $PROJECT/sandman.yaml"
(cd "$FIXTURES" && sha256sum -c SHA256SUMS >/dev/null) || fail "fixture SHA256SUMS verification failed"
(cd "$PROJECT" && sha256sum -c expected/SHA256SUMS >/dev/null) || fail "expected SHA256SUMS verification failed"
pass "fixtures and expected outputs verified against SHA256SUMS"

# ---------------------------------------------------------------------------
# 2. Offline project validation and placement/resource declaration checks.
# ---------------------------------------------------------------------------
"${CLEAN_ENV[@]}" "$SANDMAN_BIN" validate "$PROJECT/sandman.yaml" >"$tmp/validate.txt" \
  || fail "sandman validate failed: $(cat "$tmp/validate.txt")"
"${CLEAN_ENV[@]}" "$SANDMAN_BIN" validate "$PROJECT/sandman.yaml" --json >"$tmp/validate.json" \
  || fail "sandman validate --json failed"
python3 - "$tmp/validate.json" "$PROJECT/sandman.yaml" <<'PY'
import json, pathlib, sys
report = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
if not report.get("valid"):
    raise SystemExit(f"validate report not valid: {report!r}")
if report.get("project") != "document-intelligence-reference":
    raise SystemExit(f"unexpected project {report.get('project')!r}")
summary = report.get("summary", {})
if summary.get("pipelines") != 3 or summary.get("resources") != 3:
    raise SystemExit(f"unexpected summary {summary!r}")
yaml_text = pathlib.Path(sys.argv[2]).read_text(encoding="utf-8")
required = [
    "name: ingest",
    "name: extract",
    "name: ocr-gpu",
    "name: cpu-doc",
    "name: gpu-ocr",
    "placement: cpu",
    "placement: gpu",
    "gpu: 1",
]
for needle in required:
    if needle not in yaml_text:
        raise SystemExit(f"project YAML missing expected declaration {needle!r}")
PY
pass "sandman validate passed (3 pipelines, explicit CPU/GPU placement and resources)"

# ---------------------------------------------------------------------------
# 3. Deterministic ingestion (raw-1/raw-2/raw-3/degraded) and expected digests.
# ---------------------------------------------------------------------------
for snapshot in raw-1 raw-2 raw-3 degraded; do
  "${DET_ENV[@]}" python3 "$SCRIPTS/ingest.py" --fixtures "$FIXTURES" \
    --snapshot "$snapshot" --out "$tmp/raw-$snapshot" --json >"$tmp/ingest-$snapshot.json" \
    || fail "ingest $snapshot failed"
done
"${DET_ENV[@]}" python3 "$SCRIPTS/ingest.py" --fixtures "$FIXTURES" \
  --snapshot raw-2 --out "$tmp/raw-raw-2-repeat" >/dev/null \
  || fail "ingest raw-2 repeat failed"
diff -r "$tmp/raw-raw-2" "$tmp/raw-raw-2-repeat" >/dev/null \
  || fail "raw-2 ingestion is not byte-identical across runs"
python3 - "$EXPECTED/outcomes.json" "$tmp" <<'PY'
import json, pathlib, sys
expected = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
tmp = pathlib.Path(sys.argv[2])
for snapshot, want in expected["ingest"].items():
    got = json.loads((tmp / f"ingest-{snapshot}.json").read_text(encoding="utf-8"))
    if got.get("treeSha256") != want["treeSha256"]:
        raise SystemExit(f"{snapshot}: tree digest {got.get('treeSha256')} != expected {want['treeSha256']}")
    ids = [d["documentId"] for d in got["documents"]]
    if ids != want["documents"]:
        raise SystemExit(f"{snapshot}: document set {ids} != expected {want['documents']}")
    hashes = {d["documentId"]: d["sourceSha256"] for d in got["documents"]}
    if hashes != want["sourceSha256"]:
        raise SystemExit(f"{snapshot}: source hashes differ from expected")
PY
pass "deterministic ingestion matches committed raw-1/raw-2/raw-3/degraded digests"

# ---------------------------------------------------------------------------
# 4. Deterministic project-local extraction (two byte-identical runs) and
#    exact comparison with committed golden outputs.
# ---------------------------------------------------------------------------
for run in 1 2; do
  "${DET_ENV[@]}" python3 "$SCRIPTS/run_local.py" extract \
    --raw "$tmp/raw-raw-2" --out "$tmp/extract-$run" \
    --catalog "$FIXTURES/ocr-catalog.json" \
    --outcomes "$tmp/extract-outcomes-$run.json" \
    || fail "local extract run $run failed"
done
diff -r "$tmp/extract-1" "$EXPECTED/extract" >/dev/null \
  || fail "local extract output differs from expected/extract"
diff -r "$tmp/extract-1" "$tmp/extract-2" >/dev/null \
  || fail "local extract output is not byte-identical across runs"
"${DET_ENV[@]}" python3 "$SCRIPTS/check_extract.py" \
  --root "$tmp/extract-1" --input "$tmp/raw-raw-2" >"$tmp/check-ok.out" \
  || fail "extract quality contract check failed: $(cat "$tmp/check-ok.out")"
python3 - "$EXPECTED/outcomes.json" "$tmp" "$tmp/extract-1" <<'PY'
import hashlib, json, pathlib, sys
expected = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
tmp = pathlib.Path(sys.argv[2])
out_root = pathlib.Path(sys.argv[3])
for run in ("1", "2"):
    outcomes = json.loads((tmp / f"extract-outcomes-{run}.json").read_text(encoding="utf-8"))
    if outcomes != expected["extract"]["outcomes"]:
        raise SystemExit("extract datum outcomes differ from expected")
lines = []
for path in sorted(p for p in out_root.rglob("*") if p.is_file()):
    rel = path.relative_to(out_root).as_posix()
    data = path.read_bytes()
    lines.append(f"{rel}\t{len(data)}\t{hashlib.sha256(data).hexdigest()}\n")
digest = hashlib.sha256("".join(lines).encode("utf-8")).hexdigest()
if digest != expected["extract"]["treeSha256"]:
    raise SystemExit(f"extract tree digest {digest} != expected {expected['extract']['treeSha256']}")
PY
pass "CPU extraction is deterministic, byte-identical to expected/extract, and passes extract-contract"

# ---------------------------------------------------------------------------
# 5. Degraded fixtures: stable failure reasons and low-confidence quality fail.
# ---------------------------------------------------------------------------
"${DET_ENV[@]}" python3 "$SCRIPTS/run_local.py" extract \
  --raw "$tmp/raw-degraded" --out "$tmp/extract-degraded" \
  --catalog "$FIXTURES/ocr-catalog.json" \
  --outcomes "$tmp/degraded-outcomes.json" \
  || fail "degraded local extract invocation failed"
python3 - "$EXPECTED/outcomes.json" "$tmp" <<'PY'
import json, pathlib, sys
expected = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
tmp = pathlib.Path(sys.argv[2])
got = json.loads((tmp / "degraded-outcomes.json").read_text(encoding="utf-8"))
if got != expected["degraded"]["outcomes"]:
    raise SystemExit(f"degraded outcomes differ from expected: {got!r}")
by_id = {d["documentId"]: d for d in got["datums"]}
for doc_id, reason in (("corrupt-truncated", "corrupt_pdf"), ("encrypted", "encrypted_pdf")):
    if by_id[doc_id]["outcome"] != "failed" or by_id[doc_id]["reason"] != reason:
        raise SystemExit(f"{doc_id}: expected failed/{reason}, got {by_id[doc_id]!r}")
    if (tmp / "extract-degraded" / "docs" / doc_id).exists():
        raise SystemExit(f"{doc_id}: failed datum left partial output")
if by_id["low-confidence-scan"]["outcome"] != "success":
    raise SystemExit("low-confidence-scan extraction should complete and fail quality, not extraction")
PY
set +e
"${DET_ENV[@]}" python3 "$SCRIPTS/check_extract.py" \
  --root "$tmp/extract-degraded" --input "$tmp/raw-degraded" \
  >"$tmp/degraded-check.out" 2>"$tmp/degraded-check.err"
check_rc=$?
set -e
[ "$check_rc" -eq 1 ] || fail "degraded quality check exit=$check_rc, want 1"
grep -Fq "low-confidence-scan" "$tmp/degraded-check.err" \
  || fail "degraded quality check did not identify low-confidence-scan"
grep -Fq "mean_confidence_below_min" "$tmp/degraded-check.err" \
  || fail "degraded quality check missing mean_confidence_below_min"
pass "degraded fixtures fail deterministically and low-confidence output fails the quality contract"

# ---------------------------------------------------------------------------
# 6. Sandbox daemon placement-plan validation (committed project, no workers):
#    CPU and GPU pipelines must be unplaceable with the declared placement
#    labels and resource requests; no GPU work is executed.
# ---------------------------------------------------------------------------
start_daemon placement
addr="$DAEMON_ADDR"
sandman_cli "$addr" apply "$PROJECT/sandman.yaml" --json >"$tmp/apply-placement.json" \
  || fail "sandman apply of committed project failed"
sandman_cli "$addr" put "$tmp/raw-raw-2/docs" documents-raw@master:docs --no-progress \
  >"$tmp/put-placement.out" || fail "sandman put for placement plan failed"
for pipeline in extract ocr-gpu; do
  ok=0
  for i in $(seq 1 100); do
    sandman_cli "$addr" explain pipeline "$pipeline" --json >"$tmp/explain-$pipeline.json" 2>/dev/null || true
    if python3 - "$tmp/explain-$pipeline.json" <<'PY'
import json, pathlib, sys
try:
    doc = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
except Exception:
    raise SystemExit(1)
raise SystemExit(0 if doc.get("placement", {}).get("label") and doc.get("reason") else 1)
PY
    then
      ok=1
      break
    fi
    sleep 0.1
  done
  [ "$ok" -eq 1 ] || fail "placement explain for $pipeline never reported a placement decision"
done
python3 - "$tmp/explain-extract.json" "$tmp/explain-ocr-gpu.json" "$tmp/placement-jobs.json" <<'PY'
import json, pathlib, sys

def load(path):
    return json.loads(pathlib.Path(path).read_text(encoding="utf-8"))

extract = load(sys.argv[1])
gpu = load(sys.argv[2])

ep = extract.get("placement", {})
checks = {
    "extract": (ep, {"label": "cpu", "cpuRequest": 2, "cpuLimit": 4, "memoryRequest": "2G", "memoryLimit": "8G", "gpuRequest": 0}),
}
for name, (placement, want) in checks.items():
    for key, value in want.items():
        if placement.get(key) != value:
            raise SystemExit(f"{name}: placement.{key} = {placement.get(key)!r}, want {value!r}")
if "cpu" not in extract.get("reason", ""):
    raise SystemExit(f"extract waiting reason missing cpu label: {extract.get('reason')!r}")
if extract.get("eligibleWorkers") or extract.get("availableWorkers"):
    raise SystemExit("extract placement unexpectedly found a worker without workers registered")

gp = gpu.get("placement", {})
want_gpu = {"label": "gpu", "cpuRequest": 4, "memoryRequest": "8G", "gpuPerDatum": 1, "gpuRequest": 1}
for key, value in want_gpu.items():
    if gp.get(key) != value:
        raise SystemExit(f"ocr-gpu: placement.{key} = {gp.get(key)!r}, want {value!r}")
if "gpu" not in gpu.get("reason", "") or "1 free GPUs" not in gpu.get("reason", ""):
    raise SystemExit(f"ocr-gpu waiting reason missing gpu requirement: {gpu.get('reason')!r}")
if gpu.get("eligibleWorkers") or gpu.get("availableWorkers"):
    raise SystemExit("ocr-gpu placement unexpectedly found a worker without workers registered")
PY
sandman_cli "$addr" job list --json >"$tmp/placement-jobs.json"
python3 - "$tmp/placement-jobs.json" <<'PY'
import json, pathlib, sys
jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
seen = {job["pipeline"]: job for job in jobs}
for name in ("extract", "ocr-gpu"):
    if name not in seen:
        raise SystemExit(f"no queued job recorded for {name}")
    if seen[name].get("state") == "success":
        raise SystemExit(f"{name} unexpectedly executed without a worker")
PY
stop_daemon
pass "declared CPU/GPU placement and resource requests validated by sandbox placement plan (no GPU executed)"

# ---------------------------------------------------------------------------
# 7. Sandbox daemon process-backend CPU extraction run.
#    The daemon's local process backend executes only unplaced pipelines, so a
#    test-only temp overlay removes `placement: cpu` and rewrites /opt/ref
#    paths to the checked-out scripts/fixtures.  GPU placement is preserved
#    and remains unplaced (no workers).
# ---------------------------------------------------------------------------
"${DET_ENV[@]}" python3 - "$PROJECT" "$tmp/process-overlay.yaml" <<'PY'
import pathlib, sys
project = pathlib.Path(sys.argv[1])
text = (project / "sandman.yaml").read_text(encoding="utf-8")
if "    placement: cpu\n" not in text:
    raise SystemExit("committed project missing placement: cpu")
text = text.replace("    placement: cpu\n", "")
replacements = {
    "/opt/ref/fixtures/ocr-catalog.json": str(project / "fixtures" / "ocr-catalog.json"),
    "/opt/ref/fixtures": str(project / "fixtures"),
    "/opt/ref/extract.py": str(project / "scripts" / "extract.py"),
    "/opt/ref/ingest.py": str(project / "scripts" / "ingest.py"),
    "/opt/ref/check_extract.py": str(project / "scripts" / "check_extract.py"),
}
for needle, replacement in replacements.items():
    if needle not in text:
        raise SystemExit(f"committed project missing path {needle}")
    text = text.replace(needle, replacement)
pathlib.Path(sys.argv[2]).write_text(text, encoding="utf-8")
PY
"${CLEAN_ENV[@]}" "$SANDMAN_BIN" validate "$tmp/process-overlay.yaml" >/dev/null \
  || fail "generated process overlay failed sandman validate"
start_daemon process
addr="$DAEMON_ADDR"
sandman_cli "$addr" apply "$tmp/process-overlay.yaml" --json >"$tmp/apply-process.json" \
  || fail "sandman apply of process overlay failed"
sandman_cli "$addr" put "$tmp/raw-raw-2/docs" documents-raw@master:docs --no-progress \
  >"$tmp/put-process.out" || fail "sandman put for process pipeline failed"
job_state=""
for i in $(seq 1 200); do
  sandman_cli "$addr" job list extract --json >"$tmp/process-jobs.json" 2>/dev/null || true
  job_state="$(python3 - "$tmp/process-jobs.json" <<'PY'
import json, pathlib, sys
try:
    jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
except Exception:
    print("")
    raise SystemExit(0)
print(jobs[0]["state"] if jobs else "")
PY
)"
  if [ "$job_state" = "success" ] || [ "$job_state" = "failure" ] || [ "$job_state" = "failed" ]; then
    break
  fi
  sleep 0.1
done
[ "$job_state" = "success" ] || {
  echo "--- daemon log ---" >&2
  tail -n 40 "$tmp/daemon-process.log" >&2 || true
  echo "--- job list ---" >&2
  cat "$tmp/process-jobs.json" >&2 || true
  fail "sandbox daemon extract job state=$job_state, want success"
}
python3 - "$tmp/process-jobs.json" <<'PY'
import json, pathlib, sys
jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
if not jobs:
    raise SystemExit("missing extract job record")
job = jobs[0]
if job.get("pipeline") != "extract" or job.get("state") != "success":
    raise SystemExit(f"unexpected extract job record: {job!r}")
if job.get("processed") != 6:
    raise SystemExit(f"extract processed={job.get('processed')!r}, want 6")
quality = job.get("quality") or {}
if quality.get("passed") is not True or quality.get("state") != "passed":
    raise SystemExit(f"extract quality not passed: {quality!r}")
if quality.get("quarantined") is not False:
    raise SystemExit(f"extract unexpectedly quarantined: {quality!r}")
if not job.get("outputCommit"):
    raise SystemExit("extract job has no outputCommit")
PY
sandman_cli "$addr" get extract@candidate -o "$tmp/sandbox-extract/" >"$tmp/get-process.out" \
  || fail "sandman get extract@candidate failed"
diff -r "$tmp/sandbox-extract" "$EXPECTED/extract" >/dev/null \
  || fail "sandbox process-backend extract output differs from expected/extract"
# The GPU pipeline remains declared/unplaced in the overlay; it must not have
# succeeded without a GPU worker.
sandman_cli "$addr" job list ocr-gpu --json >"$tmp/process-gpu-jobs.json" 2>/dev/null || true
python3 - "$tmp/process-gpu-jobs.json" <<'PY'
import json, pathlib, sys
try:
    jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
except Exception:
    jobs = []
for job in jobs:
    if job.get("state") == "success":
        raise SystemExit("ocr-gpu unexpectedly executed without a GPU worker")
PY
stop_daemon
pass "sandbox daemon process-backend CPU extract succeeded, quality passed, and published output equals expected/extract"

pass "OK"
