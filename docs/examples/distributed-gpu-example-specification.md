# Distributed GPU inference example specification

Status: Design — specification and expected results for a proposed
distributed GPU inference example. The Sandman commands, project schema,
quality-gate/partial-output policy, datum retry and dedup behavior, placement
explain contract, and replay/retry contracts referenced here are implemented
current behavior; the example directory, fixtures, scripts, expected-outcomes
manifest, driver, and automated target described below are proposed additions
and are marked **Proposed**.

## Purpose

This document specifies a small, deterministic example that takes a fixed
batch of input records through parallel inference, verifies CPU/process
execution and explicit CPU/GPU placement declarations, exercises a deliberate
datum failure followed by a bounded retry and recovery, and aggregates the
per-record predictions into one deterministic results dataset. It is the
distributed-parallel companion to the
[local document-intelligence specification](local-document-intelligence-specification.md)
and reuses the same schema, quality, placement-explain, and verification
conventions; it does not reuse or modify the document-intelligence fixtures or
model artifacts.

The example is deliberately small enough to run on one loopback host with the
process backend, and it is explicit about what is not executed without
hardware:

- **Default lane (CPU/process):** an unplaced pipeline with no GPU request runs
  on the control-plane process backend (`sandman daemon -runner process`) with
  deterministic Python 3 scripts. No Docker, GPU, network, or external model
  service is required.
- **Optional GPU profile:** a separate generated project updates the same
  inference pipeline to `placement: gpu` with a real GPU resource request,
  validates, and surfaces a deterministic placement waiting reason when no GPU
  worker is registered. The automated lane never fabricates GPU execution and
  never silently falls back to CPU.
- **Intentional failure and retry:** one datum is made to fail deterministically
  through a test-only fault injector on its first attempts. The failed job
  retains its successful partial output, then a pipeline update with a
  transient-failure configuration reuses unchanged successful datums and
  retries the failed datum, producing the complete golden dataset for the
  aggregation stage.

Grounding references for current behavior used by this specification:

- [Declarative project definitions](../guides/project-definition.md)
  (`sandman.yaml`, `sandman validate`, `sandman apply`)
- [Pipelines in depth](../guides/pipelines.md) (datums, parallelism,
  `datumTries`, dedup/carry-forward, cross/input composition, quality)
- [Pipeline quality expectations](../reference/quality-gates.md) (quality
  checks, `maxFailureRatio`, partial-output policy, outcome dimensions)
- [Recovering failed jobs](../guides/failure-recovery.md) and
  [Reproduce and replay](../guides/reproduce-replay.md)
