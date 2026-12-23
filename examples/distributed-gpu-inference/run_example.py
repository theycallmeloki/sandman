#!/usr/bin/env python3
"""End-to-end distributed GPU inference example driver and verifier.

Reproduces the bounded deterministic example described in
docs/examples/distributed-gpu-example-specification.md on a disposable
loopback process-backend daemon:

  1. offline fixture checksum/dataset-table verification, expected-outcome
     consistency checks, generated project validation, and a no-daemon
     run_local.py golden digest check;
  2. a disposable process-backend daemon (temporary state, no network,
     Docker, or GPU);
  3. dataset publication and the intentional fault drill: rec-05 fails after
     exactly its configured attempts, the job settles failure with a passing
     quality gate (1 of 8 datums failed within maxFailureRatio 0.15), retains
     the seven-prediction partial output, and leaves candidate/master and the
     aggregate pipeline untouched;
  4. the recovery pipeline update: unchanged successful datums are skipped
     with carried outputs, only rec-05 is retried to success, the complete
     eight-prediction tree is published to infer@candidate, and the failed
     job/retained partial commit remain intact;
  5. branch adoption and whole-commit aggregation: results.json and
     results.summary.json match the pinned digests, counts, and record table;
  6. CPU/process placement explanations: local_default job decision and an
     unplaced pipeline with no GPU request;
  7. the optional GPU placement profile: validates, updates the pipeline
     version, explains the missing GPU-worker/free-GPU reason, and never
     fabricates GPU execution or silently falls back to CPU.

Exit 0 only when every assertion passes; otherwise exit non-zero naming the
failing check and the expected/actual digest or field. --json emits one
schema-versioned JSON summary on stdout.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Any

SCHEMA_VERSION = 1
DEFAULT_TIMEOUT = 120.0
EXPECTED_NAMES = {
    "aggregate": "distributed-gpu-infer-aggregate",
    "infer-fault": "distributed-gpu-infer-fault",
    "infer-recovery": "distributed-gpu-infer-recovery",
    "infer-gpu": "distributed-gpu-infer-gpu",
}
# Fixed fault-drill configuration from the example specification. Expected
# outcomes are verified against this observed behavior from the outcomes
# manifest so a corrupted manifest entry cannot silently change the drill.
FAULT_RUN_ATTEMPTS = 2
RECOVERY_RUN_ATTEMPTS = 1
DATUM_TRIES = 2


class DriverError(Exception):
    """A failed assertion or command, carrying the check name."""

    def __init__(self, check: str, message: str) -> None:
        super().__init__(message)
        self.check = check
        self.message = message


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def tree_digest(root: Path, strip_prefix: str | None = None) -> str:
    """SHA-256 over sorted `<rel_path>\\t<size>\\t<file_sha256>\\n` lines."""
    lines: list[str] = []
    prefix = strip_prefix.rstrip("/") if strip_prefix else ""
    for path in sorted(p for p in root.rglob("*") if p.is_file() and not p.is_symlink()):
        rel = path.relative_to(root).as_posix()
        if prefix:
            if rel == prefix:
                rel = ""
            elif rel.startswith(prefix + "/"):
                rel = rel[len(prefix) + 1 :]
            else:
                continue
        data = path.read_bytes()
        lines.append(f"{rel}\t{len(data)}\t{sha256_hex(data)}\n")
    return sha256_hex("".join(lines).encode("utf-8"))


def verify_sha256sums(root: Path, manifest: Path) -> int:
    checked = 0
    for number, raw in enumerate(manifest.read_text(encoding="utf-8").splitlines(), start=1):
        line = raw.strip()
        if not line:
            continue
        parts = line.split(None, 1)
        if len(parts) != 2:
            raise ValueError(f"{manifest}: line {number}: malformed checksum line")
        digest, rel = parts[0], parts[1].lstrip("*")
        target = root / rel
        if not target.is_file():
            raise ValueError(f"{manifest}: line {number}: missing file {rel}")
        actual = sha256_hex(target.read_bytes())
        if actual != digest:
            raise ValueError(f"{manifest}: {rel}: digest {actual} != expected {digest}")
        checked += 1
    return checked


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


class Driver:
    def __init__(self, args: argparse.Namespace) -> None:
        self.args = args
        self.local_root = Path(__file__).resolve().parents[2]
        self.example = self.local_root / "examples" / "distributed-gpu-inference"
        self.fixtures = self.example / "fixtures"
        self.dataset = self.fixtures / "dataset-v1"
        self.scripts = self.example / "scripts"
        self.outcomes_path = (
            Path(args.outcomes).resolve()
            if args.outcomes
            else self.example / "expected" / "outcomes.json"
        )
        self.sandman = self._resolve_sandman(args.sandman)
        try:
            self.outcomes = json.loads(self.outcomes_path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            raise SystemExit(
                f"distributed-gpu-inference: cannot read outcomes manifest {self.outcomes_path}: {exc}"
            )
        self.env = self._clean_env()
        self.work = Path(tempfile.mkdtemp(prefix="distributed-gpu-infer."))
        self.stage_base: Path | None = None
        self.exec_example = self.example
        self.fault_root = self.work
        self.fault_marker = self.fault_root / "fault-enabled"
        self.fault_state = self.fault_root / "fault-state"
        self.checks: list[dict[str, Any]] = []
        self.digests: dict[str, Any] = {}
        self.commits: dict[str, Any] = {}
        self.jobs_summary: dict[str, Any] = {}
        self.failure_result: dict[str, Any] = {}
        self.recovery_result: dict[str, Any] = {}
        self.aggregate_result: dict[str, Any] = {}
        self.gpu_result: dict[str, Any] = {}
        self.offline_result: dict[str, Any] = {}
        self.daemon_proc: subprocess.Popen[bytes] | None = None
        self.daemon_log_path = self.work / "daemon.log"
        self.daemon_log = None
        self.addr = ""
        self.known_jobs: dict[str, set[str]] = {"infer": set(), "aggregate": set()}
        self.error: DriverError | None = None

    # -- setup helpers ----------------------------------------------------

    def _resolve_sandman(self, given: str | None) -> Path:
        candidates: list[Path] = []
        if given:
            candidates.append(Path(given))
        if os.environ.get("SANDMAN_BIN"):
            candidates.append(Path(os.environ["SANDMAN_BIN"]))
        found = shutil.which("sandman")
        if found:
            candidates.append(Path(found))
        candidates.append(self.local_root / "sandman")
        for candidate in candidates:
            if candidate.is_file() and os.access(candidate, os.X_OK):
                return candidate.resolve()
        raise SystemExit(
            "distributed-gpu-inference: no executable sandman CLI found; "
            "pass --sandman <path> or set SANDMAN_BIN"
        )

    @staticmethod
    def _clean_env() -> dict[str, str]:
        env = {
            k: v
            for k, v in os.environ.items()
            if not k.startswith("SANDMAN_") and not k.startswith("INFER_")
        }
        env.update(
            {
                "PYTHONDONTWRITEBYTECODE": "1",
                "PYTHONHASHSEED": "0",
                "TZ": "UTC",
                "LC_ALL": "C.UTF-8",
                "LANG": "C.UTF-8",
            }
        )
        return env

    def prepare_staging(self) -> None:
        """Expose example assets and fault inputs through a non-/tmp path.

        The process backend rewrites /tmp in command arguments to the job
        temporary directory. A checkout under /tmp therefore needs a stable
        non-/tmp path for scripts, fixtures, and the fault marker/state.
        """
        base: Path | None = None
        for parent in ("/dev/shm", str(Path.home()), "/var/tmp"):
            if not parent or parent.startswith("/tmp") or not os.path.isdir(parent):
                continue
            if not os.access(parent, os.W_OK):
                continue
            try:
                candidate = Path(tempfile.mkdtemp(prefix="distributed-gpu-infer-stage.", dir=parent))
            except OSError:
                continue
            link = candidate / "example"
            try:
                os.symlink(self.example, link)
                (candidate / "fault").mkdir(parents=True, exist_ok=True)
            except OSError:
                shutil.rmtree(candidate, ignore_errors=True)
                continue
            base = candidate
            self.exec_example = link
            self.fault_root = candidate / "fault"
            break
        if base is None:
            if str(self.example).startswith("/tmp/"):
                raise DriverError(
                    "setup.staging",
                    "checkout is under /tmp and no writable non-/tmp staging directory is available",
                )
            self.exec_example = self.example
            self.fault_root = self.work
        self.stage_base = base
        self.fault_marker = self.fault_root / "fault-enabled"
        self.fault_state = self.fault_root / "fault-state"
        self.fault_root.mkdir(parents=True, exist_ok=True)
        self.fault_marker.write_text("enabled\n", encoding="utf-8")
        self.fault_state.mkdir(parents=True, exist_ok=True)

    # -- assertion helpers ------------------------------------------------

    def pass_check(self, name: str, detail: str = "") -> None:
        self.checks.append({"name": name, "ok": True, "detail": detail})

    def require(self, name: str, condition: bool, message: str) -> None:
        if not condition:
            raise DriverError(name, message)

    def expect(self, name: str, actual: Any, expected: Any, what: str) -> None:
        if actual != expected:
            raise DriverError(name, f"{what}: expected {expected!r}, got {actual!r}")

    def expect_close(self, name: str, actual: float, expected: float, what: str, tol: float = 1e-9) -> None:
        if not isinstance(actual, (int, float)) or not math.isfinite(float(actual)) or abs(float(actual) - float(expected)) > tol:
            raise DriverError(name, f"{what}: expected {expected!r}, got {actual!r}")

    # -- subprocess helpers ----------------------------------------------

    def run(
        self,
        cmd: list[str],
        *,
        addr: bool = False,
        check: bool = True,
        timeout: float = DEFAULT_TIMEOUT,
        cwd: Path | None = None,
    ) -> subprocess.CompletedProcess[str]:
        argv = [str(self.sandman)]
        if addr:
            if not self.addr:
                raise DriverError("cli", "daemon address not set")
            argv += ["-addr", self.addr]
        argv += [str(part) for part in cmd]
        try:
            proc = subprocess.run(
                argv,
                cwd=str(cwd or self.local_root),
                env=self.env,
                capture_output=True,
                text=True,
                timeout=timeout,
            )
        except subprocess.TimeoutExpired as exc:
            raise DriverError(
                "cli.timeout",
                f"command timed out after {timeout}s: {' '.join(argv)}",
            ) from exc
        if check and proc.returncode != 0:
            raise DriverError(
                "cli",
                f"command failed with exit {proc.returncode}: {' '.join(argv)}\n"
                f"stdout: {proc.stdout[-2000:]}\nstderr: {proc.stderr[-2000:]}",
            )
        return proc

    def cli(self, *args: str, addr: bool = True, check: bool = True, timeout: float = DEFAULT_TIMEOUT):
        return self.run(list(args), addr=addr, check=check, timeout=timeout)

    def cli_json(self, *args: str, addr: bool = True, check: bool = True, timeout: float = DEFAULT_TIMEOUT):
        proc = self.cli(*args, addr=addr, check=check, timeout=timeout)
        try:
            return json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            raise DriverError(
                "cli.json",
                f"command did not emit JSON: {' '.join(args)}\n"
                f"stdout: {proc.stdout[-2000:]}\nstderr: {proc.stderr[-2000:]}",
            ) from exc

    # -- daemon lifecycle -------------------------------------------------

    @staticmethod
    def free_port() -> int:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.bind(("127.0.0.1", 0))
            return int(sock.getsockname()[1])

    def start_daemon(self) -> None:
        state = self.work / "daemon-state"
        state.mkdir(parents=True, exist_ok=True)
        port = self.free_port()
        self.daemon_log = open(self.daemon_log_path, "wb")
        argv = [
            str(self.sandman),
            "daemon",
            "-state",
            str(state),
            "-port",
            str(port),
            "-bind",
            "127.0.0.1",
            "-no-mdns",
            "-name",
            "distributed-gpu-infer",
            "-runner",
            "process",
            "-job-retention",
            "0",
            "-job-view-retention",
            "0",
        ]
        self.daemon_proc = subprocess.Popen(
            argv,
            cwd=str(self.work),
            env=self.env,
            stdout=self.daemon_log,
            stderr=subprocess.STDOUT,
        )
        self.addr = f"127.0.0.1:{port}"
        deadline = time.monotonic() + 20.0
        last = ""
        while time.monotonic() < deadline:
            if self.daemon_proc.poll() is not None:
                raise DriverError(
                    "daemon.start",
                    f"daemon exited before becoming ready (exit {self.daemon_proc.returncode}): "
                    f"{self.daemon_log_tail()}",
                )
            probe = self.run(["version"], addr=True, check=False, timeout=5)
            last = probe.stdout + probe.stderr
            for line in probe.stdout.splitlines():
                if line.startswith("daemon: ") and "not reachable" not in line:
                    self.pass_check("daemon.ready", self.addr)
                    return
            time.sleep(0.05)
        raise DriverError(
            "daemon.ready",
            f"daemon did not become ready at {self.addr}; last output: {last[-500:]}; "
            f"log: {self.daemon_log_tail()}",
        )

    def daemon_log_tail(self, lines: int = 25) -> str:
        try:
            text = self.daemon_log_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            return ""
        return "\n".join(text.splitlines()[-lines:])

    def stop_daemon(self) -> None:
        proc = self.daemon_proc
        if proc is not None:
            if proc.poll() is None:
                try:
                    proc.send_signal(signal.SIGTERM)
                except OSError:
                    pass
                try:
                    proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    try:
                        proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        pass
            self.daemon_proc = None
        if self.daemon_log is not None:
            try:
                self.daemon_log.close()
            except OSError:
                pass
            self.daemon_log = None

    # -- offline checks ---------------------------------------------------

    def verify_fixtures_and_outcomes(self) -> None:
        dataset = self.outcomes["dataset"]
        tables = dataset["recordTable"]
        try:
            checked = verify_sha256sums(self.fixtures, self.fixtures / "SHA256SUMS")
        except (OSError, ValueError) as exc:
            raise DriverError("fixtures.checksums", str(exc)) from exc
        self.expect("fixtures.checksums", checked, len(tables), "pinned fixture checksum count")
        record_ids = sorted(dataset["records"])
        self.expect("outcomes.dataset.records", record_ids, [row["recordId"] for row in tables], "record table order")
        actual_dirs = sorted(
            p.name for p in (self.dataset / "records").iterdir() if p.is_dir()
        )
        self.expect("fixtures.records", actual_dirs, record_ids, "fixture record directories")
        digest = tree_digest(self.dataset)
        self.expect("fixtures.tree", digest, dataset["treeSha256"], "dataset fixture tree digest")
        for row in tables:
            path = self.dataset / "records" / row["recordId"] / "input.json"
            raw = path.read_bytes()
            self.expect(
                "fixtures.recordHash",
                sha256_hex(raw),
                row["inputSha256"],
                f"{row['recordId']} input sha256",
            )
            document = json.loads(raw.decode("utf-8"))
            self.expect("fixtures.recordId", document.get("id"), row["recordId"], f"{row['recordId']} id")
            self.expect("fixtures.schemaVersion", document.get("schemaVersion"), 1, f"{row['recordId']} schemaVersion")
            self.expect("fixtures.text", document.get("text"), row["text"], f"{row['recordId']} text")
        self.digests["datasetFixture"] = digest
        self.pass_check("fixtures.checksums", f"{checked} files, tree={digest}")

    def verify_outcomes_consistency(self) -> None:
        dataset = self.outcomes["dataset"]
        failure = self.outcomes["failure"]
        recovery = self.outcomes["recovery"]
        records = dataset["records"]
        total = len(records)
        self.expect("outcomes.failure.totalDatums", failure["totalDatums"], total, "failure total datums")
        self.expect(
            "outcomes.failure.counts",
            failure["processed"] + failure["failed"] + failure["skipped"],
            total,
            "failure processed+failed+skipped",
        )
        self.expect("outcomes.failure.failedDatums", failure["failedDatums"], [dataset["faultRecord"]], "failed datums")
        self.expect(
            "outcomes.failure.successfulDatums",
            sorted(failure["successfulDatums"]),
            sorted(r for r in records if r != dataset["faultRecord"]),
            "successful datums",
        )
        self.expect("outcomes.failure.faultAttempts", failure["faultAttempts"], FAULT_RUN_ATTEMPTS, "fault attempts")
        self.expect("outcomes.failure.datumTries", failure["datumTries"], DATUM_TRIES, "fault datumTries")
        self.expect("outcomes.failure.tries", failure["tries"], FAULT_RUN_ATTEMPTS, "fault tries")
        ratio = failure["failed"] / total
        self.expect_close("outcomes.failure.failureRatio", ratio, failure["failureRatio"], "failure ratio")
        self.require(
            "outcomes.failure.ratioBound",
            ratio <= failure["maxFailureRatio"],
            f"failure ratio {ratio} exceeds maxFailureRatio {failure['maxFailureRatio']}",
        )
        self.expect("outcomes.recovery.faultAttempts", recovery["faultAttempts"], RECOVERY_RUN_ATTEMPTS, "recovery fault attempts")
        self.expect("outcomes.recovery.datumTries", recovery["datumTries"], DATUM_TRIES, "recovery datumTries")
        self.expect("outcomes.recovery.tries", recovery["tries"], RECOVERY_RUN_ATTEMPTS + 1, "recovery tries")
        self.expect("outcomes.recovery.retried", recovery["retried"], RECOVERY_RUN_ATTEMPTS, "recovery retried")
        self.expect(
            "outcomes.recovery.counts",
            recovery["processed"] + recovery["skipped"] + recovery["failed"],
            total,
            "recovery processed+skipped+failed",
        )
        self.pass_check("outcomes.consistency", "expected failure/recovery/aggregate contract consistent")

    def verify_injector_contract(self) -> None:
        """Exercise the fixture fault injector's fail-closed and disabled paths."""
        infer_script = self.scripts / "infer.py"
        sandbox = self.work / "injector-check"
        input_root = sandbox / "in"
        record_id = self.outcomes["dataset"]["faultRecord"]
        target = input_root / "records" / record_id / "input.json"
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(self.dataset / "records" / record_id / "input.json", target)
        missing_marker = sandbox / "missing-marker"
        missing_state = sandbox / "missing-state"

        def invoke(extra: dict[str, str], tag: str) -> tuple[subprocess.CompletedProcess[str], Path]:
            out_root = sandbox / f"out-{tag}"
            env = dict(self.env)
            env.update(
                {
                    "PYTHONDONTWRITEBYTECODE": "1",
                    "PYTHONHASHSEED": "0",
                    "TZ": "UTC",
                    "LC_ALL": "C.UTF-8",
                    "LANG": "C.UTF-8",
                    "records": str(input_root),
                    "OUT": str(out_root),
                    "INFER_DEVICE": "cpu",
                }
            )
            env.update(extra)
            proc = subprocess.run(
                [sys.executable, str(infer_script)],
                cwd=str(sandbox),
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            return proc, out_root

        proc, out_root = invoke(
            {
                "INFER_FAULT_RECORD": record_id,
                "INFER_FAULT_ATTEMPTS": "1",
                "INFER_FAULT_MARKER": str(missing_marker),
                "INFER_FAULT_STATE": str(missing_state),
            },
            "missing-marker",
        )
        self.expect("injector.missingMarker.exit", proc.returncode, 2, "fault configuration exit code")
        self.require(
            "injector.missingMarker.reason",
            f"ERROR reason=fault_configuration record={record_id}" in proc.stderr,
            f"fault configuration stderr missing reason: {proc.stderr!r}",
        )
        self.require(
            "injector.missingMarker.noOutput",
            not (out_root / "predictions" / f"{record_id}.json").exists(),
            "failed fault configuration wrote a prediction",
        )

        proc, out_root = invoke(
            {
                "INFER_FAULT_RECORD": record_id,
                "INFER_FAULT_ATTEMPTS": "0",
                "INFER_FAULT_MARKER": str(missing_marker),
                "INFER_FAULT_STATE": str(missing_state),
            },
            "disabled",
        )
        self.expect("injector.disabled.exit", proc.returncode, 0, "disabled fault exit code")
        self.require(
            "injector.disabled.output",
            (out_root / "predictions" / f"{record_id}.json").is_file(),
            "disabled fault did not write the prediction",
        )

        env_proc = subprocess.run(
            [sys.executable, str(infer_script)],
            cwd=str(sandbox),
            env={
                **self.env,
                "PYTHONDONTWRITEBYTECODE": "1",
                "PYTHONHASHSEED": "0",
                "TZ": "UTC",
                "LC_ALL": "C.UTF-8",
                "LANG": "C.UTF-8",
                "records": str(input_root),
                "OUT": str(sandbox / "out-device"),
                "INFER_DEVICE": "tpu",
            },
            capture_output=True,
            text=True,
            timeout=30,
        )
        self.expect("injector.device.exit", env_proc.returncode, 2, "unsupported device exit code")
        self.require(
            "injector.device.reason",
            "ERROR reason=unsupported_device" in env_proc.stderr,
            f"unsupported device stderr missing reason: {env_proc.stderr!r}",
        )
        self.pass_check("injector.contract", "fail-closed configuration, disabled mode, and unsupported device")

    def run_offline_local(self, dataset_snapshot: Path) -> None:
        out = self.work / "local"
        proc = subprocess.run(
            [
                sys.executable,
                str(self.scripts / "run_local.py"),
                "--dataset",
                str(dataset_snapshot),
                "--out",
                str(out),
                "--fault-record",
                self.outcomes["dataset"]["faultRecord"],
            ],
            cwd=str(self.local_root),
            env=self.env,
            capture_output=True,
            text=True,
            timeout=120,
        )
        if proc.returncode != 0:
            raise DriverError(
                "offline.run_local",
                f"run_local.py failed (exit {proc.returncode}): {proc.stderr[-2000:]}",
            )
        try:
            report = json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            raise DriverError("offline.run_local", f"run_local did not emit JSON: {proc.stdout[-1000:]}") from exc
        self.expect("offline.schemaVersion", report.get("schemaVersion"), 1, "report schemaVersion")
        datums = report.get("datums") or []
        self.expect("offline.datums", len(datums), len(self.outcomes["dataset"]["records"]), "datum count")
        for item in datums:
            self.expect("offline.datum", item.get("outcome"), "success", f"{item.get('recordId')} outcome")
            self.expect("offline.datum", item.get("exitCode"), 0, f"{item.get('recordId')} exit code")
        expected_trees = {
            "dataset": self.outcomes["dataset"]["treeSha256"],
            "partialInference": self.outcomes["trees"]["partialInference"],
            "completeInference": self.outcomes["trees"]["completeInference"],
            "aggregate": self.outcomes["trees"]["aggregate"],
        }
        for key, expected in expected_trees.items():
            actual = (report.get("trees") or {}).get(key)
            self.expect(f"offline.tree.{key}", actual, expected, f"run_local {key} tree digest")
        # Independently recompute the digests from the materialized trees.
        recomputed = {
            "dataset": tree_digest(out / "dataset"),
            "partialInference": tree_digest(out / "partial"),
            "completeInference": tree_digest(out / "infer"),
            "aggregate": tree_digest(out / "aggregate"),
        }
        for key, expected in expected_trees.items():
            self.expect(f"offline.recomputed.{key}", recomputed[key], expected, f"recomputed {key} tree digest")
        for name, expected in self.outcomes["files"].items():
            actual = (report.get("files") or {}).get(name)
            self.expect(f"offline.file.{name}", actual, expected, f"run_local {name} sha256")
            self.expect(
                f"offline.fileRecomputed.{name}",
                sha256_hex((out / "aggregate" / name).read_bytes()),
                expected,
                f"recomputed {name} sha256",
            )
        for row in self.outcomes["dataset"]["recordTable"]:
            path = out / "infer" / "predictions" / f"{row['recordId']}.json"
            self.require("offline.prediction", path.is_file(), f"missing prediction {path.name}")
            prediction = json.loads(path.read_text(encoding="utf-8"))
            self.expect("offline.prediction.id", prediction.get("recordId"), row["recordId"], f"{row['recordId']} recordId")
            self.expect(
                "offline.prediction.inputSha256",
                prediction.get("inputSha256"),
                row["inputSha256"],
                f"{row['recordId']} inputSha256",
            )
            self.expect("offline.prediction.label", prediction.get("label"), row["label"], f"{row['recordId']} label")
            self.expect("offline.prediction.scores", prediction.get("scores"), row["scores"], f"{row['recordId']} scores")
            self.expect_close(
                "offline.prediction.confidence",
                prediction.get("confidence"),
                row["confidence"],
                f"{row['recordId']} confidence",
            )
        self.digests["offline"] = recomputed
        self.offline_result = {
            "trees": recomputed,
            "files": dict(self.outcomes["files"]),
            "datums": len(datums),
            "partialExcluded": report.get("partialExcluded") or [],
        }
        self.pass_check("offline.run_local", f"partial={recomputed['partialInference']} aggregate={recomputed['aggregate']}")

    # -- project generation ----------------------------------------------

    def base_env(self) -> dict[str, str]:
        return {
            "PYTHONHASHSEED": "0",
            "TZ": "UTC",
            "LC_ALL": "C.UTF-8",
            "LANG": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
        }

    def quality_block(
        self,
        required_paths: list[str],
        check_name: str,
        check_cmd: list[str],
        max_failure_ratio: float,
    ) -> dict[str, Any]:
        return {
            "minFiles": 1,
            "minDatums": 1,
            "maxFailureRatio": max_failure_ratio,
            "requiredPaths": required_paths,
            "checks": [
                {
                    "name": check_name,
                    "command": check_cmd,
                    "timeout": "1m",
                }
            ],
            "partialOutput": {"onFailure": "retain"},
            "quarantine": {
                "enabled": True,
                "onFailure": "quarantine",
                "repository": "quarantine",
                "branch": "quarantine/out",
                "pathPrefix": ".quarantine",
            },
        }

    def project_definitions(self) -> dict[str, dict[str, Any]]:
        scripts = self.exec_example / "scripts"
        infer_script = str(scripts / "infer.py")
        check_infer_script = str(scripts / "check_infer.py")
        aggregate_script = str(scripts / "aggregate.py")
        check_aggregate_script = str(scripts / "check_aggregate.py")
        quarantine_repo = {
            "name": "quarantine",
            "description": "Failed quality-gate outputs retained as evidence.",
        }
        dataset_repo = {
            "name": "dataset",
            "description": "Input record snapshots published by the example.",
        }
        infer_repo = {
            "name": "infer",
            "description": "Inference stage output snapshots.",
        }
        cpu_images = [{"name": "infer-tools", "image": "python:3.12-slim"}]
        gpu_images = [
            {"name": "infer-tools", "image": "python:3.12-slim"},
            {"name": "infer-tools-gpu", "image": "distributed-gpu-infer:local"},
        ]
        infer_quality = self.quality_block(
            ["predictions/*.json"],
            "infer-contract",
            ["python3", check_infer_script, "--root", "."],
            max_failure_ratio=0.15,
        )
        aggregate_quality = self.quality_block(
            ["results.json", "results.summary.json"],
            "aggregate-contract",
            ["python3", check_aggregate_script, "--root", "."],
            max_failure_ratio=0,
        )

        def infer_project(
            *,
            name: str,
            description: str,
            fault_attempts: int | None,
            image: str = "infer-tools",
            images: list[dict[str, str]] | None = None,
            cmd: list[str] | None = None,
            placement: str | None = None,
            resource_name: str | None = None,
            resources: list[dict[str, Any]] | None = None,
            parallelism: int = 4,
            device: str = "cpu",
        ) -> dict[str, Any]:
            env = {**self.base_env(), "INFER_DEVICE": device}
            if fault_attempts is not None:
                env.update(
                    {
                        "INFER_FAULT_RECORD": self.outcomes["dataset"]["faultRecord"],
                        "INFER_FAULT_ATTEMPTS": str(fault_attempts),
                        "INFER_FAULT_MARKER": str(self.fault_marker),
                        "INFER_FAULT_STATE": str(self.fault_state),
                    }
                )
            pipeline: dict[str, Any] = {
                "name": "infer",
                "description": "Deterministic per-record keyword-classifier fixture inference.",
                "image": image,
                "input": "records",
                "cmd": cmd or ["python3", infer_script],
                "env": env,
            }
            if resource_name:
                pipeline["resources"] = resource_name
            if placement:
                pipeline["placement"] = placement
            pipeline.update(
                {
                    "parallelism": {"constant": parallelism},
                    "outputBranch": "candidate",
                    "datumTries": DATUM_TRIES,
                    "datumTimeout": "1m",
                    "jobTimeout": "5m",
                    "quality": infer_quality,
                }
            )
            project: dict[str, Any] = {
                "apiVersion": "sandman/v1",
                "kind": "Project",
                "name": name,
                "description": description,
                "repos": [dataset_repo, quarantine_repo],
                "images": images or cpu_images,
                "inputs": [
                    {
                        "name": "records",
                        "repo": "dataset",
                        "branch": "master",
                        "glob": "/records/*",
                    }
                ],
                "pipelines": [pipeline],
            }
            if resources:
                project["resources"] = resources
            return project

        gpu_resources = [
            {
                "name": "gpu-infer",
                "requests": {"cpu": 2, "memory": "4G", "disk": "2G", "gpu": 1},
                "limits": {"cpu": 4, "memory": "8G"},
            }
        ]
        projects: dict[str, dict[str, Any]] = {}
        projects["aggregate"] = {
            "apiVersion": "sandman/v1",
            "kind": "Project",
            "name": EXPECTED_NAMES["aggregate"],
            "description": "Whole-commit deterministic aggregation of inference predictions.",
            "repos": [infer_repo, quarantine_repo],
            "images": cpu_images,
            "inputs": [
                {
                    "name": "predictions",
                    "repo": "infer",
                    "branch": "master",
                    "glob": "/",
                }
            ],
            "pipelines": [
                {
                    "name": "aggregate",
                    "description": "Deterministic whole-commit prediction aggregation.",
                    "image": "infer-tools",
                    "input": "predictions",
                    "cmd": ["python3", aggregate_script],
                    "env": self.base_env(),
                    "outputBranch": "candidate",
                    "datumTries": 1,
                    "datumTimeout": "1m",
                    "jobTimeout": "5m",
                    "quality": aggregate_quality,
                }
            ],
        }
        projects["infer-fault"] = infer_project(
            name=EXPECTED_NAMES["infer-fault"],
            description="Distributed deterministic inference with an intentional exhausted datum failure.",
            fault_attempts=FAULT_RUN_ATTEMPTS,
        )
        projects["infer-recovery"] = infer_project(
            name=EXPECTED_NAMES["infer-recovery"],
            description="Distributed deterministic inference recovery with a bounded transient retry.",
            fault_attempts=RECOVERY_RUN_ATTEMPTS,
        )
        projects["infer-gpu"] = infer_project(
            name=EXPECTED_NAMES["infer-gpu"],
            description=(
                "Optional GPU placement declaration for the inference pipeline; "
                "unplaceable without a GPU worker and never a CPU fallback."
            ),
            fault_attempts=None,
            image="infer-tools-gpu",
            images=gpu_images,
            cmd=["python3", "/opt/gpu-infer/scripts/infer.py"],
            placement="gpu",
            resource_name="gpu-infer",
            resources=gpu_resources,
            parallelism=2,
            device="gpu",
        )
        return projects

    def write_projects(self) -> dict[str, Path]:
        projects_dir = self.work / "projects"
        projects_dir.mkdir(parents=True, exist_ok=True)
        paths: dict[str, Path] = {}
        for key, document in self.project_definitions().items():
            path = projects_dir / f"{key}.yaml"
            path.write_text(yaml_dump(document) + "\n", encoding="utf-8", newline="\n")
            paths[key] = path
        self.pass_check("projects.generate", f"{len(paths)} project file(s) generated")
        for key, path in paths.items():
            report = self.cli_json("validate", str(path), "--json", addr=False)
            if not report.get("valid"):
                raise DriverError(
                    f"projects.validate.{key}",
                    f"generated project {path.name} failed validation: {report!r}",
                )
            self.expect(f"projects.validate.{key}", report.get("project"), EXPECTED_NAMES[key], "project name")
            self.expect(
                f"projects.validate.{key}",
                (report.get("summary") or {}).get("pipelines"),
                1,
                "validated pipeline count",
            )
            expected_resources = 1 if key == "infer-gpu" else 0
            self.expect(
                f"projects.validate.{key}",
                (report.get("summary") or {}).get("resources"),
                expected_resources,
                "validated resource profile count",
            )
            self.pass_check(f"projects.validate.{key}", "valid")
        return paths

    # -- daemon helpers ---------------------------------------------------

    def apply_project(self, key: str, path: Path) -> dict[str, Any]:
        proc = self.cli("apply", str(path), "--json")
        try:
            result = json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            raise DriverError(f"projects.apply.{key}", f"apply did not emit JSON: {proc.stdout[-1000:]}") from exc
        self.require(
            f"projects.apply.{key}",
            isinstance(result, dict) and result.get("project"),
            f"apply result has no project: {result!r}",
        )
        self.expect(f"projects.apply.{key}", result.get("project"), EXPECTED_NAMES[key], "applied project name")
        self.pass_check(f"projects.apply.{key}", f"project={result.get('project')}")
        return result

    def branch_head(self, repo: str, branch: str) -> str | None:
        branches = self.cli_json("branch", "list", repo, "--json")
        for item in branches or []:
            if item.get("branch") == branch:
                return item.get("head")
        return None

    def jobs(self, pipeline: str) -> list[dict[str, Any]]:
        return self.cli_json("job", "list", pipeline, "--json") or []

    def find_new_job(
        self,
        pipeline: str,
        before_ids: set[str],
        check_name: str,
        timeout: float = 60.0,
    ) -> dict[str, Any]:
        deadline = time.monotonic() + timeout
        while True:
            jobs = self.jobs(pipeline)
            new_jobs = [j for j in jobs if j.get("id") not in before_ids]
            terminal = [
                j
                for j in new_jobs
                if j.get("state") in ("success", "failure", "failed", "killed")
            ]
            if terminal:
                terminal.sort(key=lambda j: (j.get("started") or "", j.get("id") or ""), reverse=True)
                job = terminal[0]
                self.known_jobs[pipeline].add(job["id"])
                return job
            if time.monotonic() >= deadline:
                current = ", ".join(f"{j.get('id')}:{j.get('state')}" for j in jobs)
                raise DriverError(
                    check_name,
                    f"no new terminal job appeared for pipeline {pipeline!r} within {timeout}s; "
                    f"before={sorted(before_ids)} current=[{current}]",
                )
            time.sleep(0.1)

    def inspect_job(self, job_id: str, check_name: str) -> dict[str, Any]:
        job = self.cli_json("job", "inspect", job_id, "--json")
        self.expect(check_name, job.get("id"), job_id, "inspected job id")
        return job

    def fetch(self, repo_ref: str, tag: str) -> Path:
        dest = self.work / "downloads" / tag
        if dest.exists():
            shutil.rmtree(dest)
        dest.parent.mkdir(parents=True, exist_ok=True)
        self.cli("get", repo_ref, "-o", str(dest), timeout=120)
        self.require("download", dest.is_dir(), f"download {repo_ref} did not produce a directory")
        return dest

    def datum_by_record(self, datums: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
        by_record: dict[str, dict[str, Any]] = {}
        for datum in datums:
            datum_id = str(datum.get("datumId") or datum.get("id") or "")
            record_id = datum_id.rsplit("/", 1)[-1]
            if record_id:
                by_record[record_id] = datum
        return by_record

    def check_quality_passed(self, job: dict[str, Any], check_name: str, required_checks: list[str]) -> None:
        quality = job.get("quality") or {}
        self.expect(check_name, quality.get("state"), "passed", "job quality state")
        self.expect(check_name, quality.get("passed"), True, "job quality passed")
        self.expect(check_name, quality.get("quarantined"), False, "job quality quarantined")
        self.expect(check_name, quality.get("failedChecks") or [], [], "job quality failedChecks")
        report = job.get("qualityReport")
        self.require(check_name, isinstance(report, dict), f"job {job.get('id')} has no qualityReport")
        assert isinstance(report, dict)
        self.expect(check_name, report.get("passed"), True, "qualityReport.passed")
        self.expect(check_name, report.get("quarantined"), False, "qualityReport.quarantined")
        checks = {c.get("name"): c for c in report.get("checks") or []}
        for name in ["minFiles", "minDatums", "maxFailureRatio", "requiredPaths", *required_checks]:
            self.require(
                check_name,
                name in checks,
                f"qualityReport missing check {name!r}; have {sorted(checks)}",
            )
            self.expect(check_name + f".{name}", checks[name].get("status"), "passed", f"check {name} status")
            self.expect(check_name + f".{name}", checks[name].get("passed"), True, f"check {name} passed")

    # -- phase 1: dataset publication and intentional failure ------------

    def publish_dataset(self, snapshot: Path) -> str:
        watch_state = self.work / "dataset-watch.json"
        proc = self.cli(
            "watch",
            "--once",
            "--delete",
            "--state",
            str(watch_state),
            str(snapshot),
            "dataset@master",
            timeout=120,
        )
        match = re.search(r"^published ([0-9a-f]{16})\b", proc.stdout, re.MULTILINE)
        self.require(
            "dataset.publish",
            bool(match),
            f"watch did not publish a commit: {proc.stdout.strip()!r}",
        )
        assert match is not None
        commit = match.group(1)
        tree = self.fetch("dataset@master", "dataset-master")
        digest = tree_digest(tree)
        self.digests["datasetSnapshot"] = digest
        self.expect("dataset.publish", digest, self.outcomes["dataset"]["treeSha256"], "dataset@master tree digest")
        record_dirs = sorted(
            p.name for p in (tree / "records").iterdir() if p.is_dir()
        ) if (tree / "records").is_dir() else []
        self.expect("dataset.publish", record_dirs, sorted(self.outcomes["dataset"]["records"]), "dataset record set")
        self.commits["dataset@master"] = commit
        self.pass_check("dataset.publish", f"commit={commit} tree={digest}")
        return commit

    def failure_drill(self, infer_project: Path, aggregate_project: Path) -> str:
        expected = self.outcomes["failure"]
        dataset = self.outcomes["dataset"]
        self.apply_project("infer-fault", infer_project)
        self.apply_project("aggregate", aggregate_project)

        self.require(
            "failure.precondition.candidate",
            self.branch_head("infer", "candidate") is None,
            "infer@candidate should not exist before a successful inference",
        )
        self.require(
            "failure.precondition.master",
            self.branch_head("infer", "master") is None,
            "infer@master should not exist before branch adoption",
        )
        self.expect("failure.precondition.aggregate", self.jobs("aggregate"), [], "aggregate jobs before adoption")

        before_infer = {j["id"] for j in self.jobs("infer")}
        snapshot = self.work / "snapshot"
        self.publish_dataset(snapshot)
        self.cli("flush", "commit", "dataset@master", "--timeout", "5m", timeout=330)

        listed = self.find_new_job("infer", before_infer, "failure.job")
        self.expect("failure.job", listed.get("state"), "failure", "failed job state")
        job_id = listed["id"]
        job = self.inspect_job(job_id, "failure.job")
        self.expect("failure.job", job.get("state"), "failure", "inspected job state")
        self.expect("failure.job", job.get("processed"), expected["processed"], "processed datums")
        self.expect("failure.job", job.get("skipped") or 0, expected["skipped"], "skipped datums")
        self.expect("failure.job", job.get("failed"), expected["failed"], "failed datums")
        reason = str(job.get("reason", ""))
        for record_id in expected["failedDatums"]:
            self.require(
                "failure.job.reason",
                record_id in reason,
                f"job reason does not name {record_id}: {reason!r}",
            )
        transform = job.get("transform") or {}
        if transform:
            self.expect(
                "failure.job.datumTries",
                transform.get("datumTries"),
                expected["datumTries"],
                "job transform datumTries",
            )
        self.pass_check("failure.job", f"id={job_id} processed={expected['processed']} failed={expected['failed']}")

        # Quality passes at 1/8 = 0.125 <= 0.15 and validates the seven present predictions.
        self.check_quality_passed(job, "failure.quality", ["infer-contract"])
        quality_report = job.get("qualityReport") or {}
        checks = {c.get("name"): c for c in quality_report.get("checks") or []}
        ratio_check = checks.get("maxFailureRatio") or {}
        observed = ratio_check.get("observed") or {}
        self.expect("failure.ratio.datums", observed.get("datums"), expected["totalDatums"], "ratio total datums")
        self.expect(
            "failure.ratio.failedDatums",
            observed.get("failedDatums"),
            expected["failed"],
            "ratio failed datums",
        )
        self.expect_close(
            "failure.ratio.value",
            observed.get("failureRatio"),
            expected["failureRatio"],
            "ratio failureRatio",
        )
        ratio_limit = ratio_check.get("limit") or {}
        self.expect_close(
            "failure.ratio.limit",
            ratio_limit.get("maxFailureRatio"),
            expected["maxFailureRatio"],
            "maxFailureRatio limit",
        )
        outcome = job.get("outcome") or {}
        self.expect("failure.outcome.execution", outcome.get("execution"), expected["execution"], "outcome execution")
        self.expect("failure.outcome.dataQuality", outcome.get("dataQuality"), expected["dataQuality"], "outcome dataQuality")
        self.expect("failure.outcome.publication", outcome.get("publication"), expected["publication"], "outcome publication")
        self.expect(
            "failure.outcome.lifecycle",
            outcome.get("outputCommitLifecycle"),
            expected["lifecycle"],
            "outcome outputCommitLifecycle",
        )
        self.expect(
            "failure.outcome.partialPolicy",
            outcome.get("partialOutputPolicy"),
            "retain",
            "outcome partialOutputPolicy",
        )
        recovery_view = job.get("recovery") or {}
        recovery_output = recovery_view.get("output") or {}
        self.expect("failure.recovery.output.state", recovery_output.get("state"), "partial", "recovery output state")
        self.expect("failure.recovery.output.lifecycle", recovery_output.get("lifecycle"), expected["lifecycle"], "recovery output lifecycle")
        self.expect("failure.recovery.output.publication", recovery_output.get("publication"), expected["publication"], "recovery output publication")
        self.pass_check("failure.quality", "quality passed at ratio 0.125 <= 0.15; partial output retained")

        # Per-datum evidence: rec-05 failed after exactly the configured tries.
        listed_datums = self.cli_json("datum", "list", job_id, "--json")
        listed_ids = sorted(
            self.datum_by_record(listed_datums or []).keys()
        )
        self.expect(
            "failure.datums.list",
            listed_ids,
            sorted(self.outcomes["dataset"]["records"]),
            "datum list record set",
        )
        explain = self.cli_json("explain", "job", job_id, "--json")
        explain_datums = self.datum_by_record(explain.get("datumResults") or [])
        self.expect("failure.datums.count", len(explain_datums), expected["totalDatums"], "explain datum count")
        for record_id in expected["failedDatums"]:
            self.require("failure.datums", record_id in explain_datums, f"missing datum {record_id}")
            datum = explain_datums[record_id]
            self.expect("failure.datums.state", datum.get("outcome"), "failed", f"{record_id} outcome")
            self.expect("failure.datums.tries", datum.get("tries"), expected["tries"], f"{record_id} tries")
            datum_reason = str(datum.get("reason", ""))
            self.require(
                "failure.datums.reason",
                expected["faultReason"] in datum_reason and "status 2" in datum_reason,
                f"{record_id} reason expected exit 2/{expected['faultReason']}, got {datum_reason!r}",
            )
            self.expect("failure.datums.output", datum.get("outputFiles") or [], [], f"{record_id} output files")
        for record_id in expected["successfulDatums"]:
            self.require("failure.datums", record_id in explain_datums, f"missing datum {record_id}")
            self.expect(
                "failure.datums.state",
                explain_datums[record_id].get("outcome"),
                "success",
                f"{record_id} outcome",
            )
        self.pass_check(
            "failure.datums",
            f"{expected['failedDatums'][0]} failed after {expected['tries']} tries; {expected['processed']} succeeded",
        )

        # Retained partial commit evidence and untouched candidates/downstream.
        retained_commit = job.get("outputCommit")
        self.require(
            "failure.retained.commit",
            isinstance(retained_commit, str) and len(retained_commit) == 16,
            f"failed job has no managed output commit: {retained_commit!r}",
        )
        assert isinstance(retained_commit, str)
        self.expect(
            "failure.retained.recoveryCommit",
            recovery_output.get("commit"),
            retained_commit,
            "recovery output commit matches job outputCommit",
        )
        retained_tree = self.fetch(f"infer@{retained_commit}", "retained-partial")
        retained_digest = tree_digest(retained_tree)
        self.digests["partialInference"] = retained_digest
        self.expect(
            "failure.retained.tree",
            retained_digest,
            self.outcomes["trees"]["partialInference"],
            "retained partial tree digest",
        )
        prediction_files = sorted(
            p.name for p in (retained_tree / "predictions").glob("*.json")
        ) if (retained_tree / "predictions").is_dir() else []
        expected_files = sorted(f"{rid}.json" for rid in expected["successfulDatums"])
        self.expect("failure.retained.files", prediction_files, expected_files, "retained prediction files")
        self.expect(
            "failure.retained.candidate",
            self.branch_head("infer", "candidate"),
            None,
            "infer@candidate after retained partial",
        )
        self.expect(
            "failure.retained.master",
            self.branch_head("infer", "master"),
            None,
            "infer@master after retained partial",
        )
        self.expect("failure.retained.aggregate", self.jobs("aggregate"), [], "aggregate jobs after retained partial")
        self.pass_check("failure.retained", f"commit={retained_commit} tree={retained_digest}")

        self.commits["inferRetained"] = retained_commit
        self.jobs_summary["inferFailure"] = job_id
        self.failure_result = {
            "jobId": job_id,
            "retainedCommit": retained_commit,
            "treeSha256": retained_digest,
            "processed": expected["processed"],
            "failed": expected["failed"],
            "failureRatio": expected["failureRatio"],
        }
        return retained_commit

    # -- phase 2: recovery update ----------------------------------------

    def recovery_drill(
        self,
        recovery_project: Path,
        failed_job_id: str,
        failed_commit: str | None,
    ) -> str:
        expected = self.outcomes["recovery"]
        dataset = self.outcomes["dataset"]
        failure = self.outcomes["failure"]
        before_infer = {j["id"] for j in self.jobs("infer")}
        apply_result = self.apply_project("infer-recovery", recovery_project)
        updated = {p.get("name"): p for p in apply_result.get("updatedPipelines") or []}
        self.require(
            "recovery.apply",
            "infer" in updated,
            f"recovery apply did not update pipeline infer: {apply_result!r}",
        )
        self.require(
            "recovery.apply.version",
            int(updated["infer"].get("version") or 0) >= 2,
            f"infer pipeline version did not advance: {updated['infer']!r}",
        )
        self.pass_check("recovery.apply", f"infer v{updated['infer'].get('version')}")

        self.cli("flush", "commit", "dataset@master", "--timeout", "5m", timeout=330)
        listed = self.find_new_job("infer", before_infer, "recovery.job")
        self.expect("recovery.job", listed.get("state"), "success", "recovery job state")
        job_id = listed["id"]
        job = self.inspect_job(job_id, "recovery.job")
        self.expect("recovery.job", job.get("state"), "success", "recovery job state")
        self.expect("recovery.job", job.get("processed"), expected["processed"], "recovery processed datums")
        self.expect("recovery.job", job.get("skipped"), expected["skipped"], "recovery skipped datums")
        self.expect("recovery.job", job.get("failed") or 0, expected["failed"], "recovery failed datums")
        transform = job.get("transform") or {}
        if transform:
            self.expect(
                "recovery.job.datumTries",
                transform.get("datumTries"),
                expected["datumTries"],
                "recovery job transform datumTries",
            )
        self.check_quality_passed(job, "recovery.quality", ["infer-contract"])
        outcome = job.get("outcome") or {}
        self.expect("recovery.outcome.execution", outcome.get("execution"), "success", "recovery outcome execution")
        self.expect("recovery.outcome.dataQuality", outcome.get("dataQuality"), "passed", "recovery outcome dataQuality")
        self.expect("recovery.outcome.publication", outcome.get("publication"), "published", "recovery outcome publication")
        self.pass_check(
            "recovery.job",
            f"id={job_id} processed={expected['processed']} skipped={expected['skipped']} failed={expected['failed']}",
        )

        explain = self.cli_json("explain", "job", job_id, "--json")
        attempts = explain.get("attempts") or {}
        self.expect("recovery.explain.datumCount", attempts.get("datumCount"), expected["datumCount"], "attempts datumCount")
        self.expect("recovery.explain.succeeded", attempts.get("succeeded"), expected["succeeded"], "attempts succeeded")
        self.expect("recovery.explain.skipped", attempts.get("skipped"), expected["skipped"], "attempts skipped")
        self.expect("recovery.explain.retried", attempts.get("retried"), expected["retried"], "attempts retried")
        self.expect("recovery.explain.maxTries", attempts.get("maxTries"), expected["maxTries"], "attempts maxTries")
        self.expect("recovery.explain.failed", attempts.get("failed") or 0, expected["failed"], "attempts failed")
        self.expect("recovery.explain.failedDatums", attempts.get("failedDatums") or [], [], "attempts failedDatums")
        failed_before = self.inspect_job(failed_job_id, "recovery.failedVersion")
        failed_version = failed_before.get("version")
        recovery_version = job.get("version")
        self.require(
            "recovery.version",
            isinstance(failed_version, int) and isinstance(recovery_version, int) and recovery_version > failed_version,
            f"recovery pipeline version {recovery_version!r} must exceed failed version {failed_version!r}",
        )
        datum_results = self.datum_by_record(explain.get("datumResults") or [])
        self.expect("recovery.explain.datums", len(datum_results), expected["datumCount"], "recovery datum count")
        for record_id, datum in datum_results.items():
            identity = datum.get("executionIdentity") or {}
            if record_id == dataset["faultRecord"]:
                self.expect("recovery.explain.faultOutcome", datum.get("outcome"), "success", "recovered datum outcome")
                self.expect("recovery.explain.faultTries", datum.get("tries"), expected["tries"], "recovered datum tries")
                self.expect(
                    "recovery.explain.faultVersion",
                    identity.get("pipelineVersion"),
                    recovery_version,
                    "recovered datum execution pipelineVersion",
                )
            else:
                self.expect(
                    "recovery.explain.carriedOutcome",
                    datum.get("outcome"),
                    "success",
                    f"{record_id} outcome",
                )
                self.expect(
                    "recovery.explain.carriedTries",
                    datum.get("tries"),
                    1,
                    f"{record_id} carried datum tries",
                )
                self.expect(
                    "recovery.explain.carriedVersion",
                    identity.get("pipelineVersion"),
                    failed_version,
                    f"{record_id} carried datum execution pipelineVersion",
                )
                self.require(
                    "recovery.explain.carriedOutput",
                    bool(datum.get("outputFiles")),
                    f"{record_id} carried datum has no output files",
                )
        logs = ((explain.get("logs") or {}).get("lines")) or []
        joined_logs = "\n".join(str(line) for line in logs)
        self.require(
            "recovery.logs",
            f"ERROR reason={failure['faultReason']} record={dataset['faultRecord']}" in joined_logs,
            f"recovery job logs missing retry error line: {joined_logs[-1500:]!r}",
        )
        self.pass_check(
            "recovery.explain",
            f"datumCount={expected['datumCount']} succeeded={expected['succeeded']} skipped={expected['skipped']} "
            f"retried={expected['retried']} maxTries={expected['maxTries']}",
        )

        # Candidate tree is the complete golden inference tree.
        candidate_commit = self.branch_head("infer", "candidate")
        self.require("recovery.candidate", bool(candidate_commit), "infer@candidate missing after recovery")
        assert candidate_commit is not None
        self.expect("recovery.candidate", candidate_commit, job.get("outputCommit"), "infer@candidate == job outputCommit")
        complete_tree = self.fetch("infer@candidate", "infer-candidate")
        complete_digest = tree_digest(complete_tree)
        self.digests["completeInference"] = complete_digest
        self.expect(
            "recovery.tree",
            complete_digest,
            self.outcomes["trees"]["completeInference"],
            "complete inference tree digest",
        )
        files = sorted(p.name for p in (complete_tree / "predictions").glob("*.json")) if (complete_tree / "predictions").is_dir() else []
        self.expect(
            "recovery.tree.files",
            files,
            sorted(f"{rid}.json" for rid in dataset["records"]),
            "complete prediction files",
        )
        self.expect("recovery.master", self.branch_head("infer", "master"), None, "infer@master before adoption")
        self.pass_check("recovery.tree", f"commit={candidate_commit} tree={complete_digest}")

        # The failed job and retained partial commit remain unchanged.
        failed_job = self.inspect_job(failed_job_id, "recovery.failedUnchanged")
        self.expect("recovery.failedUnchanged.state", failed_job.get("state"), "failure", "failed job state unchanged")
        self.expect(
            "recovery.failedUnchanged.commit",
            failed_job.get("outputCommit"),
            failed_commit,
            "failed job outputCommit unchanged",
        )
        self.expect(
            "recovery.failedUnchanged.lifecycle",
            (failed_job.get("outcome") or {}).get("outputCommitLifecycle"),
            failure["lifecycle"],
            "failed job retained lifecycle unchanged",
        )
        retained_tree = self.fetch(f"infer@{failed_commit}", "retained-partial-recheck")
        self.expect(
            "recovery.failedUnchanged.tree",
            tree_digest(retained_tree),
            self.outcomes["trees"]["partialInference"],
            "retained partial tree digest unchanged",
        )

        self.commits["inferCandidate"] = candidate_commit
        self.jobs_summary["inferFailure"] = failed_job_id
        self.jobs_summary["inferRecovery"] = job_id
        self.recovery_result = {
            "jobId": job_id,
            "candidateCommit": candidate_commit,
            "treeSha256": complete_digest,
            "processed": expected["processed"],
            "skipped": expected["skipped"],
            "retried": expected["retried"],
            "maxTries": expected["maxTries"],
        }
        return candidate_commit

    # -- phase 3: CPU placement explain and aggregation ------------------

    def placement_cpu_check(self, recovery_job_id: str) -> None:
        expected = self.outcomes["placement"]["cpu"]
        explain = self.cli_json("explain", "pipeline", "infer", "--json")
        placement = explain.get("placement") or {}
        self.expect("placement.cpu.label", placement.get("label"), expected["label"], "placement label")
        self.expect("placement.cpu.gpuRequest", placement.get("gpuRequest"), expected["gpuRequest"], "placement gpuRequest")
        self.expect("placement.cpu.gpuPerDatum", placement.get("gpuPerDatum"), expected["gpuPerDatum"], "placement gpuPerDatum")
        self.expect("placement.cpu.parallelism", placement.get("parallelism"), expected["parallelism"], "placement parallelism")
        self.expect("placement.cpu.cpuRequest", placement.get("cpuRequest"), expected["cpuRequest"], "placement cpuRequest")
        self.expect("placement.cpu.memoryRequest", placement.get("memoryRequest"), expected["memoryRequest"], "placement memoryRequest")
        inputs = explain.get("inputs") or []
        records_input = None
        for inp in inputs:
            if inp.get("name") == "records" or inp.get("key") == "records" or inp.get("repo") == "dataset":
                records_input = inp
                break
        self.require("placement.cpu.input", records_input is not None, f"pipeline explain missing records input: {inputs!r}")
        self.expect("placement.cpu.inputReady", records_input.get("ready"), True, "records input ready")
        waiting = explain.get("waitingReasons") or []
        self.require(
            "placement.cpu.waiting",
            not any(("GPU" in str(r) or "placement label" in str(r)) for r in waiting),
            f"unexpected placement waiting reason: {waiting!r}",
        )
        state = explain.get("state")
        self.require(
            "placement.cpu.state",
            state in ("running", "success"),
            f"expected active pipeline state after recovery success, got {state!r}",
        )
        self.pass_check(
            "placement.cpu.pipeline",
            f"label=\"\" gpuRequest=0 parallelism={expected['parallelism']} state={state}",
        )

        placement_doc = self.cli_json("explain", "placement", recovery_job_id, "--json")
        self.expect("placement.cpu.schemaVersion", placement_doc.get("schemaVersion"), 1, "placement schemaVersion")
        self.expect("placement.cpu.jobId", placement_doc.get("jobId"), recovery_job_id, "placement jobId")
        self.expect("placement.cpu.pipeline", placement_doc.get("pipeline"), "infer", "placement pipeline")
        self.expect("placement.cpu.jobState", placement_doc.get("jobState"), "success", "placement jobState")
        decision = placement_doc.get("placementDecision")
        self.require("placement.cpu.decision", isinstance(decision, dict), f"placementDecision missing: {placement_doc!r}")
        assert isinstance(decision, dict)
        self.expect("placement.cpu.mode", decision.get("mode"), "local_default", "placementDecision mode")
        self.require(
            "placement.cpu.chosen",
            decision.get("chosen") is None,
            f"local_default placementDecision should have no chosen worker: {decision.get('chosen')!r}",
        )
        self.expect(
            "placement.cpu.candidates",
            decision.get("candidates") or [],
            [],
            "placementDecision candidates",
        )
        explain_job = self.cli_json("explain", "job", recovery_job_id, "--json")
        self.expect("placement.cpu.gpus", explain_job.get("gpus") or [], [], "job GPUs")
        self.pass_check("placement.cpu.job", "local_default, no worker lease, gpus=[]")

    def aggregation(self, candidate_commit: str) -> str:
        expected = self.outcomes["aggregate"]
        dataset = self.outcomes["dataset"]
        before_agg = {j["id"] for j in self.jobs("aggregate")}
        proc = self.cli("branch", "create", "infer", "master", candidate_commit)
        self.require(
            "aggregate.branch",
            "created branch infer@master" in proc.stdout,
            f"branch create output unexpected: {proc.stdout.strip()!r}",
        )
        self.expect("aggregate.branch", self.branch_head("infer", "master"), candidate_commit, "infer@master head")
        self.cli("flush", "commit", "infer@master", "--timeout", "5m", timeout=330)
        listed = self.find_new_job("aggregate", before_agg, "aggregate.job")
        self.expect("aggregate.job", listed.get("state"), "success", "aggregate job state")
        job_id = listed["id"]
        job = self.inspect_job(job_id, "aggregate.job")
        self.expect("aggregate.job", job.get("state"), "success", "aggregate job state")
        self.expect("aggregate.job", job.get("processed"), expected["processed"], "aggregate processed datums")
        self.expect("aggregate.job", job.get("failed") or 0, expected["failed"], "aggregate failed datums")
        self.check_quality_passed(job, "aggregate.quality", ["aggregate-contract"])
        outcome = job.get("outcome") or {}
        self.expect("aggregate.outcome.execution", outcome.get("execution"), "success", "aggregate outcome execution")
        self.expect("aggregate.outcome.dataQuality", outcome.get("dataQuality"), "passed", "aggregate outcome dataQuality")
        self.expect("aggregate.outcome.publication", outcome.get("publication"), "published", "aggregate outcome publication")
        after_agg = {j["id"] for j in self.jobs("aggregate")}
        self.expect(
            "aggregate.job.single",
            after_agg,
            before_agg | {job_id},
            "aggregate job set triggers exactly one job",
        )
        self.pass_check("aggregate.job", f"id={job_id} processed={expected['processed']}")

        output_commit = job.get("outputCommit")
        self.require("aggregate.outputCommit", isinstance(output_commit, str), f"aggregate missing outputCommit: {job!r}")
        assert isinstance(output_commit, str)
        self.expect(
            "aggregate.candidate",
            self.branch_head("aggregate", "candidate"),
            output_commit,
            "aggregate@candidate == job outputCommit",
        )
        tree = self.fetch("aggregate@candidate", "aggregate-candidate")
        digest = tree_digest(tree)
        self.digests["aggregate"] = digest
        self.expect("aggregate.tree", digest, self.outcomes["trees"]["aggregate"], "aggregate tree digest")
        files = sorted(p.name for p in tree.iterdir() if p.is_file())
        self.expect("aggregate.tree.files", files, ["results.json", "results.summary.json"], "aggregate output files")
        for name, expected_sha in self.outcomes["files"].items():
            self.expect(
                f"aggregate.file.{name}",
                sha256_hex((tree / name).read_bytes()),
                expected_sha,
                f"{name} sha256",
            )
        results = json.loads((tree / "results.json").read_text(encoding="utf-8"))
        summary = json.loads((tree / "results.summary.json").read_text(encoding="utf-8"))
        self.expect("aggregate.results.recordCount", results.get("recordCount"), expected["recordCount"], "results recordCount")
        self.expect("aggregate.results.counts", results.get("counts"), expected["counts"], "results counts")
        self.expect("aggregate.results.model", results.get("model"), expected["model"], "results model")
        self.expect("aggregate.summary.recordCount", summary.get("recordCount"), expected["recordCount"], "summary recordCount")
        self.expect("aggregate.summary.counts", summary.get("counts"), expected["counts"], "summary counts")
        self.expect("aggregate.summary.model", summary.get("model"), expected["model"], "summary model")
        self.expect(
            "aggregate.summary.resultsSha256",
            summary.get("resultsSha256"),
            sha256_hex((tree / "results.json").read_bytes()),
            "summary resultsSha256",
        )
        predictions = results.get("predictions") or []
        self.expect("aggregate.results.predictions", len(predictions), expected["recordCount"], "results prediction count")
        table = {row["recordId"]: row for row in dataset["recordTable"]}
        ordered_ids = [p.get("recordId") for p in predictions]
        self.expect("aggregate.results.order", ordered_ids, sorted(table), "results recordId order")
        for entry in predictions:
            row = table.get(entry.get("recordId"))
            self.require("aggregate.results.record", row is not None, f"unexpected recordId {entry.get('recordId')!r}")
            assert row is not None
            self.expect("aggregate.results.label", entry.get("label"), row["label"], f"{row['recordId']} label")
            self.expect_close("aggregate.results.confidence", entry.get("confidence"), row["confidence"], f"{row['recordId']} confidence")
            self.expect("aggregate.results.inputSha256", entry.get("inputSha256"), row["inputSha256"], f"{row['recordId']} inputSha256")
        self.pass_check(
            "aggregate.results",
            f"tree={digest} counts={expected['counts']} records={expected['recordCount']}",
        )
        self.commits["aggregateCandidate"] = output_commit
        self.jobs_summary["aggregate"] = job_id
        self.aggregate_result = {
            "jobId": job_id,
            "candidateCommit": output_commit,
            "treeSha256": digest,
            "files": dict(self.outcomes["files"]),
            "recordCount": expected["recordCount"],
            "counts": expected["counts"],
        }
        return output_commit

    # -- phase 4: optional GPU placement profile -------------------------

    def gpu_profile_check(self, gpu_project: Path) -> None:
        expected = self.outcomes["placement"]["gpu"]
        pre_candidate = self.branch_head("infer", "candidate")
        pre_master = self.branch_head("infer", "master")
        pre_infer_jobs = {j["id"] for j in self.jobs("infer")}
        pre_agg_jobs = {j["id"] for j in self.jobs("aggregate")}
        apply_result = self.apply_project("infer-gpu", gpu_project)
        updated = {p.get("name"): p for p in apply_result.get("updatedPipelines") or []}
        self.require(
            "gpu.apply",
            "infer" in updated,
            f"GPU project apply did not update pipeline infer: {apply_result!r}",
        )
        version = int(updated["infer"].get("version") or 0)
        self.require(
            "gpu.apply.version",
            version >= expected["pipelineVersionMin"],
            f"infer pipeline version {version} < {expected['pipelineVersionMin']}: {updated['infer']!r}",
        )
        self.pass_check("gpu.apply", f"infer v{version}")

        expected_reason = expected["reason"]
        prefixed_reason = expected["waitingReasonPrefix"] + expected_reason
        deadline = time.monotonic() + 30.0
        explain: dict[str, Any] = {}
        last_reason = ""
        while time.monotonic() < deadline:
            explain = self.cli_json("explain", "pipeline", "infer", "--json")
            placement = explain.get("placement") or {}
            reason = str(explain.get("reason", ""))
            waiting = [str(r) for r in (explain.get("waitingReasons") or [])]
            last_reason = f"reason={reason!r} waiting={waiting!r}"
            if (
                placement.get("label") == expected["label"]
                and expected_reason in reason
                and prefixed_reason in waiting
            ):
                break
            time.sleep(0.1)
        placement = explain.get("placement") or {}
        self.expect("gpu.placement.label", placement.get("label"), expected["label"], "placement label")
        self.expect("gpu.placement.gpuRequest", placement.get("gpuRequest"), expected["gpuRequest"], "placement gpuRequest")
        self.expect("gpu.placement.gpuPerDatum", placement.get("gpuPerDatum"), expected["gpuPerDatum"], "placement gpuPerDatum")
        self.expect("gpu.placement.parallelism", placement.get("parallelism"), expected["parallelism"], "placement parallelism")
        self.expect("gpu.placement.cpuRequest", placement.get("cpuRequest"), expected["cpuRequest"], "placement cpuRequest")
        self.expect("gpu.placement.memoryRequest", placement.get("memoryRequest"), expected["memoryRequest"], "placement memoryRequest")
        self.expect(
            "gpu.placement.eligibleWorkers",
            explain.get("eligibleWorkers") or [],
            [],
            "eligible workers without a GPU worker",
        )
        self.expect(
            "gpu.placement.availableWorkers",
            explain.get("availableWorkers") or [],
            [],
            "available workers without a GPU worker",
        )
        reason = str(explain.get("reason", ""))
        self.require(
            "gpu.placement.reason",
            expected_reason in reason,
            f"pipeline reason missing expected placement reason; got {last_reason}",
        )
        waiting = [str(r) for r in (explain.get("waitingReasons") or [])]
        self.require(
            "gpu.placement.waitingReasons",
            prefixed_reason in waiting,
            f"waitingReasons missing {prefixed_reason!r}: {waiting!r}",
        )

        # No GPU execution is fabricated and no CPU fallback occurs.
        after_infer_jobs = self.jobs("infer")
        new_infer_jobs = [j for j in after_infer_jobs if j.get("id") not in pre_infer_jobs]
        for item in new_infer_jobs:
            self.require(
                "gpu.noExecution",
                item.get("state") != "success",
                f"infer job unexpectedly succeeded after GPU placement update: {item!r}",
            )
        self.expect(
            "gpu.candidate",
            self.branch_head("infer", "candidate"),
            pre_candidate,
            "infer@candidate after GPU placement update",
        )
        self.expect(
            "gpu.master",
            self.branch_head("infer", "master"),
            pre_master,
            "infer@master after GPU placement update",
        )
        after_agg_jobs = {j["id"] for j in self.jobs("aggregate")}
        self.expect("gpu.aggregate", after_agg_jobs, pre_agg_jobs, "aggregate job set after GPU placement update")
        self.pass_check("gpu.placement", f"{expected_reason}; candidate={pre_candidate} unchanged")

        self.gpu_result = {
            "pipelineVersion": version,
            "label": placement.get("label"),
            "gpuRequest": placement.get("gpuRequest"),
            "gpuPerDatum": placement.get("gpuPerDatum"),
            "parallelism": placement.get("parallelism"),
            "cpuRequest": placement.get("cpuRequest"),
            "memoryRequest": placement.get("memoryRequest"),
            "reason": reason,
            "waitingReasons": waiting,
            "newInferJobs": len(new_infer_jobs),
            "cpuFallback": False,
        }

    # -- orchestration ----------------------------------------------------

    def execute(self) -> None:
        self.verify_fixtures_and_outcomes()
        self.verify_outcomes_consistency()
        self.prepare_staging()
        self.verify_injector_contract()

        snapshot = self.work / "snapshot"
        shutil.copytree(self.dataset, snapshot)
        self.run_offline_local(snapshot)
        projects = self.write_projects()

        self.start_daemon()
        failed_commit = self.failure_drill(projects["infer-fault"], projects["aggregate"])
        failed_job_id = self.jobs_summary["inferFailure"]
        candidate_commit = self.recovery_drill(
            projects["infer-recovery"], failed_job_id, failed_commit
        )
        self.placement_cpu_check(self.jobs_summary["inferRecovery"])
        self.aggregation(candidate_commit)
        self.gpu_profile_check(projects["infer-gpu"])

        for cache in self.example.rglob("__pycache__"):
            shutil.rmtree(cache, ignore_errors=True)

    def summary(self, ok: bool) -> dict[str, Any]:
        data: dict[str, Any] = {
            "schemaVersion": SCHEMA_VERSION,
            "example": "distributed-gpu-inference",
            "ok": ok,
            "checks": self.checks,
            "digests": self.digests,
            "commits": self.commits,
            "jobs": self.jobs_summary,
            "offline": self.offline_result,
            "failure": self.failure_result,
            "recovery": self.recovery_result,
            "aggregate": self.aggregate_result,
            "gpu": self.gpu_result,
        }
        if self.error is not None:
            data["error"] = {"check": self.error.check, "message": self.error.message}
        if self.args.keep_work:
            data["workDir"] = str(self.work)
            if self.stage_base is not None:
                data["stagingDir"] = str(self.stage_base)
        return data

    def cleanup(self) -> None:
        self.stop_daemon()
        for cache in self.example.rglob("__pycache__"):
            shutil.rmtree(cache, ignore_errors=True)
        if not self.args.keep_work:
            shutil.rmtree(self.work, ignore_errors=True)
            if self.stage_base is not None:
                shutil.rmtree(self.stage_base, ignore_errors=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="run the distributed GPU inference example end-to-end"
    )
    parser.add_argument("--sandman", default=None, help="path to the sandman CLI binary")
    parser.add_argument("--outcomes", default=None, help="expected outcomes manifest path")
    parser.add_argument("--json", action="store_true", help="emit one schema-versioned JSON summary")
    parser.add_argument("--keep-work", action="store_true", help="keep the temporary work directory and state")
    args = parser.parse_args(argv)

    driver = Driver(args)
    ok = False
    try:
        driver.execute()
        ok = True
    except DriverError as exc:
        driver.error = exc
    except Exception as exc:  # pragma: no cover - report unexpected errors clearly
        driver.error = DriverError("driver", f"{exc.__class__.__name__}: {exc}")
    finally:
        driver.cleanup()

    summary = driver.summary(ok)
    if args.json:
        print(json.dumps(summary, indent=2, sort_keys=True))
    else:
        for check in driver.checks:
            detail = f": {check['detail']}" if check.get("detail") else ""
            print(f"distributed-gpu-inference: {check['name']}{detail}")
        if ok:
            print("distributed-gpu-inference: OK")
    if not ok and driver.error is not None:
        print(
            f"distributed-gpu-inference: FAIL: {driver.error.check}: {driver.error.message}",
            file=sys.stderr,
        )
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
