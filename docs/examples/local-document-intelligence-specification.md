# Local document-intelligence example specification

Status: Design — specification and expected results for a proposed
single-machine document-intelligence example. The Sandman commands, project
and quality schemas, dataset contracts, watch snapshots, and promotion
contracts referenced here are implemented current behavior; the example
directory, contract document, driver, expected-outcomes manifest, and
automated target described below are proposed additions and are marked
**Proposed**.

## Purpose

This document specifies a small, deterministic, single-machine example that
takes a fixed small document corpus through PDF/image extraction,
normalization, chunking, and embedding, validates the result through pipeline
quality gates and a versioned dataset contract, and publishes a versioned
embedding dataset. It then exercises:

- an incremental document change (add, update, and delete in one snapshot);
- an intentional extraction/quality failure and recovery;
- promotion of a new dataset version and rollback to the prior version; and
- an optional GPU placement declaration for the embedding stage.

The example reuses the checked-in deterministic fixtures, scripts, and model
artifacts from [`examples/document-intelligence/`](../../examples/document-intelligence/README.md)
so there is one source of fixture bytes and stage behavior. It does not
replace the broader reference project documented in
[reference-document-intelligence.md](../guides/reference-document-intelligence.md);
it is the smaller local workflow a reader or implementer can run and verify
on one host without Docker or a GPU.

Grounding references:

- [Project definitions](../guides/project-definition.md) (`sandman.yaml`)
- [Pipelines](../guides/pipelines.md) and [watch snapshots](../guides/watch.md)
- [Pipeline quality gates](../reference/quality-gates.md)
- [Dataset contracts](../guides/dataset-contracts.md)
- [Dataset promotion](../guides/promotion.md) and the
  [rollback runbook](../operations/rollback-runbook.md)
- [Document-ingestion reference components](../guides/document-ingestion-reference.md)
- [JSON output contracts](../reference/json-contracts.md) and
  [CLI reference](../reference/cli-reference.md)
- [Product positioning](../concepts/product-positioning.md)

## 1. Example assets

### 1.1 Reused checked-in assets

The example uses these existing files unchanged:

| Asset | Use |
| --- | --- |
| `examples/document-intelligence/fixtures/ingest-sequence/raw-1.json` | Initial three-document snapshot (`digital-invoice`, `digital-report`, `scanned-receipt`). |
| `examples/document-intelligence/fixtures/ingest-sequence/raw-3.json` | Incremental five-document snapshot (adds `rotated-ticket`, `scanned-letter`, `unicode-notice`; updates `scanned-receipt`; removes `digital-invoice`). |
| `examples/document-intelligence/fixtures/ingest-sequence/degraded.json` | Nine-document failure snapshot (six valid documents plus `corrupt-truncated`, `encrypted`, `low-confidence-scan`). |
| `examples/document-intelligence/fixtures/SHA256SUMS`, `fixtures/ocr-catalog.json` | Pinned source bytes and deterministic fixture OCR table. |
| `examples/document-intelligence/scripts/ingest.py` | Deterministic full-snapshot tree builder used to materialize `raw-1`, `raw-3`, and `degraded` before publishing. |
| `examples/document-intelligence/scripts/extract.py`, `normalize.py`, `chunk.py`, `embed.py` | Stage transforms for extraction, normalization, chunking, and embeddings. |
| `examples/document-intelligence/scripts/check_extract.py`, `check_normalize.py`, `check_chunk.py`, `check_embed.py` | Stage quality-check commands. |
| `examples/document-intelligence/scripts/run_local.py` | Optional no-daemon deterministic stage verification. |
| `examples/document-intelligence/models/embedding-models.json`, `models/mini-embed-v1/`, `models/SHA256SUMS` | Pinned `mini-embed-v1` (64-dimensional, `revision: v1`) deterministic embedding oracle. |
| `examples/document-intelligence/expected/outcomes.json` | Existing golden outcomes for ingestion, extraction, normalization, chunking, and embedding when reproducing the larger reference. |

The OCR path is the documented `fixture-ocr-stub-v1` decoder, not a production
OCR engine; `mini-embed-v1` is a small deterministic reference model, not a
production embedding-quality claim.

### 1.2 Proposed additions

All of the following are **Proposed** and do not exist until the example is
implemented:

| Proposed path | Purpose |
| --- | --- |
| `examples/local-document-intelligence/README.md` | Short operator walkthrough and expected results for the local example. |
| `examples/local-document-intelligence/contracts/document-embeddings-v1.json` | Path-scoped dataset contract for the final embedding JSONL dataset. |
| `examples/local-document-intelligence/expected/outcomes.json` | Machine-readable expected digests and assertions used by the driver. |
| `examples/local-document-intelligence/run_example.py` | Local driver/verifier: materializes stage project files with checkout-relative absolute command paths, starts a loopback process-backend daemon, runs the workflow, verifies every expected result, and cleans up. |
| `scripts/local-document-intelligence-example-test.sh` and Make target `test-local-document-intelligence` | Bounded automated verification entry point that builds a temporary CLI binary and runs the driver. |

No fixture bytes, model artifacts, stage scripts, or existing check scripts
are modified.

## 2. Runtime model and local environment

The local example runs on one loopback host with no Docker, network, or GPU:

- Build the current CLI: `CGO_ENABLED=0 go build -trimpath -o /tmp/sandman .`
  (or use an installed `sandman` binary).
