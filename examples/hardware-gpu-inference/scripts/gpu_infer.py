#!/usr/bin/env python3
"""Hardware-backed quantized inference layer on an NVIDIA GPU.

Runs a tiny integer neural layer (``ReLU(W·x + b)`` and argmax label) on the
first available CUDA device through the CUDA Driver API loaded with ``ctypes``.
There is no third-party Python dependency and no CPU fallback: when the CUDA
driver or a device is unavailable, callers receive an explicit diagnostic and
must report a skip (or fail closed when a GPU was required).

All arithmetic is exact signed integer arithmetic, so the GPU result is
bit-identical to the pure-Python reference on every device; no floating-point
tolerance is involved. The kernel is embedded PTX and is JIT-compiled by the
driver for the local device.
"""

from __future__ import annotations

import argparse
import ctypes
import hashlib
import json
import os
import sys
from pathlib import Path
from typing import Any

PTX_KERNEL = r"""
.version 7.0
.target sm_52
.address_size 64

.visible .entry quantized_layer(
    .param .u64 p_inputs,
    .param .u64 p_weights,
    .param .u64 p_bias,
    .param .u64 p_out,
    .param .u32 p_batch,
    .param .u32 p_in_dim,
    .param .u32 p_out_dim
)
{
    .reg .pred %p<4>;
    .reg .b32 %r<16>;
    .reg .b64 %rd<12>;
    .reg .s32 %s<8>;

    mov.u32 %r1, %ctaid.x;
    mov.u32 %r2, %ntid.x;
    mov.u32 %r3, %tid.x;
    mad.lo.u32 %r4, %r1, %r2, %r3;
    ld.param.u32 %r5, [p_batch];
    ld.param.u32 %r6, [p_in_dim];
    ld.param.u32 %r7, [p_out_dim];
    mul.lo.u32 %r8, %r5, %r7;
    setp.ge.u32 %p1, %r4, %r8;
    @%p1 bra DONE;

    div.u32 %r9, %r4, %r7;
    rem.u32 %r10, %r4, %r7;

    ld.param.u64 %rd1, [p_inputs];
    ld.param.u64 %rd2, [p_weights];
    ld.param.u64 %rd3, [p_bias];
    ld.param.u64 %rd4, [p_out];

    mul.wide.u32 %rd5, %r10, 4;
    add.u64 %rd6, %rd3, %rd5;
    ld.global.s32 %s1, [%rd6];

    mov.u32 %r11, 0;
LOOP:
    setp.ge.u32 %p2, %r11, %r6;
    @%p2 bra AFTER;
    mul.lo.u32 %r12, %r9, %r6;
    add.u32 %r12, %r12, %r11;
    mul.wide.u32 %rd7, %r12, 4;
    add.u64 %rd7, %rd1, %rd7;
    ld.global.s32 %s2, [%rd7];

    mul.lo.u32 %r13, %r10, %r6;
    add.u32 %r13, %r13, %r11;
    mul.wide.u32 %rd8, %r13, 4;
    add.u64 %rd8, %rd2, %rd8;
    ld.global.s32 %s3, [%rd8];

    mad.lo.s32 %s1, %s2, %s3, %s1;
    add.u32 %r11, %r11, 1;
    bra LOOP;
AFTER:
    max.s32 %s1, %s1, 0;
    mul.wide.u32 %rd9, %r4, 4;
    add.u64 %rd9, %rd4, %rd9;
    st.global.s32 [%rd9], %s1;
DONE:
    ret;
}
"""

BLOCK_DIM = 64
LIBRARY_CANDIDATES = ("libcuda.so.1", "libcuda.so", "libcuda.dylib", "libcuda.dll")
LIBRARY_ENV = "SANDMAN_GPU_INFERENCE_LIBCUDA"
LAYER_DESCRIPTION = "ReLU(W*x+b) exact int32; argmax label lowest index on ties"


class GpuRuntimeError(RuntimeError):
    """The CUDA driver or device is unavailable or rejected an operation."""


