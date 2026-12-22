# Local document-intelligence example

A small, deterministic, single-machine workflow that takes a fixed document
corpus through extraction, normalization, chunking, and embedding on the
disposable loopback process backend, checks a versioned dataset contract, and
exercises failure/quarantine, incremental recovery, promotion, rollback, and
an optional GPU placement declaration.

The example reuses the checked-in fixtures, stage scripts, quality checks,
and `mini-embed-v1` model artifacts from
[`examples/document-intelligence/`](../document-intelligence/README.md)
unchanged. The OCR path is the documented `fixture-ocr-stub-v1` decoder and
`mini-embed-v1` is a tiny deterministic reference oracle, not a production
OCR/embedding-quality claim.

- **Design and expected-results contract:**
  [local document-intelligence specification](../../docs/examples/local-document-intelligence-specification.md)
- **Reused reference application and fixtures:**
  [document-intelligence reference](../../examples/document-intelligence/README.md)
- **Promotion and rollback contracts:**
  [dataset promotion](../../docs/guides/promotion.md) and
  [rollback runbook](../../docs/operations/rollback-runbook.md)

## Run the verification

From the repository root:

```sh
make test-local-document-intelligence
```

The target builds a fresh temporary `sandman` binary and runs
`scripts/local-document-intelligence-example-test.sh`, which invokes
`examples/local-document-intelligence/run_example.py --json`. You can also
run the driver directly against an existing binary:

```sh
python3 examples/local-document-intelligence/run_example.py \
  --sandman ./sandman --json
```

Requirements: Linux or macOS, the built `sandman` CLI, Python 3, POSIX
utilities, and a free loopback port. No Docker, Kubernetes, network access,
cloud account, external OCR service, or GPU is required. The driver starts a
disposable daemon on `127.0.0.1` with temporary state, waits for it to become
ready, and terminates and removes it on exit (pass `--keep-work` to retain
the temporary work directory and daemon log for inspection). `--outcomes
<path>` overrides the expected-outcomes manifest, for example to verify
that a corrupted expected digest fails the run.

When the checkout itself lives under `/tmp`, the driver exposes the
reference assets through a stable non-`/tmp` symlink because the process
backend translates container-style `/tmp` path arguments to the job temp
directory. Generated projects also set `PYTHONDONTWRITEBYTECODE=1` and use
only the declared `sandman/v1` project fields.

## What the driver verifies

1. **Offline checks:** `fixtures/SHA256SUMS`, `models/SHA256SUMS`, and
   `expected/SHA256SUMS` for the reference example; `sandman contract
   validate` for `contracts/document-embeddings-v1.json` (canonical hash
   `37e15d35148db69e1f1cda0df31ac9ad2d73c538546abc2e5984f50a68e558ba`);
   `sandman validate` for the four generated CPU stage projects and the
   optional GPU project.
2. **Contract and projects:** `sandman contract apply` assigns version 1,
   `sandman contract bind` binds `document-embeddings` to `embed@master`
   `docs/*/embeddings.jsonl`, and the four stage projects are applied to the
   disposable daemon.
3. **Initial dataset (`raw-1`):** `ingest.py` materializes the three-document
   snapshot; `watch --once --delete` publishes it and its tree digest is
   checked; extract, normalize, chunk, and embed run in dependency order
   through daemon jobs with passing quality contracts; each stage tree digest
   matches the pinned expected value; `embed@candidate` passes the path-scoped
   contract check with 3 records and 64-dimensional vectors; each stage
   `master` branch is bootstrapped from its accepted candidate commit.
4. **Intentional failure and quarantine (`degraded`):** the nine-document
   snapshot produces failed datums `corrupt-truncated` (`corrupt_pdf`) and
   `encrypted` (`encrypted_pdf`); `low-confidence-scan` extracts but fails
   the quality contract with `mean_confidence_below_min (0.4200 < 0.8500)`;
   the job settles `failure`/`quarantined` with `maxFailureRatio` (`2 of 9
   datums failed`) and `extract-contract` failing; the quarantine commit on
   `quarantine@quarantine-out` under `.quarantine` contains the
   seven-document staged payload with the pinned digest and no failed-datum
   directories; `extract@candidate`, all master branches, and downstream job
   sets are unchanged; promoting the failed producer revision with
   `--validation-policy require` is refused with
   `validation_failed`/`validation_unavailable` and no branch movement.
5. **Incremental recovery and promotion (`raw-3`):** the five-document
   snapshot adds `rotated-ticket`, `scanned-letter`, and `unicode-notice`,
   updates `scanned-receipt` to the `TOTAL 9.25` bytes, and removes
   `digital-invoice`; stages succeed with deterministic digests and reused
   datums reported as skipped; `embed@candidate` passes the contract check
   with 5 records; each stage is promoted with reviewed plan hash and head
   pins (`--validation-policy require`), producing completed audit records
   and the v2 `embed@master` tree digest.
6. **Rollback:** `promote rollback embed@master --dry-run` is reviewed and
   applied with `--expect-head`, `--expect-plan`, and `--downstream none`;
   `embed@master` returns to the exact v1 tree digest and three-document
   dataset, the v2 commit remains readable with the v2 tree digest, the
   promote and rollback records are listed and inspectable, upstream stage
   masters are unchanged, and a second rollback is refused with
   `rollback_unavailable`.
7. **Optional GPU placement:** the GPU project updates pipeline `embed` with
   `placement: gpu` and one requested GPU; `sandman explain pipeline embed
   --json` reports the GPU placement and the unplaceable reason naming the
   missing GPU worker/free GPU; no embed job succeeds and `embed@candidate`
   is unchanged (no CPU fallback, no fabricated GPU execution).

The driver exits `0` only when every assertion passes and emits one
schema-versioned JSON summary with the checks, digests, commits, promotion
records, and GPU placement result. A failed assertion exits non-zero naming
the failing check and the expected/actual digest or field.

## Files

```text
README.md                                   this walkthrough
contracts/document-embeddings-v1.json       path-scoped dataset contract
expected/outcomes.json                      expected snapshot/stage digests
run_example.py                              local driver and verifier
```

Supporting entry point:
[`scripts/local-document-intelligence-example-test.sh`](../../scripts/local-document-intelligence-example-test.sh)
and the `test-local-document-intelligence` Make target.
