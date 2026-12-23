# Distributed GPU inference example

A small, deterministic distributed-inference workflow that takes a fixed
eight-record batch through parallel keyword-classifier fixture inference,
exercises an intentional datum failure followed by a bounded retry and
recovery, aggregates the predictions into one deterministic results dataset,
and verifies CPU/process and optional GPU placement declarations on the
disposable loopback process backend.

The classifier is a deterministic fixture oracle (`keyword-classifier-v1`),
not a production model or GPU kernel. The default lane runs on the
control-plane process backend with Python 3 and requires no Docker, GPU,
network, or external model service. The optional GPU profile only validates
and declares GPU placement; it never fabricates GPU execution and never
silently falls back to CPU.

- **Design and expected results:**
  [distributed GPU inference specification](../../docs/examples/distributed-gpu-example-specification.md)
- **Related local example:**
  [local document-intelligence](../local-document-intelligence/README.md)
- **Placement and quality contracts:**
  [worker placement](../../docs/operations/worker-placement.md) and
  [quality gates](../../docs/reference/quality-gates.md)

## Run the verification

From the repository root:

```sh
make test-distributed-gpu-inference
```

The target builds a fresh temporary `sandman` binary and runs
`scripts/distributed-gpu-inference-example-test.sh`, which invokes
`examples/distributed-gpu-inference/run_example.py --json`. You can also run
the driver directly against an existing binary:

```sh
python3 examples/distributed-gpu-inference/run_example.py \
  --sandman ./sandman --json
```

Requirements: Linux or macOS, the built `sandman` CLI, Python 3, POSIX
utilities, and a free loopback port. No Docker, Kubernetes, network access,
cloud account, external model service, or GPU is required. The driver starts
a disposable daemon on `127.0.0.1` with temporary state, waits for it to
become ready, and terminates and removes it on exit (pass `--keep-work` to
retain the temporary work directory and daemon log for inspection).
`--outcomes <path>` overrides the expected-outcomes manifest, for example to
verify that a corrupted expected digest fails the run.

When the checkout itself lives under `/tmp`, the driver exposes the example
assets and fault marker/state through a stable non-`/tmp` staging directory
because the process backend translates container-style `/tmp` path arguments
to the job temporary directory. Generated projects set
`PYTHONDONTWRITEBYTECODE=1` and use only declared `sandman/v1` project fields.

The default CPU/process profile omits `placement` and GPU requests. The
declared `python:3.12-slim` image is recorded as the declared image; the
process backend executes host `python3` and does not pull or run a container.
Resource requests are accepted and recorded but not enforced by the process
backend.

## Offline no-daemon check

The fixtures can be verified and the golden stage trees reproduced without a
daemon, Docker, network, or GPU:

```sh
export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0 TZ=UTC LC_ALL=C.UTF-8 LANG=C.UTF-8
(cd examples/distributed-gpu-inference/fixtures && sha256sum -c SHA256SUMS)
python3 examples/distributed-gpu-inference/scripts/run_local.py \
  --out /tmp/distributed-gpu-inference-local
```

`scripts/run_local.py` mirrors Sandman datum execution for the inference
stage (one datum per `records/<recordId>` directory, isolated `$records` and
`$OUT` bindings, no merged output from failed datums) and the whole-commit
aggregate stage, with `INFER_FAULT_ATTEMPTS=0`. It runs the quality-contract
checks and emits one deterministic JSON report with the dataset, partial
inference, complete inference, and aggregate tree digests.

## What the driver verifies

1. **Offline checks:** `fixtures/SHA256SUMS` for the eight input files, the
   dataset tree digest and record table, the expected failure/recovery/retry
   configuration, `run_local.py` golden digests and aggregate file hashes,
   and `sandman validate` for the four generated projects
   (`distributed-gpu-infer-aggregate`, `distributed-gpu-infer-fault`,
   `distributed-gpu-infer-recovery`, and `distributed-gpu-infer-gpu`, the
   last with one resource profile).
2. **Intentional fault drill:** the dataset snapshot is published to
   `dataset@master` (`watch --once --delete`, tree digest
   `4b821379...`); under `INFER_FAULT_ATTEMPTS: "2"` and `datumTries: 2`,
   datum `rec-05` fails after exactly two attempts with
   `ERROR reason=injected_transient_failure record=rec-05` and exit status 2;
   the job settles `failure` with `processed: 7`, `failed: 1`, and a passing
   quality gate (`1/8 = 0.125 <= 0.15`, `infer-contract` validates the seven
   present predictions). The partial output is retained as a managed commit
   with lifecycle `retained` and tree digest `9fd442a8...`;
   `infer@candidate`, `infer@master`, and aggregation remain untouched.
3. **Recovery update:** applying `infer-recovery` updates pipeline `infer`
   to a new version and processes the same dataset head. The seven unchanged
   successful datums are skipped with their carried outputs from version 1;
   `rec-05` fails attempt 1 and succeeds on attempt 2 (`tries: 2`). The job
   succeeds with `processed: 1`, `skipped: 7`, `failed: 0`, attempts evidence
   `datumCount: 8`, `succeeded: 1`, `skipped: 7`, `retried: 1`,
   `maxTries: 2`, and publishes the complete eight-prediction tree
   `007bd645...` to `infer@candidate`. The failed job and its retained
   partial commit remain unchanged.