- Use Python 3.12 (matching the reference workflow) and the host `python3`.
- Start a disposable control plane on an ephemeral loopback port with a
  temporary state directory:

  ```sh
  sandman daemon \
    -state "$WORK/state" \
    -port "$PORT" \
    -bind 127.0.0.1 \
    -no-mdns \
    -name local-doc-intel \
    -runner process \
    -job-retention 0 \
    -job-view-retention 0
  ```

  Wait until `sandman -addr 127.0.0.1:$PORT version` answers with daemon
  information (not an unreachable message), and terminate the daemon in a
  cleanup trap.

- Set the deterministic environment for every command:
  `PYTHONDONTWRITEBYTECODE=1`, `PYTHONHASHSEED=0`, `TZ=UTC`,
  `LC_ALL=C.UTF-8`, and `LANG=C.UTF-8`. Clear inherited `SANDMAN_ADDR`,
  `SANDMAN_AUTH_*`, and other host control-plane variables before starting
  children, and address the disposable daemon explicitly with
  `-addr 127.0.0.1:$PORT`.
- The default stage projects omit `placement` and GPU requests, so jobs run
  on the daemon's local process runner. The declared image
  `python:3.12-slim` is required by the project schema and recorded as the
  declared image, but the process backend executes the host `python3` command
  and does not pull or run a container.
- The process backend translates container-style `/tmp` paths in command
  arguments to the job temporary directory. If the repository checkout is
  under `/tmp`, the driver must expose the example assets through a stable
  non-`/tmp` symlink (for example under `/dev/shm` or `$HOME`, as the
  existing reference test does) and use that absolute path in generated
  project commands and environment values.

The existing `sandman dev` command applies one project file and runs its
primary pipeline; this example uses an explicit disposable daemon because it
applies several stage projects, observes automatic downstream triggers, and
exercises promotion and rollback.

## 3. Proposed stage project definitions

The driver materializes four stage project files under `$WORK/projects/` with
absolute paths to the checkout's unchanged scripts, fixtures, and model
registry. Each project validates offline with `sandman validate` and uses the
same strict schema as any project definition.

| Project `name` | Pipeline | Input (`repo@branch`, glob) | Command (host absolute path) | Extra env | Quality required paths | Quality check |
| --- | --- | --- | --- | --- | --- | --- |
| `local-doc-intel-extract` | `extract` | `documents-raw@master`, `/docs/*` | `python3 <repo>/examples/document-intelligence/scripts/extract.py` | `OCR_CATALOG=<fixtures>/ocr-catalog.json`, `OCR_ENGINE=fixture-ocr-stub-v1` | `docs/*/extract.json`, `docs/*/extract.summary.json` | `extract-contract`: `check_extract.py --root .` |
| `local-doc-intel-normalize` | `normalize` | `extract@master`, `/docs/*` | `python3 <repo>/examples/document-intelligence/scripts/normalize.py` | — | `docs/*/normalized.json`, `docs/*/text.txt` | `normalize-contract`: `check_normalize.py --root .` |
| `local-doc-intel-chunk` | `chunk` | `normalize@master`, `/docs/*` | `python3 <repo>/examples/document-intelligence/scripts/chunk.py` | — | `docs/*/chunks.jsonl`, `docs/*/chunks.manifest.json` | `chunk-contract`: `check_chunk.py --root .` |
| `local-doc-intel-embed` | `embed` | `chunk@master`, `/docs/*` | `python3 <repo>/examples/document-intelligence/scripts/embed.py` | `EMBED_MODEL=mini-embed-v1`, `EMBED_DEVICE=cpu`, `EMBED_MODEL_REGISTRY=<models>/embedding-models.json` | `docs/*/embeddings.jsonl`, `docs/*/embeddings.manifest.json` | `embed-contract`: `check_embed.py --root . --registry <models>/embedding-models.json` |

All four share the following declarations:

- `apiVersion: sandman/v1`, `kind: Project`.
- `image: doc-tools` mapped to `python:3.12-slim`.
- Deterministic env: `PYTHONHASHSEED: "0"`, `TZ: UTC`, `LC_ALL: C.UTF-8`,
  `LANG: C.UTF-8`.
- `outputBranch: candidate`, `datumTries: 1`; timeouts `datumTimeout: 1m`,
  `jobTimeout: 5m` (embed may use `datumTimeout: 2m`, `jobTimeout: 10m`).
- Repositories: the upstream repository named in the input table plus a
  `quarantine` repository. Pipeline names must not collide with declared
  repository names, which is why each stage is a separate project file.
- Quality block:

  ```yaml
  quality:
    minFiles: 1
    minDatums: 1
    maxFailureRatio: 0
    requiredPaths:
      - "docs/*/extract.json"
      - "docs/*/extract.summary.json"
    checks:
      - name: extract-contract
        command: ["python3", "<repo>/examples/document-intelligence/scripts/check_extract.py", "--root", "."]
        timeout: 1m
    quarantine:
      enabled: true
      onFailure: quarantine
      repository: quarantine
      branch: quarantine/out
      pathPrefix: .quarantine
  ```

  The normalize, chunk, and embed projects use their corresponding required
  paths and check commands from the table. A quarantine branch declared as
  `quarantine/out` is normalized by the control plane to the single store
  branch `quarantine-out`; quarantine evidence paths are prefixed with
  `.quarantine`.

- The default local profile declares no `placement` and no `gpu` request.
  It runs on the process backend; no production fallback behavior is implied
  for a GPU-placed pipeline.

A complete representative extract project file (the other stages differ only
in the table fields above):

