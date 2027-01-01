# Reference examples

Status: Stable — navigation index for the checked-in reference examples; each linked example README and specification remains authoritative.

Three bounded, deterministic reference examples live under
[`examples/`](../../examples/). Each runs on one host with a built `sandman`
CLI, Python 3, POSIX utilities, and a disposable loopback process-backend
daemon. None requires Docker, Kubernetes, a network connection, a cloud
account, an external OCR/model/database/S3 service, or a GPU.

## Examples

| Example | What it demonstrates | Implementation | Specification | Verification |
| --- | --- | --- | --- | --- |
| Local document intelligence | Fixed document corpus through ingest, extract, normalize, chunk, embed, contract check, failure/quarantine, incremental recovery, promotion, rollback, and an optional GPU placement declaration. | [examples/local-document-intelligence](../../examples/local-document-intelligence/README.md) | [specification](local-document-intelligence-specification.md) | `make test-local-document-intelligence` |
| Data engineering | Incremental PostgreSQL cursor ingestion through a deterministic fake protocol server, transformation, schema-change reset recovery, quality failure/quarantine/recovery, and promotion; optional S3 declaration validation. | [examples/data-engineering](../../examples/data-engineering/README.md) | [specification](data-engineering-example-specification.md) | `make test-data-engineering-example` |
| Distributed GPU inference | Parallel fixture inference, an intentional datum failure and failed-only pipeline-update retry, whole-commit aggregation, CPU/process placement, and an optional GPU placement declaration. | [examples/distributed-gpu-inference](../../examples/distributed-gpu-inference/README.md) | [specification](distributed-gpu-example-specification.md) | `make test-distributed-gpu-inference` |

## Opt-in real workflow examples

Three additional end-to-end workflow examples are opt-in: they are not part of
`make test`, `make test-reference-examples`, or the deterministic
release-qualification gate, and each has its own Make target and CI job in
`.github/workflows/examples.yml`.

| Example | What it demonstrates | Implementation | Verification | Prerequisites and skip behavior |
| --- | --- | --- | --- | --- |
| Document processing and search | Real Markdown/plain-text corpus through ingestion, real text extraction, deterministic chunking, a content-addressed lexical search index, sandbox pipelines with quality contracts, promotion, a live loopback HTTP search API with atomic bad-index reload, and an optional GPU placement declaration. | [examples/document-processing-search](../../examples/document-processing-search/README.md) | `make test-document-processing-search-example` | Offline and deterministic; no Docker, network, GPU, or external service. Optional hardware/network omissions are reported as named JSON `skips` entries, and CI runs it on every push and pull request. |
| PostgreSQL Docker workflow | Real PostgreSQL container (`postgres:17-alpine` by default) through schema and least-privilege role assertions, incremental cursor ingestion, transformation, quality failure/quarantine/recovery, promotion, and audit checks. | [examples/postgres-docker-workflow](../../examples/postgres-docker-workflow/README.md) | `make test-postgres-docker-example` | Docker CLI/daemon and the PostgreSQL image (pulled once if absent; the only permitted network access). Reports a named `SKIP` diagnostic and exits 0 when unavailable unless `POSTGRES_DOCKER_EXAMPLE_REQUIRE=1`; CI sets the require policy. |
| Hardware-backed GPU inference | Real quantized integer neural layer executed on an NVIDIA GPU through the CUDA Driver API with an embedded PTX kernel, exact CPU-reference parity and determinism checks, pinned outputs digest, and an offline-validated Sandman `placement: gpu` project declaration. | [examples/hardware-gpu-inference](../../examples/hardware-gpu-inference/README.md) | `make test-hardware-gpu-inference-example` | NVIDIA driver (`libcuda`) and a CUDA device; no Docker, network, or third-party Python package. Reports a named `no_gpu_runtime` skip diagnostic and exits 0 when unavailable unless `GPU_INFERENCE_HARDWARE_REQUIRE=1`; no CPU fallback. CI defaults to the skip on hosted runners and can target a GPU runner. |

The local document-intelligence example reuses the checked-in fixtures, stage
scripts, quality checks, and deterministic model artifacts of the shared
[document-intelligence reference application](../../examples/document-intelligence/README.md)
(`make test-reference-document-intelligence`). That application is a shared
reference implementation, not a fourth standalone example. The directory also
holds the standalone runnable project definition [`sandman.yaml`](sandman.yaml).

## Run the verification

Run all three reference examples from the repository root:

```sh
make test-reference-examples
```

The target builds one fresh temporary `sandman` binary so an installed binary
cannot mask the checkout, runs the three example scripts in order against
isolated temporary daemons on `127.0.0.1`, and removes temporary state on
exit. Each target is bounded and deterministic and does not touch existing
daemon state, host ports, or `SANDMAN_ADDR`.

Run one example at a time with its target, or run a driver directly against a
built binary:

```sh
make test-local-document-intelligence
make test-data-engineering-example
make test-distributed-gpu-inference

python3 examples/local-document-intelligence/run_example.py \
  --sandman ./sandman --json
```

Run the opt-in real workflow examples with their own targets (not part of
`test-reference-examples`):

```sh
make test-document-processing-search-example
make test-postgres-docker-example
POSTGRES_DOCKER_EXAMPLE_REQUIRE=1 make test-postgres-docker-example
make test-hardware-gpu-inference-example
GPU_INFERENCE_HARDWARE_REQUIRE=1 make test-hardware-gpu-inference-example
```

