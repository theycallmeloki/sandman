#!/usr/bin/env python3
"""Hardware-backed GPU inference example driver.

Runs a tiny quantized integer neural layer on a real NVIDIA GPU through the
CUDA Driver API (see ``scripts/gpu_infer.py``), verifies the result is
bit-identical to the pure-Python reference and to pinned expected outcomes,
runs it twice to prove determinism, and validates the generated Sandman
project declaration (``placement: gpu`` with a GPU resource request) offline.

When no CUDA driver/device is available the driver emits one JSON summary with
``"skipped": true`` and a named ``no_gpu_runtime`` diagnostic and exits 0;
pass ``--require-gpu`` (or set ``GPU_INFERENCE_HARDWARE_REQUIRE=1``) to fail
closed instead. No CPU fallback, kernel execution, or result digest is
fabricated when the GPU runtime is absent.

No network, Docker, third-party Python package, or pre-existing daemon state
is used. Exit 0 only when every implemented assertion passes.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import platform
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import Any

sys.path.insert(0, str(Path(__file__).resolve().parent / "scripts"))
import gpu_infer  # noqa: E402

SCHEMA_VERSION = 1
LAYER_DESCRIPTION = gpu_infer.LAYER_DESCRIPTION


class DriverError(Exception):
    def __init__(self, check: str, message: str) -> None:
        super().__init__(message)
        self.check = check
        self.message = message


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def yaml_scalar(value: Any) -> str:
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (int, float)):
        return str(value)
    return json.dumps(str(value), ensure_ascii=False)


def yaml_dump(value: Any, indent: int = 0) -> str:
    """Deterministic minimal YAML emitter for project documents (no PyYAML)."""
    pad = "  " * indent
    lines: list[str] = []
    if isinstance(value, dict):
        for key, item in value.items():
            if isinstance(item, (dict, list)) and item:
                lines.append(f"{pad}{key}:")
                lines.append(yaml_dump(item, indent + 1))
            elif isinstance(item, dict):
                lines.append(f"{pad}{key}: {{}}")
            elif isinstance(item, list):
                lines.append(f"{pad}{key}: []")
            else:
                lines.append(f"{pad}{key}: {yaml_scalar(item)}")
        return "\n".join(lines)
    if isinstance(value, list):
        for item in value:
            if isinstance(item, dict) and item:
                entries = list(item.items())
                first_key, first_value = entries[0]
                if isinstance(first_value, (dict, list)) and first_value:
                    lines.append(f"{pad}- {first_key}:")
                    lines.append(yaml_dump(first_value, indent + 2))
                else:
                    lines.append(f"{pad}- {first_key}: {yaml_scalar(first_value)}")
                for key, nested in entries[1:]:
                    if isinstance(nested, (dict, list)) and nested:
                        lines.append(f"{pad}  {key}:")
                        lines.append(yaml_dump(nested, indent + 2))
                    elif isinstance(nested, dict):
                        lines.append(f"{pad}  {key}: {{}}")
                    elif isinstance(nested, list):
                        lines.append(f"{pad}  {key}: []")
                    else:
                        lines.append(f"{pad}  {key}: {yaml_scalar(nested)}")
            else:
                lines.append(f"{pad}- {yaml_scalar(item)}")
        return "\n".join(lines)
    return f"{pad}{yaml_scalar(value)}"


def canonical_outputs(model_name: str, outputs: list[list[int]], ids: list[str], labels: list[int]) -> dict[str, Any]:
    records = [
        {"id": record_id, "label": label, "logits": logits}
        for record_id, logits, label in zip(ids, outputs, labels)
    ]
    return {
        "schemaVersion": SCHEMA_VERSION,
        "model": model_name,
        "layer": LAYER_DESCRIPTION,
        "records": records,
        "labels": labels,
    }


def outputs_digest(canonical: dict[str, Any]) -> str:
    encoded = json.dumps(canonical, sort_keys=True, separators=(",", ":")).encode("utf-8")
    return sha256_hex(encoded)


class Driver:
    def __init__(self, args: argparse.Namespace) -> None:
        self.args = args
        self.root = Path(__file__).resolve().parents[2]
        self.example = self.root / "examples" / "hardware-gpu-inference"
        self.outcomes_path = Path(args.outcomes).resolve() if args.outcomes else self.example / "expected" / "outcomes.json"
        self.model_path = self.example / "model" / "quantized-layer.json"
        self.records_path = self.example / "fixtures" / "records.json"
        self.checks: list[dict[str, Any]] = []
        self.skips: list[dict[str, Any]] = []
        self.work = Path(tempfile.mkdtemp(prefix="hardware-gpu-inference."))
        self.model: dict[str, Any] = {}
        self.records: list[dict[str, Any]] = []
        self.expected: dict[str, Any] = {}
        self.cpu_outputs: list[list[int]] = []
        self.cpu_labels: list[int] = []
        self.cpu_digest = ""
        self.sandman: Path | None = None

    def pass_check(self, name: str, detail: str = "") -> None:
        self.checks.append({"name": name, "ok": True, "detail": detail})

    def require(self, name: str, condition: bool, message: str) -> None:
        if not condition:
            raise DriverError(name, message)

    def expect(self, name: str, actual: Any, expected: Any, what: str) -> None:
        if actual != expected:
            raise DriverError(name, f"{what}: expected {expected!r}, got {actual!r}")

    def skip(self, name: str, reason: str, detail: str) -> None:
        self.skips.append({"name": name, "status": "skipped", "reason": reason, "detail": detail})

    # -- fixtures and CPU reference ---------------------------------------

    def load_assets(self) -> None:
        for label, path in (
            ("model", self.model_path),
            ("records", self.records_path),
            ("expected outcomes", self.outcomes_path),
        ):
            self.require(f"assets.{label}", path.is_file(), f"missing {label} file: {path}")
        self.model = json.loads(self.model_path.read_text(encoding="utf-8"))
        records_doc = json.loads(self.records_path.read_text(encoding="utf-8"))
        self.expected = json.loads(self.outcomes_path.read_text(encoding="utf-8"))
        self.records = list(records_doc.get("records") or [])
        self.require("assets.records", len(self.records) > 0, "records fixture is empty")
        self.expect("assets.schema", self.model.get("inputDim"), 4, "model inputDim")
        self.expect("assets.schema", self.model.get("outputDim"), 3, "model outputDim")
        self.pass_check("assets.load", f"model={self.model['name']} records={len(self.records)}")

    def compute_cpu_reference(self) -> None:
        inputs = [list(record["features"]) for record in self.records]
        self.cpu_outputs = gpu_infer.cpu_reference(self.model, inputs)
        self.cpu_labels = gpu_infer.labels(self.cpu_outputs)
        canonical = canonical_outputs(
            str(self.model["name"]),
            self.cpu_outputs,
            [str(record["id"]) for record in self.records],
            self.cpu_labels,
        )
        self.cpu_digest = outputs_digest(canonical)
        self.expect("cpu.reference.labels", self.cpu_labels, self.expected.get("labels"), "CPU labels")
        self.expect("cpu.reference.records", canonical["records"], self.expected.get("outputs"), "CPU records")
        self.expect("cpu.reference.digest", self.cpu_digest, self.expected.get("outputsSha256"), "CPU outputs digest")
        self.pass_check("cpu.reference", f"outputsSha256={self.cpu_digest}")

    # -- GPU runtime ------------------------------------------------------

    def probe_gpu(self) -> dict[str, Any]:
        return gpu_infer.probe(lib_path=self.args.libcuda)

    # -- Sandman project declaration --------------------------------------

    def resolve_sandman(self) -> Path | None:
        explicit = self.args.sandman or os.environ.get("SANDMAN_BIN") or ""
        candidates: list[Path] = []
        if explicit:
            candidates.append(Path(explicit).resolve())
        candidates.append(self.root / "sandman")
        for candidate in candidates:
            if candidate.is_file() and os.access(candidate, os.X_OK):
                return candidate
        return None

    def project_definition(self) -> dict[str, Any]:
        return {
            "apiVersion": "sandman/v1",
            "kind": "Project",
            "name": "hardware-gpu-inference",
            "description": "Hardware-backed GPU inference example project declaration.",
            "repos": [
                {
                    "name": "gpu-input",
                    "description": "Quantized feature records for the GPU inference layer.",
                }
            ],
            "images": [{"name": "infer-tools", "image": "python:3.12-slim"}],
            "inputs": [
                {
                    "name": "records",
                    "repo": "gpu-input",
                    "branch": "master",
                    "glob": "/records/*.json",
                }
            ],
            "resources": [
                {
                    "name": "gpu-layer",
                    "requests": {"cpu": 2, "memory": "2G", "disk": "2G", "gpu": 1},
                    "limits": {"cpu": 4, "memory": "4G"},
                }
            ],
            "pipelines": [
                {
                    "name": "infer",
                    "description": "Run the quantized layer on a hardware GPU worker.",
                    "image": "infer-tools",
                    "input": "records",
                    "cmd": ["python3", str(self.example / "scripts" / "gpu_infer.py")],
                    "env": {
                        "PYTHONDONTWRITEBYTECODE": "1",
                        "PYTHONHASHSEED": "0",
                        "TZ": "UTC",
                        "LC_ALL": "C.UTF-8",
                        "LANG": "C.UTF-8",
                    },
                    "placement": "gpu",
                    "resources": "gpu-layer",
                    "outputBranch": "candidate",
                    "datumTries": 1,
                    "datumTimeout": "1m",
                    "jobTimeout": "5m",
                }
            ],
        }

    def validate_project(self) -> None:
        self.sandman = self.resolve_sandman()
        if self.sandman is None:
            self.skip(
                "sandman.validate",
                "sandman_cli_unavailable",
                "sandman CLI not found via --sandman, SANDMAN_BIN, or ./sandman",
            )
            return
        project_path = self.work / "projects" / "hardware-gpu-inference.yaml"
        project_path.parent.mkdir(parents=True, exist_ok=True)
        project_path.write_text(yaml_dump(self.project_definition()) + "\n", encoding="utf-8", newline="\n")
        proc = subprocess.run(
            [str(self.sandman), "validate", str(project_path), "--json"],
            capture_output=True,
            text=True,
            timeout=60,
        )
        self.require(
            "sandman.validate",
            proc.returncode == 0,
            f"sandman validate failed (exit {proc.returncode}): {proc.stderr[-1000:]}",
        )
        report = json.loads(proc.stdout)
        self.expect("sandman.validate", report.get("valid"), True, "project valid")
        self.expect("sandman.validate", report.get("project"), "hardware-gpu-inference", "project name")
        self.expect("sandman.validate", (report.get("summary") or {}).get("pipelines"), 1, "pipeline count")
        self.pass_check("sandman.validate", "placement=gpu resources=gpu-layer validated offline")

    # -- main flow --------------------------------------------------------

    def run(self) -> dict[str, Any]:
        try:
            self.load_assets()
            self.compute_cpu_reference()
            probe = self.probe_gpu()
            if not probe.get("available"):
                detail = str(probe.get("detail") or probe.get("reason") or "no CUDA device")
                if self.args.require_gpu:
                    raise DriverError("gpu.runtime", f"no GPU runtime and --require-gpu is set: {detail}")
                self.skip("gpu.runtime", str(probe.get("reason") or "no_gpu_runtime"), detail)
                return self.summary(skipped=True, skip_reason=str(probe.get("reason") or "no_gpu_runtime"), skip_detail=detail)

            self.pass_check(
                "gpu.runtime",
                f"devices={probe['deviceCount']} first={probe['devices'][0]['name']} cc={probe['devices'][0]['computeCapability']}",
            )
            inputs = [list(record["features"]) for record in self.records]
            outputs_run1, meta = gpu_infer.run_inference(
                self.model,
                inputs,
                device_index=self.args.device_index,
                lib_path=self.args.libcuda,
            )
            outputs_run2, _ = gpu_infer.run_inference(
                self.model,
                inputs,
                device_index=self.args.device_index,
                lib_path=self.args.libcuda,
            )
            labels_run1 = gpu_infer.labels(outputs_run1)
            canonical = canonical_outputs(
                str(self.model["name"]),
                outputs_run1,
                [str(record["id"]) for record in self.records],
                labels_run1,
            )
            digest = outputs_digest(canonical)
            self.expect("gpu.cpu_parity.outputs", outputs_run1, self.cpu_outputs, "GPU outputs vs CPU reference")
            self.expect("gpu.cpu_parity.labels", labels_run1, self.cpu_labels, "GPU labels vs CPU reference")
            self.pass_check("gpu.cpu_parity", "GPU outputs bit-identical to Python reference")
            self.expect("gpu.determinism", outputs_run2, outputs_run1, "second GPU run outputs")
            self.pass_check("gpu.determinism", "two GPU runs identical")
            self.expect("gpu.expected.records", canonical["records"], self.expected.get("outputs"), "expected records")
            self.expect("gpu.expected.labels", labels_run1, self.expected.get("labels"), "expected labels")
            self.expect("gpu.expected.digest", digest, self.expected.get("outputsSha256"), "expected outputs digest")
            self.pass_check("gpu.expected", f"outputsSha256={digest}")
            self.validate_project()
            return self.summary(
                skipped=False,
                gpu_outputs=canonical["records"],
                labels=labels_run1,
                digest=digest,
                gpu_meta=meta,
                probe=probe,
            )
        finally:
            self.cleanup()

    def cleanup(self) -> None:
        if not self.args.keep_work:
            import shutil

            shutil.rmtree(self.work, ignore_errors=True)

    def summary(
        self,
        *,
        skipped: bool,
        skip_reason: str = "",
        skip_detail: str = "",
        gpu_outputs: list[dict[str, Any]] | None = None,
        labels: list[int] | None = None,
        digest: str = "",
        gpu_meta: dict[str, Any] | None = None,
        probe: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        summary: dict[str, Any] = {
            "schemaVersion": SCHEMA_VERSION,
            "example": "hardware-gpu-inference",
            "ok": True,
            "skipped": skipped,
            "platform": platform.system().lower(),
            "model": self.model.get("name"),
            "cpuReference": {"labels": self.cpu_labels, "outputsSha256": self.cpu_digest},
            "checks": self.checks,
            "skips": self.skips,
        }
        if skipped:
            summary["skipReason"] = skip_reason
            summary["skipDetail"] = skip_detail
            summary["gpu"] = {"executed": False, "cpuFallbackExecuted": False}
        else:
            summary["gpu"] = {
                "executed": True,
                "cpuFallbackExecuted": False,
                "probe": probe or {},
                "run": gpu_meta or {},
                "labels": labels or [],
                "outputs": gpu_outputs or [],
                "outputsSha256": digest,
            }
        return summary


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="run the opt-in hardware-backed GPU inference example")
    parser.add_argument("--sandman", default=None, help="path to the sandman CLI binary")
    parser.add_argument("--outcomes", default=None, help="expected outcomes manifest path")
    parser.add_argument("--device-index", type=int, default=0, help="CUDA device index (default 0)")
    parser.add_argument("--libcuda", default=None, help="override the CUDA driver library path")
    parser.add_argument(
        "--require-gpu",
        action="store_true",
        help="fail instead of skipping when the CUDA driver or device is unavailable",
    )
    parser.add_argument("--json", action="store_true", help="emit one schema-versioned JSON summary")
    parser.add_argument("--keep-work", action="store_true", help="keep the temporary work directory")
    args = parser.parse_args(argv)
    try:
        driver = Driver(args)
        summary = driver.run()
    except DriverError as exc:
        print(f"hardware-gpu-inference: FAIL: {exc.check}: {exc.message}", file=sys.stderr)
        return 1
    except Exception as exc:  # unexpected error is a failure, never a skip
        print(f"hardware-gpu-inference: FAIL: unexpected: {exc}", file=sys.stderr)
        return 1

    if args.json:
        print(json.dumps(summary, indent=2, sort_keys=True))
    else:
        if summary["skipped"]:
            print(f"hardware-gpu-inference: SKIP ({summary['skipReason']}): {summary['skipDetail']}")
        else:
            print(f"hardware-gpu-inference: PASS: {summary['gpu']['run'].get('device')} sha256={summary['gpu']['outputsSha256']}")
        for skip in summary["skips"]:
            print(f"hardware-gpu-inference: SKIP {skip['name']} ({skip['reason']}): {skip['detail']}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