```yaml
apiVersion: sandman/v1
kind: Project
name: local-doc-intel-extract
repos:
  - name: documents-raw
    description: Full document snapshots published by the local example.
  - name: quarantine
    description: Failed quality-gate outputs retained as evidence.
images:
  - name: doc-tools
    image: python:3.12-slim
inputs:
  - name: documents
    repo: documents-raw
    branch: master
    glob: "/docs/*"
pipelines:
  - name: extract
    image: doc-tools
    input: documents
    cmd: ["python3", "<repo>/examples/document-intelligence/scripts/extract.py"]
    env:
      PYTHONHASHSEED: "0"
      TZ: UTC
      LC_ALL: C.UTF-8
      LANG: C.UTF-8
      OCR_CATALOG: "<repo>/examples/document-intelligence/fixtures/ocr-catalog.json"
      OCR_ENGINE: fixture-ocr-stub-v1
    outputBranch: candidate
    datumTries: 1
    datumTimeout: 1m
    jobTimeout: 5m
    quality:
      minFiles: 1
      minDatums: 1
      maxFailureRatio: 0
      requiredPaths:
        - "docs/*/extract.json"
        - "docs/*/extract.summary.json"
      checks:
        - name: extract-contract
          command:
            - python3
            - "<repo>/examples/document-intelligence/scripts/check_extract.py"
            - --root
            - .
          timeout: 1m
      quarantine:
        enabled: true
        onFailure: quarantine
        repository: quarantine
        branch: quarantine/out
        pathPrefix: .quarantine
```

### 3.1 Optional GPU placement profile (**Proposed**)

An alternate generated project `local-doc-intel-embed-gpu` updates the same
pipeline name `embed` (same `embed` output repository) with GPU placement.
It uses the same command, output contract, and quality block as the local
embed project, with:

```yaml
resources:
  - name: gpu-embed
    requests:
      cpu: 4
      memory: 8G
      disk: 8G
      gpu: 1
    limits:
      cpu: 8
      memory: 16G
pipelines:
  - name: embed
    image: doc-tools
    input: chunks
    placement: gpu
    resources: gpu-embed
    # same cmd/outputBranch/timeouts/quality as local-doc-intel-embed;
    # env adds EMBED_DEVICE: gpu
```

Applying this file updates pipeline `embed` to a new pipeline version with
`placement: gpu` and `requests.gpu: 1`. Without a registered worker bearing
label `gpu` and a free GPU, `sandman explain pipeline embed --json` reports
the placement label `gpu`, `gpuRequest: 1`, and a waiting/refusal reason
naming the missing GPU worker (the existing reference documentation records
the deterministic reason `no execution host bearing placement label "gpu"
with 1 free GPUs`). The pipeline must not fall back to CPU. The default
automated verification validates this project definition and checks the
unplaceable plan; it never fabricates GPU execution.

## 4. Proposed dataset contract

**Proposed** `examples/local-document-intelligence/contracts/document-embeddings-v1.json`:

```json
{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "document-embeddings",
  "description": "Local document-intelligence embedding dataset (mini-embed-v1, 64 dimensions).",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "schemaVersion", "type": "int64"},
      {"name": "chunkId", "type": "string", "constraints": {"minLength": 1, "maxLength": 64}},
      {"name": "documentId", "type": "string"},
      {"name": "ordinal", "type": "int64", "constraints": {"minimum": 0}},
      {"name": "model", "type": {"type": "struct", "fields": [
        {"name": "name", "type": "string"},
        {"name": "revision", "type": "string"},
        {"name": "dim", "type": "int64"},
        {"name": "preprocessingVersion", "type": "string"},
        {"name": "weightsSha256", "type": "string"},
        {"name": "tokenizerSha256", "type": "string"}
      ]}},
      {"name": "vector", "type": {"type": "list", "element": "float64"}},
      {"name": "vectorSha256", "type": "string"},
      {"name": "norm", "type": "float64"}
    ],
    "primaryKey": ["chunkId"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {
    "recordCount": {"min": 1, "max": 1000},
    "maxNullRatio": 0,
    "fieldExpectations": {"chunkId": {"unique": true}},
    "embedding": {"field": "vector", "dimensionality": 64}
  }
}
```

The document validates offline with `sandman contract validate` and has
canonical content hash
`37e15d35148db69e1f1cda0df31ac9ad2d73c538546abc2e5984f50a68e558ba`.
`contract apply` assigns it immutable version `1`. The default required
contract check families are `format`, `schema`, `compatibility`, and
`expectations`; `drift` is skipped unless enabled.

Bind the contract to the canonical dataset path:

```sh
sandman contract bind \
  --contract document-embeddings \
  --repo embed --branch master \
  --path 'docs/*/embeddings.jsonl'
```

Before each promotion of `embed@candidate`, evaluate the contract against the
candidate revision explicitly with the path-scoped check:

```sh
sandman contract check embed@candidate \
  --contract document-embeddings \
  --path 'docs/*/embeddings.jsonl' --json
```

Expected report: `outcome: "pass"`, `complete: true`, `truncated: false`,
`gaps: []`, checks `format`/`schema`/`compatibility`/`expectations` all
`passed`, `drift` `skipped`, and `profile.records` equal to the dataset
record count (`3` for `raw-1`, `5` for `raw-3`). The contract is intentionally
evaluated through the bound path-scoped check rather than a pipeline
`quality.contract` declaration: pipeline-declared contracts evaluate the
whole staged output view, while each embedding document directory also
contains an `embeddings.manifest.json` manifest that does not have JSONL
format.

## 5. Publishing snapshots, versions, and rollback

### 5.1 Full-snapshot publication