def _load_cuda() -> ctypes.CDLL:
    override = os.environ.get(LIBRARY_ENV, "").strip()
    candidates = (override,) if override else LIBRARY_CANDIDATES
    last_error = ""
    for name in candidates:
        if not name:
            continue
        try:
            cu = ctypes.CDLL(name)
        except OSError as exc:
            last_error = str(exc)
            continue
        return cu
    raise GpuRuntimeError(
        f"CUDA driver library not loadable ({last_error or 'not found'}); "
        "an NVIDIA driver providing libcuda is required"
    )


def _bind(cu: ctypes.CDLL) -> ctypes.CDLL:
    cu.cuInit.argtypes = [ctypes.c_uint]
    cu.cuInit.restype = ctypes.c_int
    cu.cuDeviceGetCount.argtypes = [ctypes.POINTER(ctypes.c_int)]
    cu.cuDeviceGetCount.restype = ctypes.c_int
    cu.cuDeviceGet.argtypes = [ctypes.POINTER(ctypes.c_int), ctypes.c_int]
    cu.cuDeviceGet.restype = ctypes.c_int
    cu.cuDeviceGetName.argtypes = [ctypes.c_char_p, ctypes.c_int, ctypes.c_int]
    cu.cuDeviceGetName.restype = ctypes.c_int
    cu.cuDeviceGetAttribute.argtypes = [
        ctypes.POINTER(ctypes.c_int),
        ctypes.c_int,
        ctypes.c_int,
    ]
    cu.cuDeviceGetAttribute.restype = ctypes.c_int
    cu.cuDevicePrimaryCtxRetain.argtypes = [ctypes.POINTER(ctypes.c_void_p), ctypes.c_int]
    cu.cuDevicePrimaryCtxRetain.restype = ctypes.c_int
    cu.cuCtxSetCurrent.argtypes = [ctypes.c_void_p]
    cu.cuCtxSetCurrent.restype = ctypes.c_int
    cu.cuModuleLoadData.argtypes = [ctypes.POINTER(ctypes.c_void_p), ctypes.c_void_p]
    cu.cuModuleLoadData.restype = ctypes.c_int
    cu.cuModuleGetFunction.argtypes = [
        ctypes.POINTER(ctypes.c_void_p),
        ctypes.c_void_p,
        ctypes.c_char_p,
    ]
    cu.cuModuleGetFunction.restype = ctypes.c_int
    cu.cuMemAlloc_v2.argtypes = [ctypes.POINTER(ctypes.c_uint64), ctypes.c_size_t]
    cu.cuMemAlloc_v2.restype = ctypes.c_int
    cu.cuMemFree_v2.argtypes = [ctypes.c_uint64]
    cu.cuMemFree_v2.restype = ctypes.c_int
    cu.cuMemcpyHtoD_v2.argtypes = [ctypes.c_uint64, ctypes.c_void_p, ctypes.c_size_t]
    cu.cuMemcpyHtoD_v2.restype = ctypes.c_int
    cu.cuMemcpyDtoH_v2.argtypes = [ctypes.c_void_p, ctypes.c_uint64, ctypes.c_size_t]
    cu.cuMemcpyDtoH_v2.restype = ctypes.c_int
    cu.cuLaunchKernel.argtypes = [
        ctypes.c_void_p,
        ctypes.c_uint,
        ctypes.c_uint,
        ctypes.c_uint,
        ctypes.c_uint,
        ctypes.c_uint,
        ctypes.c_uint,
        ctypes.c_uint,
        ctypes.c_void_p,
        ctypes.POINTER(ctypes.c_void_p),
        ctypes.POINTER(ctypes.c_void_p),
    ]
    cu.cuLaunchKernel.restype = ctypes.c_int
    cu.cuCtxSynchronize.argtypes = []
    cu.cuCtxSynchronize.restype = ctypes.c_int
    cu.cuModuleUnload.argtypes = [ctypes.c_void_p]
    cu.cuModuleUnload.restype = ctypes.c_int
    cu.cuGetErrorString.argtypes = [ctypes.c_int, ctypes.POINTER(ctypes.c_char_p)]
    cu.cuGetErrorString.restype = ctypes.c_int
    return cu


