# Document-intelligence production reference project

Status: Preview — design contract for the document-intelligence production
reference project with a checked-in, continuously tested bounded CPU/golden
lane (fixtures, deterministic stages, process-backend stage chain, and
search-api); GPU execution, the MinIO connector lane, and pinned
container-image lanes remain unclaimed design targets and are not executed by
the checked-in workflow.

This document specifies the design contract for a continuously tested
production reference project covering document ingestion,
OCR/extraction, normalization, chunking, GPU embeddings,
quality/quarantine, promotion/rollback, historical backfill, and search
serving. It is the design contract for `sandman-6au`, `sandman-gtz`,
`sandman-p7y`, `sandman-6do`, and `sandman-828`, and complements
[ADR 0008](../adr/0008-source-connectors.md), [project definitions](project-definition.md),
[quality gates](../reference/quality-gates.md), [promotion](promotion.md),
[backfill](backfill.md), and [worker placement](../operations/worker-placement.md).

The checked-in slice is a real, bounded reference project, not a mock: it
uses deterministic PDF/image fixtures and model artifacts, a filesystem
importer, CPU extraction/normalization/chunking/index stages, a GPU-placed
(`placement: gpu`, `requests.gpu: 1`) embedding declaration exercised through
its CPU test overlay, Sandman quality gates and quarantine, branch promotion
and rollback, and a live search HTTP service. The full deployment shape
(pinned container images, S3/MinIO ingestion, and a real GPU embedding
worker) is a design target; the bounded lane validates declarations/placement
plans and never fabricates GPU execution. Every checked-in stage has
reproducible expected outputs and continuous CI checks that fail on
regression ([qualification registry](../qualification-registry.json)).

Operator walkthrough: see
[reference-document-intelligence-runbook.md](../operations/reference-document-intelligence-runbook.md)
for the end-to-end ingestion-to-serving/recovery runbook, and
[`examples/document-intelligence/`](../../examples/document-intelligence/README.md)
for the checked-in fixture, project, script, and golden layout.

## 1. Repository layout and project decomposition

The checked-in reference assets live under
[`examples/document-intelligence/`](../../examples/document-intelligence/README.md);
the tree below is the design-target decomposition, with the exact checked-in
layout documented in that README and the
[operator runbook](../operations/reference-document-intelligence-runbook.md). The logical
layout is:

```text
reference/document-intelligence/
  README.md                         operator-facing overview (sandman-828)
  images.lock.json                  pinned image refs/digests and tool versions
  models/embedding-models.json      model registry (names, revisions, digests)
  models/<model-revision>/          pinned model/tokenizer artifacts (small, offline)
  fixtures/corpus/                  fixed source PDF/image bytes
  fixtures/ingest-sequence/         ordered full-snapshot manifests for raw history
  fixtures/degraded/                corrupt/encrypted/low-confidence fixture set
  expected/                         golden stage/search outcomes and tree digests
  projects/
    extract/sandman.yaml            project docs-extract, pipeline extract
    normalize/sandman.yaml          project docs-normalize, pipeline normalize
    chunk/sandman.yaml              project docs-chunk, pipeline chunk
    embed/sandman.yaml              project docs-embed, pipeline embed
    index/sandman.yaml              project docs-index, pipeline search-index
    serve/sandman.yaml              project docs-serve, pipeline search-api
  tools/
    ingest_fs.py                    deterministic filesystem -> documents-raw importer
    validate_outputs.py             shared reference output/quality checks
    run_reference.py                driver: bootstrap, live flow, failure drills
    run_backfill.py                 staged historical backfill driver
    verify_goldens.py               tree digest and outcome comparison
  connectors/
    documents-s3.yaml               S3/MinIO connector declaration (secret refs only)
  ci/
    expected-outcomes.json          stage/search golden summary (generated/checked)
    cpu-overlay/                    test-only CPU embedding overlay for CPU CI
```

Each stage is its own declarative project because a project declaration
requires every consumed repository under `repos` and forbids a pipeline name
from colliding with a declared repository (a pipeline's output repository is
named after the pipeline). Separate project files let each stage declare its
upstream repository (`documents-raw`, `extract`, `normalize`, `chunk`,
`embed`, `search-index`) without colliding with its own pipeline name and let
each stage be versioned/promoted/backfilled independently.

### Branches and data flow

Every transform pipeline writes its normal output to branch `candidate` and
consumes its upstream stage from branch `master` (the serving pipeline
consumes `production`). Promotion moves `repo@candidate` to `repo@master`
after the producer job passes usable quality gates; the final
`search-index@candidate` is promoted to `search-index@production`, which the
search service materializes.

```text
filesystem importer / S3 connector (ADR 0008)
        |  immutable commits (full snapshots, add/change/delete)
        v
documents-raw@master
        |-- extract (CPU/OCR)        --> extract@candidate  --promote--> extract@master
                |-- normalize (CPU)  --> normalize@candidate --promote--> normalize@master
                        |-- chunk (CPU) --> chunk@candidate --promote--> chunk@master
                                |-- embed (GPU) --> embed@candidate --promote--> embed@master
                                        |-- search-index (CPU) --> search-index@candidate
                                                --promote--> search-index@production
                                                            --> search-api (service, HTTP)
```

Backfill writes to destination branch `master` in each stage's output
repository (normal output is `candidate`, so `master` is an allowed isolated
destination), allowing stage-by-stage historical rebuilds and an explicit
final promotion of the validated index commit to `production` (§7).

## 2. Inputs, fixtures, and ingestion

### 2.1 Fixture corpus

`fixtures/corpus/` holds fixed, license-clean source bytes checked into the
repository; files are never fetched from the network during tests or
runtime. `fixtures/corpus/SHA256SUMS` pins every byte. The canonical source
directory layout is a relative document path; ingestion maps a source file
`<relative-path>` to `docs/<documentId>/source.<ext>` in `documents-raw`,
where `documentId` is the normalized relative stem (safe name, `/` → `__`)
and extension is lowercase. A document directory may also contain optional
sidecar text/metadata files; one top-level directory under `docs/` is one
pipeline datum (`glob: "/docs/*"`), so OCR/extraction runs per document in
parallel and a multi-file document stays together.

Canonical fixtures:

| Document ID | Source file | Kind | Pages / dimensions | Expected extraction behavior |
|---|---|---|---|---|
| `digital-report` | `corpus/digital-report.pdf` | text-layer PDF | 2 pages | Digital text extraction, no OCR; both pages in reading order. |
| `digital-invoice` | `corpus/digital-invoice.pdf` | text-layer PDF | 1 page | Digital text extraction; table rows preserved as ordered text/elements. |
| `scanned-receipt` | `corpus/scanned-receipt.png` | 300 DPI grayscale PNG | 1 image | OCR with orientation 0; deterministic text and line boxes. |
| `scanned-letter` | `corpus/scanned-letter.pdf` | image-only PDF | 2 pages | Rasterize at 300 DPI then OCR both pages; page order and per-page text. |
| `rotated-ticket` | `corpus/rotated-ticket.png` | PNG rotated 90° | 1 image | Orientation detection/rotation before OCR; upright expected text. |
| `unicode-notice` | `corpus/unicode-notice.pdf` | text-layer PDF | 1 page | Contains decomposed accented and non-ASCII text; normalization to NFC is asserted. |
| `low-confidence-scan` | `degraded/low-confidence-scan.png` | blurred/low-contrast image (degraded set only) | 1 image | OCR completes but mean confidence/blank ratio fails the OCR quality check, triggering quarantine. |
| `corrupt-truncated` | `degraded/corrupt-truncated.pdf` | truncated/invalid PDF (degraded set only) | n/a | Datum fails deterministically with reason `corrupt_pdf`; no partial extract file committed for that datum. |
| `encrypted` | `degraded/encrypted.pdf` | password-encrypted PDF (degraded set only) | n/a | Datum fails deterministically with reason `encrypted_pdf`; no password guessing. |

`fixtures/ingest-sequence/` defines full-snapshot raw histories used by live
and backfill tests:

| Commit label | Snapshot contents | Exercises |
|---|---|---|
| `raw-1` | `digital-report`, `digital-invoice`, `scanned-receipt` | Initial ingest, digital + scanned + image documents. |
| `raw-2` | Adds `scanned-letter`, `rotated-ticket`, `unicode-notice` (6 docs) | Incremental add, multi-page OCR, rotation, normalization. |
| `raw-3` | Updates `scanned-receipt.png` bytes and removes `digital-invoice` (5 docs) | Changed-object update, deletion propagation, derived-snapshot recomputation. |

The degraded fixture set is a separate full snapshot containing the six valid
documents plus `low-confidence-scan`, `corrupt-truncated`, and `encrypted`; it
is used only for failure, quarantine, and quality-gate drills so that golden
happy-path outputs stay stable.

### 2.2 Filesystem ingestion

`tools/ingest_fs.py` is a deterministic Python SDK importer (no job
containers) used for local development and CI. It:

- reads a source directory and manifest (or `fixtures/ingest-sequence`),
  validates safe relative paths and SHA-256 against `SHA256SUMS`;
- opens a commit on `documents-raw@master` (`commit(description=...)`) and
  writes `docs/<documentId>/source.<ext>` plus a deterministic per-document
  `docs/<documentId>/source.json` (`{documentId, sourcePath, sourceSha256,
  bytes, mediaType}`) and a top-level `.sandman/ingest-manifest.json`;
- deletes derived source files for documents removed from the snapshot so
  the repository tree is a full snapshot;
- is idempotent: if the target tree digest equals the desired snapshot it
  reports `up_to_date` and creates no commit; a concurrent branch conflict is
  left open and reported (never force-retried);
- never reads/writes secrets and accepts only a daemon address/auth config
  from environment/flags; streaming uploads use bounded SDK buffers.

For S3/MinIO, `connectors/documents-s3.yaml` declares an ADR 0008 `s3`
connector targeting `documents-raw@master` with `pathPrefix: docs`,
include patterns for `.pdf/.png/.jpg/.jpeg`, `versioning: required`,
`onDelete: delete`, and secret references (`minio-access-key`,
`minio-secret-key`, optional `minio-session-token`) with no inline values.
The design's planned MinIO integration lane would upload the same fixture
objects under a prefix and assert the produced `documents-raw` tree
layout/digests match the filesystem importer snapshot (connector manifest
provenance differs by source type/run metadata; document content layout is
identical). That lane is a design target, not implemented by the checked-in
workflow; the bounded lane validates the connector declaration/configuration
only and uses the filesystem importer for execution.

## 3. Stage specifications

Common conventions across stages:

- Every stage reads its input datum directory from the input binding
  environment path (the matched `docs/<documentId>` subtree) and writes to
  `$OUT` (default `/sandman/out`), preserving `docs/<documentId>/...` paths so
  downstream `/docs/*` globs enumerate one datum per document.
- Outputs are UTF-8, LF line endings, JSON with sorted keys, stable numeric
  formatting, and no wall-clock timestamps or random values. Processing
  loops are sorted by document/page/chunk ID. `PYTHONHASHSEED=0`, `TZ=UTC`,
  `LC_ALL=C.UTF-8`, and single-threaded deterministic OCR kernels are set in
  pipeline env or image entrypoint.
- Images are pinned by digest in `images.lock.json`; transforms run offline
  (no package installs, model downloads, or network). Model artifacts and
  helper scripts are baked into the images and verified by SHA-256 at
  container start.
- `candidate` is the pipeline `outputBranch`. Each pipeline declares a
  quality block and writes failures to the `quarantine` repository (declared
  under `repos`) with `onFailure: quarantine`.
- Pipeline transforms exit non-zero for unexpected internal failures and for
  unreadable/encrypted/corrupt source documents, producing a failed datum
  with a stable reason. Deterministic per-document rejection artifacts are
  emitted only for documents that complete extraction but fail content
  quality checks (handled by quality gates).

### 3.1 `extract` — CPU OCR/extraction (bead `sandman-6au`)

Project `docs-extract` (`projects/extract/sandman.yaml`), pipeline `extract`,
image `doc-tools` (pinned digest; contains PyMuPDF/poppler, Tesseract with
`eng` traineddata, Pillow, helper scripts, no network), placement `cpu`,
resources `cpu-doc`, input `documents` = `documents-raw@master:/docs/*`,
output branch `candidate`, `datumTries: 1`, `datumTimeout: 5m`,
`jobTimeout: 30m`.

Behavior per datum (`docs/<documentId>/`):

- Identify input file(s) by extension/media type. For PDFs, open read-only;
  reject invalid/truncated (`corrupt_pdf`) or password-protected
  (`encrypted_pdf`) PDFs with non-zero exit and a stable stderr reason line.
  If a PDF has a usable text layer (mean extracted characters per page above
  the configured threshold), extract digital text with PDF coordinates; blank
  or image-only pages are rasterized at 300 DPI and OCR'd. PNG/JPEG images
  are passed to OCR after EXIF/orientation handling.
- OCR uses fixed parameters: Tesseract `--oem 1 --psm 3 -l eng`, fixed DPI
  metadata, deterministic threading, orientation detection where configured.
  Text is emitted in reading order per page.
- Outputs under `$OUT/docs/<documentId>/`:

| File | Schema/content |
|---|---|
| `extract.json` | `schemaVersion: 1`, `documentId`, `sourceFile`, `sourceSha256`, `mediaType`, `kind` (`digital_pdf`/`scanned_pdf`/`image`), `pageCount`, `extractor: {name, version, imageDigest}`, `pages[]` (`pageNumber`, `width`, `height`, `rotation`, `method`: `pdf_text`/`ocr`/`image`, `text`, `textSha256`, `charCount`, optional `meanConfidence`, `blank`), `warnings[]`. |
| `pages/<NNNN>.txt` | Canonical raw page text (pre-normalization), zero-padded four-digit page index. |
| `elements.jsonl` | One JSON object per text block/line in order (`page`, `index`, `type`, `bbox` rounded to 3 decimals, optional `confidence` rounded to 4 decimals, `text`). |
| `extract.summary.json` | Document counts/aggregates used by quality checks (`schemaVersion`, `documentId`, `pageCount`, `charCount`, `meanConfidence`, `blankPageCount`, `failureReason: ""`). |

Quality block: `minFiles: 1`, `requiredPaths: ["docs/*/extract.json", "docs/*/extract.summary.json"]`,
`maxFailureRatio: 0`, custom check `extract-contract` running
`python /opt/ref/checks/extract.py` (schema shape, source SHA-256 matches
input, page count/order, non-empty page text except blank PDFs, confidence
range, vocabulary of failure reasons), optional `schema` check on
`extract.json` with `schema/extract.schema.json` shipped in the image,
`quarantine: {enabled: true, onFailure: quarantine, repository: quarantine,
branch: quarantine/out, pathPrefix: .quarantine}`.

Expected outputs (per fixture, pinned by `expected/`):

- `digital-report`: kind `digital_pdf`, 2 pages, both `method: pdf_text`,
  zero OCR confidence fields.
- `digital-invoice`: kind `digital_pdf`, 1 page, `method: pdf_text`, table
  text lines in deterministic order.
- `scanned-receipt`: kind `image`, 1 page `method: ocr`, page text equals
  the golden text, numeric total token present, confidence above floor.
- `scanned-letter`: kind `scanned_pdf`, 2 pages `method: ocr`, page order
  matches rasterization order.
- `rotated-ticket`: kind `image`, 1 page, `method: ocr`, `rotation: 90`
  corrected, upright golden text, no rotated gibberish.
- `unicode-notice`: kind `digital_pdf`, 1 page, raw page text retains the
  source code points; normalization is asserted in the next stage.
- Degraded set: `corrupt-truncated` and `encrypted` produce failed datums
  with stable reasons; `low-confidence-scan` completes extraction but its
  `meanConfidence`/`blank` metrics fail the `extract-contract` check, so the
  job fails quality and a quarantine commit is written while `candidate` is
  not published.

### 3.2 `normalize` — CPU normalization (bead `sandman-gtz`)

Project `docs-normalize`, pipeline `normalize`, image `doc-tools`, placement
`cpu`, resources `cpu-small`, input `extractions` =
`extract@master:/docs/*`, output branch `candidate`.

Behavior per document datum: read `extract.json` and page texts; apply
deterministic text normalization version `normalize-v1`:

- Unicode NFC; map common ligatures (ﬁ/ﬂ/ﬀ/ﬃ) to ASCII equivalents; remove
  soft hyphens and join line-break hyphenation; normalize CRLF/CR to LF;
  normalize horizontal whitespace runs to one space and trim lines; remove
  control characters except `\n`; normalize quotation/dash variants to
  canonical ASCII forms; preserve case and non-ASCII letters/digits;
  collapse more than two blank lines; join pages with a single form-feed-less
  page separator `\n\n` while retaining page offsets.

Outputs under `$OUT/docs/<documentId>/`:

| File | Content |
|---|---|
| `normalized.json` | `schemaVersion: 1`, `documentId`, `sourceSha256`, `normalizer: {name: "normalize-v1", version}`, `pageCount`, `pageOffsets[]`, `charCount`, `textSha256`, `warnings[]`. |
| `text.txt` | The complete normalized UTF-8 document text. |
| `normalize.diff.json` | Deterministic summary of transformations applied (counts by operation; no full text duplication). |

Quality block: `minFiles: 1`, `requiredPaths: ["docs/*/normalized.json",
"docs/*/text.txt"]`, `maxFailureRatio: 0`, custom check
`normalize-contract` (`python /opt/ref/checks/normalize.py`: NFC, LF,
no control chars, offsets match `text.txt` slices, `textSha256` matches,
non-empty text for all six valid fixtures; rejects residual soft hyphens or
raw ligature code points).

Expected outputs: all six valid docs produce exact golden `normalized.json`
and `text.txt`; `unicode-notice` is NFC-identical; `digital-invoice` retains
all table tokens in order; page offsets equal page text boundaries.

### 3.3 `chunk` — CPU deterministic chunking (bead `sandman-gtz`)

Project `docs-chunk`, pipeline `chunk`, image `doc-tools`, placement `cpu`,
resources `cpu-small`, input `normalized` = `normalize@master:/docs/*`,
output branch `candidate`.

Chunker parameters (pipeline env and baked defaults, recorded in outputs):
`CHUNKER_VERSION=chunker-v1`, `CHUNK_TOKENS=500`, `CHUNK_OVERLAP=50`,
`CHUNK_MIN_TOKENS=20`, token definition = deterministic regex over Unicode
words/numbers/punctuation with whitespace ignored (not a model tokenizer), so
chunk boundaries are language- and library- independent.

Behavior: split normalized text into ordered overlapping chunks of at most
500 tokens with 50-token overlap; merge trailing fragments below 20 tokens
into the previous chunk unless the document has only one chunk; retain exact
character offsets into `text.txt`; chunk text is the exact substring for
`[startOffset, endOffset)` trimmed only at non-content whitespace boundaries
recorded by the algorithm; update last-token/overlap deterministically.

Outputs under `$OUT/docs/<documentId>/`:

| File | Content |
|---|---|
| `chunks.jsonl` | One sorted record per chunk: `schemaVersion: 1`, `chunkId` (`sha256(documentId + "\x00" + ordinal + "\x00" + chunkText)`), `documentId`, `ordinal`, `startOffset`, `endOffset`, `tokenCount`, `text`, `contentSha256`, `chunker: {name: "chunker-v1", tokenLimit: 500, overlap: 50}`. |
| `chunks.manifest.json` | `documentId`, `sourceSha256`, `chunkCount`, `totalTokens`, `firstChunkId`, `lastChunkId`, `chunksSha256`. |

