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
# The process backend translates container-style /tmp paths in command args
# to the job temp dir. When the checkout itself lives under /tmp, expose it
# through a stable non-/tmp symlink for process-executed overlays.
EXEC_PROJECT="$PROJECT"
STAGE_ROOT=""
if [[ "$PROJECT" == /tmp/* ]]; then
  if [ -d /dev/shm ] && [ -w /dev/shm ]; then
    STAGE_ROOT="$(mktemp -d /dev/shm/sandman-doc-ref-stage.XXXXXX)"
  else
    STAGE_ROOT="$(mktemp -d "$HOME/.sandman-doc-ref-stage.XXXXXX")"
  fi
  ln -s "$PROJECT" "$STAGE_ROOT/project"
  EXEC_PROJECT="$STAGE_ROOT/project"
fi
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
  if [ -n "$STAGE_ROOT" ]; then
    rm -rf "$STAGE_ROOT"
  fi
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

# Normalize/chunk/embed stage projects: declared placement and GPU request
# must be reported as unplaceable with no workers registered.
sandman_cli "$addr" apply "$PROJECT/projects/normalize/sandman.yaml" --json >"$tmp/apply-normalize.json" \
  || fail "sandman apply of normalize project failed"
sandman_cli "$addr" put "$PROJECT/expected/extract/docs" extract@master:docs --no-progress \
  >"$tmp/put-extract.out" || fail "sandman put for normalize input failed"
sandman_cli "$addr" apply "$PROJECT/projects/chunk/sandman.yaml" --json >"$tmp/apply-chunk.json" \
  || fail "sandman apply of chunk project failed"
sandman_cli "$addr" put "$PROJECT/expected/normalize/docs" normalize@master:docs --no-progress \
  >"$tmp/put-normalize.out" || fail "sandman put for chunk input failed"
sandman_cli "$addr" apply "$PROJECT/projects/embed/sandman.yaml" --json >"$tmp/apply-embed.json" \
  || fail "sandman apply of embed project failed"
sandman_cli "$addr" put "$PROJECT/expected/chunk/docs" chunk@master:docs --no-progress \
  >"$tmp/put-chunk.out" || fail "sandman put for embed input failed"
for pipeline in normalize chunk embed; do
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
python3 - "$tmp/explain-normalize.json" "$tmp/explain-chunk.json" "$tmp/explain-embed.json" <<'PY'
import json, pathlib, sys
def load(path):
    return json.loads(pathlib.Path(path).read_text(encoding="utf-8"))
for name, path, want in (
    ("normalize", sys.argv[1], {"label": "cpu", "cpuRequest": 1, "gpuRequest": 0, "memoryRequest": "1G"}),
    ("chunk", sys.argv[2], {"label": "cpu", "cpuRequest": 1, "gpuRequest": 0, "memoryRequest": "1G"}),
    ("embed", sys.argv[3], {"label": "gpu", "cpuRequest": 4, "gpuRequest": 1, "gpuPerDatum": 1, "memoryRequest": "8G"}),
):
    doc = load(path)
    placement = doc.get("placement", {})
    for key, value in want.items():
        if placement.get(key) != value:
            raise SystemExit(f"{name}: placement.{key} = {placement.get(key)!r}, want {value!r}")
    if want["label"] not in doc.get("reason", ""):
        raise SystemExit(f"{name}: waiting reason missing {want['label']} label: {doc.get('reason')!r}")
    if name == "embed" and "1 free GPUs" not in doc.get("reason", ""):
        raise SystemExit(f"embed: waiting reason missing gpu requirement: {doc.get('reason')!r}")
    if doc.get("eligibleWorkers") or doc.get("availableWorkers"):
        raise SystemExit(f"{name}: placement unexpectedly found a worker without workers registered")
PY
sandman_cli "$addr" job list --json >"$tmp/placement-jobs-stage.json"
python3 - "$tmp/placement-jobs-stage.json" <<'PY'
import json, pathlib, sys
jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
seen = {job["pipeline"]: job for job in jobs}
for name in ("normalize", "chunk", "embed"):
    if name not in seen:
        raise SystemExit(f"no queued job recorded for stage {name}")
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
"${DET_ENV[@]}" python3 - "$EXEC_PROJECT" "$tmp/process-overlay.yaml" <<'PY'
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

# ---------------------------------------------------------------------------
# 8. Normalize / chunk / embed deterministic goldens, model v1/v2 switch,
#    embedding cache namespaces/hits, artifact fail-closed, and GPU placement
#    project declarations.  All local transforms are offline stdlib Python.
# ---------------------------------------------------------------------------
(cd "$PROJECT/models" && sha256sum -c SHA256SUMS >/dev/null) \
  || fail "model artifact SHA256SUMS verification failed"
for stage in normalize chunk embed; do
  "${CLEAN_ENV[@]}" "$SANDMAN_BIN" validate "$PROJECT/projects/$stage/sandman.yaml" --json \
    >"$tmp/validate-$stage.json" || fail "sandman validate failed for $stage project"
done
"${CLEAN_ENV[@]}" "$SANDMAN_BIN" validate "$PROJECT/ci/cpu-overlay/sandman.yaml" --json \
  >"$tmp/validate-cpu-overlay.json" || fail "sandman validate failed for CPU overlay project"
python3 - "$tmp/validate-normalize.json" "$tmp/validate-chunk.json" "$tmp/validate-embed.json" \
  "$tmp/validate-cpu-overlay.json" "$PROJECT" <<'PY'
import json, pathlib, sys
paths = sys.argv[1:5]
project = pathlib.Path(sys.argv[5])
for path, name in zip(paths, ("normalize", "chunk", "embed", "cpu-overlay")):
    report = json.loads(pathlib.Path(path).read_text(encoding="utf-8"))
    if not report.get("valid"):
        raise SystemExit(f"{name}: validate report invalid: {report!r}")
    summary = report.get("summary", {})
    if summary.get("pipelines") != 1:
        raise SystemExit(f"{name}: expected 1 pipeline, got {summary!r}")
required = {
    "projects/normalize/sandman.yaml": ["placement: cpu", "name: normalize", "normalize.py"],
    "projects/chunk/sandman.yaml": ["placement: cpu", "name: chunk", "chunk.py", "CHUNK_TOKENS: \"500\"", "CHUNK_OVERLAP: \"50\""],
    "projects/embed/sandman.yaml": ["placement: gpu", "name: embed", "gpu: 1", "EMBED_MODEL: mini-embed-v1", "EMBED_DEVICE: gpu", "embed-gpu"],
    "ci/cpu-overlay/sandman.yaml": ["placement: cpu", "name: embed", "EMBED_MODEL: mini-embed-v1", "EMBED_DEVICE: cpu"],
}
for rel, needles in required.items():
    text = (project / rel).read_text(encoding="utf-8")
    for needle in needles:
        if needle not in text:
            raise SystemExit(f"{rel}: missing declaration {needle!r}")
overlay_word = (project / "ci/cpu-overlay/sandman.yaml").read_text(encoding="utf-8")
prod_word = (project / "projects/embed/sandman.yaml").read_text(encoding="utf-8")
if "gpu:" in overlay_word or "gpu:" not in prod_word:
    raise SystemExit("CPU overlay must omit GPU request while production embed declares it")
PY
pass "normalize/chunk/embed/CPU-overlay projects validate with declared CPU/GPU placement"

for run in 1 2; do
  "${DET_ENV[@]}" python3 "$SCRIPTS/run_local.py" normalize \
    --input "$tmp/extract-1" --out "$tmp/normalize-$run" \
    --outcomes "$tmp/normalize-outcomes-$run.json" \
    || fail "local normalize run $run failed"
done
diff -r "$tmp/normalize-1" "$EXPECTED/normalize" >/dev/null \
  || fail "local normalize output differs from expected/normalize"
diff -r "$tmp/normalize-1" "$tmp/normalize-2" >/dev/null \
  || fail "local normalize output is not byte-identical across runs"
"${DET_ENV[@]}" python3 "$SCRIPTS/check_normalize.py" \
  --root "$tmp/normalize-1" --input "$tmp/extract-1" >"$tmp/check-normalize.out" \
  || fail "normalize quality contract check failed: $(cat "$tmp/check-normalize.out")"
pass "normalize-v1 is deterministic, byte-identical to expected/normalize, and passes normalize-contract"

for run in 1 2; do
  "${DET_ENV[@]}" python3 "$SCRIPTS/run_local.py" chunk \
    --input "$tmp/normalize-1" --out "$tmp/chunk-$run" \
    --outcomes "$tmp/chunk-outcomes-$run.json" \
    || fail "local chunk run $run failed"
done
diff -r "$tmp/chunk-1" "$EXPECTED/chunk" >/dev/null \
  || fail "local chunk output differs from expected/chunk"
diff -r "$tmp/chunk-1" "$tmp/chunk-2" >/dev/null \
  || fail "local chunk output is not byte-identical across runs"
"${DET_ENV[@]}" python3 "$SCRIPTS/check_chunk.py" \
  --root "$tmp/chunk-1" --input "$tmp/normalize-1" >"$tmp/check-chunk.out" \
  || fail "chunk quality contract check failed: $(cat "$tmp/check-chunk.out")"
pass "chunker-v1 is deterministic, byte-identical to expected/chunk, and passes chunk-contract"

# Long synthetic document exercises overlap (exact 50 tokens), 500-token
# limits, full coverage, and trailing-fragment handling beyond fixture sizes.
"${DET_ENV[@]}" python3 - "$tmp" "$SCRIPTS" <<'PY'
import hashlib, json, pathlib, subprocess, sys
tmp = pathlib.Path(sys.argv[1])
scripts = pathlib.Path(sys.argv[2])
root = tmp / "chunk-sync"
doc_dir = root / "docs" / "synthetic-long"
doc_dir.mkdir(parents=True, exist_ok=True)
words = [f"token{i:04d}" for i in range(1100)]
text = " ".join(words)
doc = {
    "schemaVersion": 1,
    "documentId": "synthetic-long",
    "sourceSha256": hashlib.sha256(b"synthetic").hexdigest(),
    "normalizer": {"name": "normalize-v1", "version": "1"},
    "pageCount": 1,
    "pageOffsets": [0],
    "charCount": len(text),
    "textSha256": hashlib.sha256(text.encode()).hexdigest(),
    "warnings": [],
}
(doc_dir / "normalized.json").write_text(json.dumps(doc, indent=2, sort_keys=True) + "\n", encoding="utf-8")
(doc_dir / "text.txt").write_text(text, encoding="utf-8")
out = tmp / "chunk-sync-out"
proc = subprocess.run(
    [sys.executable, str(scripts / "chunk.py"), "--input", str(root), "--out", str(out)],
    env={"PATH": "/usr/bin:/bin", "PYTHONHASHSEED": "0", "TZ": "UTC", "LC_ALL": "C.UTF-8", "LANG": "C.UTF-8"},
    capture_output=True,
    text=True,
)
if proc.returncode != 0:
    raise SystemExit(f"synthetic chunk run failed: {proc.stderr}")
records = [json.loads(line) for line in (out / "docs" / "synthetic-long" / "chunks.jsonl").read_text().splitlines()]
if len(records) < 3:
    raise SystemExit(f"expected >=3 chunks for 1100 tokens, got {len(records)}")
for index, record in enumerate(records):
    if record["tokenCount"] > 500:
        raise SystemExit(f"chunk {index} exceeded token limit")
    if index:
        prev = records[index - 1]
        overlap_text = text[record["startOffset"]:prev["endOffset"]]
        overlap_tokens = len(overlap_text.split())
        if overlap_tokens != 50:
            raise SystemExit(f"chunk {index} overlap tokens {overlap_tokens} != 50")
if records[-1]["tokenCount"] < 20:
    raise SystemExit("synthetic trailing chunk below minimum was not merged")
PY
"${DET_ENV[@]}" python3 "$SCRIPTS/check_chunk.py" \
  --root "$tmp/chunk-sync-out" --input "$tmp/chunk-sync" >"$tmp/check-chunk-sync.out" \
  || fail "synthetic long chunk contract failed: $(cat "$tmp/check-chunk-sync.out")"
pass "chunker-v1 overlap/limit/coverage verified on synthetic 1100-token document"

for run in 1 2; do
  "${DET_ENV[@]}" python3 "$SCRIPTS/run_local.py" embed \
    --input "$tmp/chunk-1" --out "$tmp/embed-v1-$run" --model mini-embed-v1 \
    --outcomes "$tmp/embed-v1-outcomes-$run.json" \
    || fail "local embed v1 run $run failed"
done
diff -r "$tmp/embed-v1-1" "$EXPECTED/embed-v1" >/dev/null \
  || fail "local embed v1 output differs from expected/embed-v1"
diff -r "$tmp/embed-v1-1" "$tmp/embed-v1-2" >/dev/null \
  || fail "local embed v1 output is not byte-identical across runs"
"${DET_ENV[@]}" EMBED_MODEL=mini-embed-v1 python3 "$SCRIPTS/check_embed.py" \
  --root "$tmp/embed-v1-1" --model mini-embed-v1 >"$tmp/check-embed-v1.out" \
  || fail "embed v1 quality contract failed: $(cat "$tmp/check-embed-v1.out")"

"${DET_ENV[@]}" python3 "$SCRIPTS/run_local.py" embed \
  --input "$tmp/chunk-1" --out "$tmp/embed-v2" --model mini-embed-v2 \
  --outcomes "$tmp/embed-v2-outcomes.json" \
  || fail "local embed v2 run failed"
diff -r "$tmp/embed-v2" "$EXPECTED/embed-v2" >/dev/null \
  || fail "local embed v2 output differs from expected/embed-v2"
"${DET_ENV[@]}" EMBED_MODEL=mini-embed-v2 python3 "$SCRIPTS/check_embed.py" \
  --root "$tmp/embed-v2" --model mini-embed-v2 >"$tmp/check-embed-v2.out" \
  || fail "embed v2 quality contract failed: $(cat "$tmp/check-embed-v2.out")"

python3 - "$EXPECTED/outcomes.json" "$tmp" "$tmp/chunk-1" <<'PY'
import hashlib, json, pathlib, sys
expected = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
tmp = pathlib.Path(sys.argv[2])
chunk_root = pathlib.Path(sys.argv[3])
def tree_digest(root):
    lines = []
    for path in sorted(p for p in root.rglob("*") if p.is_file()):
        rel = path.relative_to(root).as_posix()
        data = path.read_bytes()
        lines.append(f"{rel}\t{len(data)}\t{hashlib.sha256(data).hexdigest()}\n")
    return hashlib.sha256("".join(lines).encode("utf-8")).hexdigest()
for stage, expected_key, output_dir in (
    ("normalize", "normalize", "normalize-1"),
    ("chunk", "chunk", "chunk-1"),
    ("embed-v1", "embed", "embed-v1-1"),
    ("embed-v2", "embed", "embed-v2"),
):
    for run in (("1", "2") if stage in ("normalize", "chunk", "embed-v1") else ("",)):
        outcomes_name = f"{stage}-outcomes-{run}.json" if run else f"{stage}-outcomes.json"
        outcomes = json.loads((tmp / outcomes_name).read_text(encoding="utf-8"))
        if outcomes != expected[expected_key]["outcomes"]:
            raise SystemExit(f"{stage}: datum outcomes differ from expected")
    digest = tree_digest(tmp / output_dir)
    if stage == "normalize":
        want = expected["normalize"]["treeSha256"]
    elif stage == "chunk":
        want = expected["chunk"]["treeSha256"]
    else:
        want = expected["embed"]["models"]["mini-embed-" + ("v1" if stage == "embed-v1" else "v2")]["treeSha256"]
    if digest != want:
        raise SystemExit(f"{stage}: tree digest {digest} != expected {want}")
for doc_dir in sorted((chunk_root / "docs").iterdir()):
    manifest = json.loads((doc_dir / "chunks.manifest.json").read_text(encoding="utf-8"))
    if manifest["chunkCount"] != expected["chunk"]["chunkCounts"][doc_dir.name]:
        raise SystemExit(f"{doc_dir.name}: golden chunk count mismatch")
PY

# Model switch produces fresh outputs with no v1 reuse: dims/models differ,
# vector hashes differ, and v1 outputs are byte-identical to golden v1.
python3 - "$tmp/embed-v1-1" "$tmp/embed-v2" <<'PY'
import json, pathlib, sys
v1_root = pathlib.Path(sys.argv[1])
v2_root = pathlib.Path(sys.argv[2])
for doc_dir in sorted((v1_root / "docs").iterdir()):
    v2_dir = v2_root / "docs" / doc_dir.name
    v1_manifest = json.loads((doc_dir / "embeddings.manifest.json").read_text())
    v2_manifest = json.loads((v2_dir / "embeddings.manifest.json").read_text())
    if v1_manifest["dim"] != 64 or v2_manifest["dim"] != 96:
        raise SystemExit("model dims must be v1=64 and v2=96")
    if v1_manifest["model"]["revision"] != "v1" or v2_manifest["model"]["revision"] != "v2":
        raise SystemExit("model revisions not recorded correctly")
    if v1_manifest["model"]["weightsSha256"] == v2_manifest["model"]["weightsSha256"]:
        raise SystemExit("model v1/v2 must use distinct pinned weights")
    v1_records = [json.loads(line) for line in (doc_dir / "embeddings.jsonl").read_text().splitlines()]
    v2_records = [json.loads(line) for line in (v2_dir / "embeddings.jsonl").read_text().splitlines()]
    if [r["chunkId"] for r in v1_records] != [r["chunkId"] for r in v2_records]:
        raise SystemExit("chunk IDs should match across model switch")
    for v1, v2 in zip(v1_records, v2_records):
        if len(v1["vector"]) != 64 or len(v2["vector"]) != 96:
            raise SystemExit("vector dimension mismatch across model switch")
        if v1["vectorSha256"] == v2["vectorSha256"]:
            raise SystemExit("model v2 reused v1 vector hash")
PY
pass "embed v1 (dim 64) and v2 (dim 96) are deterministic, goldened, and never reuse across model versions"

# Embedding cache: first run misses, repeated run hits, model v2 with the same
# cache directory misses all entries because cache keys include model identity.
"${DET_ENV[@]}" python3 "$SCRIPTS/embed.py" \
  --input "$tmp/chunk-1" --out "$tmp/cache-v1-1" --model mini-embed-v1 \
  --registry "$PROJECT/models/embedding-models.json" --device cpu \
  --cache-dir "$tmp/embed-cache" --cache-stats "$tmp/cache-stats-1.json" \
  || fail "embed cache first run failed"
"${DET_ENV[@]}" python3 "$SCRIPTS/embed.py" \
  --input "$tmp/chunk-1" --out "$tmp/cache-v1-2" --model mini-embed-v1 \
  --registry "$PROJECT/models/embedding-models.json" --device cpu \
  --cache-dir "$tmp/embed-cache" --cache-stats "$tmp/cache-stats-2.json" \
  || fail "embed cache repeat run failed"
"${DET_ENV[@]}" python3 "$SCRIPTS/embed.py" \
  --input "$tmp/chunk-1" --out "$tmp/cache-v2" --model mini-embed-v2 \
  --registry "$PROJECT/models/embedding-models.json" --device cpu \
  --cache-dir "$tmp/embed-cache" --cache-stats "$tmp/cache-stats-v2.json" \
  || fail "embed cache v2 run failed"
diff -r "$tmp/cache-v1-1" "$EXPECTED/embed-v1" >/dev/null \
  || fail "cached v1 first run differs from expected/embed-v1"
diff -r "$tmp/cache-v1-2" "$EXPECTED/embed-v1" >/dev/null \
  || fail "cached v1 repeat run differs from expected/embed-v1"
diff -r "$tmp/cache-v2" "$EXPECTED/embed-v2" >/dev/null \
  || fail "cached v2 run differs from expected/embed-v2"
python3 - "$tmp" <<'PY'
import json, pathlib, sys
tmp = pathlib.Path(sys.argv[1])
first = json.loads((tmp / "cache-stats-1.json").read_text())
second = json.loads((tmp / "cache-stats-2.json").read_text())
v2 = json.loads((tmp / "cache-stats-v2.json").read_text())
if first["hits"] != 0 or first["misses"] != 6:
    raise SystemExit(f"first cache run stats wrong: {first!r}")
if second["hits"] != 6 or second["misses"] != 0:
    raise SystemExit(f"repeat cache run must hit all embeddings: {second!r}")
if v2["hits"] != 0 or v2["misses"] != 6:
    raise SystemExit(f"v2 model must not reuse v1 cache entries: {v2!r}")
cache_files = sorted(p.name for p in (tmp / "embed-cache").glob("*.json"))
if len(cache_files) != 12:
    raise SystemExit(f"expected 6 v1 + 6 v2 cache entries, got {len(cache_files)}")
PY
pass "embedding cache reports 6 misses then 6 hits for repeated v1 and 6 misses for v2 (no cross-version reuse)"

# Fail-closed artifact verification: tampered registry hash must fail before
# writing outputs.
"${DET_ENV[@]}" python3 - "$PROJECT/models" "$tmp/bad-models" <<'PY'
import json, pathlib, shutil, sys
src = pathlib.Path(sys.argv[1])
dst = pathlib.Path(sys.argv[2])
shutil.copytree(src, dst)
registry_path = dst / "embedding-models.json"
registry = json.loads(registry_path.read_text(encoding="utf-8"))
for entry in registry["models"]:
    if entry["name"] == "mini-embed-v1":
        entry["weightsSha256"] = "0" * 64
registry_path.write_text(json.dumps(registry, indent=2, sort_keys=True) + "\n", encoding="utf-8")
PY
set +e
"${DET_ENV[@]}" python3 "$SCRIPTS/embed.py" \
  --input "$tmp/chunk-1" --out "$tmp/embed-bad" --model mini-embed-v1 \
  --registry "$tmp/bad-models/embedding-models.json" \
  >"$tmp/embed-bad.out" 2>"$tmp/embed-bad.err"
bad_rc=$?
"${DET_ENV[@]}" python3 "$SCRIPTS/embed.py" \
  --input "$tmp/chunk-1" --out "$tmp/embed-missing" --model mini-embed-missing \
  --registry "$PROJECT/models/embedding-models.json" \
  >"$tmp/embed-missing.out" 2>"$tmp/embed-missing.err"
missing_rc=$?
set -e
[ "$bad_rc" -eq 2 ] || fail "tampered model artifact exit=$bad_rc, want 2"
grep -Fq "model_artifact_mismatch" "$tmp/embed-bad.err" \
  || fail "tampered model artifact did not report model_artifact_mismatch"
[ ! -e "$tmp/embed-bad/docs" ] || fail "tampered model artifact wrote output"
[ "$missing_rc" -eq 2 ] || fail "unknown model exit=$missing_rc, want 2"
grep -Fq "model_not_found" "$tmp/embed-missing.err" \
  || fail "unknown model did not report model_not_found"
pass "model artifacts fail closed on tampered weights and unknown model selection"

# ---------------------------------------------------------------------------
# 9. Sandbox daemon process-backend stage chain: normalize -> chunk -> embed
#    (CPU overlay), dedup cache hit on repeated embed run, and model switch
#    to mini-embed-v2 producing fresh dim-96 outputs at a new pipeline version.
# ---------------------------------------------------------------------------
"${DET_ENV[@]}" python3 - "$EXEC_PROJECT" "$tmp" <<'PY'
import pathlib, sys
project = pathlib.Path(sys.argv[1])
tmp = pathlib.Path(sys.argv[2])
sources = {
    "normalize": project / "projects" / "normalize" / "sandman.yaml",
    "chunk": project / "projects" / "chunk" / "sandman.yaml",
    "embed": project / "ci" / "cpu-overlay" / "sandman.yaml",
}
for name, source in sources.items():
    text = source.read_text(encoding="utf-8")
    if "    placement: cpu\n" not in text:
        raise SystemExit(f"{name}: overlay source missing placement: cpu")
    text = text.replace("    placement: cpu\n", "")
    text = text.replace("/opt/ref/models", str(project / "models"))
    for script in (
        "normalize.py",
        "check_normalize.py",
        "chunk.py",
        "check_chunk.py",
        "embed.py",
        "check_embed.py",
    ):
        text = text.replace("/opt/ref/" + script, str(project / "scripts" / script))
    if "/opt/ref" in text:
        raise SystemExit(f"{name}: unresolved /opt/ref path in overlay")
    (tmp / f"stage-{name}-overlay.yaml").write_text(text, encoding="utf-8")
embed_v2 = (tmp / "stage-embed-overlay.yaml").read_text(encoding="utf-8")
if "EMBED_MODEL: mini-embed-v1" not in embed_v2:
    raise SystemExit("embed overlay missing model v1 selection")
if "    outputBranch: candidate\n" not in embed_v2:
    raise SystemExit("embed overlay missing outputBranch")
embed_v2 = embed_v2.replace(
    "    outputBranch: candidate\n",
    "    outputBranch: candidate\n    reprocess: true\n",
)
(tmp / "stage-embed-v2-overlay.yaml").write_text(
    embed_v2.replace("EMBED_MODEL: mini-embed-v1", "EMBED_MODEL: mini-embed-v2"),
    encoding="utf-8",
)
PY

wait_pipeline_job() {
  local addr="$1" pipeline="$2" out_file="$3"
  local i state=""
  for i in $(seq 1 300); do
    sandman_cli "$addr" job list "$pipeline" --json >"$out_file" 2>/dev/null || true
    state="$(python3 - "$out_file" <<'PY'
import json, pathlib, sys
try:
    jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
except Exception:
    print("")
    raise SystemExit(0)
print(jobs[0]["state"] if jobs else "")
PY
)"
    if [ "$state" = "success" ] || [ "$state" = "failure" ] || [ "$state" = "failed" ] || [ "$state" = "killed" ]; then
      return 0
    fi
    sleep 0.1
  done
  return 1
}

start_daemon stages
addr="$DAEMON_ADDR"

sandman_cli "$addr" apply "$tmp/stage-normalize-overlay.yaml" --json >"$tmp/apply-stage-normalize.json" \
  || fail "sandbox apply of normalize overlay failed"
sandman_cli "$addr" put "$PROJECT/expected/extract/docs" extract@master:docs --no-progress \
  >"$tmp/put-stage-extract.out" || fail "sandbox put extract input failed"
wait_pipeline_job "$addr" normalize "$tmp/stage-normalize-jobs.json" \
  || fail "sandbox normalize job did not settle"
python3 - "$tmp/stage-normalize-jobs.json" <<'PY'
import json, pathlib, sys
jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
job = jobs[0]
if job.get("state") != "success" or job.get("processed") != 6:
    raise SystemExit(f"normalize job wrong: {job!r}")
if (job.get("quality") or {}).get("passed") is not True:
    raise SystemExit(f"normalize quality not passed: {job.get('quality')!r}")
PY
sandman_cli "$addr" get normalize@candidate -o "$tmp/stage-normalize-out" >"$tmp/get-stage-normalize.out" \
  || fail "sandbox get normalize@candidate failed"
diff -r "$tmp/stage-normalize-out" "$EXPECTED/normalize" >/dev/null \
  || fail "sandbox normalize output differs from expected/normalize"

sandman_cli "$addr" apply "$tmp/stage-chunk-overlay.yaml" --json >"$tmp/apply-stage-chunk.json" \
  || fail "sandbox apply of chunk overlay failed"
sandman_cli "$addr" put "$PROJECT/expected/normalize/docs" normalize@master:docs --no-progress \
  >"$tmp/put-stage-normalize.out" || fail "sandbox put normalize input failed"
wait_pipeline_job "$addr" chunk "$tmp/stage-chunk-jobs.json" \
  || fail "sandbox chunk job did not settle"
python3 - "$tmp/stage-chunk-jobs.json" <<'PY'
import json, pathlib, sys
jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
job = jobs[0]
if job.get("state") != "success" or job.get("processed") != 6:
    raise SystemExit(f"chunk job wrong: {job!r}")
if (job.get("quality") or {}).get("passed") is not True:
    raise SystemExit(f"chunk quality not passed: {job.get('quality')!r}")
PY
sandman_cli "$addr" get chunk@candidate -o "$tmp/stage-chunk-out" >"$tmp/get-stage-chunk.out" \
  || fail "sandbox get chunk@candidate failed"
diff -r "$tmp/stage-chunk-out" "$EXPECTED/chunk" >/dev/null \
  || fail "sandbox chunk output differs from expected/chunk"

sandman_cli "$addr" apply "$tmp/stage-embed-overlay.yaml" --json >"$tmp/apply-stage-embed.json" \
  || fail "sandbox apply of embed CPU overlay failed"
sandman_cli "$addr" put "$PROJECT/expected/chunk/docs" chunk@master:docs --no-progress \
  >"$tmp/put-stage-chunk.out" || fail "sandbox put chunk input failed"
wait_pipeline_job "$addr" embed "$tmp/stage-embed-jobs.json" \
  || fail "sandbox embed v1 job did not settle"
python3 - "$tmp/stage-embed-jobs.json" <<'PY'
import json, pathlib, sys
jobs = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))
job = jobs[0]
if job.get("state") != "success" or job.get("processed") != 6:
    raise SystemExit(f"embed v1 job wrong: {job!r}")
if (job.get("quality") or {}).get("passed") is not True:
    raise SystemExit(f"embed v1 quality not passed: {job.get('quality')!r}")
if job.get("version") != 1:
    raise SystemExit(f"embed v1 pipeline version should be 1: {job!r}")
PY
sandman_cli "$addr" get embed@candidate -o "$tmp/stage-embed-v1-out" >"$tmp/get-stage-embed.out" \
  || fail "sandbox get embed@candidate failed"
diff -r "$tmp/stage-embed-v1-out" "$EXPECTED/embed-v1" >/dev/null \
  || fail "sandbox embed v1 output differs from expected/embed-v1"

# Repeated run on unchanged input/pipeline: Sandman dedup skips every datum
# and publishes no new output.
sandman_cli "$addr" job list embed --json >"$tmp/stage-embed-before-rerun.json"
rerun_id="$(sandman_cli "$addr" pipeline run embed)"
rerun_id="$(printf '%s' "$rerun_id" | tr -d '[:space:]')"
[ -n "$rerun_id" ] || fail "pipeline run embed did not return a job id"
python3 - "$addr" "$SANDMAN_BIN" "$rerun_id" "$tmp/stage-embed-rerun.json" <<'PY' || fail "dedup rerun job did not settle"
import json, os, pathlib, subprocess, sys, time
addr, bin_path, job_id, out_path = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
env = {
    k: v for k, v in os.environ.items()
    if not k.startswith("SANDMAN_") and k not in ("SANDMAN_ADDR",)
}
job = None
for _ in range(300):
    proc = subprocess.run(
        [bin_path, "-addr", addr, "job", "list", "embed", "--json"],
        env=env,
        capture_output=True,
        text=True,
    )
    if proc.returncode == 0:
        try:
            jobs = json.loads(proc.stdout)
        except json.JSONDecodeError:
            jobs = []
        for item in jobs:
            if item.get("id") == job_id:
                job = item
                break
        if job and job.get("state") in ("success", "failure", "failed", "killed"):
            break
    time.sleep(0.1)
if not job:
    raise SystemExit(f"rerun job {job_id} not found")
if job.get("state") != "success":
    raise SystemExit(f"dedup rerun job state {job.get('state')}: {job!r}")
if (job.get("processed") or 0) != 0 or job.get("skipped") != 6:
    raise SystemExit(
        "dedup rerun should process 0 and skip 6 datums: "
        + json.dumps({k: job.get(k) for k in ("processed", "skipped", "recovered", "failed", "manual", "version", "reason")}, sort_keys=True)
    )
pathlib.Path(out_path).write_text(json.dumps(job, sort_keys=True), encoding="utf-8")
PY
sandman_cli "$addr" get embed@candidate -o "$tmp/stage-embed-rerun-out" >"$tmp/get-stage-embed-rerun.out" \
  || fail "sandbox get embed@candidate after rerun failed"
diff -r "$tmp/stage-embed-rerun-out" "$EXPECTED/embed-v1" >/dev/null \
  || fail "embed output changed after dedup rerun"

# Model-version switch: update the pipeline to mini-embed-v2. The new
# pipeline version must rerun all datums and publish dim-96 outputs; v1
# cache entries are not reused.
sandman_cli "$addr" apply "$tmp/stage-embed-v2-overlay.yaml" --json >"$tmp/apply-stage-embed-v2.json" \
  || fail "sandbox apply of embed v2 overlay failed"
"${DET_ENV[@]}" python3 - "$addr" "$SANDMAN_BIN" "$rerun_id" "$tmp/stage-embed-v2-jobs.json" <<'PY' || fail "model v2 pipeline job did not settle"
import json, os, pathlib, subprocess, sys, time
addr, bin_path, previous_id, out_path = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
env = {
    k: v for k, v in os.environ.items()
    if not k.startswith("SANDMAN_") and k not in ("SANDMAN_ADDR",)
}
job = None
for _ in range(300):
    proc = subprocess.run(
        [bin_path, "-addr", addr, "job", "list", "embed", "--json"],
        env=env,
        capture_output=True,
        text=True,
    )
    if proc.returncode == 0:
        try:
            jobs = json.loads(proc.stdout)
        except json.JSONDecodeError:
            jobs = []
        candidates = [item for item in jobs if item.get("version") == 2 and item.get("id") != previous_id]
        if candidates:
            job = candidates[0]
        if job and job.get("state") in ("success", "failure", "failed", "killed"):
            break
    time.sleep(0.1)
if not job:
    raise SystemExit("no version-2 embed job was scheduled")
if job.get("state") != "success":
    raise SystemExit(f"embed v2 job state {job.get('state')}: {job!r}")
if job.get("processed") != 6:
    raise SystemExit(f"embed v2 must reprocess all 6 datums (no v1 cache reuse): {job!r}")
if (job.get("quality") or {}).get("passed") is not True:
    raise SystemExit(f"embed v2 quality not passed: {job.get('quality')!r}")
pathlib.Path(out_path).write_text(json.dumps(job, sort_keys=True), encoding="utf-8")
PY
sandman_cli "$addr" get embed@candidate -o "$tmp/stage-embed-v2-out" >"$tmp/get-stage-embed-v2.out" \
  || fail "sandbox get embed@candidate v2 failed"
diff -r "$tmp/stage-embed-v2-out" "$EXPECTED/embed-v2" >/dev/null \
  || fail "sandbox embed v2 output differs from expected/embed-v2"
stop_daemon
pass "sandbox stage chain succeeds, repeated embed run reports skipped=6/processed=0, and model v2 switch publishes dim-96 goldens without v1 reuse"

pass "OK"