`examples/document-intelligence/scripts/ingest.py` produces a deterministic
full snapshot tree (`docs/<documentId>/source.*`, `source.json`, and
`.sandman/ingest-manifest.json`) whose tree digest matches the checked-in
`expected/outcomes.json` values. Publish each snapshot as the exact tree of
`documents-raw@master` with the implemented one-shot watch sync:

```sh
sandman watch --once --delete \
  --state "$WORK/documents-watch.json" \
  "$WORK/raw-<snapshot>" documents-raw@master
```

`--delete` removes remote paths that are absent from the source snapshot so
updates and removals propagate in one commit. A plain `sandman put` replaces
only the destination paths it uploads and does not delete omitted paths, so
this example uses `watch --once --delete` for complete snapshots. Keep the
watch journal outside the snapshot directory and reuse the same journal
across the sequence. The published commit's tree digest must equal the
snapshot digest from the expected-outcomes table.

After publication, wait for the downstream job closure to settle:

```sh
sandman flush commit documents-raw@master --timeout 5m
```

Individual stage progress can be inspected with `sandman job list <stage>
--json`, `sandman job inspect <job-id> --json`, `sandman branch inspect
<repo> candidate`, and `sandman get <repo>@candidate -o <dir>`.

### 5.2 Initial dataset version (`raw-1`)

Every stage writes its normal output to `candidate`; downstream stages read
their upstream stage's `master` branch. Promotion is a same-repository branch
compare-and-swap and requires the destination branch to already exist with a
finished head. For the first dataset version, bootstrap each stage's
`master` branch from its accepted candidate commit after checking its job
quality evidence, tree digest, and (for `embed`) the dataset contract:

```sh
# After extract succeeds and its candidate tree is verified:
sandman branch create extract master "$EXTRACT_V1"
# Creating extract@master triggers normalize; continue in order.
sandman branch create normalize master "$NORMALIZE_V1"
sandman branch create chunk master "$CHUNK_V1"
sandman branch create embed master "$EMBED_V1"
```

Order is important: each branch creation advances the next stage's watched
`master` input and triggers the next job. Wait for each job and verify its
candidate before creating the next branch.

Expected v1 dataset (`raw-1`): three documents (`digital-invoice`,
`digital-report`, `scanned-receipt`), three chunks/embeddings total (one
chunk per document), embedding dimension 64, `embed@master` tree digest
`a3556dd27d1b2b311a86db51a254bb25e9b1cacf91bb5d2b62548dff2a80fc7d`.

### 5.3 Intentional failure and quarantine (`degraded`)

After v1 is published, publish the degraded snapshot and let the existing
`extract` pipeline process it:

```sh
sandman watch --once --delete --state "$WORK/documents-watch.json" \
  "$WORK/raw-degraded" documents-raw@master
sandman flush commit documents-raw@master --timeout 5m
```

Expected behavior:

- `extract` settles `failure` with `quality.state: "quarantined"`,
  `quality.passed: false`, `quality.quarantined: true`, and a quarantine
  commit on repository `quarantine`, branch `quarantine-out`, prefix
  `.quarantine`.
- The failed check list includes `maxFailureRatio` (`2 of 9 datums failed`,
  ratio `0.2222` exceeding `0.0000`) and `extract-contract` (exit code 1).
- Failed datums are `corrupt-truncated` (exit 2, reason `corrupt_pdf`) and
  `encrypted` (exit 2, reason `encrypted_pdf`); neither contributes partial
  output. `low-confidence-scan` completes extraction but fails the contract
  check with `mean_confidence_below_min (0.4200 < 0.8500)`.
- The argument-free local contract invocation confirms the quality failure:

  ```sh
  python3 examples/document-intelligence/scripts/check_extract.py \
    --root "$WORK/extract-degraded" --input "$WORK/raw-degraded"
  # stderr:
  # check_extract: low-confidence-scan: mean_confidence_below_min (0.4200 < 0.8500)
  # check_extract: FAILED with 1 error(s)
  # exit code 1
  ```

  The successful-datum staged payload copied under `.quarantine/` contains
  the seven successful document directories (all valid documents plus
  `low-confidence-scan`) and has unprefixed payload tree digest
  `e4ebb3367c7d5da42918ce9b901eb6916b97cf9ae13dfb6c3fb23935abbddabc`;
  there is no `docs/corrupt-truncated` or `docs/encrypted` directory.

- `extract@candidate` remains at the previously published v1 commit (or is
  absent if no prior candidate existed); downstream `normalize`, `chunk`,
  and `embed` jobs are not triggered; `extract@master` does not move.
- Promoting the failed/quarantined producer revision under
  `--validation-policy require` is refused with `validation_failed` (or a
  plan blocking entry naming `validation_failed`/`validation_unavailable`);
  no destination branch moves.

Recovery uses the known-good incremental snapshot (`raw-3`), not editing or
disabling the quality contract.

### 5.4 Incremental change, recovery, and v2 promotion (`raw-3`)

Publish `raw-3` with the same watch sync and flush:

```sh
sandman watch --once --delete --state "$WORK/documents-watch.json" \
  "$WORK/raw-3" documents-raw@master
sandman flush commit documents-raw@master --timeout 5m
```

This both recovers from the degraded failure and applies the incremental
document change: three documents are added, `scanned-receipt` is updated to
the `TOTAL 9.25` bytes (`fixtures/updates/scanned-receipt.png`), and
`digital-invoice` is removed. Expected dataset: five documents
(`digital-report`, `rotated-ticket`, `scanned-letter`, `scanned-receipt`,
`unicode-notice`), five chunks/embeddings total.

