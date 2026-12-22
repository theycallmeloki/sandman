# Document-intelligence reference application operator runbook

Status: Stable — current operator walkthrough for the document-intelligence
reference application; bounded local validation runs on the CPU/process backend
and does not claim live GPU execution.

This runbook is the end-to-end operator walkthrough for the checked-in
document-intelligence reference application under
[`examples/document-intelligence/`](../../examples/document-intelligence/README.md).
It takes an operator from fixture validation and ingestion through
extraction, normalization, chunking, embeddings, search indexing, promotion,
serving, recovery/rollback, monitoring, and cleanup.

It complements the design contract in
[reference-document-intelligence.md](../guides/reference-document-intelligence.md) and
the component/fixture reference in
[document-ingestion-reference.md](../guides/document-ingestion-reference.md). Related
operator contracts are [project-definition.md](../guides/project-definition.md),
[quality-gates.md](../reference/quality-gates.md), [promotion.md](../guides/promotion.md),
[rollback-runbook.md](rollback-runbook.md), [runbook-operations.md](runbook-operations.md),
[runbook-alerts.md](runbook-alerts.md), [worker-draining.md](worker-draining.md),
and [backfill.md](../guides/backfill.md).

Run commands from the repository root unless a step says otherwise.

## 1. Scope, preconditions, and environment

The checked-in bundle is offline and deterministic:

- Required for the bounded validation and local walkthrough: `python3`, a POSIX
  shell, `sha256sum`, `diff`, and with the sandbox daemon checks a Go toolchain
  to build the CLI.
- Required for a live distributed deployment: a running Sandman daemon with
  container execution and workers bearing the exact placement labels used by
  the projects (`cpu`, `gpu` with at least one GPU, `serve`), plus pinned
  images. The committed project uses the placeholder image
  `python:3.12-slim` for local/process demonstration; a production deployment
  must pin immutable image digests and bake `/opt/ref` scripts, fixtures, and
  models into the images.
- No network, Docker, Kubernetes, MinIO, or real GPU is required by the
  bounded validation. The production GPU pipeline is declared and validated
  for placement, but the bounded script does not fabricate GPU execution.

Set the deterministic environment for every local command:

```sh
export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0
export TZ=UTC
export LC_ALL=C.UTF-8
export LANG=C.UTF-8
P=examples/document-intelligence
```

`PYTHONDONTWRITEBYTECODE=1` keeps the checked-out fixture/script tree free of
`__pycache__`. Outputs are canonical UTF-8/LF JSON/text with no timestamps,
random IDs, or host paths, so stage trees can be compared byte-for-byte.

## 2. Verify fixtures, models, and goldens

```sh
(cd "$P/fixtures" && sha256sum -c SHA256SUMS)
(cd "$P/models" && sha256sum -c SHA256SUMS)
(cd "$P" && sha256sum -c expected/SHA256SUMS)
```

All lines must report `OK`. `fixtures/SHA256SUMS` pins every source byte,
OCR catalog, and snapshot manifest; `models/SHA256SUMS` pins the tiny
`mini-embed-v1` (dimension 64) and `mini-embed-v2` (dimension 96) artifacts;
`expected/SHA256SUMS` pins every golden artifact.

Build the CLI and validate every project definition (offline, no daemon):

```sh
CGO_ENABLED=0 go build -trimpath -o /tmp/sandman .
BIN=/tmp/sandman
for f in "$P/sandman.yaml" "$P"/projects/*/sandman.yaml "$P/ci/cpu-overlay/sandman.yaml"; do
  "$BIN" validate "$f"
done
```

Each file must report `ok: ...` and exit 0. The root project declares
`ingest`, `extract`, and `ocr-gpu`; each stage project declares one pipeline
(`normalize`, `chunk`, `embed`, `search-index`, `search-api`) with its own
upstream repositories and quality/quarantine block. `ci/cpu-overlay/sandman.yaml`
is test-only and must not be used as the production embed definition.

Run the complete bounded reference check:

```sh
make test-reference-document-intelligence
```