Quality block: `minFiles: 1`, `requiredPaths: ["docs/*/chunks.jsonl",
"docs/*/chunks.manifest.json"]`, `maxFailureRatio: 0`, custom check
`chunk-contract` (`python /opt/ref/checks/chunk.py`: ordinal contiguous from
0, IDs unique and match content hash, `tokenCount <= 500`, overlap ≤ 50 and
exact for adjacent chunks where applicable, offsets within text, every
character of `text.txt` covered by at least one chunk, minimum tail merge
rule, no duplicate chunks across documents).

Expected outputs: exact golden `chunks.jsonl` per fixture, deterministic
`chunkId`s and counts; every valid document yields at least one chunk; total
characters covered match `text.txt`; `unicode-notice` chunks preserve NFC
offsets. Golden chunk counts/digests are recorded in `expected/outcomes.json`.

### 3.4 `embed` — GPU embeddings and model versions (bead `sandman-gtz`)

Project `docs-embed`, pipeline `embed`, image `embed-gpu` (pinned digest;
CUDA runtime, offline runtime, both pinned model artifacts, helper script),
placement `gpu`, resources `gpu-embed` (`requests.gpu: 1`, cpu 4, memory 8G,
disk 8G; limits cpu 8, memory 16G), input `chunks` =
`chunk@master:/docs/*`, output branch `candidate`, `datumTries: 1`,
`datumTimeout: 10m`, `jobTimeout: 60m`.

Model registry `models/embedding-models.json` (`schemaVersion: 1`):

| Model name | Revision | Dimension | Precision | Artifacts | Notes |
|---|---|---|---|---|---|
| `mini-embed-v1` | `v1` | 64 | float32 inference, canonical output rounded to 6 decimals after L2 normalization | weights `.bin`/`.onnx` + tokenizer JSON; SHA-256 pinned | Initial production model. |
| `mini-embed-v2` | `v2` | 96 | same, separate weights/tokenizer | separate pinned SHA-256 | Model-version switch, backfill, rollback drill. |

Each registry entry records `{name, revision, dim, dtype: "float32",
normalized: true, maxTokens, preprocessingVersion, weightsSha256,
tokenizerSha256, license}`. Runtime verifies artifact SHA-256 and fails
closed on mismatch. No model is downloaded or selected at runtime; the
pipeline env `EMBED_MODEL=mini-embed-v1` selects a baked entry. Changing the
model is a pipeline/project version update (env change + image if artifacts
change) and bumps the pipeline version; `reprocess: true` reruns current
head, and §7 backfills history.

Behavior per document datum: read `chunks.jsonl`; tokenize with the pinned
tokenizer/preprocessing version; run deterministic inference with fixed seed
and deterministic kernels (`CUDA deterministic settings`, `CUBLAS_WORKSPACE`
config, single process/no nondeterministic ops, fixed batch layout sorted by
chunkId); L2-normalize zero-vector handling (zero stays zero); quantize
output values to 6 decimal places with round-half-even for canonical
serialization; assert all values finite.

Outputs under `$OUT/docs/<documentId>/`:

| File | Content |
|---|---|
| `embeddings.jsonl` | One record per chunk in ordinal order: `schemaVersion: 1`, `chunkId`, `documentId`, `ordinal`, `model: {name, revision, dim, preprocessingVersion, weightsSha256, tokenizerSha256}`, `vector` (array of JSON numbers with ≤6 decimals), `vectorSha256` (SHA-256 over canonical model metadata + chunkId + fixed-format vector), `norm`. |
| `embeddings.manifest.json` | `documentId`, `sourceSha256`, `model`, `chunkCount`, `embeddingCount`, `dim`, `embeddingsSha256`, `cacheKeyVersion: "embed-v1"`. |

Caching and idempotency: pipeline dedup skips unchanged datum/pipeline
version, and worker input cache supplies unchanged input bytes; repeated runs
with unchanged inputs must report datums skipped and produce no new commit.
Embedding cache/namespace keys include `(model.revision, weightsSha256,
tokenizerSha256, preprocessingVersion, chunkerVersion, chunkId)` so model v2
never reuses v1 vectors; outputs are never reused across
`sourceIdentity`/model versions. Within one job, no cross-process cache is
required beyond Sandman dedup/input cache, but the output records make cache
key correctness explicit.

Determinism: the canonical JSON vector and `vectorSha256` are exact golden
outputs on the pinned CPU reference implementation (`ci/cpu-overlay` runs the
same model artifacts/scripts with `placement: cpu` and no GPU request).
Cross-device comparison targets (`maxAbsDiff <= 2e-3`, cosine similarity >=
0.9999) and a pinned GPU CI runner image are design targets; no GPU runner is
wired into default CI and no GPU execution is claimed. Production never falls
back to CPU when `gpu` placement is unavailable.

Quality block: `minFiles: 1`, `requiredPaths`: embeddings + manifest per doc,
`maxFailureRatio: 0`, custom check `embed-contract`
(`python /opt/ref/checks/embed.py`: every chunk has one vector, dimensions
match model metadata, finite values, normalized norms within tolerance,
model metadata uniform across the job and matches `EMBED_MODEL`, vector and
manifest hashes valid, no duplicate chunk IDs), `quarantine` per common
policy.

Expected outputs: all six valid docs embed deterministically; model v1
records dim 64, v2 records dim 96; `vectorSha256` matches golden; repeated
run produces zero processed datums; search query embedding for a query using
the same preprocessing matches the pipeline embedding within tolerance.

### 3.5 `search-index` — CPU deterministic index build (bead `sandman-p7y`)

Project `docs-index`, pipeline `search-index`, image `doc-tools`, placement
`cpu`, resources `cpu-small`, input dataset = cross-join of the dataset-wide
`/docs` views `embed@master:/docs`, `chunk@master:/docs`, and
`normalize@master:/docs` (one directory datum for the whole dataset; each
upstream stage owns only its output files, so the index stage joins the three
named sides `embeddings`, `chunks`, and `normalized`), output branch
`candidate`, `jobTimeout: 30m`.

Behavior: read all `docs/*/embeddings.jsonl`, `docs/*/embeddings.manifest.json`,
`docs/*/chunks.jsonl`, and `docs/*/normalized.json`; verify one model
name/revision/dim across all documents (mixed model versions fail closed),
unique chunk IDs, counts match; sort documents/chunks deterministically by
`(documentId, ordinal)`; write:

| File | Content |
|---|---|
| `index/manifest.json` | `schemaVersion: 1`, `indexFormat: "reference-index-v1"`, `model: {name, revision, dim, preprocessingVersion, weightsSha256, tokenizerSha256}`, `documentCount`, `chunkCount`, `documentsSha256`, `vectorsSha256`, `indexDigest` (SHA-256 tree digest over sorted `documents.jsonl`/`vectors.jsonl` byte lines), `sourceEmbedCommit` (from the input binding env `embeddings_COMMIT`), `indexCommit` (from the job env `OUTPUT_COMMIT` so the manifest identifies its own published revision), `builderVersion`. |
| `index/documents.jsonl` | One record per document/chunk metadata (no vector): `documentId`, `ordinal`, `chunkId`, `text` (exact chunk text for serving previews/search), `startOffset`, `endOffset`, `sourcePath` (canonical `docs/<documentId>` document path), `contentSha256`. Sorted. |
| `index/vectors.jsonl` | One record per chunk: `chunkId`, `documentId`, `ordinal`, `vector[]`, `norm`. Sorted by `(documentId, ordinal)`. |
| `index/schema.json` | JSON Schema for the manifest record, used by the built-in schema check. |

Quality block: `minFiles: 1`, `requiredPaths: ["index/manifest.json",
"index/documents.jsonl", "index/vectors.jsonl", "index/schema.json"]`,
`minDatums: 1`, `maxFailureRatio: 0`, built-in `schema` check
(`schemaPath: "index/schema.json"`, `pattern: "index/manifest.json"`), custom check
`index-contract` (`python /opt/ref/check_index.py --root .`: counts
reconcile with docs/vectors, IDs unique, finite/normalized vectors, model
uniform, sorted order, manifest hashes match, every source document present
when optional `--input`/`--chunks`/`--normalized` views are supplied, chunk
text matches content hash, `documentCount >= 1`, `previousOutput` built-in
with minimum retained ratio 0.5 to catch catastrophic shrink), `quarantine`
per common policy.

Expected outputs: golden index files for each fixture snapshot/model
version; counts equal sum of document chunk counts; model v1/v2 manifests
differ correctly; no vector columns missing. `expected/outcomes.json`
records exact file tree digests except vector numeric tolerance fields.

### 3.6 `search-api` — live serving service (bead `sandman-p7y`)

Project `docs-serve`, pipeline `search-api`, image `search-api` (pinned;
includes sandbox HTTP server, model artifacts for both `mini-embed-v1` and
`mini-embed-v2` and tokenizer/embedding code, no network), placement
`serve`, resources `serve-small`, `service: {internalPort: 8080,
externalPort: 18080, annotations: optional}`, input `index` =
`search-index@production:/` (whole commit view; reads `index/manifest.json`,
`index/documents.jsonl`, `index/vectors.jsonl`). The service is long-lived,
parallelism 1; Sandman refreshes the materialized service input view when
`search-index@production` moves (promotion/rollback) and the API loads a new
index atomically (validate manifest/schema/model/checksums, build in-memory
vectors/documents, then swap; reject invalid index and keep serving the last
valid loaded index with a health/status error). Startup fails health if no
valid production index exists.

Input binding envs (`index_COMMIT`, etc.) and manifests carry the revision
identity. Query embedding uses the same pinned model/tokenizer/preprocessing as the
index manifest's model (CPU inference in the service image for serving
latency/placement; same weights verified by hash). Cosine similarity is
computed in fixed row order with deterministic rounding to 6 decimals; ties
break by `chunkId` lexicographically; scores below `minScore` (default 0)
are omitted.

HTTP API (JSON `schemaVersion: 1`, stable field names, UTF-8; errors use
`{"error": "...", "code": "...", "schemaVersion": 1}`):

| Route | Behavior |
|---|---|
| `GET /healthz` | 200 `{status:"ok"}` when a valid index is loaded (`status:"degraded"`/503 with `code` when not); no secrets. |
| `GET /v1/status` | `schemaVersion`, `indexCommit` (manifest `indexCommit`, the published `search-index` commit), `sourceEmbedCommit`, `model` (name/revision/dim), `documentCount`, `chunkCount`, `indexDigest` (from manifest), `loadedAt` runtime timestamp, `state`. |
| `GET /v1/search?q=<text>&k=<1..50>&minScore=<0..1>` | 400 `invalid_query` for empty/too-long (>1024 chars) query or invalid `k`/`minScore`; returns `{schemaVersion, query, k, modelVersion, indexCommit, results:[{chunkId, documentId, ordinal, score, textPreview, sourcePath}]}` where `modelVersion` is `<name>@<revision>`, sorted by score desc then chunkId; `textPreview` bounded (≤256 chars) from indexed chunk text; deterministic for same index/model/query. |
| `GET /v1/documents/{documentId}` | Document metadata + ordered chunk records (no vectors by default); 404 `document_not_found` for unknown IDs; deterministic. |
| `GET /v1/index/manifest` | The loaded index manifest JSON (read-only). |
| `GET /metrics` | Bounded counters: requests, errors, loaded index generation, search latency histogram; no query text or document content in labels. |

`GET /v1/search` for a golden query phrase from each fixture returns the
expected document/chunk as top result for both model versions; `k` bounds
enforced; after promotion to v2, status reports v2 model/index commit; after
rollback, status reports prior v1 index commit and v1 results without
restarting the service; 404/400 paths tested.

## 4. Quality, quarantine, promotion, and rollback

Every pipeline's `quality` block is enforced on terminal settlement per
[quality-gates.md](../reference/quality-gates.md):

- Happy-path runs pass all built-in/custom checks and publish to
  `candidate`; `quality` evidence/contract is attached to the job, job
  record, report, and protected mirror; `GET /api/v1/jobs/{id}/quality` (or
  SDK `client.quality.report(job_id)`) shows `passed`.
- A failed quality gate with the configured quarantine policy writes a
  quarantine commit to `quarantine@quarantine-out` under
  `.quarantine/...` (with job/run identity and failed outputs), settles the
  job `failure` with `quality.quarantined`, and does not publish the
  `candidate` branch or trigger downstream. Failed quarantine writes fail
  closed (`quarantine_failed`).
- Datum failures beyond `maxFailureRatio` or custom-check failures follow
  the same failed-gate behavior; partial output is not promoted.

Promotion flow (one stage at a time, gated by `require` validation policy):

```sh
# After candidate job succeeds and quality evidence is verified:
sandman promote plan extract@candidate --to extract@master
sandman promote apply extract@candidate --to extract@master \
  --expect-head <current master head> --idempotency-key <key>
# repeat for normalize, chunk, embed using @candidate -> @master
# final index:
sandman promote apply search-index@candidate --to search-index@production \
  --expect-head <current production head> --idempotency-key <key>
```

- Promotion is same-repository branch CAS only (ADR 0004). The bootstrap
  helper (`tools/run_reference.py`) creates initial `master`/`production`
  branches at the first accepted candidate revisions using the control-plane
  branch creation/retarget API; all later advances are promotions. Validate
  expected-head conflicts (`destination_head_changed`) leave heads unchanged.