Advance each stage through promotion in dependency order:

```sh
sandman promote plan extract@candidate --to extract@master \
  --validation-policy require --json
# Read expectedDestinationHead, resultRevision, and planHash from the plan.
sandman promote apply extract@candidate --to extract@master \
  --expect-head "$EXPECTED_HEAD" --expect-plan "$PLAN_HASH" \
  --validation-policy require --idempotency-key local-doc-intel-extract-v2 --json
sandman flush commit extract@master --timeout 5m
```

Repeat the same plan/apply pattern for `normalize`, `chunk`, and `embed`,
waiting for each stage's new candidate before planning its promotion. Use a
unique idempotency key per apply. Before promoting `embed`, run the
path-scoped contract check on `embed@candidate` and require `outcome: "pass"`
with five records.

Expected successful promotion record: `action: "promote"`,
`status: "completed"`, `result.applied: true`, `result.branchMoved: true`,
`destination.priorHead` equal to the v1 commit and
`destination.resultingHead`/`resultRevision` equal to the validated v2
commit, and a recorded validation outcome with no blocking checks.

### 5.5 Rollback to the prior dataset

After v2 is promoted, preview and apply a rollback of the final dataset
branch:

```sh
sandman promote rollback embed@master --dry-run --json
# Review expectedDestinationHead (v2), resultRevision (v1), planHash,
# downstreamPolicy (none), and downstream entries.
sandman promote rollback embed@master \
  --expect-head "$V2_COMMIT" \
  --expect-plan "$ROLLBACK_PLAN_HASH" \
  --downstream none \
  --idempotency-key local-doc-intel-rollback-v1 --json
```

Expected results:

- Rollback record has `action: "rollback"`, `status: "completed"`,
  `result.applied: true`, `result.branchMoved: true`, `result.toHead` equal
  to the v1 commit, and no error.
- `embed@master` now resolves to the v1 commit; downloading it yields the
  v1 tree digest
  `a3556dd27d1b2b311a86db51a254bb25e9b1cacf91bb5d2b62548dff2a80fc7d`
  and the three `raw-1` document directories. The v2 commit remains
  immutable and readable by its commit ID.
- `sandman promote inspect <rollback-promotion-id>` and `sandman promote
  list --destination embed@master --json` show the completed promote and
  rollback records.
- A second rollback without a new promotion is refused with
  `rollback_unavailable` (`already_rolled_back`).
- Rollback is per repository. With `--downstream none`, upstream stage
  branches (`extract@master`, `normalize@master`, `chunk@master`) are not
  moved; an operator who wants the whole pipeline history aligned can roll
  each stage back in reverse order, but the versioned embedding dataset is
  restored by the `embed@master` rollback alone.

### 5.6 Optional GPU placement check

After the CPU workflow and rollback checks, apply the proposed GPU embed
project to the disposable daemon and run:

```sh
sandman validate "$WORK/projects/embed-gpu.yaml"
sandman apply "$WORK/projects/embed-gpu.yaml" --json
sandman explain pipeline embed --json
```

Expected: `explain` reports `placement.label: "gpu"`,
`placement.gpuRequest: 1` (and the `gpu-embed` resource request), and a
waiting/refusal reason naming the missing GPU worker/free GPU. No embed job
runs and no CPU fallback occurs. If an operator supplies a real GPU worker
(`sandman worker -control http://127.0.0.1:$PORT -name gpu-worker-1 -label
gpu -gpu 0 ...`) with an image containing the checked-in scripts and model
artifacts at the configured paths, the same deterministic `embed.py` runs
with `EMBED_DEVICE=gpu`; because the script is a deterministic fixture oracle,
its output tree must match the CPU golden digest
`fc8319dd7f82e3de8ca7ef37fd5001d9ae9dfcf5d3890c6c28055a0dd604096a`
for `raw-3`. This GPU execution is optional, not claimed by default
verification, and makes no hardware-performance or production-model claim.

## 6. Deterministic expected results

Tree digest definition (same as the existing document-intelligence goldens):
SHA-256 over the concatenation of sorted lines
`<relative_path>\t<byte_size>\t<file_sha256>\n` for every regular file in the
tree; no timestamps, random IDs, or host paths appear in outputs. Commit IDs
vary between runs and are never asserted literally; assert branch content,
tree digests, job/quality/contract fields, and audit semantics instead.
Stage outputs are canonical UTF-8/LF JSON/JSONL/text.

### 6.1 Snapshot digests (`expected/outcomes.json` from the existing reference)

| Snapshot | Documents | Tree SHA-256 |
| --- | --- | --- |
| `raw-1` | 3: `digital-invoice`, `digital-report`, `scanned-receipt` | `46fea2b5a900edd414b7825d5867745f8d136003fcb15f312e07fb4d3d9ccc77` |
| `raw-3` | 5: `digital-report`, `rotated-ticket`, `scanned-letter`, `scanned-receipt`, `unicode-notice` | `b6049d495d972ac0adf99f9fa84225c6575cbbc3ce87698e5d19c75e8285f648` |
| `degraded` | 9: six valid plus `corrupt-truncated`, `encrypted`, `low-confidence-scan` | `6df2a08ab81a9a8c04093349992eb427dfee6fa93e5668e14c36d8b6e63dd76c` |

`documents-raw@master` after each watch sync must have the corresponding
snapshot tree digest. `raw-1` and `raw-3` contain one chunk and one embedding
per document (3 and 5 total respectively).

### 6.2 Stage tree digests for the local example