This builds a fresh temporary CLI binary and runs
[`scripts/document-intelligence-reference-test.sh`](../../scripts/document-intelligence-reference-test.sh).
It checks fixture/golden/model checksums, offline validation, all four ingest
snapshots, deterministic extraction and degraded failure reasons, local
normalize/chunk/embed/index goldens, placement plans, process-backend stage
execution, embedding dedup, model v1→v2 switching, and live search serving
including bad-index rejection and atomic reload. A failure names the failing
stage/check on stderr; there are no retries.

The real-daemon promotion/rollback/quarantine/serving fixture is covered by
the root Go test:

```sh
go test -run '^TestReferenceDocumentIntelligence' -count=1 .
```

## 3. Local deterministic walkthrough (no daemon)

This walkthrough reproduces the golden stage chain directly against the
checked-in fixtures. It uses temporary state outside the repository.

### 3.1 Ingest snapshots

```sh
WORK=$(mktemp -d "${TMPDIR:-/tmp}/sandman-doc-walkthrough.XXXXXX")
for s in raw-1 raw-2 raw-3 degraded; do
  python3 "$P/scripts/ingest.py" \
    --fixtures "$P/fixtures" --snapshot "$s" --out "$WORK/raw-$s" --json \
    > "$WORK/ingest-$s.json"
done
```

`ingest.py` verifies every source against `fixtures/SHA256SUMS` and writes a
full snapshot tree `docs/<documentId>/source.<ext>`, deterministic
`docs/<documentId>/source.json`, and `.sandman/ingest-manifest.json`. The
expected tree digests in `expected/outcomes.json` are:

| Snapshot | Documents | Tree SHA-256 |
| --- | --- | --- |
| `raw-1` | 3 | `46fea2b5a900edd414b7825d5867745f8d136003fcb15f312e07fb4d3d9ccc77` |
| `raw-2` | 6 | `d949d3f25c7fe95ff6715fdb59bf3e113f2234e39d843d79c5174ef96905eb91` |
| `raw-3` | 5 (`scanned-receipt` changed, `digital-invoice` removed) | `b6049d495d972ac0adf99f9fa84225c6575cbbc3ce87698e5d19c75e8285f648` |
| `degraded` | 9 (6 valid + 3 degraded) | `6df2a08ab81a9a8c04093349992eb427dfee6fa93e5668e14c36d8b6e63dd76c` |

A wrong digest or document set is a fixture/ingest regression; do not edit
goldens to match production output. Re-run `ingest.py` and compare the
`treeSha256` field in `ingest-<snapshot>.json` against `expected/outcomes.json`.

### 3.2 Run the valid stage chain

```sh
python3 "$P/scripts/run_local.py" extract \
  --raw "$WORK/raw-raw-2" --out "$WORK/extract" \
  --outcomes "$WORK/extract-outcomes.json"
diff -ru "$WORK/extract" "$P/expected/extract"

python3 "$P/scripts/run_local.py" normalize \
  --input "$WORK/extract" --out "$WORK/normalize"
diff -ru "$WORK/normalize" "$P/expected/normalize"

python3 "$P/scripts/run_local.py" chunk \
  --input "$WORK/normalize" --out "$WORK/chunk"
diff -ru "$WORK/chunk" "$P/expected/chunk"

python3 "$P/scripts/run_local.py" embed \
  --input "$WORK/chunk" --out "$WORK/embed-v1" \
  --model mini-embed-v1 --device cpu
diff -ru "$WORK/embed-v1" "$P/expected/embed-v1"

python3 "$P/scripts/run_local.py" index \
  --input "$WORK/embed-v1" --chunks "$WORK/chunk" --normalized "$WORK/normalize" \
  --out "$WORK/index-v1" \
  --source-embed-commit 1111111111111111 --index-commit 1212121212121212
diff -ru "$WORK/index-v1" "$P/expected/index-v1"
```

Each `diff -ru` must produce no output. `run_local.py` executes one isolated
subprocess per `docs/<documentId>` datum with the same deterministic
environment and input-binding conventions as Sandman, merges successful
datum outputs in sorted order, and leaves no partial output from failed
datums. `extract-outcomes.json` reports six `success` datums for `raw-2`.

Model v2 uses the same chunk/normalize inputs and produces dimension-96
vectors and a new index:

```sh
python3 "$P/scripts/run_local.py" embed \
  --input "$WORK/chunk" --out "$WORK/embed-v2" \
  --model mini-embed-v2 --device cpu
diff -ru "$WORK/embed-v2" "$P/expected/embed-v2"

python3 "$P/scripts/run_local.py" index \
  --input "$WORK/embed-v2" --chunks "$WORK/chunk" --normalized "$WORK/normalize" \
  --out "$WORK/index-v2" \
  --source-embed-commit 3333333333333333 --index-commit 3434343434343434
diff -ru "$WORK/index-v2" "$P/expected/index-v2"
```

### 3.3 Exercise degraded fixtures and quality failure

```sh
python3 "$P/scripts/run_local.py" extract \
  --raw "$WORK/raw-degraded" --out "$WORK/extract-degraded" \
  --outcomes "$WORK/extract-degraded-outcomes.json"
cat "$WORK/extract-degraded-outcomes.json"
```

Expected datum outcomes: `corrupt-truncated` is `failed` with reason
`corrupt_pdf` (exit 2), `encrypted` is `failed` with reason `encrypted_pdf`
(exit 2), and neither leaves a partial output directory.
`low-confidence-scan` extracts successfully but fails the quality contract:

```sh
python3 "$P/scripts/check_extract.py" \
  --root "$WORK/extract-degraded" --input "$WORK/raw-degraded"
```

The command exits 1 with
`low-confidence-scan: mean_confidence_below_min (0.4200 < 0.8500)` and
`FAILED with 1 error(s)`. That is the expected quality-gate failure; in a
daemon deployment it produces a quarantine commit and leaves
`extract@candidate` unchanged.

### 3.4 Serve the golden index directly

Materialize the layout expected by `search_api.py` (`<root>/index/...`) from
the golden v1 index:

```sh
mkdir -p "$WORK/root"
cp -R "$P/expected/index-v1/index" "$WORK/root/index"
PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1]);s.close()')
python3 "$P/scripts/search_api.py" \
  --index-dir "$WORK/root" \
  --registry "$P/models/embedding-models.json" \
  --host 127.0.0.1 --port "$PORT" --reload-interval-ms 30 \
  > "$WORK/search-api.log" 2>&1 &
API_PID=$!
```

Poll `/healthz` (retry briefly after startup), then verify status, a golden
query, document lookup, manifest, metrics, and error paths:

```sh
BASE="http://127.0.0.1:$PORT"
curl -fsS "$BASE/healthz"
curl -fsS "$BASE/v1/status"
curl -fsS --get \
  --data-urlencode 'q=Widget A 2 19.50 Widget B 1 7.25' \
  --data-urlencode 'k=3' --data-urlencode 'minScore=0' \
  "$BASE/v1/search"
curl -fsS "$BASE/v1/documents/digital-invoice"
curl -fsS "$BASE/v1/index/manifest"
curl -fsS "$BASE/metrics"
curl -s -o /dev/null -w '%{http_code}\n' "$BASE/v1/search?q="
curl -s -o /dev/null -w '%{http_code}\n' "$BASE/v1/documents/unknown-doc"
```

Healthy output includes `status: "ok"`, status `state: "ready"`,
`indexCommit: "1212121212121212"`, `model: {"name":"mini-embed-v1",
"revision":"v1","dim":64}`, `documentCount: 6`, `chunkCount: 6`; the golden
top result is `digital-invoice` with score `0.838607` (within
`expected/search/queries.json` tolerance). Invalid query returns HTTP 400
`invalid_query`; unknown document returns HTTP 404 `document_not_found`.

Hot reload and rollback can be exercised by replacing the materialized index
directory atomically (write files to temporary names and rename, manifest
last) with `expected/index-v2/index`. `/v1/status` must switch to
`3434343434343434` / model `mini-embed-v2` revision `v2` without restarting
the process. Replacing it with `expected/index-v1/index` returns to v1. A
malformed/partial manifest is rejected: `/healthz` returns 503 `degraded`
with code `index_invalid` while the last valid index keeps serving. Stop the
process with:

```sh
kill -TERM "$API_PID"
wait "$API_PID" 2>/dev/null || true
rm -rf "$WORK"
```

## 4. Live deployment walkthrough

This section assumes a real control plane with container execution and
workers (or a disposable sandbox for validation). Use `SANDMAN_ADDR` or
`-addr <host:port>`. For a disposable local daemon with the process backend,
remember that the process backend executes only unplaced pipelines; the
bounded test script generates a temporary overlay that removes
`placement: cpu` for its sandbox run and never modifies the committed project
for GPU execution.