- Promotion refuses failed/killed/quarantined producers, missing/mismatched
  quality evidence, empty revisions, or stale expected heads. A degraded
  batch failure therefore cannot reach `master`/`production`, and the
  serving API continues serving the last valid production index.
- Rollback uses `sandman promote rollback search-index@production
  --expect-head <current production head> --idempotency-key <key>` per
  ADR 0004. The rollback audit manifest records the prior/restored
  revision; `production` moves back to the previous v1 index commit; the
  service reloads the prior index and `/v1/status` reports it. Downstream
  watchers see the restored revision through normal delivery records; no
  history is rewritten or deleted.
- Rollback drill: publish v2 candidate → quality pass → promote to
  `master`/`production` → verify v2 status/search → rollback to prior
  `production` head → verify v1 status/search and audit chain → optionally
  re-promote v2 with a new idempotency key.

## 5. Resource placement and deployment

Placement labels and worker roles are explicit; the bounded lane validates
declared placement/resource plans and unplaceable reasons, while live
GPU/serving-worker failure drills remain design targets and are not claimed
as executed:

| Role | Worker | Labels | Pipelines | Resource requests (limits) | Image |
|---|---|---|---|---|---|
| CPU OCR/extract | CPU worker | `cpu` | `extract`, `normalize`, `chunk`, `search-index` | `cpu-doc`: 2 CPU, 2G mem, 4G disk (4 CPU, 4G/8G) ; `cpu-small`: 1 CPU, 1G mem, 2G disk | `doc-tools` |
| GPU embedding | GPU worker | `gpu`, with 1+ NVIDIA GPU (`-gpu`) | `embed` | `gpu-embed`: 4 CPU, 8G mem, 8G disk, 1 GPU (8 CPU, 16G mem) | `embed-gpu` |
| Serving | serving worker/local host | `serve` | `search-api` (service, parallelism 1, internal 8080/external 18080) | `serve-small`: 1 CPU, 1G mem, 2G disk (2 CPU, 2G) | `search-api` |

- Workers register with the exact labels required; a missing `gpu` worker
  leaves `embed` jobs queued/unplaced (pipeline `crashed`/waiting reason),
  while extract/normalize/chunk/index/serving continue on CPU/serve workers.
  `sandman explain placement <job>` records chosen worker/labels/GPU fit and
  unplaceable reasons.
- `images.lock.json` records each image's full digest and build provenance
  (base image digest, package archive hashes, model artifact hashes,
  entrypoint/script hashes). Project files reference pinned digests, not
  mutable tags; the design requires CI to verify the lock matches running
  images, but the checked-in bounded lane uses fixture/process execution and
  does not build or run container images. Model/tool updates require updating
  lock, pipelines/version, regenerating goldens with recorded reason, and
  backfill where historical outputs change.
- CPU/GPU/serving workers may be separate hosts or processes in the full
  deployment design; the checked-in bounded lane asserts placement decisions
  and runs only the process-backend CPU stages, never GPU work. GPU worker
  drain/undrain and restart failure drills remain design targets and are not
  claimed by the checked-in workflow.
- Storage: raw fixtures and derived repos are ordinary repositories (blob
  dedup across snapshots); quarantine commits retained as evidence; model
  artifacts are baked into images (not fetched/stored per run); job
  scratch/timeouts bounded; retention/GC preserves authoritative job,
  quality, promotion, backfill, and connector state per
  [storage-retention.md](../operations/storage-retention.md).

## 6. Expected outputs and golden verification

`expected/` contains immutable golden artifacts for the canonical fixture
sequence and model versions:

```text
expected/
  outcomes.json                    schemaVersion 1 summary: fixture/snapshot id,
                                   stage, model version, document/chunk counts,
                                   expected tree digests, quarantine expectations,
                                   backfill expected counts, search query results
  extract/<documentId>/...         exact expected JSON/text manifests
  normalize/<documentId>/...       exact expected normalized manifests/text
  chunk/<documentId>/chunks.jsonl  exact expected chunks (IDs/offsets/text)
  embed/<model>/<documentId>/...   expected metadata, vectorSha256 and vector
                                   values (exact CPU oracle; tolerance on GPU)
  index/<model>/...                expected index manifests/counts and tree digests
  search/queries.json              queries, corpus snapshot, model version,
                                   expected top-k document/chunk IDs, score tolerance
```

Golden rules:

- Exact comparisons: JSON structures (canonical sorted keys), text,
  `chunkId`/`contentSha256`/`vectorSha256`, counts, model metadata, index
  manifests/documents, file tree digest = SHA-256 over sorted
  `(relative path, size, content SHA-256)` of all files in a stage output.
  Deterministic files never include timestamps/random IDs.
- Vector comparisons: exact hash on the pinned CPU oracle (the checked-in
  golden lane); a pinned GPU CI runner image and cross-backend tolerance
  checks (`maxAbsDiff <= 2e-3`, cosine similarity >= 0.9999) are design
  targets, not executed in the checked-in workflow. Search results compare
  ordered IDs and rounded scores within `1e-4`; top-1 document is exact.
- `expected/outcomes.json` is the single source for `sandman-6do` assertions:
  live flow (raw-1→raw-2→raw-3) waits for each stage candidate, verifies
  quality, promotes, verifies golden tree digests/counts; model v1→v2 switch
  with backfill; degraded failure/quarantine; rollback; search API queries;
  cache-hit rerun. Goldens change only in a reviewed commit that updates
  fixture/image/model digests and the expected outcome together; tests never
  auto-rewrite goldens.

## 7. Historical backfill

Historical backfill rebuilds derived datasets from the raw commit history
under a new pipeline/model version without rewriting live candidate history.
It uses durable `sandman backfill plan/execute` records for each stage:

1. Pause/avoid concurrent promotions while the drill runs; raw history is
   `documents-raw@master` commits `raw-1`, `raw-2`, `raw-3` (or the
   connector's complete history).
2. Update pipeline projects to the target model/tool version as needed
   (e.g., `embed` env `EMBED_MODEL=mini-embed-v2`; image/model lock updated).
   Pipeline version increases; `reprocess` handles the current head in the
   live flow, while backfill covers all historical revisions.
3. Stage `extract`: `sandman backfill execute documents-raw --branch master
   --from <raw-1> --to <raw-3> --destination-branch master --downstream none
   --failure-policy stop --input-policy original --wait`. Affected pipeline
   `extract` (which watches `documents-raw@master`) produces one job per raw
   revision; outputs append linearly on `extract@master`.
4. Stage `normalize`: collect the output commits produced by stage 3 in
   plan order (from the backfill record's items/durable job output commits;
   they form a contiguous linear range on `extract@master`) and execute
   `sandman backfill execute extract --branch master --from <first> --to
   <last> --destination-branch master --failure-policy stop
   --input-policy original --wait`. Repeat for `chunk` (`normalize@master`),
   `embed` (`chunk@master`), and `search-index` (`embed@master`).
5. `tools/run_backfill.py` orchestrates stages idempotently: it waits on a
   durable backfill record, resumes `backfill status` after interruption,
   verifies all items succeeded (no quality-gate quarantine/failures), and
   computes next-stage ranges from the durable output commits. Re-running a
   completed stage detects the existing backfill items/commits and does not
   duplicate work.
6. Validate the final `search-index@master` backfilled commit has the
   expected document/chunk counts, model v2 manifest, quality evidence, and
   golden/deterministic assertions; promote that commit explicitly to
   `search-index@production` with expected-head CAS, then verify serving
   status/search and rollback capability. Backfill destination `master` is
   distinct from normal output `candidate`; the normal live `candidate` head
   and prior production history are never rewritten or deleted.

Backfill failures preserve isolation: a failed item settles failed/killed,
the configured failure policy applies, no partial output is published to
`master`, and a failed quality gate writes an isolated quarantine commit on a
job-scoped branch (`<branch>-<jobID>` per quality rules) without mutating
live state. `--downstream` remains a planning preview only; execution runs
the direct stage jobs and the driver invokes downstream stages explicitly.

## 8. Failure and recovery scenarios

Each scenario is an automated drill with deterministic fault injection and
asserts the listed postconditions:

| Scenario | Fault / trigger | Expected behavior | Recovery and assertions |
|---|---|---|---|
| Filesystem ingest crash/idempotency | Interrupt importer between uploads or rerun same snapshot | No partial commit finished (open commit left/reported, no branch move); rerun sees matching tree and reports `up_to_date` or completes one new commit | Branch head matches desired snapshot exactly; no duplicate commit. |
| S3 connector crash/checkpoint | Kill/restart daemon after staging, after commit finish before publish, after publish before checkpoint, and mid-listing (ADR 0008 crash points) | Run journal reconciles without duplicate/lost revisions; incomplete listing commits nothing; checkpoint matches published commit | Reconnect source, run completes; only one commit on target branch per run; downstream job once. |
| S3 source update/delete | Update object bytes and delete an object on raw-3 | Changed object content and target path update/delete operations committed incrementally; no stale file remains; unchanged objects reused | Search/index reflects removed `digital-invoice`; golden tree digest matches raw-3. |
| Corrupt/encrypted document | Ingest degraded set with invalid PDFs | Datums fail with stable reasons; extract job fails; quality gate fails; quarantine commit written; `extract@candidate` unchanged; promotion refused | Inspect job/quality/quarantine commit; fix fixture input and rerun; failure remains auditable. |
| Low-confidence OCR | Ingest `low-confidence-scan` | Extraction completes but custom check fails mean confidence/blank ratio; quarantine written; candidate unchanged | Adjust fixture/threshold version, rerun; quality evidence clear. |
| Worker/GPU loss | Kill GPU worker or drain host during embed; kill CPU worker during OCR | In-flight job settles as failure/killed per lifecycle; unplaced jobs wait with `explain placement` reason; serving/production branches unchanged | Restart/undrain worker; replay failed-only or rerun; successful datum dedup prevents duplicate work; outputs converge to golden. |
| Pipeline quality regression | Update a custom check threshold or corrupt output fixture | Candidate job fails and quarantines; promotion plan/apply reports producer ineligible; production unchanged | Rollback not needed; revert change, rerun; audit records kept. |
| Model v2 bad/degraded | Before promotion, force a v2 quality/search regression (test overlay) | v2 candidate fails quality or golden search assertion; v1 production continues serving | Promote only after fix; quarantine evidence retained. |
| Promotion/rollback | Promote v2 to production, then rollback to prior commit | CAS conflict leaves heads unchanged on stale expected head; rollback audit records prior/restored revisions; serving reloads v1 index; v2 history remains immutable | `/v1/status` reports prior index commit/model; queries return v1 expected results; re-promote possible by new CAS. |
| Serving restart/bad index | Stop/restart search-api; load malformed index (test-only) | Valid production view reloads atomically; malformed index rejected without partial swap and health reports error; old valid index served until restart/fix | Health/status reflect loaded commit; search remains deterministic. |
| Daemon restart mid-job | Restart daemon while OCR/embed/index jobs queued/running | Startup recovery marks stale jobs failed (attempt preserved), no partial candidate published, checkpoints/backfill records intact | Replay failed-only/rerun; retries keep lineage; output equals golden. |
| Backfill interruption | Kill daemon/coordinator mid-stage backfill; rerun driver | Durable backfill record resumes pending items without re-dispatching completed jobs; no duplicate commits; destination branch linear | Final backfilled index matches expected counts/model/golden; promotion succeeds. |
| Secret rotation/missing | Rotate MinIO secret; delete referenced secret before sync | Next attempt uses rotated value; missing secret blocks with `secret_missing` and no credential leak; checkpoint unchanged | Recreate secret, run resumes; sentinel never appears in output/logs/status. |
| Disk pressure/quota | Exercise low-disk/disk-pressure pause or quota exhaustion during staging/job | Admission pauses or staging fails cleanly without advancing checkpoints; no partial publication; existing production/serving remains healthy | Free space/resume; retry succeeds; scratch cleaned. |

## 9. Continuous CI qualification (bead `sandman-6do`)

CI runs the reference as a bounded, deterministic integration workflow
(`.github/workflows/reference-document-intelligence.yml`, driven by
`make test-reference-document-intelligence`) on every pull request and
release qualification. It never skips required stages silently; missing
required runtime capability fails with a named diagnostic.

Implemented wiring in this tree: the checked-in reference assets live under
`examples/document-intelligence/`. The workflow runs on push to `main`, pull
requests, and manual dispatch, pins Go from `go.mod` and Python 3.12, and
executes `scripts/document-intelligence-reference-test.sh` via the Make target
(a fresh CLI binary is built into a temporary directory). That script covers
the committed CPU/golden lane: fixture/golden checksums, `sandman validate`,
deterministic ingest/extract/normalize/chunk/embed/search-index trees,
quality contracts and degraded failures, placement-plan checks for declared
CPU/GPU placement (with no GPU execution fabricated), the process-backend
CPU stage chain, embedding cache/model v1-v2 switch, and live `search-api`
serving/error/reload checks. The design's S3/MinIO connector lane, pinned
container-image build/run lane, and GPU worker lane are not wired by this
workflow or the bounded script. The root Go fixture
`TestReferenceDocumentIntelligence...` covers quality quarantine,
promotion/rollback, and search-api reload/serving and runs in the Go
workflow's root test step. The target is also part of `make release-qualify`
and `scripts/release-check.sh`; any golden, determinism, quality, placement,
or serving regression fails with the failing check named. GPU execution,
MinIO, and container-image lanes requiring hardware or services absent from
the standard runner are not claimed by this workflow; the GPU placement
declaration is validated but no GPU work is executed.

Environment controls: `PYTHONHASHSEED=0`, `TZ=UTC`,
`LC_ALL=C.UTF-8`, fixed seeds/thread counts, no network during transforms,
pinned base/model/image digests, temporary daemon state/prefix per test,
dynamic free ports, per-step timeouts, `-count=1`/no retries on assertions,
and cleanup of daemon/workers/containers on exit.

Design target lanes and checks (only the bounded CPU/golden lane is checked
in and executed today; the remaining lanes are design targets and explicitly
unclaimed):

1. **Unit/golden lane (CPU, no daemon):** run stage scripts (`extract`,
   `normalize`, `chunk`, CPU embed oracle, `search-index`) directly on
   fixtures against `expected/`; assert exact golden outputs, vector
   hashes/tolerances, deterministic reruns (byte-identical trees), model
   registry hash verification, schema checks, and golden fixture digests.
   Any mismatch fails.
2. **Reference CPU end-to-end lane:** build the current daemon/worker binary
   and pinned `doc-tools`/`search-api`/CPU-overlay images; start a daemon
   with a temp state dir and workers registered with labels `cpu` and
   `serve` (and a test-only `gpu` label/GPU=0 only for CPU-overlay embed
   project, never for the production definition); run
   `sandman validate`/`plan`/`apply` for all stage projects; execute
   `tools/run_reference.py` covering: filesystem ingest raw-1→raw-2→raw-3;
   pipeline runs + quality + stage promotions (including stale expected-head
   conflict); golden tree digests/counts; dedup/cache-hit rerun (zero datums
   processed, no new commit); degraded failure/quarantine and promotion
   refusal; model v1→v2 switch via CPU overlay; rollback drill; serving
   `/healthz`, `/v1/status`, `/v1/search` golden queries, `/v1/documents`,
   error paths; restart recovery and replay; backfill of raw history using
   the staged script. A future S3/MinIO connector lane (against a local
   MinIO/fake S3-compatible server) is a design target not implemented by
   the checked-in script. Store logs/JSON evidence artifacts on failure.
3. **Reference GPU lane (design target; not wired or claimed):** planned
   execution of the production `projects/embed/sandman.yaml` (placement
   `gpu`, `requests.gpu: 1`) on a runner with a `gpu` worker would verify
   placement on the GPU worker via explain, exact golden hashes on a pinned
   runner image and cross-backend vector tolerance, model v1/v2 vector
   outputs, cache hits, backfill + promotion/rollback, and search API
   results. No GPU lane currently exists in CI or release qualification;
   default CI executes no GPU work and missing GPU capacity is not reported
   as a qualification pass. The bounded CPU lane remains the required PR
   check.
4. **Regression gates:** any golden tree/vector/search mismatch, quality
   gate bypass, promotion of failed/quarantined producer, rollback failure,
   duplicate commit after restart, secret sentinel appearance, placement
   mismatch (CPU job on GPU-only worker or GPU request on non-GPU worker),
   non-deterministic output, or timeout fails the job with the stage,
   fixture, document, and expected/actual digest or vector delta. Test
   artifacts include sanitized stage outcome JSON, job/quality/promotion
   IDs, and tree digests (no secrets, no host paths).

## 10. Implementation bead map and acceptance checks

| Bead | Scope in this reference | Acceptance checks |
|---|---|---|
| `sandman-6au` | Fixtures/SHA256SUMS; `doc-tools` image; `extract` project/scripts/schema/quality; filesystem importer; raw golden outputs; CPU placement; failure fixtures and extraction tests. | `sandman validate` passes; fixed fixtures produce exact golden extract outputs; corrupt/encrypted fail deterministically; degraded low-confidence quarantines; filesystem ingest raw-1/2/3 snapshots; placement on `cpu` worker. |
| `sandman-gtz` | `normalize`, `chunk`, `embed` projects/scripts/model registry/pinned model artifacts/GPU placement/CPU CI overlay; deterministic normalization/chunking/vectors; dedup/cache-hit and model v1/v2 switching tests. | Exact golden normalized/chunk outputs and IDs; model v1 dim 64/v2 dim 96 exact CPU oracle/vector tolerance on GPU; repeated run cache hit; model switch produces new outputs without v1 reuse; GPU placement explains. |
| `sandman-p7y` | `search-index` and `search-api` projects/services; quality checks/quarantine config; promotion C1 evidence checks; rollback; serving API endpoints and reload; backfill driver and model-version backfill scenario. | Quality reject/quarantine prevents promotion; index golden/counts; promotion plan/apply/rollback with audit and serving reload; search golden queries/errors; staged backfill over raw history succeeds and final index promotable/rollbackable. |
| `sandman-6do` | `tools/verify_goldens.py`, `ci/expected-outcomes.json`, CI workflow/make target, bounded CPU/golden lane, failure drills, artifact reporting; GPU and MinIO lanes remain design targets. | CI runs the bounded reference workflow and fails on any injected regression (golden, quality, rollback, restart, duplicate commit, placement, secret leak, determinism); bounded runtime/timeouts. No GPU or MinIO qualification lane is wired or claimed. |
| `sandman-828` | Operator runbook/README referring to this spec: bootstrap, workers/labels, images/models, live flow, backfill, rollback, quarantine cleanup, CI run and troubleshooting ([operator runbook](../operations/reference-document-intelligence-runbook.md), [asset README](../../examples/document-intelligence/README.md)). | Documented commands reproduce the golden workflow on a clean deployment with required workers. |

---

## 11. Non-goals and limits

- The reference fixtures and tiny `mini-embed` models are small deterministic
  models for reproducible integration testing; they are not production-grade
  OCR/LLM quality claims. The bounded checked-in lane demonstrates fixture
  ingestion, deterministic CPU stages, GPU placement declarations, quality
  gates, promotion/rollback, backfill, serving, and failure recovery; real
  GPU execution, pinned container-image execution, and MinIO connector lanes
  remain design targets and are not qualified or claimed.
- No external network access, model downloads, cloud credentials, or
  third-party OCR API is required at runtime or in default CI. The design's
  MinIO lane would be local/self-contained, but it is not implemented in the
  checked-in workflow.
- Search serving is an in-memory exact cosine reference index over the
  promoted dataset; approximate vector databases, multi-tenant authz, and
  streaming ingestion are out of scope for this reference.
- Cross-repository promotion is not used; every promotion is same-repository
  branch CAS per ADR 0004, and service cutover happens by moving
  `search-index@production`.