| Corpus | `extract` | `normalize` | `chunk` | `embed` (`mini-embed-v1`) |
| --- | --- | --- | --- | --- |
| `raw-1` (v1) | `19b3f61ce850f235fa949683346aebc2af6c6f2ef6c3bd055d06d20447507fd0` | `dd8c016642da59bd585f852fa5775263734444f1ec45b213ae0f0a58daaeeb82` | `7092f8f3a2d854560b144fb3f1437dd8b4b79ee039ab3ce0dba5c95c928111e4` | `a3556dd27d1b2b311a86db51a254bb25e9b1cacf91bb5d2b62548dff2a80fc7d` |
| `raw-3` (v2) | `242d743a2ea4bc7504b765b1f7c055ca9c27175fbc2a43453f95f025f1e26d8e` | `42458191ac4077009d5c03d117eab7e5ea8835bd999dbd0919cb4eec9e28ee7d` | `0d6bdba29fd58b131c235a9d8135f92b2cd7cd27cf066eb6119b94e349ce4768` | `fc8319dd7f82e3de8ca7ef37fd5001d9ae9dfcf5d3890c6c28055a0dd604096a` |

These digests are produced by the unchanged `extract.py`, `normalize.py`,
`chunk.py`, and `embed.py` with the deterministic environment and are
independent of whether a stage runs through `run_local.py` or the daemon's
process backend. Every stage job must report quality `passed: true`,
`quarantined: false`, with its named contract check (`extract-contract`,
`normalize-contract`, `chunk-contract`, `embed-contract`) passing.

### 6.3 Failure, contract, and audit expectations

| Check | Expected |
| --- | --- |
| Degraded extract datum outcomes | `corrupt-truncated`: failed, exit 2, reason `corrupt_pdf`; `encrypted`: failed, exit 2, reason `encrypted_pdf`; the seven remaining datums succeed, including `low-confidence-scan`. |
| Degraded quality failure | Job quality `state: "quarantined"`, `passed: false`, `quarantined: true`; failed checks include `maxFailureRatio` and `extract-contract`; the `extract-contract` check output/logs report `low-confidence-scan: mean_confidence_below_min (0.4200 < 0.8500)`; quarantine commit on `quarantine@quarantine-out` under `.quarantine`; `extract@candidate` unchanged; downstream not triggered. |
| Dataset contract | `document-embeddings` version 1, canonical hash `37e15d35148db69e1f1cda0df31ac9ad2d73c538546abc2e5984f50a68e558ba`; report `outcome: "pass"`, `complete: true`, `gaps: []`, `format`/`schema`/`compatibility`/`expectations` passed, `drift` skipped; `profile.records` 3 for v1 and 5 for v2; embeddings dimension 64. |
| Version promotion | v2 promotion records `action: "promote"`, `status: "completed"`, `result.applied: true`, `result.branchMoved: true`, prior head = v1 commit, result revision = v2 commit, no blocking validation. |
| Rollback | `action: "rollback"`, `status: "completed"`, destination `embed@master` restored to v1 commit and v1 tree digest; v2 commit remains readable; second rollback refused `rollback_unavailable` / `already_rolled_back`. |
| Optional GPU placement | Project validates; `explain pipeline embed --json` reports placement label `gpu` and one requested GPU with a missing-worker/free-GPU reason; no store/CPU fallback execution. |

### 6.4 Proposed expected-outcomes manifest

**Proposed** `examples/local-document-intelligence/expected/outcomes.json`
should encode the values above in stable JSON, for example:

```json
{
  "schemaVersion": 1,
  "referenceExample": "examples/document-intelligence",
  "snapshots": {
    "raw-1": {"documents": ["digital-invoice", "digital-report", "scanned-receipt"], "treeSha256": "46fea2b5a900edd414b7825d5867745f8d136003fcb15f312e07fb4d3d9ccc77"},
    "raw-3": {"documents": ["digital-report", "rotated-ticket", "scanned-letter", "scanned-receipt", "unicode-notice"], "treeSha256": "b6049d495d972ac0adf99f9fa84225c6575cbbc3ce87698e5d19c75e8285f648"},
    "degraded": {"documents": ["corrupt-truncated", "digital-invoice", "digital-report", "encrypted", "low-confidence-scan", "rotated-ticket", "scanned-letter", "scanned-receipt", "unicode-notice"], "treeSha256": "6df2a08ab81a9a8c04093349992eb427dfee6fa93e5668e14c36d8b6e63dd76c"}
  },
  "stages": {
    "raw-1": {
      "extract": "19b3f61ce850f235fa949683346aebc2af6c6f2ef6c3bd055d06d20447507fd0",
      "normalize": "dd8c016642da59bd585f852fa5775263734444f1ec45b213ae0f0a58daaeeb82",
      "chunk": "7092f8f3a2d854560b144fb3f1437dd8b4b79ee039ab3ce0dba5c95c928111e4",
      "embed": "a3556dd27d1b2b311a86db51a254bb25e9b1cacf91bb5d2b62548dff2a80fc7d"
    },
    "raw-3": {
      "extract": "242d743a2ea4bc7504b765b1f7c055ca9c27175fbc2a43453f95f025f1e26d8e",
      "normalize": "42458191ac4077009d5c03d117eab7e5ea8835bd999dbd0919cb4eec9e28ee7d",
      "chunk": "0d6bdba29fd58b131c235a9d8135f92b2cd7cd27cf066eb6119b94e349ce4768",
      "embed": "fc8319dd7f82e3de8ca7ef37fd5001d9ae9dfcf5d3890c6c28055a0dd604096a"
    }
  },
  "degraded": {
    "successfulDatums": ["digital-invoice", "digital-report", "low-confidence-scan", "rotated-ticket", "scanned-letter", "scanned-receipt", "unicode-notice"],
    "failedDatums": {"corrupt-truncated": "corrupt_pdf", "encrypted": "encrypted_pdf"},
    "stagedPayloadTreeSha256": "e4ebb3367c7d5da42918ce9b901eb6916b97cf9ae13dfb6c3fb23935abbddabc",
    "qualityFailureDocument": "low-confidence-scan",
    "qualityFailureReason": "mean_confidence_below_min"
  },
  "contract": {
    "name": "document-embeddings",
    "version": 1,
    "hash": "37e15d35148db69e1f1cda0df31ac9ad2d73c538546abc2e5984f50a68e558ba",
    "records": {"raw-1": 3, "raw-3": 5},
    "embeddingDimensionality": 64
  }
}
```