### 4.1 Start the control plane and workers

Start the daemon with a state directory (dedicated state per environment),
then register workers with the labels declared by the projects:

```sh
sandman daemon -state /var/lib/sandman -port 4242 -name doc-intel-control

# CPU worker: extract, normalize, chunk, search-index (cpu-doc / cpu-small)
sandman worker -control http://127.0.0.1:4242 -name cpu-worker-1 \
  -label cpu -port 4343 -advertise <cpu-host>:4343

# GPU worker: embed (gpu-embed requests 1 GPU); add as needed for ocr-gpu
sandman worker -control http://127.0.0.1:4242 -name gpu-worker-1 \
  -label gpu -gpu 0 -port 4344 -advertise <gpu-host>:4344

# Serve worker: search-api service (placement serve)
sandman worker -control http://127.0.0.1:4242 -name serve-worker-1 \
  -label serve -port 4345 -advertise <serve-host>:4345
```

Inspect placement before publishing data:

```sh
sandman explain pipeline extract --json
sandman explain pipeline ocr-gpu --json
sandman explain pipeline embed --json
sandman explain pipeline search-api --json
```

`extract` must report placement `cpu`, `cpu-doc` (2 CPU request / 2G
memory request / 4G disk); `ocr-gpu` must report placement `gpu`, `gpu-ocr`
(4 CPU / 8G / 8G / 1 GPU); `embed` must report placement `gpu` with
`gpu: 1`; `search-api` must report placement `serve`, ports 8080/18080.
Without the matching worker, the pipeline stays queued with an
`unavailable worker` explanation and never runs on the control plane's local
fallback.

For a production GPU host, drain/undrain maintenance with
[worker-draining.md](worker-draining.md) rather than deleting worker state.

### 4.2 Apply the projects and publish raw snapshots

Build/package images with `/opt/ref` assets (see
[document-ingestion-reference.md](../guides/document-ingestion-reference.md) and pin
image digests in the project), then apply the project definitions:

```sh
sandman apply "$P/sandman.yaml" --json
sandman apply "$P/projects/normalize/sandman.yaml" --json
sandman apply "$P/projects/chunk/sandman.yaml" --json
sandman apply "$P/projects/embed/sandman.yaml" --json
sandman apply "$P/projects/index/sandman.yaml" --json
sandman apply "$P/projects/serve/sandman.yaml" --json
```

`apply` is transactional and idempotent; re-applying an unchanged definition
is a no-op, and an ambiguous response must be retried with the same
`--idempotency-key`, never by deleting repositories (see
[project-definition.md](../guides/project-definition.md)).

Publish the raw snapshots. For the canonical golden sequence, generate each
snapshot with `ingest.py` as in §3.1, then upload:

```sh
sandman put "$WORK/raw-raw-1/docs" documents-raw@master:docs --no-progress
# ... validate extract@candidate, promote extract@candidate to extract@master ...
sandman put "$WORK/raw-raw-2/docs" documents-raw@master:docs --no-progress
# ... promote each stage in order ...
sandman put "$WORK/raw-raw-3/docs" documents-raw@master:docs --no-progress
```

Each `put` commits a full snapshot; deletes in `raw-3` (for example
`digital-invoice`) propagate to derived stages. `raw-1` has three documents,
`raw-2` six, `raw-3` five. For the ingest spout path, trigger
`ingest` explicitly with `sandman pipeline run ingest` (or its spout
schedule); it produces the `raw-1` fixture snapshot.

### 4.3 Run, inspect, and promote each stage

Publishing input commits triggers subscribed pipelines. You can also trigger
a pipeline explicitly:

```sh
sandman pipeline run extract
sandman job list extract --json
sandman job inspect <job-id> --json
```

For a successful job, verify `state: "success"`, processed/skipped counts,
`outputCommit`, and `quality.passed: true` with `quarantined: false`. The
quality report is available from the API:

```sh
curl -fsS "http://<daemon>:<port>/api/v1/jobs/<job-id>/quality"
```