## Prerequisites and skip/fail behavior

| Requirement | Behavior |
| --- | --- |
| Go toolchain matching `go.mod` | Required to build the temporary CLI; a toolchain or build failure exits non-zero and names the failing target. |
| `python3` (standard library only) | Required; `make test-reference-examples` and each example target fail closed with a named diagnostic when `python3` is absent. No example silently skips. |
| POSIX utilities and free loopback ports | Required by the drivers and scripts; a port conflict fails the affected example with a named diagnostic. |
| Docker, Kubernetes, network access, cloud accounts, external services | Not required for the three reference examples or document-processing-search: drivers run host `python3`, set `PYTHONDONTWRITEBYTECODE=1`, and bind only ephemeral loopback ports. The opt-in PostgreSQL Docker workflow example requires Docker and may pull its PostgreSQL image once; it skips with a named diagnostic when unavailable unless `POSTGRES_DOCKER_EXAMPLE_REQUIRE=1`. |
| GPU hardware or driver (NVIDIA CUDA / `nvidia-smi`) | Not required for the three reference examples, document-processing-search, or the PostgreSQL workflow: their optional GPU profiles validate declarations, placement, and deterministic unplaceable/no-fallback behavior and never fabricate GPU execution. The opt-in hardware-backed GPU inference example runs a real kernel through the CUDA Driver API when a CUDA driver/device is present and reports a named `no_gpu_runtime` skip (or fails with `GPU_INFERENCE_HARDWARE_REQUIRE=1`) otherwise; it never falls back to CPU. |

Each driver emits one JSON summary. It exits `0` when every executed assertion
passes; the opt-in PostgreSQL Docker and hardware-backed GPU drivers may exit
`0` with a named skip when their documented prerequisite is unavailable unless
the require option is set. A failed assertion or missing required prerequisite
exits non-zero naming the failed check and expected/actual value. `--keep-work`
retains the temporary work directory and daemon log for inspection;
`--outcomes <path>` overrides the expected-outcomes manifest to verify
fail-closed behavior. Scripts remove generated `__pycache__` directories on
exit.

## Hardware and network caveats

- **Process backend, not containers.** The three reference examples, document
  processing and search, and the Sandman pipelines in the PostgreSQL workflow
  run on the disposable loopback process backend, which executes host `python3`
  and does not pull or run the declared `python:3.12-slim` image. The
  PostgreSQL workflow does run a real `postgres:17-alpine` container as its
  source database, but its Sandman transform is still a host `python3` process.
  Containerized Sandman transform execution remains covered by the main test
  suites, not these examples.
- **GPU execution boundaries.** The optional GPU profiles in the local
  document-intelligence, distributed GPU inference, and document processing
  and search examples declare placement labels, `gpuRequest`, and resource
  requests, then verify unplaceable `explain pipeline` output (and `explain
  placement` where the driver checks it) and confirm no job is placed without
  a matching GPU worker. No GPU is requested
  from the host, no GPU kernel runs, and there is no silent CPU fallback. The
  opt-in hardware-backed GPU inference example does run a real CUDA Driver API
  kernel, but directly from its driver rather than as a Sandman-placed GPU job,
  and it skips with a named diagnostic and never falls back to CPU when no CUDA
  runtime exists. Sandman GPU placement requires a registered execution host
  advertising GPUs (`nvidia-smi` on Linux; no GPU placement on Apple Silicon)
  and is not exercised by `make test-reference-examples`.
- **Resources recorded, not enforced.** CPU, memory, disk, and GPU requests in
  the generated example projects are accepted and recorded; the process
  backend does not enforce them.
- **Loopback only.** Drivers bind disposable daemons, deterministic protocol
  fakes (PostgreSQL/S3 fakes in the data-engineering example), and the search
  API to ephemeral loopback ports. The reference examples, document search,
  and hardware GPU inference need no outbound network access; the PostgreSQL
  workflow may pull the PostgreSQL image once when it is absent locally. When
  the checkout lives under `/tmp`, scripts stage assets through a stable
  non-`/tmp` path so the process backend's `/tmp` argument translation does not
  hide them.
- **Deterministic oracles.** OCR uses the documented `fixture-ocr-stub-v1`
  decoder, embeddings use the `mini-embed-v1` reference oracle, and
  classification uses `keyword-classifier-v1`; these are deterministic
  fixtures, not production OCR or model-quality claims.
- **Linux and macOS only.** The examples assume a POSIX host; Windows-native
  hosts are unsupported. GPU placement is unavailable on Apple Silicon.

## Context-pack example

The neutral decision/fix/convention context pack and its deterministic
`context resolve` spike live in
[`context-pack/`](context-pack/README.md), with the runnable commands and the
honest kill/follow-up assessment in its README.

## Related documents

- [Documentation catalogue](../reference/documentation-catalogue.md) — generated index of all active documentation
- [Documentation home](../README.md)
- [Document intelligence reference application](../../examples/document-intelligence/README.md)
- [Worker placement](../operations/worker-placement.md)
- [Dataset promotion](../guides/promotion.md)
- [Failure recovery](../guides/failure-recovery.md)
- [Quality gates](../reference/quality-gates.md)
- [Dataset contracts and drift](../guides/dataset-contracts.md)
- [Test environment and determinism](../contributing/test-environment.md)
- [Release qualification gates](../contributing/release-qualification.md)