- [Worker placement scoring and explain](../operations/worker-placement.md)
- [Installation and GPUs](../getting-started/installation.md#gpus)
- [Capacity planning report](../operations/capacity-planning.md)
- [JSON output contracts](../reference/json-contracts.md) and
  [CLI reference](../reference/cli-reference.md)
- [Feature boundaries](../architecture/feature-boundaries.md)

## 1. Proposed example assets

All paths in this section are **Proposed** and do not exist until the example
is implemented. No existing fixture, script, model, or document is modified.

| Proposed path | Purpose |
| --- | --- |
| `examples/distributed-gpu-inference/README.md` | Short operator walkthrough and expected results. |
| `examples/distributed-gpu-inference/fixtures/dataset-v1/records/rec-01/input.json` … `rec-08/input.json` | Checked-in eight-record deterministic dataset snapshot. |
| `examples/distributed-gpu-inference/fixtures/SHA256SUMS` | Pinned SHA-256 sums for the eight input files. |
| `examples/distributed-gpu-inference/scripts/infer.py` | Deterministic per-record inference transform and test-only fault injector. |
| `examples/distributed-gpu-inference/scripts/check_infer.py` | Quality-contract check for `predictions/*.json`. |
| `examples/distributed-gpu-inference/scripts/aggregate.py` | Deterministic whole-commit aggregation transform. |
| `examples/distributed-gpu-inference/scripts/check_aggregate.py` | Quality-contract check for `results.json` and `results.summary.json`. |
| `examples/distributed-gpu-inference/scripts/run_local.py` | Optional no-daemon deterministic runner used for offline golden checks. |
| `examples/distributed-gpu-inference/expected/outcomes.json` | Machine-readable expected datasets, digests, failure/retry outcomes, and placement assertions. |
| `examples/distributed-gpu-inference/run_example.py` | Disposable-daemon driver and verifier; emits one schema-versioned JSON summary. |
| `scripts/distributed-gpu-inference-example-test.sh` and Make target `test-distributed-gpu-inference` | Bounded automated verification entry point that builds a temporary CLI binary and runs the driver. |

The example does not add a production model, GPU kernel, container image, or
performance claim. The classifier in `infer.py` is a deterministic fixture
oracle.

## 2. Dataset and deterministic inference oracle

### 2.1 Dataset snapshot

The published dataset snapshot contains one directory per record at
`records/<recordId>/input.json`, so the pipeline input glob `/records/*`
matches one datum per directory and each datum receives the matched subtree
(`$records/records/<recordId>/input.json`). Each input file is canonical UTF-8
JSON (`json.dumps(obj, indent=2, sort_keys=True, ensure_ascii=False)` plus one
LF) with exactly these fields:

```json
{
  "id": "rec-01",
  "schemaVersion": 1,
  "text": "Invoice charge for the last payment"
}
```

The eight records and their expected inference results are:

| Record | Text | Expected label | Scores (billing, shipping, account, technical) | Confidence | Input file SHA-256 |
| --- | --- | --- | --- | --- | --- |
| `rec-01` | `Invoice charge for the last payment` | `billing` | 3, 0, 0, 0 | `1.0` | `dc63394c4dbed7c3b2a4aba674f587e8a0209f14666cf2ea8206bbeea67f7e5a` |
| `rec-02` | `Package delivery tracking is late` | `shipping` | 0, 3, 0, 0 | `1.0` | `d6d4fe7f562d3a6933c47264abc6ebebc4e9656d12968552dec2aa3f9d685758` |
| `rec-03` | `Login password reset for profile signup` | `account` | 0, 0, 4, 0 | `1.0` | `95ad6f0e1d76fa5a346db6adb4475826e1a54bd5c221229a79a64e3ed0b2e09e` |
| `rec-04` | `Application crash after timeout bug error` | `technical` | 0, 0, 0, 4 | `1.0` | `6eb6182461918127599d15c0ff99456b0ee3683162bffb70ee721e8fc05acd42` |
| `rec-05` | `Refund my payment charge` | `billing` | 3, 0, 0, 0 | `1.0` | `61c6b818608800c4099257a6150452a69414fef35e39557c3e2833e05ad372e9` |
| `rec-06` | `Delivery package tracking update` | `shipping` | 0, 3, 0, 0 | `1.0` | `757da317f162e1011fcbb9df3cd1c4fc79a6ea994d974f78be21abffd3b9c7f7` |
| `rec-07` | `Invoice refund and package delivery` | `billing` (tie broken by label order) | 2, 2, 0, 0 | `0.5` | `3a9c5d04253dac1a09408cbdd360b889511b1e5698585d1ced1d99d815c703c3` |
| `rec-08` | `Error after login timeout crash` | `technical` | 0, 0, 1, 3 | `0.75` | `72c45b9d74c8301a75e031231719fdf4645e42986491b84d8f851c6a150989e5` |

The dataset tree digest, using the repository's tree-digest convention
(SHA-256 over the concatenation of sorted `<relative_path>\t<byte_size>\t<file_sha256>\n`
lines for every regular file), is:

```text
4b82137997d70f59ea593900eed3bb7e25489c6f0dee3707ff3e6b09471710ae
```

`rec-05` is the intentional failure record in the failure drill; its input
bytes and expected prediction are unchanged in the recovery run.

### 2.2 Deterministic oracle behavior

`scripts/infer.py` is standard-library Python 3.12 and reads:

- input root from `$records` (in a datum) or `--input`; default
  `/sandman/in/records`;
- output root from `$OUT` or `--out`; default `/sandman/out`;
- `INFER_DEVICE` (optional; `cpu` default or `gpu`; any other value fails with
  reason `unsupported_device`).

It discovers exactly one `records/*/input.json` under the input root (fail
with `missing_input` or `ambiguous_input` otherwise), derives `recordId` from
the directory name, validates `id == recordId` and `schemaVersion == 1`, and
uses this fixed oracle:

1. Tokenize `text.lower()` with `[a-z0-9]+`.
2. Labels are ordered `billing`, `shipping`, `account`, `technical`; keyword
   sets are `billing: {invoice, refund, charge, payment}`,
   `shipping: {ship, package, delivery, tracking}`,
   `account: {login, password, profile, signup}`, and
   `technical: {error, crash, timeout, bug}`.
3. Each label's score is the number of token occurrences in its keyword set.
4. The label is the highest score; ties break by the label order above.
   `top` is the highest score, `second` the next-highest score; confidence is
   `round(top / (top + second), 6)` when `top + second > 0`, else `0.0`.
5. Write canonical JSON `predictions/<recordId>.json` with exactly:
   `schemaVersion` (`1`), `recordId`, `inputSha256` (SHA-256 of the
   `input.json` bytes), `model` (`{name: "keyword-classifier-v1", revision:
   "v1"}`), `label`, `scores` (all four label keys with integer values), and
   `confidence`. The output intentionally does not record `INFER_DEVICE`, so
   the CPU and GPU profiles produce byte-identical deterministic output.

A failed or retried attempt contributes no partial output for that datum.
Repeated runs on the same input produce the same bytes and tree digest.

### 2.3 Test-only fault injection and retry state

To exercise partial failure and retry deterministically without external
services, `infer.py` supports these test-only environment variables:

- `INFER_FAULT_RECORD` — record ID to fault (the example uses `rec-05`);
- `INFER_FAULT_ATTEMPTS` — non-negative integer; when positive, the named
  record fails the first `INFER_FAULT_ATTEMPTS` attempts of each job;
- `INFER_FAULT_MARKER` — path to a regular file that enables fault injection
  when it exists (the driver creates it in its temporary work directory);
- `INFER_FAULT_STATE` — directory for per-job attempt counters.

For the fault record, on each attempt while the marker exists and
`INFER_FAULT_ATTEMPTS > 0`, the script derives a counter path from `JOB_ID`
(available to transforms; `local` when absent) and the record ID, increments
the counter, and if the new count is at most `INFER_FAULT_ATTEMPTS` prints
`ERROR reason=injected_transient_failure record=<recordId>` to stderr and
exits `2` without output. Once the counter exceeds the configured attempts
the script succeeds. If fault injection is configured but the marker or state
directory is unavailable, the script fails closed with a configuration reason
rather than silently disabling the drill. With `INFER_FAULT_ATTEMPTS` absent
or `0`, the script ignores all fault variables and succeeds deterministically.
This is a fixture-testing mechanism, not a Sandman transform contract.

### 2.4 Aggregation and output contracts

`scripts/aggregate.py` runs as one whole-commit datum: the aggregate pipeline
input glob is `/`, so the entire `infer@master` commit is one datum. It reads
`$predictions/predictions/*.json` (default `/sandman/in/predictions`), requires
at least one prediction and uniform model metadata, sorts predictions by
`recordId`, and writes two canonical JSON files to `$OUT`:

- `results.json` — `schemaVersion: 1`, `model`, `recordCount`, `counts` (all
  four labels with integer counts), and `predictions` entries containing
  `recordId`, `label`, `confidence`, and `inputSha256` sorted by `recordId`;
- `results.summary.json` — `schemaVersion: 1`, `model`, `recordCount`, the
  same `counts`, and `resultsSha256` equal to the SHA-256 of the exact bytes
  of `results.json`.

No timestamps, host paths, job IDs, or device names appear in stage outputs.
The complete inference tree contains eight `predictions/rec-XX.json` files;
the complete aggregate tree contains `results.json` and
`results.summary.json`. The expected digests are in §5.

## 3. Runtime model and local environment

The default verification lane runs on one loopback host with no Docker,
network, or GPU:

- Build the current CLI:
  `CGO_ENABLED=0 go build -trimpath -o /tmp/sandman-distributed-gpu-inference .`
  (or use an installed `sandman`).
- Use Python 3.12 as `python3` and POSIX utilities for manual checks.
- Start a disposable process-backend daemon on an ephemeral loopback port with
  temporary state:

  ```sh
  sandman daemon \
    -state "$WORK/state" \
    -port "$PORT" \
    -bind 127.0.0.1 \
    -no-mdns \
    -name distributed-gpu-infer \
    -runner process \
    -job-retention 0 \
    -job-view-retention 0
  ```

  Wait until `sandman -addr 127.0.0.1:$PORT version` reports daemon
  information (not unreachable), and terminate the daemon in a cleanup trap.
- Set the deterministic environment for every command and generated project:
  `PYTHONDONTWRITEBYTECODE=1`, `PYTHONHASHSEED=0`, `TZ=UTC`,
  `LC_ALL=C.UTF-8`, `LANG=C.UTF-8`. Clear inherited `SANDMAN_ADDR`,
  `SANDMAN_AUTH_*`, and other host control-plane variables before starting
  children, and address the disposable daemon explicitly with
  `-addr 127.0.0.1:$PORT`.
- The default CPU/process profile omits `placement` and GPU requests, so jobs
  run on the daemon's local process runner. The declared `python:3.12-slim`
  image is required by the project schema and recorded as the declared image;
  the process backend executes host `python3` and does not pull a container.
  Resource requests are accepted and recorded but not enforced by the process
  backend.
- The process backend translates container-style `/tmp` paths in command
  arguments to the job temporary directory. When the checkout lives under
  `/tmp`, the driver must expose the example assets through a stable non-`/tmp`
  symlink (for example under `/dev/shm` or `$HOME`, as the existing local
  example does) and use that absolute path in generated commands and env.

## 4. Proposed project definitions and profiles

The driver generates project files under `$WORK/projects/` with absolute paths
to the checkout's proposed scripts/fixtures and validates each offline with
`sandman validate`. All generated projects use `apiVersion: sandman/v1`,
`kind: Project`, deterministic base environment (including
`PYTHONDONTWRITEBYTECODE: "1"`), `outputBranch: candidate`, a `quarantine`
repository, and quality checks/quarantine. The pipeline `infer` consumes
`dataset@master` glob `/records/*`; `aggregate` consumes `infer@master` glob
`/`.

| Generated project | Pipeline `name` | Profile purpose | Command | Parallelism | Quality / placement |
| --- | --- | --- | --- | --- | --- |
| `aggregate` (`distributed-gpu-infer-aggregate`) | `aggregate` | Whole-commit aggregation | `python3 <repo>/examples/distributed-gpu-inference/scripts/aggregate.py` | default 1 | `aggregate-contract`, maxFailureRatio `0`, no placement/GPU |
| `infer-fault` (`distributed-gpu-infer-fault`) | `infer` | Intentional exhausted failure (`INFER_FAULT_ATTEMPTS: "2"`, `datumTries: 2`) | `python3 <repo>/examples/distributed-gpu-inference/scripts/infer.py` | `constant: 4` | `infer-contract`, maxFailureRatio `0.15`, partialOutput `retain`, no placement/GPU |
| `infer-recovery` (`distributed-gpu-infer-recovery`) | `infer` | Same pipeline update; transient failure retried (`INFER_FAULT_ATTEMPTS: "1"`, `datumTries: 2`) | same | `constant: 4` | same |
| `infer-gpu` (`distributed-gpu-infer-gpu`) | `infer` | Optional GPU placement declaration | `python3 /opt/gpu-infer/scripts/infer.py` | `constant: 2` | `placement: gpu`, resources `gpu-infer` requests `gpu: 1`, `INFER_DEVICE: gpu`, quality check using the control-plane checkout path |

The CPU `infer` profiles also set `INFER_FAULT_RECORD: rec-05`,
`INFER_FAULT_MARKER` and `INFER_FAULT_STATE` to temporary paths the driver
creates, and either `INFER_FAULT_ATTEMPTS: "2"` (fault run) or `"1"`
(recovery); the GPU profile sets none of the fault variables. The GPU profile declares a distinct image
`infer-tools-gpu` mapped to `distributed-gpu-infer:local` (an operator-built
image containing Python 3.12, the scripts at `/opt/gpu-infer/scripts`, and the
fixtures if needed); the CPU profiles declare `infer-tools: python:3.12-slim`.
The pipeline names are `infer` in all three inference profiles, so applying
the recovery or GPU project is a pipeline update that creates a new immutable
pipeline version and processes the input head under the new transform.

Representative `infer-fault` project (the recovery/GPU profiles differ only
in the documented fields):

```yaml
apiVersion: sandman/v1
kind: Project
name: distributed-gpu-infer-fault
description: Distributed deterministic inference with an intentional exhausted datum failure.
repos:
  - name: dataset
    description: Input record snapshots published by the example.
  - name: quarantine
    description: Failed quality-gate outputs retained as evidence.
images:
  - name: infer-tools
    image: python:3.12-slim
inputs:
  - name: records
    repo: dataset
    branch: master
    glob: "/records/*"
pipelines:
  - name: infer
    image: infer-tools
    input: records
    cmd: ["python3", "<repo>/examples/distributed-gpu-inference/scripts/infer.py"]
    env:
      PYTHONHASHSEED: "0"
      TZ: UTC
      LC_ALL: C.UTF-8
      LANG: C.UTF-8
      INFER_DEVICE: cpu
      INFER_FAULT_RECORD: rec-05
      INFER_FAULT_ATTEMPTS: "2"
      INFER_FAULT_MARKER: "<work>/fault-enabled"
      INFER_FAULT_STATE: "<work>/fault-state"
    parallelism:
      constant: 4
    outputBranch: candidate
    datumTries: 2
    datumTimeout: 1m
    jobTimeout: 5m
    quality:
      minFiles: 1
      minDatums: 1
      maxFailureRatio: 0.15
      requiredPaths:
        - "predictions/*.json"
      checks:
        - name: infer-contract
          command:
            - python3
            - "<repo>/examples/distributed-gpu-inference/scripts/check_infer.py"
            - --root
            - .
          timeout: 1m
      partialOutput:
        onFailure: retain
      quarantine:
        enabled: true
        onFailure: quarantine
        repository: quarantine
        branch: quarantine/out
        pathPrefix: .quarantine
```

The `aggregate` project declares input `predictions` on repo `infer`, branch
`master`, glob `/`; command `python3 <repo>/examples/distributed-gpu-inference/scripts/aggregate.py`;
required paths `results.json` and `results.summary.json`; check
`aggregate-contract` running `check_aggregate.py --root .`; `maxFailureRatio: 0`;
and the same quarantine declaration. The optional GPU profile adds:

```yaml
resources:
  - name: gpu-infer
    requests:
      cpu: 2
      memory: 4G
      disk: 2G
      gpu: 1
    limits:
      cpu: 4
      memory: 8G
# pipeline infer updates additionally:
#   image: infer-tools-gpu
#   placement: gpu
#   resources: gpu-infer
#   parallelism: {constant: 2}
#   env: INFER_DEVICE: gpu (and no fault variables)
```

The GPU profile's command and check paths in the generated project are
`/opt/gpu-infer/scripts/infer.py` and the checkout's
`<repo>/examples/distributed-gpu-inference/scripts/check_infer.py` respectively
(quality checks execute on the control-plane host, not inside the worker
container). The generated project is valid under the current strict project
schema; it does not add new schema fields.

## 5. Expected results

Tree digests use the convention in §2.1. All JSON outputs are canonical
UTF-8/LF; commit IDs and timestamps vary by run and are never asserted
literally.

### 5.1 Inference and aggregate digests

| Tree | Contents | Tree SHA-256 |
| --- | --- | --- |
| `dataset@master` snapshot | Eight `records/rec-XX/input.json` files | `4b82137997d70f59ea593900eed3bb7e25489c6f0dee3707ff3e6b09471710ae` |
| Partial inference output (failed `rec-05`, 7 predictions) | `predictions/rec-01.json`, `rec-02`, `rec-03`, `rec-04`, `rec-06`, `rec-07`, `rec-08` | `9fd442a8e217277249a594580e586f6e4bba2965f96b930e8f249433a0b4d44d` |
| Complete inference output (8 predictions) | all eight `predictions/rec-XX.json` | `007bd645e6a208ed7f34dd96c3e77af8f4acf5a1a8029f35eaa146ec9e28ecc6` |
| Complete aggregate output | `results.json` and `results.summary.json` | `27843018830469888c112351cd79319b95c4ecb2fbfc231bc79899c3409f2561` |

Exact aggregate file hashes:

| File | SHA-256 |
| --- | --- |
| `results.json` | `00885bf502500e0eb06883f46c5eec2e412e5b21ac5450e2003c2ff4a5e96a87` |
| `results.summary.json` | `b1bdfeabd57c34ebf8c185b818b8397c2e00a8442d5d29e72d5d9c675ea4479c` |

Expected `results.json` values: `recordCount: 8`, `counts:
{billing: 3, shipping: 2, account: 1, technical: 2}`, model
`{name: "keyword-classifier-v1", revision: "v1"}`, and the eight prediction
entries matching the §2.1 table in `recordId` order. `resultsSha256` in
`results.summary.json` equals the `results.json` file SHA-256 above.

### 5.2 Failure, retry, and recovery expectations

| Phase | Expected durable evidence |
| --- | --- |
| Initial fault run (`INFER_FAULT_ATTEMPTS: "2"`, `datumTries: 2`) | Seven datums succeed; datum `rec-05` fails after exactly 2 attempts (`tries: 2`), with stderr/log `ERROR reason=injected_transient_failure record=rec-05` and exit status 2. Job state `failure`; `processed: 7`, `failed: 1`; job reason names `rec-05`; `quality.state: "passed"`, `quality.passed: true`, `quality.failedChecks: []` (failure ratio `1/8 = 0.125` is within `maxFailureRatio: 0.15`, and `infer-contract` validates the seven present predictions). `outcome.execution: "partial_failure"`, `outcome.dataQuality: "passed"`, `outcome.publication: "retained"`. The managed output commit is finished with `lifecycle: "retained"` and tree digest `9fd442a8...`; `infer@candidate` is absent/unchanged; `aggregate` has no job and `infer@master` is absent. `sandman job inspect <job> --json` recovery output state is `partial`, promotion is `blocked` with `producer_failed` and `partial_output` among reasons, and `sandman datum list <job>` reports `rec-05` failed and seven success datums. |
| Recovery update (`INFER_FAULT_ATTEMPTS: "1"`, `datumTries: 2`) | Applying the `infer-recovery` project updates pipeline `infer` to a new version and processes the same `dataset@master` head. Datums `rec-01`–`rec-04`, `rec-06`–`rec-08` are unchanged and skipped with carried outputs; `rec-05` runs, fails attempt 1 with `injected_transient_failure`, succeeds attempt 2 (`tries: 2`). Job state `success`; `processed: 1`, `skipped: 7`, `failed: 0`; `explain job` attempts report `datumCount: 8`, `succeeded: 1`, `skipped: 7`, `retried: 1`, `maxTries: 2`. Quality passed; output published to `infer@candidate` with complete tree digest `007bd645...`; logs contain the retry error line and the second attempt. The failed job record, retained partial commit, and their evidence are unchanged. |
| Aggregation | `sandman branch create infer master <infer-candidate-commit>` creates the watched branch at the verified candidate commit and triggers `aggregate` exactly once. `sandman flush commit infer@master --timeout 5m` settles it. Job state `success`; `processed: 1`; quality passed with `aggregate-contract`; `aggregate@candidate` tree digest `278430188...`; `results.json`/`results.summary.json` hashes match §5.1; `aggregate@master` is not required. |

### 5.3 Placement explanation expectations

| Check | Expected |
| --- | --- |
| Default CPU/process profile (`explain pipeline infer --json` after recovery) | `placement.label: ""`, `placement.gpuRequest: 0`, `placement.gpuPerDatum: 0`, `placement.parallelism: 4`, `placement.cpuRequest: 0`, `placement.memoryRequest: ""`; input `records` ready; no GPU waiting reason; pipeline state `running` after success. |
| Default CPU/process job placement (`explain placement <infer-job-id> --json` and `explain job`) | Response `schemaVersion: 1`, matching `jobId`/`pipeline: "infer"`, `jobState: "success"` (or terminal state), and persisted `placementDecision.mode: "local_default"` with `placementDecision.chosen` absent/null and `placementDecision.candidates: []`; the job's `gpus` is empty. No worker lease was required; `sandman explain placement` returns the stored snapshot verbatim. |
| GPU profile apply (`explain pipeline infer --json` after applying `infer-gpu`) | Pipeline updated to a new version (`>= 3`) with `placement.label: "gpu"`, `placement.gpuPerDatum: 1`, `placement.parallelism: 2`, `placement.gpuRequest: 2`, `placement.cpuRequest: 2`, `placement.memoryRequest: "4G"`; `eligibleWorkers: []`, `availableWorkers: []`; `reason` and `waitingReasons` include the deterministic reason `no execution host bearing placement label "gpu" with 2 free GPUs` (waiting reason prefixed `unavailable worker: ` in `waitingReasons`). If a job record is created for the input head it must not succeed; `infer@candidate` remains the recovery commit (`007bd645...`), `infer@master` is unchanged, and `aggregate` has no new job. No CPU fallback execution occurs. Attempting `sandman flush commit dataset@master` after the unplaceable GPU update must not be part of the automated lane. |

## 6. Workflow and operator steps

### 6.1 Offline validation and deterministic no-daemon check

```sh
export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0 TZ=UTC LC_ALL=C.UTF-8 LANG=C.UTF-8
(cd examples/distributed-gpu-inference/fixtures && sha256sum -c SHA256SUMS)
```

The proposed `scripts/run_local.py` (or direct invocation of `infer.py` per
record and `aggregate.py` on the merged output) must reproduce the §5.1
digests with `INFER_FAULT_ATTEMPTS=0` and with no daemon, network, Docker, or
GPU. The driver validates generated projects offline:

```sh
sandman validate "$WORK/projects/aggregate.yaml" --json
sandman validate "$WORK/projects/infer-fault.yaml" --json
sandman validate "$WORK/projects/infer-recovery.yaml" --json
sandman validate "$WORK/projects/infer-gpu.yaml" --json
```

Each report must exit 0 with `valid: true`, the expected project name, and
one pipeline (and `resources` count 1 for the GPU project).

### 6.2 Daemon workflow

After starting the disposable process daemon (§3) and applying the
`infer-fault` project followed by the `aggregate` project, publish the dataset
snapshot and wait for the failure drill to settle:

```sh
sandman watch --once --delete --state "$WORK/dataset-watch.json" \
  "$WORK/raw-1" dataset@master
sandman flush commit dataset@master --timeout 5m
```

The published commit's tree digest must equal `4b821379...`. Identify the
failed `infer` job with `sandman job list infer --json` (or the failed job for
the published commit), then inspect its evidence with `sandman job inspect
<job-id> --json`, `sandman explain job <job-id> --json`, `sandman datum list
<job-id> --json`, and `sandman explain commit <retained-output-commit>`
(confirming `lifecycle: retained`; the retained commit's staged output tree
digest is `9fd442a8...`). Confirm no `infer@candidate`, no `infer@master`, and
no aggregate job.

Apply the recovery profile and flush the resulting job (the project update
itself triggers processing of the same dataset head):

```sh
sandman apply "$WORK/projects/infer-recovery.yaml" --json
sandman flush commit dataset@master --timeout 5m
```

Confirm the new `infer` job succeeded with the counts and retry evidence in
§5.2, download/verify `infer@candidate` tree digest `007bd645...`, then adopt
the verified commit on the watched branch and run aggregation:

```sh
sandman branch create infer master "$INFER_CANDIDATE"
sandman flush commit infer@master --timeout 5m
```

Verify the aggregate job succeeded and `aggregate@candidate` matches §5.1
(for example `sandman get aggregate@candidate -o "$WORK/aggregate-out"` and
tree-digest the downloaded tree). Keep the dataset watch journal outside the
snapshot directory; `--delete` is required so the remote dataset tree exactly
matches the snapshot. A plain `put` does not delete omitted paths.

### 6.3 GPU profile validation

After the CPU workflow and aggregate verification, validate and apply the
optional GPU project, then inspect placement without waiting for a job:

```sh
sandman validate "$WORK/projects/infer-gpu.yaml" --json
sandman apply "$WORK/projects/infer-gpu.yaml" --json
sandman explain pipeline infer --json
```

Expected fields are in §5.3. Do not start a flush after this apply and do not
expect a successful GPU job on the process-only default lane. No automatic
CPU fallback is implied by the failed placement; the deterministic CPU/process
lane is the explicit profile used earlier, and choosing it is an operator
decision, not a runtime fallback.

## 7. Hardware, runtime, and scope caveats

- **Default requirements:** Linux or macOS, a built or installed `sandman`
  binary, Python 3.12, POSIX utilities for manual checks (`sha256sum`), and a
  free loopback port. No Docker, Kubernetes, network, cloud account, external
  model service, or GPU is required by the default lane.
- **Process-backend scope:** the process backend runs unplaced transformations
  directly on the daemon host. It does not enforce resource requests/limits,
  does not pull or run the declared image, and records `imageDigest: null`.
  The default CPU profile therefore omits `placement` and GPU requests; a
  placed pipeline cannot be forced onto the process backend.
- **No automatic GPU fallback:** production and this example never silently
  degrade a `gpu`-placed pipeline to CPU. Missing GPU capacity leaves the
  pipeline/job waiting or crashed with the deterministic placement reason in
  §5.3. The deterministic CPU/process path is an explicitly selected profile.
- **Failed-only replay is not the process-lane recovery path:** the
  process backend is not an `ImageDigester` and leaves the job's
  `imageDigest` null; `sandman job replay --failed-only` requires a recorded
  immutable OCI digest from a container/worker execution and will refuse such
  a process job. This example therefore recovers through a pipeline update
  with the same input head, which reuses unchanged successful datums through
  live dedup and retries only the failed datum. If a container/worker lane is
  added later, the same failure drill may also be exercised with failed-only
  replay against a recorded image digest.
- **Optional GPU hardware:** running the GPU profile for real requires
  Docker, an NVIDIA driver/GPU set, and a registered worker bearing the `gpu`
  label with at least 2 schedulable devices, for example:
  `sandman worker -name gpu-worker-1 -control http://127.0.0.1:$PORT -port <n>
  -label gpu -gpu 0 -gpu 1`. The worker must execute an image containing
  Python 3.12 and the example scripts at `/opt/gpu-infer/scripts` (the
  proposed `distributed-gpu-infer:local` image). The daemon host must resolve
  the generated quality-check script path. The deterministic fixture oracle
  produces the same output bytes when `INFER_DEVICE=gpu`; it performs no CUDA
  kernel work and makes no GPU performance, utilization, or production-model
  accuracy claim. No GPU CI lane is wired by default.
- **Optional GPU profile `parallelism`:** the GPU profile sets
  `parallelism: 2` with `requests.gpu: 1`, so the pipeline's `gpuRequest` is
  `2`; a worker with only one GPU is ineligible (`requires 2 GPUs; worker
  advertises 1` or `requires 2 free GPUs; worker has 1 of 1 free`). Use two
  GPUs or adjust the profile in a local experiment, never by weakening the
  default example.
- **Checkout path translation:** when the checkout lives under `/tmp`, the
  process backend rewrites `/tmp` in command arguments; the driver must use a
  stable non-`/tmp` path for scripts/fixtures and the fault marker/state.
- **Fault injection:** the fault marker and state are temporary test inputs
  outside the repository; they must be removed with the work directory. Do
  not ship fault settings in a production project. The state counter is keyed
  by `JOB_ID` so each job starts a bounded, deterministic retry schedule.
- **Quality and determinism limits:** the custom checks validate the fixture
  contract, not production model quality. Stage outputs exclude timestamps,
  random IDs, host paths, and device names; reruns are byte-identical.
- **Cleanup:** run with `PYTHONDONTWRITEBYTECODE=1`; stop the daemon and any
  optional worker, remove temporary state, the watch journal, fault marker
  and state, and any `__pycache__` under the example directory. Bind
  loopback only; the example uses no secrets.

## 8. Automated verification contract

The proposed driver `run_example.py --sandman <binary> --json` must:

1. Verify `fixtures/SHA256SUMS` for the eight input files and validate all
   four generated projects offline; assert the input table and dataset digest
   in §2/§5.
2. Create a temporary work directory (with a non-`/tmp` asset path when the
   checkout is under `/tmp`), create the fault marker/state, materialize the
   dataset snapshot, and confirm the offline no-daemon digests when
   `run_local.py` is used.
3. Start the disposable process-backend daemon, wait for readiness, apply the
   `infer-fault` project followed by the `aggregate` project, publish
   `dataset@master` with
   `watch --once --delete`, flush, and assert the failure evidence in §5.2:
   dataset digest, exactly one failed datum `rec-05` with 2 tries and exit 2,
   seven successful datums, job state `failure`, quality passed with ratio
   `0.125 <= 0.15`, `partialOutput` retained, partial commit digest
   `9fd442a8...`, absent/unchanged `infer@candidate`, no `infer@master`, and
   no aggregate job.
4. Apply `infer-recovery`, flush, and assert the new pipeline version and job
   succeeded with `processed: 1`, `skipped: 7`, `retried: 1`, `maxTries: 2`,
   quality passed, and complete candidate tree digest `007bd645...`.
   Confirm the failed job and retained commit remain unchanged.
5. Create `infer@master` at the verified candidate commit, flush, and assert
   one successful aggregate job, quality passed, aggregate tree digest
   `278430188...`, `results.json`/`results.summary.json` hashes, record count
   8, and counts `{billing: 3, shipping: 2, account: 1, technical: 2}`.
6. Assert the CPU/process placement explanations in §5.3 (local-default job
   decision, empty label/GPU request, parallelism 4).
7. Apply `infer-gpu`, assert a new pipeline version and the exact GPU
   placement fields/refusal reason in §5.3; assert no successful new `infer`
   job, `infer@candidate` and `infer@master` unchanged, no new aggregate job,
   and no CPU fallback. Do not flush or wait on the unplaceable GPU update.
8. Emit one schema-versioned JSON summary and exit `0` only if every
   assertion passes; fail non-zero naming the failing check and expected/actual
   digest or field. A deliberately corrupted expected digest, fixture byte,
   fault-count configuration, or placement expectation must make the driver
   fail. The shell/Make wrapper must build a fresh temporary CLI binary,
   invoke the driver, and not run the full conformance suite.

Documentation checks for this specification (and the proposed example README)
are:

```sh
scripts/check-markdown-links.sh
scripts/check-terminology.sh
scripts/check-lifecycle-docs-policy.sh --static-only
scripts/check-lifecycle-docs-policy.sh
```

## 9. Acceptance criteria

The proposed example is complete when all of the following hold:

1. The proposed assets exist at §1; the fixture checksums and dataset tree
   digest match §2; the scripts implement the deterministic oracle, fault
   injection, aggregation, and checks without non-standard dependencies; and
   the four generated projects validate with the current strict project
   schema using only implemented fields.
2. The default no-daemon and one-command daemon verification run on a clean
   machine with no Docker, GPU, network, or pre-existing daemon state; the
   driver matches every digest, count, quality/outcome field, and placement
   assertion in §5 and exits 0 only when all pass.
3. The intentional fault run reproducibly fails `rec-05` after 2 attempts,
   passes the declared quality gate at ratio `0.125`, retains the seven-datum
   partial commit `9fd442a8...`, leaves candidate/master/aggregate untouched,
   and records the recovery summary evidence.
4. The recovery pipeline update reuses seven successful datums, retries only
   `rec-05` to success with `retried: 1`/`maxTries: 2`, publishes complete
   inference tree `007bd645...`, and the adopted `infer@master` triggers
   aggregation to tree `278430188...` with the exact results hashes/counts.
5. The optional GPU project validates, updates the pipeline version, and
   `sandman explain pipeline infer --json` reports `placement.label: "gpu"`,
   `gpuRequest: 2`, `gpuPerDatum: 1`, `parallelism: 2`, the requested CPU/
   memory values, empty eligible/available workers, and the exact missing
   GPU-worker/free-GPU reason; no GPU execution is fabricated and no CPU
   fallback occurs.
6. A deliberately broken expected digest/fixture or fault configuration makes
   the driver fail non-zero with the failing check named; repeated successful
   runs produce byte-identical stage trees.
7. Link, terminology, and lifecycle-doc policy checks pass for the added
   documentation; no generated `__pycache__`, temporary daemon state, or
   fault artifacts remain in the repository.

## Related documents

- [Local document-intelligence example specification](local-document-intelligence-specification.md)
- [Declarative project definitions](../guides/project-definition.md)
- [Pipelines in depth](../guides/pipelines.md)
- [Pipeline quality expectations](../reference/quality-gates.md)
- [Recovering failed jobs](../guides/failure-recovery.md)
- [Reproduce and replay](../guides/reproduce-replay.md)
- [Worker placement scoring and explain](../operations/worker-placement.md)
- [Installation and GPUs](../getting-started/installation.md#gpus)
- [Capacity planning report](../operations/capacity-planning.md)
- [JSON output contracts](../reference/json-contracts.md)
- [CLI reference](../reference/cli-reference.md)
- [Feature boundaries](../architecture/feature-boundaries.md)