## 7. Automated verification commands

### 7.1 Offline fixture, golden, and contract checks

```sh
export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0 TZ=UTC LC_ALL=C.UTF-8 LANG=C.UTF-8
(cd examples/document-intelligence/fixtures && sha256sum -c SHA256SUMS)
(cd examples/document-intelligence/models && sha256sum -c SHA256SUMS)
(cd examples/document-intelligence && sha256sum -c expected/SHA256SUMS)
sandman contract validate \
  -f examples/local-document-intelligence/contracts/document-embeddings-v1.json
```

All lines must report `OK`, and contract validation must exit `0` with
`"valid": true` and the expected canonical hash.

### 7.2 No-daemon deterministic stage check

These commands reproduce the expected stage trees directly from the reused
scripts and fixtures:

```sh
P=examples/document-intelligence
WORK=$(mktemp -d "${TMPDIR:-/tmp}/local-doc-intel.XXXXXX")
for snapshot in raw-1 raw-3 degraded; do
  python3 "$P/scripts/ingest.py" --fixtures "$P/fixtures" \
    --snapshot "$snapshot" --out "$WORK/$snapshot"
done
for snapshot in raw-1 raw-3; do
  python3 "$P/scripts/run_local.py" extract \
    --raw "$WORK/$snapshot" --out "$WORK/$snapshot-extract" \
    --outcomes "$WORK/$snapshot-extract-outcomes.json"
  python3 "$P/scripts/run_local.py" normalize \
    --input "$WORK/$snapshot-extract" --out "$WORK/$snapshot-normalize"
  python3 "$P/scripts/run_local.py" chunk \
    --input "$WORK/$snapshot-normalize" --out "$WORK/$snapshot-chunk"
  python3 "$P/scripts/run_local.py" embed \
    --input "$WORK/$snapshot-chunk" --out "$WORK/$snapshot-embed" \
    --model mini-embed-v1 --device cpu
done
python3 "$P/scripts/check_extract.py" --root "$WORK/raw-1-extract" --input "$WORK/raw-1"
python3 "$P/scripts/check_normalize.py" --root "$WORK/raw-3-normalize" --input "$WORK/raw-3-extract"
python3 "$P/scripts/check_chunk.py" --root "$WORK/raw-3-chunk" --input "$WORK/raw-3-normalize"
python3 "$P/scripts/check_embed.py" --root "$WORK/raw-3-embed" \
  --registry "$P/models/embedding-models.json"
```

Compare each stage tree against the digests in §6.2 (the proposed
`expected/outcomes.json` records them for the driver). For the degraded
failure check:

```sh
python3 "$P/scripts/run_local.py" extract \
  --raw "$WORK/degraded" --out "$WORK/degraded-extract" \
  --outcomes "$WORK/degraded-outcomes.json"
# expect exit 1 from the quality contract with:
python3 "$P/scripts/check_extract.py" --root "$WORK/degraded-extract" --input "$WORK/degraded"
```

The expected error is `low-confidence-scan: mean_confidence_below_min
(0.4200 < 0.8500)` and `FAILED with 1 error(s)`.

### 7.3 Proposed one-command daemon verification

**Proposed** implementation command (after the example assets exist):

```sh
CGO_ENABLED=0 go build -trimpath -o /tmp/sandman-local-doc-intel .
python3 examples/local-document-intelligence/run_example.py \
  --sandman /tmp/sandman-local-doc-intel --json
```

The driver must:

1. Create a temporary work directory and copy/materialize the expected
   snapshot trees via `ingest.py`; choose a non-`/tmp` symlink for checkout
   paths when needed; generate the four CPU stage project files and the
   optional GPU project file with absolute paths.
2. Start a loopback process-backend daemon, wait for readiness, and install a
   cleanup trap that terminates it and removes temporary state unless
   `--keep-work` is requested.
3. Apply the contract (version 1), bind it to `embed@master`
   `docs/*/embeddings.jsonl`, validate, and apply all four CPU stage projects.
4. Publish `raw-1` with `watch --once --delete` and `flush commit
   documents-raw@master`; assert the published snapshot digest, successful
   jobs, quality reports, stage digests, and contract check; bootstrap each
   stage's `master` branch in dependency order and verify `embed@master`
   equals the v1 digest.
5. Publish `degraded`; assert the failure/quarantine behavior, unchanged
   `extract@candidate`, no downstream job, quarantine evidence, and refused
   promotion of the failed producer.
6. Publish `raw-3`; assert recovery success, stage digests, contract check
   with five records, dependency-ordered v2 promotions, and the final v2
   digest.
7. Roll back `embed@master` with reviewed pins and `--downstream none`;
   assert restored v1 digest, completed audit record, preserved v2 commit,
   and refused second rollback.
