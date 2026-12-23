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

## Prerequisites and skip/fail behavior

| Requirement | Behavior |
| --- | --- |
| Go toolchain matching `go.mod` | Required to build the temporary CLI; a toolchain or build failure exits non-zero and names the failing target. |
| `python3` (standard library only) | Required; `make test-reference-examples` and each example target fail closed with a named diagnostic when `python3` is absent. No example silently skips. |
| POSIX utilities and free loopback ports | Required by the drivers and scripts; a port conflict fails the affected example with a named diagnostic. |
| Docker, Kubernetes, network access, cloud accounts, external services | Not required and not used. Drivers run host `python3`, set `PYTHONDONTWRITEBYTECODE=1`, and bind only ephemeral loopback ports. |
| GPU hardware or driver (`nvidia-smi`) | Not required. Optional GPU profiles validate declarations, placement, and deterministic unplaceable/no-fallback behavior; they never execute a GPU kernel or fabricate GPU execution. |

Each driver emits one JSON summary and exits `0` only when every assertion
passes; a failed assertion exits non-zero naming the failed check and
expected/actual value. `--keep-work` retains the temporary work directory and
daemon log for inspection; `--outcomes <path>` overrides the expected-outcomes
manifest to verify fail-closed behavior. Scripts remove generated
`__pycache__` directories on exit.

## Hardware and network caveats

- **Process backend, not containers.** The examples run on the disposable
  loopback process backend, which executes host `python3` and does not pull or
  run the declared `python:3.12-slim` image. Real container execution remains
  covered by the main test suites and the document-intelligence reference
  workflow.
- **No GPU execution.** The optional GPU profiles in the local
  document-intelligence and distributed GPU examples declare placement labels,
  `gpuRequest`, and resource requests, then verify `explain pipeline` and
  `explain placement` output and confirm no job is placed without a matching
  GPU worker. No GPU is requested from the host, no GPU kernel runs, and there
  is no silent CPU fallback. Real GPU placement requires a registered execution
  host advertising GPUs (`nvidia-smi` on Linux; no GPU placement on Apple
  Silicon) and is not exercised by `make test-reference-examples`.
- **Resources recorded, not enforced.** CPU, memory, disk, and GPU requests in
  the generated example projects are accepted and recorded; the process
  backend does not enforce them.
- **Loopback only.** Drivers bind disposable daemons and deterministic protocol
  fakes (PostgreSQL/S3 fakes in the data-engineering example) to ephemeral
  loopback ports and need no outbound network access. When the checkout lives
  under `/tmp`, scripts stage assets through a stable non-`/tmp` path so the
  process backend's `/tmp` argument translation does not hide them.
- **Deterministic oracles.** OCR uses the documented `fixture-ocr-stub-v1`
  decoder, embeddings use the `mini-embed-v1` reference oracle, and
  classification uses `keyword-classifier-v1`; these are deterministic
  fixtures, not production OCR or model-quality claims.
- **Linux and macOS only.** The examples assume a POSIX host; Windows-native
  hosts are unsupported. GPU placement is unavailable on Apple Silicon.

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