`extract` has quality check `extract-contract`; `normalize` has
`normalize-contract`; `chunk` has `chunk-contract`; `embed` has
`embed-contract`; `search-index` has `manifest-schema`, `index-contract`, and
`previous-output` (`minRetainedRatio: 0.5`). A failed gate with quarantine
writes `.quarantine/...` to `quarantine@quarantine-out`, settles the job
failure with `quality.quarantined`, does not move `candidate`, and blocks
promotion.

Stage outputs are published to `candidate`; downstream stages consume
upstream `master` (the search service consumes `search-index@production`).
Bootstrap the first accepted `master`/`production` branch at the first
passing candidate revision:

```sh
sandman get extract@candidate -o "$WORK/out-extract"
diff -ru "$WORK/out-extract" "$P/expected/extract"
sandman branch inspect extract candidate
sandman branch create extract master <candidate-commit>
```

Repeat for `normalize`, `chunk`, `embed`, and `search-index` using the golden
trees (`expected/normalize`, `expected/chunk`, `expected/embed-v1`,
`expected/index-v1`). For `search-index`, bootstrap `production` from the
first validated index candidate:

```sh
sandman branch create search-index production <candidate-commit>
```

All subsequent advances use promotion, never direct branch edits. Always
plan and review first, then apply with the reviewed expected head and a
unique idempotency key:

```sh
sandman promote plan extract@candidate --to extract@master \
  --validation-policy require --json
sandman promote apply extract@candidate --to extract@master \
  --expect-head <current-master-head> \
  --idempotency-key extract-<unique-key> --json
```

Use the same pattern in order for `normalize`, `chunk`, `embed`, and finally
`search-index@candidate` -> `search-index@production`:

```sh
sandman promote plan search-index@candidate --to search-index@production \
  --validation-policy require --json
sandman promote apply search-index@candidate --to search-index@production \
  --expect-head <current-production-head> \
  --idempotency-key index-<unique-key> --json
```

Promotion is same-repository branch CAS only. `--validation-policy require`
refuses failed/killed/quarantined producers, missing/mismatched quality
evidence, empty revisions, and stale expected heads; the error reason is
`validation_failed` or `destination_head_changed` and no head moves. Extract
the `expectedDestinationHead` / `resultRevision` from the reviewed plan
rather than guessing. Plans and apply records are inspectable with
`sandman promote inspect <promotion-id>` and
`sandman promote list --destination <repo@branch> --json`. See
[promotion.md](../guides/promotion.md) for audit fields, diff/provenance evidence,
idempotency, and lost-response reconciliation.

### 4.4 Model switch (v1 to v2)

After v1 serving is verified, update the production embed project to
`EMBED_MODEL: mini-embed-v2` with `reprocess: true` (pipeline version
increases so all six datums reprocess and v1 cache entries are not reused),
apply the updated definition, and verify the new candidate:

```sh
# edit projects/embed/sandman.yaml: EMBED_MODEL mini-embed-v2, reprocess: true
sandman apply "$P/projects/embed/sandman.yaml" --json
sandman job list embed --json
sandman job inspect <v2-job-id> --json
```

`embed@candidate` must hold `expected/embed-v2` (dimension 96). A repeated
run on unchanged input/pipeline reports `processed: 0`, `skipped: 6`, and
publishes no new output. The downstream `search-index` rebuilds when
`embed@master` advances; validate the new `expected/index-v2` golden and
promote it to `search-index@production`. The serving API reloads atomically
to `modelVersion: "mini-embed-v2@v2"` and `indexCommit: "3434343434343434"`
on golden fixtures. A v1 index remains intact in history for rollback.

