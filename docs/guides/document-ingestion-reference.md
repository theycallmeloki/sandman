# Document ingestion, OCR/extraction reference (CPU/GPU placement)

Status: Stable — current deterministic document-ingestion reference components
and CPU/GPU placement declarations; OCR is a fixture decoder stub and actual
GPU execution is not claimed by the reference test.

This page documents the deterministic document-intelligence reference
components for PDF/image ingestion and extraction,
normalization, chunking, and CPU-reference/GPU-placed embeddings with model
versions, and search indexing, quality/quarantine,
promotion/rollback, and live search serving, aligned
with the broader contract in
[reference-document-intelligence.md](reference-document-intelligence.md) and
the project schema in [project-definition.md](project-definition.md).

All new assets live under `examples/document-intelligence/` plus the bounded
test script `scripts/document-intelligence-reference-test.sh`. The
end-to-end operator walkthrough (ingestion through serving, promotion/
rollback, monitoring, limits, and cleanup) is
[reference-document-intelligence-runbook.md](../operations/reference-document-intelligence-runbook.md);
the checked-in asset overview is
[`examples/document-intelligence/README.md`](../../examples/document-intelligence/README.md).
The reference
is offline: it needs no Docker, network, Kubernetes, external OCR service, or
real GPU. The committed OCR path is an explicit **fixture decoder stub**, not
a production OCR engine; the tiny `mini-embed` models are deterministic
reference oracles, not production embedding-quality claims (see
[Limitations](#limitations)).

## Architecture and data flow

```text
fixtures/corpus + fixtures/degraded + fixtures/updates
    |  scripts/ingest.py (full-snapshot raw tree, SHA256SUMS verified)
    v
documents-raw@master: docs/<documentId>/source.<ext> + source.json
    |-- CPU extract    (placement cpu, resources cpu-doc) --> extract@candidate
    |-- GPU ocr-gpu    (placement gpu, resources gpu-ocr) --> ocr-gpu@candidate
    |-- CPU ingest spout (placement cpu, resources cpu-small) --> ingest@candidate
    `-- quality failure --> quarantine@quarantine/out(.quarantine/...)
```

- `examples/document-intelligence/sandman.yaml` is the declarative project
  `document-intelligence-reference`. It declares `documents-raw` and
  `quarantine` repositories, one `/docs/*` input datum per document, and
  explicit CPU/GPU resource profiles and placement labels.
- One input datum is `docs/<documentId>/`; the transform reads the input
  directory from `$documents` (default `/sandman/in/documents`) and writes
  deterministic UTF-8/LF output under `$OUT` (default `/sandman/out`),
  preserving `docs/<documentId>/...`.
- `scripts/ingest.py` is the deterministic filesystem importer. It verifies
  every source against `fixtures/SHA256SUMS`, writes
  `docs/<id>/source.<ext>`, deterministic `source.json`, and
  `.sandman/ingest-manifest.json` for full snapshots `raw-1`, `raw-2`,
  `raw-3`, and `degraded`. Output trees are byte-identical across runs.
- `scripts/extract.py` extracts the minimal text layer from the fixture PDFs,
  rejects truncated/encrypted PDFs with stable stderr lines
  (`ERROR reason=corrupt_pdf document=<id>` /
  `ERROR reason=encrypted_pdf document=<id>`), and for image/scanned fixtures
  looks up the expected text and metadata in
  `fixtures/ocr-catalog.json` keyed by source SHA-256. It writes:
  - `docs/<id>/extract.json` (document/pages metadata, text and hashes),
  - `docs/<id>/pages/<NNNN>.txt` (canonical raw page text),
  - `docs/<id>/elements.jsonl` (ordered line boxes and optional confidence),
  - `docs/<id>/extract.summary.json` (counts, mean confidence, blank ratio).
- `scripts/check_extract.py` implements the deterministic
  `extract-contract` quality check: schema shape, page order/files/hashes,
  source-hash agreement, element bounds, and OCR confidence/blank thresholds
  (`min-mean-confidence` 0.85, `max-blank-ratio` 0.5).
- `scripts/run_local.py extract` is a project-local runner that mirrors
  Sandman datum execution (one isolated process per `docs/<id>` datum,
  sorted merge of successful outputs, no partial output from failed datums,
  deterministic `PYTHONHASHSEED=0`, `TZ=UTC`, `LC_ALL=C.UTF-8`).

### Pipeline specs and placement intent

| Pipeline | Kind | Placement label | Resources (requests / limits) | Image | Input → output | Role |
|---|---|---|---|---|---|---|
| `ingest` | spout | `cpu` | `cpu-small`: 1 CPU, 1G mem, 2G disk / 2 CPU, 2G mem | `doc-tools` | none → `ingest@candidate` | CPU deterministic fixture snapshot producer (`raw-1`). |
| `extract` | transform | `cpu` | `cpu-doc`: 2 CPU, 2G mem, 4G disk / 4 CPU, 8G mem | `doc-tools` | `documents-raw@master:/docs/*` → `extract@candidate` | CPU PDF/image ingestion extraction; writes `docs/<id>/...`; quality gate `extract-contract`, `minFiles: 1`, `minDatums: 1`, `maxFailureRatio: 0`, quarantine on failure. |
| `ocr-gpu` | transform | `gpu` | `gpu-ocr`: 4 CPU, 8G mem, 8G disk, **1 GPU** / 8 CPU, 16G mem | `doc-tools-gpu` | `documents-raw@master:/docs/*` → `ocr-gpu@candidate` | GPU-placed OCR/extraction pipeline using the deterministic fixture stub; requires `placement: gpu` and a worker with `-label gpu` and ≥1 GPU (`-gpu`). Same output contract and quality gate as `extract`. |

`placement` is the schema-supported placement label; pipeline labels are not
a separate schema field. GPU capacity is declared through
`resources.requests.gpu: 1`. The GPU pipeline's command/quality declaration is
real and placeable on a GPU worker; running it on a worker with a real GPU is
described below. The reference test never reports GPU execution as performed:
without a GPU worker, `sandman explain pipeline ocr-gpu` reports the
unplaceable reason `no execution host bearing placement label "gpu" with 1
free GPUs`.

## Fixtures

`fixtures/SHA256SUMS` pins every fixture byte (including the OCR catalog and
snapshot manifests).

| Fixture path | Document ID / use | SHA-256 | Expected behavior |
|---|---|---|---|
| `corpus/digital-report.pdf` | `digital-report` | `bcbb35733e58401192f847207dc35eb0ebb04cda9a8cad08f546dbef4088f35f` | 2-page text-layer PDF; `kind: digital_pdf`, both pages `method: pdf_text`, reading order, no OCR confidence. |
| `corpus/digital-invoice.pdf` | `digital-invoice` | `4b0b99866254dd110bfd196984691493b1da781af87f50fd4d14a041410cb48f` | 1-page text-layer PDF with ordered table lines and `TOTAL 26.75`. |
| `corpus/unicode-notice.pdf` | `unicode-notice` | `fb1ff4ce0c267a8be6712716021aa560ec189a8dd3033a5ecc884457307156ed` | 1-page text-layer PDF retaining decomposed accents and non-ASCII code points (`Cafe\u0301`, `re\u0301sume\u0301`, `\u03a9`, `\u00b5`, `\u2014`, curly quotes) pre-normalization. |
| `corpus/scanned-letter.pdf` | `scanned-letter` | `c0ad6d2ad178089b08de43f483501f4ab16988b4e3c8322689226b02159658f1` | 2-page image-only PDF; `kind: scanned_pdf`, two `ocr` pages decoded from the fixture catalog in page order. |
| `corpus/scanned-receipt.png` | `scanned-receipt` | `52f7b666cf38ca284fbc67373c1701a80a79fc3fd73151f1ef7b2364a871c380` | 1-page PNG; `kind: image`, `method: ocr`, receipt lines including `TOTAL 7.75`, mean confidence 0.976. |
| `corpus/rotated-ticket.png` | `rotated-ticket` | `0ebe3818558822ead85459bb3dc93caaba3ea14387a3ec1744702dc871daedb0` | 1-page PNG with fixture catalog rotation `90` corrected; upright text (`BOARDING PASS`, `SEAT 14A`, `GATE B7`). |
| `updates/scanned-receipt.png` | `raw-3` changed object | `16b05031e0d052fd78b7bc2fb1b25e64936476666496841025af02ae1c2c101f` | Changed receipt bytes for the `raw-3` snapshot (`TOTAL 9.25`). |
| `degraded/corrupt-truncated.pdf` | `corrupt-truncated` | `857537fa9d615a1b3055980e28f0b1b6a08f3fb6fd0408778744fec2bbb824d3` | Truncated PDF; datum fails deterministically with `corrupt_pdf`, exit 2, no partial output. |
| `degraded/encrypted.pdf` | `encrypted` | `fd622c51baad3da428db4ee2e55c5d476b4cc5d0a0164ab3d9000aed3fa4ef6e` | PDF trailer carrying `/Encrypt`; fails deterministically with `encrypted_pdf`, no password guessing, no partial output. |
| `degraded/low-confidence-scan.png` | `low-confidence-scan` | `afca6ae8b1515b4711a08bdb504534fa98c21713c2e38bf61af64e35c2815d12` | 1-page PNG extraction succeeds but mean confidence 0.42 fails `extract-contract` (`mean_confidence_below_min`), so the quality gate fails/quarantines rather than publishing. |
| `ocr-catalog.json` | fixture decoder table | `eefa68ab75f63762d45d624828a9d492bc7c73acc018b1b12ef38589b320fc2f` | Deterministic `fixture-ocr-stub-v1` table keyed by source SHA-256. Not a production OCR engine. |
| `ingest-sequence/raw-1.json` | snapshot manifest | pinned in SHA256SUMS | 3 documents: `digital-invoice`, `digital-report`, `scanned-receipt`. |
| `ingest-sequence/raw-2.json` | snapshot manifest | pinned in SHA256SUMS | Adds `scanned-letter`, `rotated-ticket`, `unicode-notice` (6 documents). |
| `ingest-sequence/raw-3.json` | snapshot manifest | pinned in SHA256SUMS | Updates `scanned-receipt`, removes `digital-invoice` (5 documents). |
| `ingest-sequence/degraded.json` | snapshot manifest | pinned in SHA256SUMS | Six valid documents plus the three degraded fixtures (9 documents). |

`scripts/make_fixtures.py` regenerates all fixture bytes and `SHA256SUMS`
deterministically with only the Python standard library (no timestamps or
randomness).

## Expected outputs and checksums

Committed goldens live under `examples/document-intelligence/expected/`:

- `expected/extract/docs/<documentId>/...` — exact extraction output tree for
  the six valid `raw-2` documents.
- `expected/outcomes.json` — machine-checkable summary:
  - extract snapshot `raw-2`, datum outcomes, and output tree SHA-256
    `c7c306a606b7b092ec3407bdbcd68670e7c5aff6dd1bfb3aafd08f6ad5db9c73`;
  - degraded datum outcomes and expected quality failure
    (`low-confidence-scan`, `mean_confidence_below_min`);
  - ingest tree digests and source hashes for `raw-1`, `raw-2`, `raw-3`,
    and `degraded`:
    - `raw-1`: `46fea2b5a900edd414b7825d5867745f8d136003fcb15f312e07fb4d3d9ccc77`
    - `raw-2`: `d949d3f25c7fe95ff6715fdb59bf3e113f2234e39d843d79c5174ef96905eb91`
    - `raw-3`: `b6049d495d972ac0adf99f9fa84225c6575cbbc3ce87698e5d19c75e8285f648`
    - `degraded`: `6df2a08ab81a9a8c04093349992eb427dfee6fa93e5668e14c36d8b6e63dd76c`
  - placement intent metadata for `extract` (cpu) and `ocr-gpu` (gpu, 1 GPU).
- `expected/SHA256SUMS` — SHA-256 of every expected artifact; verified by the
  test script.

Tree digest definition (used for ingest and extraction goldens): SHA-256 over
the concatenation of sorted lines
`<relative_path>\t<byte_size>\t<file_sha256>\n` for every file in the tree.
No output includes wall-clock timestamps, random values, or host paths.

`scripts/check_extract.py` validates the contract for valid outputs and
fails the degraded output tree with:

```text
check_extract: low-confidence-scan: mean_confidence_below_min (0.4200 < 0.8500)
check_extract: FAILED with 1 error(s)
```

## Running the reference test

```sh
# builds a fresh CLI binary from this checkout, then runs the workflow
make test-reference-document-intelligence

# or run the shell script directly against an existing binary:
export PATH="$HOME/.local/bin:$PATH"
bash scripts/document-intelligence-reference-test.sh
```

Environment: `SANDMAN_BIN` may point at a specific CLI binary; otherwise
`sandman` is resolved from `PATH` (falling back to `./sandman` or
`$HOME/.local/bin/sandman`). `SANDMAN_ADDR`, `SANDMAN_AUTH_*`, and
`SANDMAN_STATE` from the caller are stripped for sandbox commands. The Make
target builds into a temporary directory and passes `SANDMAN_BIN`, so a
system-installed binary cannot mask the checkout. Python 3 is required; a
missing runtime or CLI fails with a named diagnostic.

The script performs bounded, real checks:

1. `sha256sum -c` for `fixtures/SHA256SUMS` and `expected/SHA256SUMS`.
2. `sandman validate` (human and `--json`) on the committed project, plus
   static assertions for the declared pipeline/resource/placement names.
3. Deterministic ingestion of `raw-1`, `raw-2`, `raw-3`, and `degraded`;
   compares tree digests, document sets, and source hashes against
   `expected/outcomes.json`; repeats `raw-2` and asserts byte-identical trees.
4. Two project-local extraction runs over `raw-2`, byte-identical to each
   other and to `expected/extract`; compares datum outcomes and tree digest;
   runs `check_extract.py` successfully.
5. Degraded fixtures: asserts `corrupt-truncated`/`encrypted` fail with
   `corrupt_pdf`/`encrypted_pdf` and no partial output; asserts
   `low-confidence-scan` extracts but fails the quality contract.
6. Starts an isolated sandbox daemon (`-bind 127.0.0.1 -no-mdns -runner
   process`, free port, temp state), applies the **committed** project with
   no workers, puts `raw-2`, and asserts `explain pipeline` reports the
   declared CPU placement/resources (`cpu`, 2 CPU request, 2G memory) and GPU
   placement/resources (`gpu`, 4 CPU, 8G memory, 1 GPU) as unplaceable, with
   no GPU job success.
7. Starts another isolated sandbox daemon with a **test-only temp overlay**
   generated from the committed project: only `placement: cpu` is removed
   (the daemon's local process backend executes only unplaced work) and
   `/opt/ref/...` paths are rewritten to the checked-out scripts/fixtures;
   GPU placement stays declared and unplaced. It applies the overlay, puts
   `raw-2`, waits for the CPU `extract` job to succeed with quality `passed`
   and 6 processed datums, fetches `extract@candidate`, and asserts the
   published tree equals `expected/extract` byte-for-byte.
8. Validates the normalize/chunk/embed/CPU-overlay projects, runs local
   normalize/chunk/embed transforms byte-identically against goldens,
   checks contracts and a synthetic overlap case, verifies the embedding
   cache and model v1/v2 switch, and runs the sandbox daemon stage chain
   (including dedup skip counts and the v1→v2 pipeline update).
9. Validates the index/serve projects, runs local `search-index` v1/v2
   byte-identically against `expected/index-v1`/`expected/index-v2` with
   `check_index.py`, asserts mixed model versions fail closed with no
   partial output, and runs the live `search-api` service directly over
   golden queries, documents/status/manifest/metrics routes, 400/404 error
   paths, atomic bad-index rejection, and v1→v2 reload.

The full daemon promotion/rollback/serving fixture lives in the root Go
tests (`go test -run '^TestReferenceDocumentIntelligence' -count=1 .`), as
described in the search-index and serving section above.

All daemon state, logs, and temporary trees are under a `mktemp` directory
outside the repository and cleaned up by an `EXIT` trap.

### Continuous CI

`.github/workflows/reference-document-intelligence.yml` runs
`make test-reference-document-intelligence` on every push to `main`, every
pull request, and manual `workflow_dispatch`. It pins Go from `go.mod` and
Python 3.12, sets `PYTHONHASHSEED=0`, `TZ=UTC`, and `LC_ALL=C.UTF-8`, bounds
the job/step with timeouts, and never retries or uses `continue-on-error`.
Every step above is a required assertion: a fixture or golden digest mismatch,
non-deterministic output, quality-contract failure, placement mismatch, or
search-serving mismatch fails the workflow, and the workflow log is uploaded
as a failure artifact.

The same target is part of `make release-qualify` and
`scripts/release-check.sh`. The root Go fixture
`go test -run '^TestReferenceDocumentIntelligence' -count=1 .` (promotion,
rollback, quarantine, and search-api reload/serving) is already run by the Go
workflow's root test step. The CI workflow runs the deterministic CPU/oracle
lane and validates the GPU placement/resource declaration and unplaceable plan
without fabricating GPU execution (see [Limitations](#limitations)).

### Limit of the process-backend execution

Docker/container execution was not used by the test. The daemon's
`-runner process` backend intentionally executes only unplaced pipelines and
does not enforce resource requests or placement labels. Therefore the
committed `sandman.yaml` is validated and its placement plan is checked with
a no-worker sandbox daemon, while actual process-backend execution uses the
documented temp overlay that removes `placement: cpu`. The GPU pipeline is
never executed by the test because no GPU worker exists; the test only
asserts the GPU placement/resource/plan declaration.

## Running on real CPU/GPU placement

For a real distributed deployment (on a host with Docker/container runtime
and a GPU host with NVIDIA runtime):

1. Build/package both images and pin their digests in the project instead of
   the placeholder `python:3.12-slim` reference. Bake into the image:
   - `scripts/extract.py`, `scripts/ingest.py`, `scripts/check_extract.py`
     at `/opt/ref/`,
   - `fixtures/ocr-catalog.json` and the fixture tree at
     `/opt/ref/fixtures/`,
   - a real production OCR/extraction backend for real documents (see
     below).
2. Start workers with the exact labels required by the project:
   ```sh
   sandman worker -control http://<daemon>:<port> -name cpu-worker-1 \
     -label cpu -port 4343 -advertise <host>:4343
   sandman worker -control http://<daemon>:<port> -name gpu-worker-1 \
     -label gpu -gpu 0 -port 4344 -advertise <host>:4344
   ```
3. Apply and trigger the project:
   ```sh
   sandman apply examples/document-intelligence/sandman.yaml --json
   sandman put <raw-snapshot>/docs documents-raw@master:docs
   sandman explain pipeline extract --json
   sandman explain pipeline ocr-gpu --json
   sandman explain placement <job-id> --json
   ```
   `extract` places on the `cpu` worker (`cpu-doc`: 2 CPU/2G/4G request);
   `ocr-gpu` places on the `gpu` worker with one free GPU (`gpu-ocr`: 4
   CPU/8G/8G + 1 GPU request). The `ingest` spout runs on CPU via
   `sandman pipeline run ingest --wait` or its spout schedule.
4. Fetch outputs with `sandman get extract@candidate -o out/` or
   `sandman get ocr-gpu@candidate -o out/` and run
   `python3 /opt/ref/check_extract.py --root out --input <raw-snapshot>` as
   a deployment-side sanity check (the pipeline's quality block runs the same
   contract automatically).

## Normalization, chunking, and embeddings

The reference stages continue the data flow after extraction:

```text
extract@master:/docs/*
    |  scripts/normalize.py (normalize-v1, CPU) --> normalize@candidate
    |  scripts/chunk.py (chunker-v1, CPU)       --> chunk@candidate
    |  scripts/embed.py (mini-embed, GPU)       --> embed@candidate
    `-- quality failures --> quarantine@quarantine/out(.quarantine/...)
```

Stage projects live under `projects/normalize/sandman.yaml`,
`projects/chunk/sandman.yaml`, and `projects/embed/sandman.yaml`. Each is a
separate declarative project because a pipeline's output repository is named
after the pipeline and must not collide with a declared upstream repository.
The production embed project declares `placement: gpu`, resources `gpu-embed`
(`requests.gpu: 1`, 4 CPU/8G/8G; limits 8 CPU/16G), `EMBED_MODEL:
mini-embed-v1`, and `EMBED_DEVICE: gpu`. `ci/cpu-overlay/sandman.yaml` is the
test-only CPU CI overlay using the same scripts/model artifacts/quality
contract with `placement: cpu` and no GPU request; production never falls
back to CPU.

- **Normalize** (`scripts/normalize.py`, `normalize-v1`): reads
  `extract.json` + `pages/<NNNN>.txt` from `$extractions`, applies Unicode NFC,
  ligature/quote/dash mapping, soft-hyphen removal, line-break hyphenation
  joining, LF normalization, control-character removal, horizontal whitespace
  collapse/trim, and blank-line collapse; joins pages with `\n\n` and retains
  `pageOffsets`. Writes `normalized.json`, `text.txt`, and
  `normalize.diff.json`. `scripts/check_normalize.py` validates the
  `normalize-contract` (NFC, LF, no residues/control chars, offsets/slices,
  text hash, non-empty valid documents).
- **Chunk** (`scripts/chunk.py`, `chunker-v1`): reads `normalized.json` +
  `text.txt` from `$normalized` and splits on a deterministic Unicode
  words/numbers/punctuation token regex into overlapping chunks (`CHUNK_TOKENS`
  500, `CHUNK_OVERLAP` 50, `CHUNK_MIN_TOKENS` 20), preserving exact
  character offsets, deterministic `chunkId`s, per-chunk content hashes, and
  `chunks.manifest.json`. `scripts/check_chunk.py` validates the
  `chunk-contract` (ordinals, IDs/hashes, token limits, exact overlap,
  coverage, tail merge, unique IDs).
- **Embed** (`scripts/embed.py`, `embed-v1`): reads `chunks.jsonl` from
  `$chunks`, verifies the selected model's pinned artifact SHA-256 values
  fail-closed, tokenizes with the pinned tokenizer/preprocessing version,
  runs deterministic fixed-layout inference, L2-normalizes (zero stays zero),
  and quantizes to 6 decimals (round-half-even). Writes `embeddings.jsonl`
  with model metadata, `vector` (dim 64 for `mini-embed-v1`, dim 96 for
  `mini-embed-v2`), `vectorSha256`, and `norm`, plus
  `embeddings.manifest.json` (`cacheKeyVersion: "embed-v1"`).
  `scripts/check_embed.py` validates the `embed-contract` (uniform model
  metadata, dimensions, finiteness, normalized norms, hashes, unique chunk
  IDs). Model registry and pinned artifacts live under `models/` with
  `models/SHA256SUMS`; `scripts/make_models.py` reproduces them
  deterministically.
- **Caching and model switch**: the optional embedding cache key includes
  `(model.name, model.revision, weightsSha256, tokenizerSha256,
  preprocessingVersion, chunkerVersion, chunkId)`. Tests assert 6 misses then
  6 hits for a repeated v1 run, 6 misses for v2 in the same cache directory,
  and distinct v1/v2 model metadata, dimensions, and vector hashes. Through
  the sandbox daemon, a repeated run reports `skipped: 6`, `processed: 0` and
  leaves the published tree unchanged; switching the pipeline to
  `EMBED_MODEL: mini-embed-v2` with `reprocess: true` bumps the pipeline
  version, reprocesses all six datums, and publishes the dim-96 golden tree.
- **Goldens and checks**: expected outputs live in `expected/normalize/`,
  `expected/chunk/`, `expected/embed-v1/`, and `expected/embed-v2/`;
  `expected/outcomes.json` records outcomes, chunk counts, model metadata,
  tree digests, and placement intent; `expected/SHA256SUMS` pins every
  expected artifact. The bounded test script validates project definitions,
  local deterministic reruns byte-for-byte, quality checks, a synthetic
  1100-token overlap/coverage case, cache hits/namespace isolation,
  artifact-tamper failure, GPU placement explains, dedup skip counts, and the
  v1→v2 pipeline switch.

## Search index, quality/quarantine, promotion/rollback, and serving

The reference stages continue after embeddings with a deterministic index
build and a long-lived search HTTP service:

```text
embed@master:/docs + chunk@master:/docs + normalize@master:/docs
    |  scripts/search_index.py (reference-index-v1, CPU) --> search-index@candidate
    |  quality: manifest-schema + index-contract + previous-output
    `-- quality failure --> quarantine@quarantine-out(.quarantine/index/...)
                                                              |
                  promotion CAS / rollback (audit manifest) --+--> search-index@production
                                                                       |
                                                     scripts/search_api.py (service, HTTP)
```

Stage project `projects/index/sandman.yaml` (`docs-index`, pipeline
`search-index`, placement `cpu`, resources `cpu-small`, output branch
`candidate`, `jobTimeout: 30m`) cross-joins the dataset-wide `/docs` inputs
of `embed`, `chunk`, and `normalize` (each stage repository contains only its
own output files, so the index stage joins the three upstream snapshots as
named sides `embeddings`, `chunks`, and `normalized`). It writes
`index/manifest.json` (`schemaVersion: 1`, `indexFormat: "reference-index-v1"`,
model name/revision/dim/preprocessingVersion/weightsSha256/tokenizerSha256,
counts, `documentsSha256`, `vectorsSha256`, `indexDigest`, `sourceEmbedCommit`
from `embeddings_COMMIT`, `indexCommit` from `OUTPUT_COMMIT`,
`builderVersion: "search-index-v1"`), sorted `index/documents.jsonl`
(documentId, ordinal, chunkId, text, startOffset, endOffset, sourcePath,
contentSha256), sorted `index/vectors.jsonl` (chunkId, documentId, ordinal,
vector, norm), and `index/schema.json` (manifest JSON Schema for the built-in
schema check). `sourcePath` is the canonical document path
`docs/<documentId>`; `indexDigest` is the SHA-256 tree digest over sorted
`(documents.jsonl, vectors.jsonl)` name/size/hash lines. Missing or corrupt
inputs, document-set mismatches, duplicate chunk IDs, count/ordinal
mismatches, non-finite vectors, and mixed model versions across documents
fail closed (exit 2 with `ERROR reason=... document=...`) without writing a
partial index.

Quality block: `minFiles: 1`, `minDatums: 1`, `maxFailureRatio: 0`,
`requiredPaths` for all four index files, built-in `manifest-schema` (`schema`
with `schemaPath: "index/schema.json"`, `pattern: "index/manifest.json"`),
custom command `index-contract` (`scripts/check_index.py --root .`), and
built-in `previous-output` (`minRetainedRatio: 0.5`). `check_index.py`
verifies manifest/schema/counts/hashes, sorted order and unique IDs, finite
L2-normalized 6-decimal vectors, matching norms, chunk text content hashes,
and (with optional `--input`, `--chunks`, `--normalized`) that every input
document/chunk/model matches the index. Quarantine is enabled with
`onFailure: quarantine`, repository `quarantine`, branch `quarantine/out`
(store branch `quarantine-out`), and path prefix `.quarantine`; a failed gate
writes the rejected output under `.quarantine/index/...`, never moves
`search-index@candidate`, and is refused by promotion.

Stage project `projects/serve/sandman.yaml` (`docs-serve`, pipeline
`search-api`, image `search-api`, placement `serve`, resources `serve-small`,
parallelism 1, service ports internal `8080` / external `18080`, input `index`
= `search-index@production:/`) runs `scripts/search_api.py` as a long-lived
service. It validates `index/manifest.json`, `index/documents.jsonl`, and
`index/vectors.jsonl` (format, counts, hashes, model metadata, finite
normalized vectors, content hashes), loads the pinned model artifacts from
`models/embedding-models.json` (same tokenizer/preprocessing/normalized
cosine inference as the embed stage), and swaps indexes atomically on reload
when the materialized `search-index@production` view changes (promotion or
rollback, no process restart). A partial/invalid reload is rejected while the
last valid index keeps serving and `/healthz`/`/v1/status` report
`degraded` plus `code`/`error`.

The serving API uses JSON `schemaVersion: 1` and the uniform error shape
`{"error": "...", "code": "...", "schemaVersion": 1}`:

| Route | Behavior |
|---|---|
| `GET /healthz` | 200 `{"schemaVersion":1,"status":"ok"}` when healthy; 503 `status:"degraded"` with `code`/`error` when no valid index is loaded or the latest reload failed. |
| `GET /v1/status` | `indexCommit`, `sourceEmbedCommit`, `model` (`name`/`revision`/`dim`), `documentCount`, `chunkCount`, `indexDigest`, runtime `loadedAt`, `state` (`ready` or `degraded`; degraded status includes `code`/`error` and still serves the last valid index). |
| `GET /v1/search?q=...&k=1..50&minScore=0..1` | 400 `invalid_query` for empty or >1024-char query or invalid `k`/`minScore`; `modelVersion` is `<name>@<revision>`; results carry `chunkId`, `documentId`, `ordinal`, `score` (cosine rounded to 6 decimals), `textPreview` (≤256 chars), and `sourcePath`, sorted by score desc then `chunkId`, scores below `minScore` omitted. |
| `GET /v1/documents/{documentId}` | Document metadata and ordered chunks (no vectors); 404 `document_not_found` for unknown IDs. |
| `GET /v1/index/manifest` | The loaded manifest JSON (read-only). |
| `GET /metrics` | Bounded JSON counters: request/error totals by route/code, loaded index generation/load errors, and search latency buckets; no query text or document content. |

`scripts/run_local.py index --input <embed-tree> --chunks <chunk-tree>
--normalized <normalize-tree> --out <dir> [--source-embed-commit <16hex>
--index-commit <16hex>]` runs the index transform locally with deterministic
commit placeholders for the goldens (`expected/index-v1` uses source
`1111111111111111` / index `1212121212121212`; `expected/index-v2` uses
`3333333333333333` / `3434343434343434`). `expected/search/queries.json`
pins six golden fixture queries with top-3 document/chunk IDs and rounded
scores (tolerance `1e-4`) for both model versions; `expected/outcomes.json`
adds `index`, `search`, and placement metadata for `search-index` (cpu,
`cpu-small`) and `search-api` (serve, `serve-small`, ports 8080/18080).

End-to-end behavior is exercised by
`go test -run '^TestReferenceDocumentIntelligence' -count=1 .` in the
repository root:

- `TestReferenceDocumentIntelligenceQualityQuarantinePromotionRollbackServing`
  drives the real daemon API over the committed `raw-2` reference dataset:
  successful v1 index build with passed quality evidence, quarantined reject
  of a corrupted embedding (failed `index-contract`, `.quarantine/index/...`
  commit, candidate unchanged, promotion refused with `validation_failed`),
  healthy v2 build, stale expected-head conflict, promotion plan/apply with
  C1/C2 producer validation and audit chain, live `search-api` service
  serving v1/v2 golden queries and endpoints, rollback plan/apply restoring
  v1, and no-restart serving reload after both promotion and rollback.
- `TestReferenceDocumentIntelligenceSearchAPIReloadAndValidation` runs
  `search_api.py` directly against an absent index (degraded 503), loads v1,
  rejects a malformed manifest atomically while continuing to serve the last
  valid index with a degraded health/status error, then swaps in a valid v2
  index and verifies golden queries, error paths, documents/manifest routes,
  and bounded metrics.

The bounded shell fixture `scripts/document-intelligence-reference-test.sh`
additionally validates the committed `index` and `serve` projects, compares
local `search-index` v1/v2 output byte-for-byte with
`expected/index-v1`/`expected/index-v2`, runs `check_index.py`, verifies
mixed model versions fail closed with no partial output, and exercises the
live search API (golden queries, 400/404 paths, bad-index rejection, v1→v2
reload).

## Limitations

- **OCR is a deterministic fixture stub.** `extract.py` does not perform
  image recognition. It parses a minimal PDF text layer emitted by
  `make_fixtures.py` and looks up scanned/image fixture text, line boxes,
  orientation metadata, and confidence in `fixtures/ocr-catalog.json` by
  source SHA-256. `rotated-ticket` rotation is catalog metadata, not detected
  from pixels. Do not treat these outputs as evidence of production OCR
  accuracy, orientation detection, confidence calibration, or robustness to
  real scans. Replacing the stub with a real OCR engine (for example a
  pinned Tesseract/PaddleOCR/GPU OCR image) requires regenerating goldens in a
  reviewed commit with recorded model/tool versions and accuracy evidence.
- **Minimal PDF parser.** The stdlib parser reads the simple uncompressed
  content streams and page trees produced by `make_fixtures.py`; it is not a
  general-purpose PDF parser, does not handle arbitrary fonts/CMaps/object
  streams/encryption algorithms, and rejects encrypted PDFs
  deterministically without password guessing rather than decrypting them.
- **Placeholder images.** `sandman.yaml` references `python:3.12-slim` for
  local/process demonstration; a real deployment must pin immutable image
  digests and include `/opt/ref` assets and a real OCR backend. The project
  does not build or push container images.
- **Scope of this reference slice.** The deterministic stages through
  `search-index` and the live `search-api` service, along with their quality,
  quarantine, promotion/rollback, and serving fixtures, are implemented in
  this slice. The S3/MinIO connector and failure-drill lanes remain tracked
  by the other slices in
  [reference-document-intelligence.md](reference-document-intelligence.md)
  and are not claimed here. Promotion/rollback behavior is the real Sandman
  promotion/rollback implementation exercised through the reference workflow
  (the reference service is a stdlib exact-cosine reference, not a
  production vector database or multi-tenant authorization layer).
- **Embeddings are deterministic reference oracles.** `mini-embed` v1/v2
  artifacts are tiny stdlib-generated pinned weights/tokenizers for
  reproducible integration tests; they are not production semantic-quality
  embedding models and make no accuracy claims. The GPU production project's
  declaration, `requests.gpu: 1`, and unplaceable reason are validated by the
  sandbox placement check; actual CUDA kernel execution and cross-device
  tolerance measurements are not performed by
  `scripts/document-intelligence-reference-test.sh` (the CPU overlay runs the
  exact reference oracle).
 - **No GPU execution in the test.** The GPU pipeline's declaration and
   placement plan are validated by the no-worker sandbox check; actual GPU
   execution and container resource enforcement are not exercised by
   `scripts/document-intelligence-reference-test.sh`. For a real NVIDIA CUDA
   kernel run directly through the driver API (not a Sandman-placed GPU job),
   see the opt-in
   [hardware-backed GPU inference example](../../examples/hardware-gpu-inference/README.md),
   which skips without a CUDA runtime and never falls back to CPU.