def _error_string(cu: ctypes.CDLL, code: int) -> str:
    text = ctypes.c_char_p()
    try:
        if cu.cuGetErrorString(code, ctypes.byref(text)) == 0 and text.value:
            return text.value.decode("utf-8", "replace")
    except Exception:
        pass
    return "unknown CUDA driver error"


def _check(cu: ctypes.CDLL, result: int, what: str) -> None:
    if result != 0:
        raise GpuRuntimeError(f"{what} failed: CUresult={result} ({_error_string(cu, result)})")


def probe(lib_path: str | None = None) -> dict[str, Any]:
    """Return availability and device metadata without raising on absence."""
    saved = None
    if lib_path is not None:
        saved = os.environ.get(LIBRARY_ENV)
        os.environ[LIBRARY_ENV] = lib_path
    try:
        cu = _bind(_load_cuda())
        _check(cu, cu.cuInit(0), "cuInit")
        count = ctypes.c_int(0)
        _check(cu, cu.cuDeviceGetCount(ctypes.byref(count)), "cuDeviceGetCount")
        if count.value < 1:
            return {
                "available": False,
                "reason": "no_cuda_device",
                "detail": "CUDA driver initialized but reported zero devices",
            }
        devices: list[dict[str, Any]] = []
        for index in range(count.value):
            dev = ctypes.c_int(0)
            _check(cu, cu.cuDeviceGet(ctypes.byref(dev), index), f"cuDeviceGet({index})")
            name_buf = ctypes.create_string_buffer(256)
            _check(cu, cu.cuDeviceGetName(name_buf, 256, dev.value), f"cuDeviceGetName({index})")
            major = ctypes.c_int(0)
            minor = ctypes.c_int(0)
            cu.cuDeviceGetAttribute(ctypes.byref(major), 75, dev.value)  # COMPUTE_CAPABILITY_MAJOR
            cu.cuDeviceGetAttribute(ctypes.byref(minor), 76, dev.value)  # COMPUTE_CAPABILITY_MINOR
            devices.append(
                {
                    "index": index,
                    "name": name_buf.value.decode("utf-8", "replace"),
                    "computeCapability": f"{major.value}.{minor.value}",
                }
            )
        return {
            "available": True,
            "library": os.environ.get(LIBRARY_ENV, "").strip() or "libcuda",
            "deviceCount": count.value,
            "devices": devices,
        }
    except Exception as exc:
        return {"available": False, "reason": "no_gpu_runtime", "detail": str(exc)}
    finally:
        if lib_path is not None:
            if saved is None:
                os.environ.pop(LIBRARY_ENV, None)
            else:
                os.environ[LIBRARY_ENV] = saved


def cpu_reference(model: dict[str, Any], inputs: list[list[int]]) -> list[list[int]]:
    """Pure-Python exact integer reference for the quantized layer."""
    weights = model["weights"]
    bias = model["bias"]
    out_dim = int(model["outputDim"])
    results: list[list[int]] = []
    for row in inputs:
        out = []
        for o in range(out_dim):
            acc = int(bias[o])
            for i, value in enumerate(row):
                acc += int(value) * int(weights[o][i])
            out.append(max(acc, 0))
        results.append(out)
    return results


def labels(outputs: list[list[int]]) -> list[int]:
    return [max(range(len(row)), key=lambda i: (row[i], -i)) for row in outputs]