The full historical backfill driver over raw-1→raw-3 is specified in
[reference-document-intelligence.md](../guides/reference-document-intelligence.md#7-historical-backfill)
and [backfill.md](../guides/backfill.md); it is not part of this checked-in slice (see
§8). Re-ingesting the fixture snapshots and rerunning stages with the normal
apply/run flow exercises the same per-snapshot computation.

### 4.5 Serving verification

Materialize the promoted index and verify it (direct local invocation, or the
`search-api` service pipeline on a `serve` worker):

```sh
sandman get search-index@production -o "$WORK/serve-root"
ls "$WORK/serve-root/index"
# index/manifest.json, index/documents.jsonl, index/vectors.jsonl, index/schema.json
```

The committed `projects/serve/sandman.yaml` service runs
`search_api.py` on a `serve` worker with internal port 8080 and external port
18080, watching `search-index@production`. It reloads atomically on
promotion or rollback without a restart. Verify against `BASE` for the
service endpoint (or a direct `search_api.py` process as in §3.4):

```sh
curl -fsS "$BASE/healthz"
curl -fsS "$BASE/v1/status"
curl -fsS "$BASE/v1/index/manifest"
curl -fsS --get --data-urlencode 'q=Quarterly Operations Report Prepared for the regional review' \
  --data-urlencode 'k=3' --data-urlencode 'minScore=0' "$BASE/v1/search"
curl -fsS "$BASE/v1/documents/digital-report"
curl -fsS "$BASE/metrics"
```

Check `/v1/status` matches the promoted commit, model name/revision/dim,
documentCount/chunkCount (6/6 on raw-2), and `indexDigest`. Check golden
queries return ordered document/chunk IDs and scores within `1e-4` of
`expected/search/queries.json`; top-1 document is exact. Invalid queries
return 400 `invalid_query`; unknown document IDs return 404
`document_not_found` with `schemaVersion: 1`; `/metrics` must never contain
query or document text.

### 4.6 Promotion and rollback drill

To test recovery after a v2 promotion:

```sh
sandman branch inspect search-index production
sandman promote rollback search-index@production --dry-run --json
```

Review `expectedDestinationHead` and `resultRevision` (the prior production
head). Apply with explicit pins and a unique key:

```sh
sandman promote rollback search-index@production \
  --expect-head <current-production-head> \
  --expect-plan <reviewed-plan-hash> \
  --downstream none \
  --idempotency-key rollback-<unique-key> --json
```

`--downstream none` is the safe choice for the serving cutover because
rollback restores `search-index@production` and the service reloads the prior
index; downstream mutation policy choices (`none`, `recompute`, `restore`)
and their tradeoffs are in [rollback-runbook.md](rollback-runbook.md).
Verify:

```sh
sandman branch inspect search-index production
sandman promote list --destination search-index@production --json
sandman promote inspect <rollback-promotion-id>
curl -fsS "$BASE/v1/status"   # prior indexCommit/model, state ready
curl -fsS --get --data-urlencode 'q=Widget A 2 19.50 Widget B 1 7.25' \
  --data-urlencode 'k=3' --data-urlencode 'minScore=0' "$BASE/v1/search"
```

Expected: production head equals the prior v1 commit, audit records show
`action: "rollback"`, `status: "completed"`, the prior/restored revisions,
and v1 golden query results are served without restarting `search-api`.
Rollback never rewrites history; v2 commits remain immutable. A second
rollback without a new promotion is refused; to re-promote v2, run a fresh
`promote plan/apply` with a new expected head and idempotency key.

## 5. Monitoring and troubleshooting

### 5.1 Control-plane and job diagnostics

```sh
sandman status
sandman check [--json]
sandman doctor [--json] [--fail-on-critical]
sandman job list [<pipeline>] --json
sandman job inspect <job-id> --json
sandman logs <job-id>            # follow with --follow
sandman explain pipeline <name> --json
sandman explain placement <job-id> --json
sandman explain commit <commit> --json
sandman check --deep [--repo <repo>] [--job <job-id>] --json
```

Health/doctor/check share the same bounded snapshot; an unreachable daemon
is reported unknown/unavailable, never healthy zero. Alert codes,
thresholds, and remediation map to [runbook-alerts.md](runbook-alerts.md);
broad recovery procedures (backup/restore, checkpointed transactions,
orphaned commits, stale heads, GC/retention) are in
[runbook-operations.md](runbook-operations.md).

| Symptom | Check | Action |
| --- | --- | --- |
| Job stays queued, no job runs | `sandman explain pipeline <name> --json`, `sandman explain placement <job-id> --json` | Confirm worker registered with the pipeline's exact placement label (`cpu`, `gpu`, `serve`) and required CPU/memory/GPU. Start/undrain the matching worker; never remove placement or run GPU work on CPU fallback. |
| `extract` job failed with `corrupt_pdf`/`encrypted_pdf` | `sandman job inspect <id> --json`, quality report, `extract` logs | Failed datums leave no partial output. Replace/fix the source fixture or quarantine the input, then rerun; do not bypass `maxFailureRatio: 0` or quality checks. |
| `low-confidence-scan` quality failure / quarantine | `sandman job inspect <id> --json`, `GET /api/v1/jobs/<id>/quality`, `sandman get quarantine@quarantine-out` | Expected: `mean_confidence_below_min`; `.quarantine/...` commit exists, `candidate` unchanged, promotion refused `validation_failed`. Fix the input/threshold/version, rerun, and keep quarantine evidence. |
| Promotion refused with `validation_failed` | `sandman promote plan ... --json`; `sandman promote inspect` | Producer job is failed/quarantined or quality/provenance evidence is missing. Fix and re-run the producing stage; then re-plan. Do not override in production. |
| Promotion refused with `destination_head_changed` | Re-run `promote plan`; compare `expectedDestinationHead` with live head | Re-review the new plan and apply with the current head and a new unique idempotency key; never force-ref branches. |
| Ambiguous apply/promote response (EOF/timeout/5xx) | Retry the same request with the same idempotency key; query `/api/v1/promotions/by-key/<key>` or `sandman promote inspect` | Same key replays the terminal record without a second mutation; a different key is a conflict. Do not delete repositories/promotions to "clear" state. |
| `/healthz` returns 503 `degraded` / code `index_invalid` | `/v1/status`, `/v1/index/manifest`, reload log; compare materialized index with `search-index@production` | A bad/partial index was rejected; the last valid index keeps serving. Fix the published index (promote a valid commit or rollback) and match the expected manifest/hashes; no restart needed. |
| Search returns 400 `invalid_query` / 404 `document_not_found` | Query parameters and document ID | Empty or >1024-char `q`, `k` outside 1..50, `minScore` outside 0..1, or non-numeric values are `invalid_query`; unknown documents are `document_not_found`. These are correct error paths. |
| Model version mismatch / mixed-model index failure | `embed` manifest, `search-index` logs, `expected/outcomes.json` | Re-run embed with one model version; `search_index.py` fails closed with `mixed_model_versions` and writes no partial index. Do not mix v1/v2 documents in one index. |
| Worker killed/drained mid-job | `sandman status`, `sandman explain placement`, worker logs, `sandman host status` | In-flight jobs settle failure/killed per lifecycle; unplaced jobs wait. Restart/undrain worker and replay failed-only or rerun the pipeline; successful datum dedup avoids duplicate work. Use [worker-draining.md](worker-draining.md). |
| Stale open commits / interrupted transactions after daemon crash | `sandman check --json`, `sandman commit inspect <id>`, `sandman transaction list` | Startup recovery reconciles; preserve journals and authoritative state. Use documented finish/recovery workflow in [runbook-operations.md](runbook-operations.md); do not delete state or edit refs. |
| Disk/inode pressure during staging or jobs | `sandman doctor --json`, `sandman job prune --dry-run`, `df -h`/`df -i` | Free space/inodes, prune only terminal scratch via supported commands, take/verify backup; keep commits, quality evidence, quarantine, and promotion audits ([storage-retention.md](storage-retention.md)). |

### 5.2 Service metrics

`/metrics` returns `schemaVersion: 1` bounded JSON counters: request/error
totals by route/code, loaded index generation and load errors, and search
latency buckets. It must never expose query strings or document content.
Use `/v1/status` for loaded commit/model/count/digest/state and `/healthz`
for liveness (200 `ok`, 503 `degraded`), plus the daemon `/api/v1/health`,
`/api/v1/metrics`, and `sandman doctor` for control-plane health.

## 6. Backup and recovery

Before maintenance or destructive changes, take and verify a control-plane
backup (see [backup.md](backup.md) and [runbook-operations.md](runbook-operations.md)):

```sh
sandman backup /var/backups/sandman-$(date +%Y%m%d-%H%M%S).tar.gz
sandman backup verify /var/backups/sandman-YYYYMMDD-HHMMSS.tar.gz
```

Recovery building blocks:

- **Serving failure:** verify `/healthz` and `/v1/status`; if the index is
  invalid, rollback `search-index@production` to the previous completed
  promotion or promote the last known-good candidate. The service reloads
  without restart. The current valid index continues serving during a bad
  reload; a restart with no valid index reports 503 degraded.
- **Bad stage output:** do not promote it; inspect quality/quarantine, fix the
  input/project, rerun the stage, and verify golden digests with
  `sandman get <repo>@candidate -o <dir>` and `diff -ru`. Promotion refuses
  ineligible producers, so production keeps serving the prior revision.
- **Promoted regression:** use `sandman promote rollback search-index@production`
  (review the dry-run and choose downstream policy) and verify v1 serving and
  the audit chain as in §4.6. For stage `master` branches, rollback/fix the
  stage, reprocess, and promote forward rather than hand-editing branches.
- **Daemon restart / crash:** restart with the same state directory; startup
  recovery settles interrupted work and reconciles promotions/deliveries.
  Inspect with `sandman check`, `sandman status`, `sandman explain commit`,
  and rerun/replay affected pipelines. Preserve commit, quality, quarantine,
  promotion, and delivery evidence.

## 7. Limits and non-goals

- **Fixture OCR stub:** `extract.py` decodes minimal test PDFs and looks up
  scanned/image fixture text, boxes, rotation, and confidence in
  `fixtures/ocr-catalog.json` by source SHA-256. It is not production OCR and
  makes no accuracy/orientation/calibration claims.
- **Minimal PDF parser:** supports the simple fixture PDFs; not arbitrary
  fonts/CMaps/object streams/encryption. Rejects corrupt/encrypted inputs
  deterministically without password guessing.
- **Placeholder images:** committed projects use `python:3.12-slim`; no
  container images are built/pushed by this slice. Real deployment must pin
  image digests and include `/opt/ref` scripts, fixtures, and models.
- **Embedding oracle:** `mini-embed` v1/v2 are tiny deterministic pinned
  models for reproducibility (not semantic quality). The committed `embed`
  project declares GPU placement with `requests.gpu: 1`; the bounded script
  validates the declaration/placement plan and uses `ci/cpu-overlay/sandman.yaml`
  only as a test overlay—no CUDA execution or cross-device tolerance claim.
- **Process backend:** the daemon's `-runner process` executes only unplaced
  pipelines and does not enforce container resource requests or placement
  labels. It is for sandbox tests; production uses workers with container
  execution and real labels. The bounded script uses a temporary overlay for
  its process-backend extract/stage runs and never claims GPU execution.
- **Checked-in slice:** ingestion, deterministic stages, quality/quarantine,
  promotion/rollback, and search serving are implemented and tested here.
  S3/MinIO connector lanes, external OCR/model services, real GPU kernel
  execution, multi-tenant authz, approximate vector databases, streaming
  ingestion, and the full historical backfill driver remain in the broader
  design in [reference-document-intelligence.md](../guides/reference-document-intelligence.md)
  and are not claimed by these fixtures. `search_api.py` is an in-memory exact
  cosine reference service, not a production vector database.
- **No network at runtime:** transforms, checks, and bounded tests are
  offline; MinIO/GPU/Docker lanes require explicit infrastructure and are
  outside the default bounded run.

## 8. Cleanup

- **Local walkthrough:** stop the direct `search_api.py` process
  (`kill -TERM "$API_PID"; wait "$API_PID" 2>/dev/null || true`), then remove
  only your temporary work directory (`rm -rf "$WORK"`). `make
  test-reference-document-intelligence` and the test script clean their own
  `mktemp` state and temporary CLI binary on exit. Confirm no `__pycache__`
  was left (`find examples/document-intelligence -name __pycache__`).
- **Disposable sandbox daemon:** stop services/workers and the daemon
  gracefully (use `sandman host drain` before maintenance); or for a
  throwaway sandbox only, `sandman reset --yes` destroys repositories,
  pipelines, jobs, secrets, tags, spout markers, and triggers. Never use
  `reset --yes` on a data-bearing control plane; rollback, retention, and
  backup remain authoritative.
- **Production state:** do not delete commits, quality/quarantine evidence,
  promotion audit records, or delivery/transaction journals to clean up.
  Remove only terminal job scratch with `sandman job prune --dry-run` then
  `sandman job prune [--older-than <duration>]`; retain backups, quarantine
  commits for failed-gate audits, and promotion records per
  [storage-retention.md](storage-retention.md). Containers/workers from a
  test run are cleaned by the test/driver; if run manually, stop workers and
  daemon with normal shutdown signals and verify
  `sandman status` before removing their temporary state directory.
