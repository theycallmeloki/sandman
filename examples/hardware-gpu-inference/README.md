# Hardware-backed GPU inference example

An opt-in, bounded example that runs a real quantized integer neural layer on
an NVIDIA GPU through the CUDA Driver API and validates the corresponding
Sandman project declaration (`placement: gpu`, one GPU requested).

Unlike the deterministic fixture lanes in
[distributed GPU inference](../distributed-gpu-inference/README.md) and
[document processing and search](../document-processing-search/README.md),
which only declare and explain GPU placement, this example executes an actual
GPU kernel. The kernel is embedded PTX loaded with `ctypes` from `libcuda`, so
no third-party Python package, CUDA toolkit (`nvcc`), Docker, or network access
is required beyond an installed NVIDIA driver and device.

## Requirements and skip behavior

- An NVIDIA driver providing `libcuda.so.1` (Linux), `libcuda.dylib` (macOS), or
  `libcuda.dll` (Windows) and at least one CUDA device. The PTX kernel targets
  `sm_52` and is JIT-compiled by the driver for the local device.
- Python 3 (standard library only), a built `sandman` CLI, and POSIX utilities
  (Windows-native hosts are not exercised by the Make wrapper).
- No Docker, network, cloud account, external model service, or pre-existing
  daemon state.

The GPU runtime is strictly opt-in. When the CUDA driver or a device is
unavailable, the driver computes the pure-Python reference checks, reports
`"skipped": true` with a named `no_gpu_runtime` skip diagnostic, and exits `0`.
It never fabricates a GPU result and never silently falls back to CPU (the JSON
summary includes `cpuFallbackExecuted: false`). Pass `--require-gpu` (or set
`GPU_INFERENCE_HARDWARE_REQUIRE=1` for the Make target) to fail closed instead.

## Run

From the repository root, the opt-in Make target builds a fresh temporary
`sandman` binary (so an installed binary cannot mask the checkout) and runs the
driver:

```sh
make test-hardware-gpu-inference-example
GPU_INFERENCE_HARDWARE_REQUIRE=1 make test-hardware-gpu-inference-example
```

The target is not part of `make test` or the deterministic
release-qualification gate. CI runs it in `.github/workflows/examples.yml`; on
a hosted runner without a GPU it reports the designed skip, and a repository
variable can point the job at a GPU-capable runner and require the GPU. You
can also run the driver directly against an existing binary:

```sh
python3 examples/hardware-gpu-inference/run_example.py \
  --sandman ./sandman --json
python3 examples/hardware-gpu-inference/run_example.py \
  --sandman ./sandman --require-gpu --json
```

`--device-index N` selects a CUDA device (default `0`); `--libcuda` overrides
the driver library path; `--keep-work` retains the temporary project directory;
`--outcomes <path>` overrides the expected-outcomes manifest to verify
fail-closed digest handling. `--json` emits one schema-versioned summary with
device metadata, checks, explicit skips, outputs, labels, and digests.

## What the driver verifies

1. **Pinned model and fixture:** `model/quantized-layer.json` (4 inputs, 3
   outputs, exact signed int32 weights and bias) and
   `fixtures/records.json` (six records) load and match the expected shape.
2. **CPU reference oracle:** the pure-Python `ReLU(W·x + b)` computation and
   deterministic argmax labels (lowest index on ties) match
   `expected/outcomes.json`, including its canonical `outputsSha256`.
3. **GPU runtime:** the CUDA Driver API initializes (`cuInit`), enumerates at
   least one device, and reports device name and compute capability. If it does
   not, the run is the designed `no_gpu_runtime` skip or a fail-closed error
   with `--require-gpu`.
4. **Real kernel execution:** the embedded `quantized_layer` PTX kernel runs
   on the device over the full batch (`batch × outputDim` threads), with
   device allocation and host/device copies through the driver API.
5. **Exact parity and determinism:** GPU outputs and labels are bit-identical
   to the CPU reference (all arithmetic is exact integer, no float tolerance);
   a second GPU run is identical; the canonical digest matches
   `expected/outcomes.json` (`7a974219…c9cc6`).
6. **Sandman project declaration:** a generated `sandman/v1` project with
   `placement: gpu`, a `gpu: 1` resource request, and the inference command is
   validated offline with `sandman validate --json` (no daemon required).

## Limits

- **Execution path.** The driver executes the GPU kernel directly through the
  CUDA Driver API; it does not wait for a Sandman worker to schedule the job.
  The generated project is validated, not applied/run, because the process
  backend has no GPU worker and a containerized GPU worker would require a
  CUDA image pull. The example is honest about this: the GPU work is real, the
  placement declaration is validated, and no fabricated Sandman GPU job
  execution is claimed.
- **Model size and quality.** The layer is deliberately tiny (4→3 quantized
  integers) and is an inference-mechanics example, not a model-quality or
  throughput benchmark.
- **Hardware scope.** Only NVIDIA CUDA devices are exercised. Multi-GPU
  selection, memory pressure, and concurrent execution are out of scope.
- **Platforms.** The Make wrapper assumes a POSIX host; the driver itself uses
  `ctypes` and can load the platform library names, but only Linux/macOS hosts
  are documented and tested.

## Files

```text
README.md                              this walkthrough
model/quantized-layer.json             deterministic int32 weights and bias
fixtures/records.json                  six deterministic feature records
expected/outcomes.json                 pinned outputs, labels, and outputsSha256
scripts/gpu_infer.py                   CUDA Driver API loader, embedded PTX kernel, CPU reference
run_example.py                         opt-in driver, skip/require policy, assertions, JSON summary
```

Supporting entry points:
[`scripts/hardware-gpu-inference-example-test.sh`](../../scripts/hardware-gpu-inference-example-test.sh),
Make target `test-hardware-gpu-inference-example`, and
[`docs/examples/README.md`](../../docs/examples/README.md).