def run_inference(
    model: dict[str, Any],
    inputs: list[list[int]],
    device_index: int = 0,
    lib_path: str | None = None,
) -> tuple[list[list[int]], dict[str, Any]]:
    """Run the layer on a CUDA device; raise GpuRuntimeError on any failure."""
    saved = None
    if lib_path is not None:
        saved = os.environ.get(LIBRARY_ENV)
        os.environ[LIBRARY_ENV] = lib_path
    try:
        cu = _bind(_load_cuda())
        _check(cu, cu.cuInit(0), "cuInit")
        count = ctypes.c_int(0)
        _check(cu, cu.cuDeviceGetCount(ctypes.byref(count)), "cuDeviceGetCount")
        if count.value < 1:
            raise GpuRuntimeError("no CUDA device available")
        if device_index < 0 or device_index >= count.value:
            raise GpuRuntimeError(f"CUDA device index {device_index} out of range (count={count.value})")
        dev = ctypes.c_int(0)
        _check(cu, cu.cuDeviceGet(ctypes.byref(dev), device_index), "cuDeviceGet")
        name_buf = ctypes.create_string_buffer(256)
        _check(cu, cu.cuDeviceGetName(name_buf, 256, dev.value), "cuDeviceGetName")
        device_name = name_buf.value.decode("utf-8", "replace")

        ctx = ctypes.c_void_p()
        _check(cu, cu.cuDevicePrimaryCtxRetain(ctypes.byref(ctx), dev.value), "cuDevicePrimaryCtxRetain")
        _check(cu, cu.cuCtxSetCurrent(ctx), "cuCtxSetCurrent")

        batch = len(inputs)
        in_dim = int(model["inputDim"])
        out_dim = int(model["outputDim"])
        if batch == 0:
            raise GpuRuntimeError("no input records")
        flat_inputs = [int(v) for row in inputs for v in row]
        if len(flat_inputs) != batch * in_dim:
            raise GpuRuntimeError(f"input shape mismatch: wanted {batch}x{in_dim}, got {len(flat_inputs)} values")
        flat_weights = [int(v) for row in model["weights"] for v in row]
        flat_bias = [int(v) for v in model["bias"]]
        if len(flat_weights) != out_dim * in_dim or len(flat_bias) != out_dim:
            raise GpuRuntimeError("model weight/bias shape mismatch")

        def to_i32_buffer(values: list[int]) -> ctypes.Array:
            return (ctypes.c_int32 * len(values))(*values)

        in_buf = to_i32_buffer(flat_inputs)
        w_buf = to_i32_buffer(flat_weights)
        b_buf = to_i32_buffer(flat_bias)
        out_count = batch * out_dim
        out_buf = (ctypes.c_int32 * out_count)()

        pointers: list[ctypes.c_uint64] = []
        try:
            for buf in (in_buf, w_buf, b_buf):
                pointer = ctypes.c_uint64(0)
                _check(
                    cu,
                    cu.cuMemAlloc_v2(ctypes.byref(pointer), ctypes.sizeof(buf)),
                    "cuMemAlloc",
                )
                pointers.append(pointer)
                _check(
                    cu,
                    cu.cuMemcpyHtoD_v2(pointer, ctypes.cast(buf, ctypes.c_void_p), ctypes.sizeof(buf)),
                    "cuMemcpyHtoD",
                )
            out_ptr = ctypes.c_uint64(0)
            _check(cu, cu.cuMemAlloc_v2(ctypes.byref(out_ptr), ctypes.sizeof(out_buf)), "cuMemAlloc(out)")
            pointers.append(out_ptr)

            ptx_buf = ctypes.create_string_buffer(PTX_KERNEL.encode("utf-8"))
            module = ctypes.c_void_p()
            _check(
                cu,
                cu.cuModuleLoadData(ctypes.byref(module), ctypes.cast(ptx_buf, ctypes.c_void_p)),
                "cuModuleLoadData",
            )
            function = ctypes.c_void_p()
            _check(
                cu,
                cu.cuModuleGetFunction(ctypes.byref(function), module, b"quantized_layer"),
                "cuModuleGetFunction",
            )

            args = [
                ctypes.c_uint64(pointers[0].value),
                ctypes.c_uint64(pointers[1].value),
                ctypes.c_uint64(pointers[2].value),
                ctypes.c_uint64(pointers[3].value),
                ctypes.c_uint32(batch),
                ctypes.c_uint32(in_dim),
                ctypes.c_uint32(out_dim),
            ]
            param_array = (ctypes.c_void_p * len(args))(
                *[ctypes.cast(ctypes.byref(arg), ctypes.c_void_p) for arg in args]
            )
            grid_x = (out_count + BLOCK_DIM - 1) // BLOCK_DIM
            _check(
                cu,
                cu.cuLaunchKernel(
                    function,
                    grid_x,
                    1,
                    1,
                    BLOCK_DIM,
                    1,
                    1,
                    0,
                    None,
                    param_array,
                    None,
                ),
                "cuLaunchKernel",
            )
            _check(cu, cu.cuCtxSynchronize(), "cuCtxSynchronize")
            _check(
                cu,
                cu.cuMemcpyDtoH_v2(ctypes.cast(out_buf, ctypes.c_void_p), out_ptr, ctypes.sizeof(out_buf)),
                "cuMemcpyDtoH",
            )
            flat_out = [int(v) for v in out_buf]
            outputs = [flat_out[r * out_dim : (r + 1) * out_dim] for r in range(batch)]
            meta = {
                "backend": "cuda-driver-api",
                "device": device_name,
                "deviceIndex": device_index,
                "computeCapability": None,
                "ptxTarget": "sm_52",
                "kernel": "quantized_layer",
                "gridX": grid_x,
                "blockX": BLOCK_DIM,
                "exactIntegerArithmetic": True,
            }
            major = ctypes.c_int(0)
            minor = ctypes.c_int(0)
            cu.cuDeviceGetAttribute(ctypes.byref(major), 75, dev.value)
            cu.cuDeviceGetAttribute(ctypes.byref(minor), 76, dev.value)
            meta["computeCapability"] = f"{major.value}.{minor.value}"
            for pointer in pointers:
                cu.cuMemFree_v2(pointer)
            try:
                cu.cuModuleUnload(module)
            except Exception:
                pass
            return outputs, meta
        except Exception:
            for pointer in pointers:
                try:
                    cu.cuMemFree_v2(pointer)
                except Exception:
                    pass
            raise
    finally:
        if lib_path is not None:
            if saved is None:
                os.environ.pop(LIBRARY_ENV, None)
            else:
                os.environ[LIBRARY_ENV] = saved