8. Apply the optional GPU project, run `sandman explain pipeline embed
   --json`, and assert the GPU placement declaration/refusal without
   executing GPU work.
9. Emit one schema-versioned JSON summary and exit `0` only when every
   assertion passes; fail non-zero naming the failing stage/check and
   expected/actual digest or field. Any deliberately corrupted expected
   digest, fixture/script change, quality failure, promotion bypass, or
   rollback mismatch must fail the command.

The proposed shell/Make wrapper should build a fresh temporary CLI binary and
invoke the driver, matching the existing
`make test-reference-document-intelligence` pattern. It must not run the full
`./conformance` suite.

### 7.4 Documentation verification

When this specification or the example README is changed, run:

```sh
scripts/check-markdown-links.sh
scripts/check-terminology.sh
scripts/check-lifecycle-docs-policy.sh --static-only
scripts/check-lifecycle-docs-policy.sh
```

Also ensure no generated `__pycache__` directories remain under `examples/`
and that the disposable daemon/temporary state is removed.

## 8. Hardware, runtime, and scope caveats

- **Required for the default example:** Linux or macOS, a built or installed
  `sandman` binary, Python 3.12, standard POSIX utilities for manual checks
  (`sha256sum`, `diff`), and a free loopback port. No Docker, Kubernetes,
  network, cloud account, external OCR service, or GPU is required.
- **Process backend only runs unplaced work:** the default generated stage
  projects omit `placement` and GPU requests so they execute on the daemon's
  local process runner. A placed pipeline cannot be forced onto the process
  backend; container execution requires Docker and a worker with the matching
  placement label and pinned image containing the scripts/models.
- **Checkout path translation:** when the checkout lives under `/tmp`, the
  process backend rewrites `/tmp` in command arguments; the driver must use
  a stable non-`/tmp` path as described in §2.
- **Snapshots and deletions:** `watch --once --delete` is required to make
  the repository tree exactly match each full snapshot. A plain `put` does
  not remove files absent from the source directory. The watch journal is
  durable and must be kept outside the source tree; use fresh state per run.
- **Quality and contract limits:** stage quality checks exercise deterministic
  fixture contract validators, not production document-quality guarantees.
  The dataset contract is path-scoped and explicitly evaluated before final
  promotion; it is not a substitute for the stage quality checks.
- **GPU non-claims:** the optional GPU project validates placement intent and
  `sandman explain` behavior. Real execution requires a GPU worker and a
  container image built with the checked-in scripts, fixtures, and model
  artifacts at the configured paths; no GPU CI lane, performance claim, or
  production embedding-quality claim is made. Missing GPU capacity stays
  queued/unplaceable and never falls back to CPU.
- **Versioning semantics:** promotion and rollback never rewrite history;
  commit IDs and timestamps vary by run, so assertions use content tree
  digests, branch heads relative to captured pre/post commits, and audit
  fields. Rollback affects one repository/branch; upstream stage branches
  remain unchanged under `--downstream none`.
- **Cleanup:** run with `PYTHONDONTWRITEBYTECODE=1`; remove temporary state,
  quarantine data, work directories, and stop the daemon after
  verification. Do not expose the loopback control-plane port beyond the
  host; the example uses no secrets and loopback-only binding.

## 9. Acceptance criteria for the example implementation

The proposed example is complete when all of the following hold:

1. The proposed assets exist at the paths in §1.2; the contract validates
   with the expected canonical hash; the driver generates valid CPU and GPU
   project files using only implemented `sandman/v1` project schema fields
   and unchanged reference scripts/fixtures/models.
2. The default automated command (§7.3) exits `0`, reproduces all digests and
   contract/quality fields in §6, and passes with no network, Docker, GPU, or
   pre-existing daemon state.
3. The failure drill produces the deterministic failed datums and
   `low-confidence-scan` quality failure, writes quarantine evidence, leaves
   `extract@candidate` and all masters unchanged, and refuses promotion of
   the failed producer.
4. The incremental `raw-3` recovery reproduces the five-document v2 dataset
   and all stage digests; promotions complete with validation and audit
   evidence; rollback restores the exact v1 dataset tree and refuses a second
   rollback.
5. The optional GPU project validates and `sandman explain pipeline embed
   --json` reports the GPU placement/unplaceable reason without executing
   GPU work or falling back to CPU.
6. A deliberately broken expected digest or injected stage regression makes
   the automated command fail non-zero with the failing check named; reruns
   are byte-identical for stage trees.
7. Documentation links, terminology, and lifecycle-doc policy checks pass
   for the added specification/README and docs-home entry; no `__pycache__`
   or temporary daemon state is left in the repository.

## Related documents

- [Document-intelligence reference application](../../examples/document-intelligence/README.md)
- [Document-ingestion reference components](../guides/document-ingestion-reference.md)
- [Document-intelligence production reference design](../guides/reference-document-intelligence.md)
- [Document-intelligence operator runbook](../operations/reference-document-intelligence-runbook.md)
- [Declarative project definitions](../guides/project-definition.md)
- [Pipelines in depth](../guides/pipelines.md)
- [Watch: filesystem ingestion](../guides/watch.md)
- [Pipeline quality gates](../reference/quality-gates.md)
- [Dataset contracts and drift](../guides/dataset-contracts.md)
- [Dataset promotion](../guides/promotion.md)
- [Dataset promotion rollback runbook](../operations/rollback-runbook.md)
- [Worker placement scoring and explain](../operations/worker-placement.md)
- [Product positioning](../concepts/product-positioning.md)
