# Document processing and search workflow example

An opt-in, single-machine end-to-end example that takes a small corpus of real
Markdown and plain-text documents through ingestion, real text extraction,
deterministic chunking, a content-addressed lexical search index, sandbox
pipeline execution, and a live HTTP search API.

The example runs entirely offline on a disposable loopback process-backend
daemon. It needs a built `sandman` CLI, Python 3 (standard library only), POSIX
utilities, and free loopback ports. It does not require Docker, Kubernetes,
network access, a cloud account, an external OCR/model service, or a GPU, and it
stores no secrets.

## Run

From the repository root, the opt-in Make target builds a fresh temporary
`sandman` CLI (so an installed binary cannot mask the checkout) and runs the
driver against a disposable loopback daemon:

```sh
make test-document-processing-search-example
```

The target is not part of `make test` or the deterministic
release-qualification gate. It is offline and deterministic, and CI runs it on
every push and pull request in `.github/workflows/examples.yml`. You can also
run the driver directly against an existing binary:

```sh
python3 examples/document-processing-search/run_example.py \
  --sandman ./sandman --json
```

`--sandman` may point at an installed binary; `--json` emits one
schema-versioned summary containing `checks`, structured `skips`, digests,
commits, index identity, and search/GPU results. `--keep-work` keeps the
temporary work directory and logs, and `--outcomes <path>` overrides the
expected-outcomes manifest to verify fail-closed behavior.

## What the driver verifies

1. **Pinned corpus and local determinism:** `corpus/SHA256SUMS` is verified;
   `scripts/ingest.py` pins the snapshot digest; extract, chunk, and index
   contracts pass; the full local pipeline is run twice and must be
   byte-identical and match `expected/outcomes.json`.
2. **Real extraction:** Markdown structure (headings, lists, quotes, links,
   inline code, fences) is converted to ordered plain text; plain-text titles
   are derived from the first non-empty line; invalid UTF-8, empty, binary, and
   unsupported inputs fail closed with stable `ERROR reason=...` lines and no
   partial output.
3. **Fail-closed indexing:** duplicate chunk IDs fail the index builder with no
   partial `index/` directory; tampering with `documents.jsonl` makes
   `check_index.py` recompute terms/statistics and reject the index.
4. **Sandbox daemon workflow:** generated projects are validated and applied;
   the corpus is published with `sandman watch`; extract, chunk, and index run
   as real pipeline jobs with passing quality contracts (`extract-contract`,
   `chunk-contract`, `index-contract`); each `candidate` commit is fetched and
   must match the local deterministic tree digest, then promoted to `master`.
5. **Live search API:** a stdlib HTTP service loads the fetched index and
   serves `/healthz`, `/v1/status`, `/v1/search`, `/v1/documents/{id}`,
   `/v1/index/manifest`, and `/metrics`. Golden queries assert top chunk,
   ordinal, score tolerance, match counts, k limits, `minScore` filtering,
   stopword-only empty results, document metadata, invalid-query/404/405 error
   paths, and non-leaking metrics. An invalid manifest is rejected atomically
   while the last valid index keeps serving; restoring a valid manifest
   recovers to `ready`.
6. **Optional hardware placement:** a GPU-placed index project is applied
   (pipeline version advances) and `explain pipeline index` must report
   `placement: gpu`, `gpuRequest: 1`, no eligible worker, and the missing-GPU
   reason. No job executes and `index@candidate` is unchanged (no CPU fallback).

## Skipped reporting

The JSON summary carries an explicit `skips` array; nothing unavailable is
silently treated as passed:

- `hardware.gpu` — `status: skipped`, `reason: no_gpu_worker`: the GPU overlay
  is validated and reported unplaceable; no GPU kernel runs and no CPU fallback
  is fabricated.
- `network.external` — `status: skipped`, `reason: offline_by_design`: the
  daemon and search API bind ephemeral `127.0.0.1` ports only; no outbound
  network or external service is used.

## Limits

- **Corpus format:** the example processes Markdown and plain-text documents
  only. It is not a PDF/OCR pipeline; the text extraction path is a real local
  parser for these formats, not a fixture OCR stub or a production document
  converter.
- **Search quality:** the index is a deterministic lexical TF-IDF cosine model
  with a fixed stopword list and word-boundary chunking. It is not a semantic
  embedding model and does not match synonyms or paraphrases without shared
  terms.
- **Process backend:** CPU stages are intentionally unplaced because the
  disposable process backend executes unplaced work locally; the GPU project is
  declaration/placement reporting only. Container image execution and real GPU
  execution are outside this example's scope.
- **Bounds:** the checked-in corpus is tiny and bounded; scores and digests are
  pinned for this corpus and analyzer version. Resource enforcement, multi-node
  placement, and production-size indexing are not exercised here.
- **Platforms:** Linux and macOS only (POSIX host); when the checkout lives
  under `/tmp`, script paths are staged through a stable non-`/tmp` symlink for
  the process backend.

## Files

```text
README.md                       this walkthrough
corpus/                         four real Markdown/plain-text documents + SHA256SUMS
expected/outcomes.json          pinned snapshot/stage digests, index identity, query expectations
run_example.py                  opt-in driver, deterministic assertions, skip reporting
scripts/textutil.py             shared analyzer/tokenization helpers
scripts/ingest.py               corpus snapshot ingestion with checksum verification
scripts/extract.py              Markdown/text extraction with fail-closed reasons
scripts/check_extract.py        extract-contract quality check
scripts/chunk.py                deterministic overlapping word-token chunking
scripts/check_chunk.py          chunk-contract quality check
scripts/indexlib.py             index format, builder, validator, query scoring
scripts/build_index.py          content-addressed lexical index builder
scripts/check_index.py          index-contract quality check (recomputes statistics)
scripts/search_api.py           live stdlib HTTP search service with atomic reload
```