def main(argv: list[str] | None = None) -> int:
    """Run the layer from checked-in assets and print one JSON result.

    This is the command declared by the example's Sandman project. A GPU
    worker running it must have the CUDA driver and device; unlike the
    example driver, this command fails closed when no GPU runtime is present
    so a scheduled job never reports a fake success.
    """
    here = Path(__file__).resolve().parent
    example = here.parent
    parser = argparse.ArgumentParser(description="run the quantized integer layer on a CUDA device")
    parser.add_argument("--model", default=str(example / "model" / "quantized-layer.json"))
    parser.add_argument("--records", default=str(example / "fixtures" / "records.json"))
    parser.add_argument("--device-index", type=int, default=0)
    parser.add_argument("--libcuda", default=None)
    args = parser.parse_args(argv)
    model = json.loads(Path(args.model).read_text(encoding="utf-8"))
    records = json.loads(Path(args.records).read_text(encoding="utf-8"))["records"]
    inputs = [list(record["features"]) for record in records]
    try:
        outputs, meta = run_inference(model, inputs, device_index=args.device_index, lib_path=args.libcuda)
    except GpuRuntimeError as exc:
        print(f"gpu_infer: ERROR: {exc}", file=sys.stderr)
        return 1
    predicted = labels(outputs)
    canonical = {
        "schemaVersion": 1,
        "model": model["name"],
        "layer": LAYER_DESCRIPTION,
        "records": [
            {"id": str(record["id"]), "label": label, "logits": logits}
            for record, logits, label in zip(records, outputs, predicted)
        ],
        "labels": predicted,
    }
    digest = hashlib.sha256(
        json.dumps(canonical, sort_keys=True, separators=(",", ":")).encode("utf-8")
    ).hexdigest()
    print(json.dumps({"meta": meta, "result": canonical, "outputsSha256": digest}, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