4. **Aggregation:** `infer@master` is created at the verified candidate
   commit, triggering exactly one `aggregate` job over the whole commit.
   The job succeeds with one processed datum and a passing
   `aggregate-contract` check; `aggregate@candidate` matches tree digest
   `278430188...` with `results.json` hash `00885bf5...` and
   `results.summary.json` hash `b1bdfeab...`, `recordCount: 8`, counts
   `{billing: 3, shipping: 2, account: 1, technical: 2}`, and the eight
   prediction entries in `recordId` order matching the input table.
5. **CPU/process placement:** `explain pipeline infer --json` reports an
   empty placement label, `gpuRequest: 0`, `gpuPerDatum: 0`,
   `parallelism: 4`, `cpuRequest: 0`, empty `memoryRequest`, ready `records`
   input, no GPU waiting reason, and pipeline state `running`.
   `explain placement <infer-job-id> --json` reports the persisted
   `placementDecision.mode: "local_default"` with no chosen worker and no
   candidates; the job's `gpus` is empty.
6. **Optional GPU placement profile:** applying `infer-gpu` updates pipeline
   `infer` to a new version with `placement.label: "gpu"`,
   `gpuRequest: 2`, `gpuPerDatum: 1`, `parallelism: 2`, `cpuRequest: 2`,
   and `memoryRequest: "4G"`. `explain pipeline infer --json` reports empty
   eligible/available workers and the deterministic reason
   `no execution host bearing placement label "gpu" with 2 free GPUs`
   (prefixed `unavailable worker: ` in `waitingReasons`). No GPU execution is
   fabricated: no new inference job succeeds, `infer@candidate` and
   `infer@master` are unchanged, aggregation has no new job, and no CPU
   fallback occurs.

The driver exits `0` only when every assertion passes and emits one
schema-versioned JSON summary with the checks, digests, commits, jobs,
failure/recovery evidence, aggregate result, and GPU placement result. A
failed assertion exits non-zero naming the failing check and the
expected/actual digest or field.

## Expected digests

Tree digests are SHA-256 over the concatenation of sorted
`<relative_path>\t<byte_size>\t<file_sha256>\n` lines for every regular file.

| Tree | Tree SHA-256 |
| --- | --- |
| `dataset@master` snapshot (eight `records/rec-XX/input.json`) | `4b82137997d70f59ea593900eed3bb7e25489c6f0dee3707ff3e6b09471710ae` |
| Partial inference output (failed `rec-05`, seven predictions) | `9fd442a8e217277249a594580e586f6e4bba2965f96b930e8f249433a0b4d44d` |
| Complete inference output (all eight predictions) | `007bd645e6a208ed7f34dd96c3e77af8f4acf5a1a8029f35eaa146ec9e28ecc6` |
| Complete aggregate output (`results.json`, `results.summary.json`) | `27843018830469888c112351cd79319b95c4ecb2fbfc231bc79899c3409f2561` |

| Aggregate file | SHA-256 |
| --- | --- |
| `results.json` | `00885bf502500e0eb06883f46c5eec2e412e5b21ac5450e2003c2ff4a5e96a87` |
| `results.summary.json` | `b1bdfeabd57c34ebf8c185b818b8397c2e00a8442d5d29e72d5d9c675ea4479c` |

## Failure and retry behavior

`scripts/infer.py` is standard-library Python 3. It discovers exactly one
`records/*/input.json`, validates the record id and schema version, scores
the four label keyword sets, breaks ties by label order (`billing`,
`shipping`, `account`, `technical`), and writes a canonical JSON prediction.
`INFER_DEVICE` is accepted as `cpu` or `gpu` (any other value fails with
`unsupported_device`) but is intentionally absent from the output, so both
profiles produce byte-identical predictions.

The test-only fault injector uses `INFER_FAULT_RECORD`,
`INFER_FAULT_ATTEMPTS`, `INFER_FAULT_MARKER`, and `INFER_FAULT_STATE`. It is
enabled only for the named record while the marker file exists and the
attempt count is positive; the counter is keyed by `JOB_ID`, so each job gets
a bounded, deterministic retry schedule. If fault injection is configured
but the marker or state directory is unavailable, the script fails closed
with `fault_configuration` rather than silently disabling the drill. With
`INFER_FAULT_ATTEMPTS` absent or `0`, all fault variables are ignored.

The process backend is not an `ImageDigester` and leaves
`imageDigest: null`, so failed-only replay is not the process-lane recovery
path for this example. Recovery uses a pipeline update over the same input
head: unchanged successful datums are carried forward and only the failed
datum is retried. A container/worker lane could additionally exercise
failed-only replay against a recorded image digest; that lane is not wired
here and no GPU CI job is configured by default.

## Files

```text
README.md                                       this walkthrough
fixtures/SHA256SUMS                             pinned sums for the eight inputs
fixtures/dataset-v1/records/rec-01/input.json   checked-in record snapshot (rec-01..rec-08)
scripts/infer.py                                deterministic per-record oracle and fault injector
scripts/check_infer.py                          predictions/*.json quality-contract check
scripts/aggregate.py                            whole-commit aggregation transform
scripts/check_aggregate.py                      results.json/results.summary.json contract check
scripts/run_local.py                            no-daemon deterministic golden runner
expected/outcomes.json                          expected digests, records, retry and placement values
run_example.py                                  disposable-daemon driver and verifier
```
