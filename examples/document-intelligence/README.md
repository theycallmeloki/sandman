# Document-intelligence reference application

This directory contains the checked-in, continuously tested document
reference application: deterministic fixture corpus ingestion, CPU
extraction, normalization, chunking, GPU-placed embeddings, quality gates
and quarantine, promotion/rollback, deterministic search-index builds, and a
live HTTP search service.

- **Design contract:** [../../docs/guides/reference-document-intelligence.md](../../docs/guides/reference-document-intelligence.md)
- **Component reference and fixture details:** [../../docs/guides/document-ingestion-reference.md](../../docs/guides/document-ingestion-reference.md)
- **End-to-end operator runbook:** [../../docs/operations/reference-document-intelligence-runbook.md](../../docs/operations/reference-document-intelligence-runbook.md)

The reference is offline and deterministic. It needs Python 3 (and Go for
the bounded CLI/daemon checks); it does not need Docker, Kubernetes, network
access, a cloud connector, or a real GPU. The committed OCR path is a fixture
decoder stub and the `mini-embed` models are tiny pinned oracles, not
production-quality OCR/embedding claims; see the limits in the runbook.

## Layout

```text
sandman.yaml                    project document-intelligence-reference:
                                ingest (spout), extract (cpu), ocr-gpu (gpu)
projects/normalize/sandman.yaml docs-normalize / normalize (cpu)
projects/chunk/sandman.yaml     docs-chunk / chunk (cpu)
projects/embed/sandman.yaml     docs-embed / embed (gpu, mini-embed-v1)
projects/index/sandman.yaml     docs-index / search-index (cpu)
projects/serve/sandman.yaml     docs-serve / search-api (serve service)
ci/cpu-overlay/sandman.yaml     test-only CPU embed overlay (no GPU request)
fixtures/corpus/                valid PDF/PNG source bytes
fixtures/degraded/              corrupt, encrypted, low-confidence fixtures
fixtures/updates/               changed receipt used by raw-3
fixtures/ingest-sequence/       raw-1, raw-2, raw-3, degraded manifests
fixtures/ocr-catalog.json       deterministic fixture OCR lookup table
fixtures/SHA256SUMS             pinned fixture digests
models/embedding-models.json    pinned mini-embed v1 (dim 64) / v2 (dim 96)
models/SHA256SUMS               pinned model artifact digests
scripts/                        ingest, extract, normalize, chunk, embed,
                                search_index, search_api, checks, run_local
expected/                       immutable stage/search goldens and summaries
```

`raw-2` is the six-document golden snapshot (`digital-report`,
`digital-invoice`, `scanned-receipt`, `scanned-letter`, `rotated-ticket`,
`unicode-notice`). `raw-3` updates `scanned-receipt` and removes
`digital-invoice`. `degraded` adds `corrupt-truncated`, `encrypted`, and
`low-confidence-scan` for failure/quarantine drills.

## Bounded validation

Run from the repository root:

```sh
make test-reference-document-intelligence
```

The target builds a fresh temporary CLI binary and runs
`scripts/document-intelligence-reference-test.sh`: fixture/golden/model
checksum verification, `sandman validate`, deterministic ingestion and
stage goldens, degraded failure reasons, placement-plan checks, process-
backend CPU stage execution, embedding dedup and model v1→v2 switching, and
live `search-api` serving/error/reload checks. The root Go fixture covers
quality quarantine, promotion/rollback, and serving reload:

```sh
go test -run '^TestReferenceDocumentIntelligence' -count=1 .
```

See the [operator runbook](../../docs/operations/reference-document-intelligence-runbook.md)
for the no-daemon local walkthrough, a live deployment flow, promotion and
rollback, monitoring, troubleshooting, limits, and cleanup.
