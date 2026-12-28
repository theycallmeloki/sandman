#!/usr/bin/env python3
"""End-to-end local document-intelligence example driver and verifier.

This reproduces the small single-machine workflow described in
docs/examples/local-document-intelligence-specification.md on top of the
unchanged reference project in examples/document-intelligence:

  1. offline fixture/model/golden checksum verification and contract/project
     validation;
  2. a disposable loopback process-backend daemon (temporary state, no
     network, Docker, or GPU);
  3. raw-1 publication, extract -> normalize -> chunk -> embed stage execution,
     quality gates, path-scoped dataset contract check, and v1 bootstrap;
  4. degraded publication: deterministic failed datums, quality quarantine,
     unchanged candidate/downstream state, and refused promotion of the failed
     producer;
  5. raw-3 incremental recovery (documents added/updated/removed), stage
     digests, contract check, and dependency-ordered v2 promotions with audit
     evidence;
  6. rollback of embed@master to the exact v1 dataset tree with preserved v2
     commit, completed audit records, and a refused second rollback;
  7. optional GPU placement project validation and an unplaceable explain
     check with no GPU execution or CPU fallback.

Exit 0 only when every assertion passes; otherwise exit non-zero naming the
failing check and the expected/actual digest or field. --json emits one
schema-versioned JSON summary on stdout.
"""

from __future__ import annotations

import argparse
import hashlib
import json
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
        self.reference = self.local_root / "examples" / "document-intelligence"
        self.local_example = self.local_root / "examples" / "local-document-intelligence"
        self.contract_path = self.local_example / "contracts" / "document-embeddings-v1.json"
        self.outcomes_path = (
            Path(args.outcomes).resolve()
            if args.outcomes
            else self.local_example / "expected" / "outcomes.json"
        )
        self.sandman = self._resolve_sandman(args.sandman)
        self.outcomes = json.loads(self.outcomes_path.read_text(encoding="utf-8"))
        self.env = self._clean_env()
        self.work = Path(tempfile.mkdtemp(prefix="local-doc-intel."))
        self.stage_root: Path | None = None
        self.exec_ref = self.reference
        self.checks: list[dict[str, Any]] = []
        self.digests: dict[str, Any] = {"snapshots": {}, "stages": {}}
        self.commits: dict[str, Any] = {}
        self.promotions: dict[str, Any] = {}
        self.contract_result: dict[str, Any] = {}
        self.gpu_result: dict[str, Any] = {}
        self.daemon_proc: subprocess.Popen[bytes] | None = None
        self.daemon_log_path = self.work / "daemon.log"
        self.daemon_log = None
        self.addr = ""
        self.known_jobs: dict[str, set[str]] = {
            "extract": set(),
            "normalize": set(),
            "chunk": set(),
            "embed": set(),
        }
        self.error: DriverError | None = None

    # -- setup helpers ----------------------------------------------------

    def _resolve_sandman(self, given: str | None) -> Path:
        candidates: list[Path] = []
        if given:
            candidates.append(Path(given))
        if os.environ.get("SANDMAN_BIN"):
            candidates.append(Path(os.environ["SANDMAN_BIN"]))
        for name in ("sandman",):
            found = shutil.which(name)
            if found:
                candidates.append(Path(found))
        candidates.append(self.local_root / "sandman")
        for candidate in candidates:
            if candidate.is_file() and os.access(candidate, os.X_OK):
                return candidate.resolve()
        raise SystemExit(
            "local-document-intelligence: no executable sandman CLI found; "
            "pass --sandman <path> or set SANDMAN_BIN"
        )

    @staticmethod
    def _clean_env() -> dict[str, str]:
        env = {k: v for k, v in os.environ.items() if not k.startswith("SANDMAN_")}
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
        """Expose the checkout's reference assets through a non-/tmp path.

        The process backend rewrites container-style /tmp path arguments to
        the job temp dir, so a checkout under /tmp must be reachable through
        a stable non-/tmp symlink in generated project commands.
        """
        ref = str(self.reference)
        if not ref.startswith("/tmp/"):
            self.exec_ref = self.reference
            return
        for parent in ("/dev/shm", str(Path.home()), "/var/tmp"):
            if not parent or parent.startswith("/tmp") or not os.path.isdir(parent):
                continue
            if not os.access(parent, os.W_OK):
                continue
            try:
                base = Path(tempfile.mkdtemp(prefix="local-doc-intel-stage.", dir=parent))
            except OSError:
                continue
            link = base / "document-intelligence"
            try:
                os.symlink(self.reference, link)
            except OSError:
                shutil.rmtree(base, ignore_errors=True)
                continue
            self.stage_root = base
            self.exec_ref = link
            return
        raise DriverError(
            "setup.staging",
            "checkout is under /tmp and no writable non-/tmp staging directory is available",
        )

    # -- assertion helpers ------------------------------------------------

    def pass_check(self, name: str, detail: str = "") -> None:
        self.checks.append({"name": name, "ok": True, "detail": detail})

    def require(self, name: str, condition: bool, message: str) -> None:
        if not condition:
            raise DriverError(name, message)

    def expect(self, name: str, actual: Any, expected: Any, what: str) -> None:
        if actual != expected:
            raise DriverError(
                name,
                f"{what}: expected {expected!r}, got {actual!r}",
            )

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

    def run_python(self, script: Path, *args: str, timeout: float = DEFAULT_TIMEOUT, cwd: Path | None = None):
        try:
            proc = subprocess.run(
                [sys.executable, str(script), *[str(a) for a in args]],
                cwd=str(cwd or self.local_root),
                env=self.env,
                capture_output=True,
                text=True,
                timeout=timeout,
            )
        except subprocess.TimeoutExpired as exc:
            raise DriverError(
                "python.timeout",
                f"python script timed out after {timeout}s: {script}",
            ) from exc
        if proc.returncode != 0:
            raise DriverError(
                "python",
                f"python script failed with exit {proc.returncode}: {script}\n"
                f"stdout: {proc.stdout[-2000:]}\nstderr: {proc.stderr[-2000:]}",
            )
        return proc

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
            f"local-doc-intel-{os.getpid()}",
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
        tail = text.splitlines()[-lines:]
        return "\n".join(tail)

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

    # -- reference assets and project generation -------------------------

    def verify_reference_assets(self) -> None:
        total = 0
        for label, root, manifest in (
            ("fixtures", self.reference / "fixtures", self.reference / "fixtures" / "SHA256SUMS"),
            ("models", self.reference / "models", self.reference / "models" / "SHA256SUMS"),
            ("expected", self.reference, self.reference / "expected" / "SHA256SUMS"),
        ):
            try:
                total += verify_sha256sums(root, manifest)
            except (OSError, ValueError) as exc:
                raise DriverError("reference.checksums", f"{label}: {exc}") from exc
        self.pass_check("reference.checksums", f"{total} pinned file(s) verified")

    def base_env(self) -> dict[str, str]:
        return {
            "PYTHONHASHSEED": "0",
            "TZ": "UTC",
            "LC_ALL": "C.UTF-8",
            "LANG": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
        }

    def quality_block(self, required_paths: list[str], check_name: str, check_cmd: list[str]) -> dict[str, Any]:
        return {
            "minFiles": 1,
            "minDatums": 1,
            "maxFailureRatio": 0,
            "requiredPaths": required_paths,
            "checks": [
                {
                    "name": check_name,
                    "command": check_cmd,
                    "timeout": "1m",
                }
            ],
            "quarantine": {
                "enabled": True,
                "onFailure": "quarantine",
                "repository": "quarantine",
                "branch": "quarantine/out",
                "pathPrefix": ".quarantine",
            },
        }

    def project_definitions(self) -> dict[str, dict[str, Any]]:
        ref = self.exec_ref
        scripts = ref / "scripts"
        fixtures = ref / "fixtures"
        models = ref / "models"
        repos_quarantine = {
            "name": "quarantine",
            "description": "Failed quality-gate outputs retained as evidence.",
        }
        image = [{"name": "doc-tools", "image": "python:3.12-slim"}]

        extract_cmd = ["python3", str(scripts / "extract.py")]
        extract_env = {
            **self.base_env(),
            "OCR_CATALOG": str(fixtures / "ocr-catalog.json"),
            "OCR_ENGINE": "fixture-ocr-stub-v1",
        }
        extract_quality = self.quality_block(
            ["docs/*/extract.json", "docs/*/extract.summary.json"],
            "extract-contract",
            ["python3", str(scripts / "check_extract.py"), "--root", "."],
        )

        normalize_cmd = ["python3", str(scripts / "normalize.py")]
        normalize_quality = self.quality_block(
            ["docs/*/normalized.json", "docs/*/text.txt"],
            "normalize-contract",
            ["python3", str(scripts / "check_normalize.py"), "--root", "."],
        )

        chunk_cmd = ["python3", str(scripts / "chunk.py")]
        chunk_quality = self.quality_block(
            ["docs/*/chunks.jsonl", "docs/*/chunks.manifest.json"],
            "chunk-contract",
            ["python3", str(scripts / "check_chunk.py"), "--root", "."],
        )

        embed_env = {
            **self.base_env(),
            "EMBED_MODEL": "mini-embed-v1",
            "EMBED_DEVICE": "cpu",
            "EMBED_MODEL_REGISTRY": str(models / "embedding-models.json"),
        }
        embed_cmd = ["python3", str(scripts / "embed.py")]
        embed_quality = self.quality_block(
            ["docs/*/embeddings.jsonl", "docs/*/embeddings.manifest.json"],
            "embed-contract",
            [
                "python3",
                str(scripts / "check_embed.py"),
                "--root",
                ".",
                "--registry",
                str(models / "embedding-models.json"),
            ],
        )

        def stage_project(
            *,
            name: str,
            description: str,
            repos: list[dict[str, str]],
            input_name: str,
            input_repo: str,
            pipeline_name: str,
            pipeline_description: str,
            cmd: list[str],
            env: dict[str, str],
            quality: dict[str, Any],
            datum_timeout: str,
            job_timeout: str,
            resources: list[dict[str, Any]] | None = None,
            placement: str | None = None,
            resource_name: str | None = None,
        ) -> dict[str, Any]:
            pipeline: dict[str, Any] = {
                "name": pipeline_name,
                "description": pipeline_description,
                "image": "doc-tools",
                "input": input_name,
                "cmd": cmd,
                "env": env,
            }
            if resources:
                pipeline["resources"] = resource_name
            if placement:
                pipeline["placement"] = placement
            pipeline.update(
                {
                    "outputBranch": "candidate",
                    "datumTries": 1,
                    "datumTimeout": datum_timeout,
                    "jobTimeout": job_timeout,
                    "quality": quality,
                }
            )
            project: dict[str, Any] = {
                "apiVersion": "sandman/v1",
                "kind": "Project",
                "name": name,
                "description": description,
                "repos": repos,
                "images": image,
                "inputs": [
                    {
                        "name": input_name,
                        "repo": input_repo,
                        "branch": "master",
                        "glob": "/docs/*",
                    }
                ],
                "pipelines": [pipeline],
            }
            if resources:
                project["resources"] = resources
            return project

        projects: dict[str, dict[str, Any]] = {}
        projects["extract"] = stage_project(
            name="local-doc-intel-extract",
            description="Local deterministic document extraction (fixture OCR stub).",
            repos=[
                {
                    "name": "documents-raw",
                    "description": "Full document snapshots published by the local example.",
                },
                repos_quarantine,
            ],
            input_name="documents",
            input_repo="documents-raw",
            pipeline_name="extract",
            pipeline_description="Deterministic CPU extraction of full document snapshots.",
            cmd=extract_cmd,
            env=extract_env,
            quality=extract_quality,
            datum_timeout="1m",
            job_timeout="5m",
        )
        projects["normalize"] = stage_project(
            name="local-doc-intel-normalize",
            description="Local deterministic text normalization.",
            repos=[
                {
                    "name": "extract",
                    "description": "Upstream extract stage output snapshots.",
                },
                repos_quarantine,
            ],
            input_name="extractions",
            input_repo="extract",
            pipeline_name="normalize",
            pipeline_description="Deterministic Unicode text normalization.",
            cmd=normalize_cmd,
            env=self.base_env(),
            quality=normalize_quality,
            datum_timeout="1m",
            job_timeout="5m",
        )
        projects["chunk"] = stage_project(
            name="local-doc-intel-chunk",
            description="Local deterministic overlapping chunking.",
            repos=[
                {
                    "name": "normalize",
                    "description": "Upstream normalize stage output snapshots.",
                },
                repos_quarantine,
            ],
            input_name="normalized",
            input_repo="normalize",
            pipeline_name="chunk",
            pipeline_description="Deterministic overlapping token chunking.",
            cmd=chunk_cmd,
            env=self.base_env(),
            quality=chunk_quality,
            datum_timeout="1m",
            job_timeout="5m",
        )
        projects["embed"] = stage_project(
            name="local-doc-intel-embed",
            description="Local deterministic mini-embed-v1 CPU embeddings.",
            repos=[
                {
                    "name": "chunk",
                    "description": "Upstream chunk stage output snapshots.",
                },
                repos_quarantine,
            ],
            input_name="chunks",
            input_repo="chunk",
            pipeline_name="embed",
            pipeline_description="Deterministic mini-embed-v1 CPU embedding inference.",
            cmd=embed_cmd,
            env=embed_env,
            quality=embed_quality,
            datum_timeout="2m",
            job_timeout="10m",
        )

        gpu_env = dict(embed_env)
        gpu_env["EMBED_DEVICE"] = "gpu"
        gpu_resources = [
            {
                "name": "gpu-embed",
                "requests": {"cpu": 4, "memory": "8G", "disk": "8G", "gpu": 1},
                "limits": {"cpu": 8, "memory": "16G"},
            }
        ]
        projects["embed-gpu"] = stage_project(
            name="local-doc-intel-embed-gpu",
            description=(
                "Optional GPU placement declaration for the local embedding stage; "
                "unplaceable without a GPU worker and never a CPU fallback."
            ),
            repos=[
                {
                    "name": "chunk",
                    "description": "Upstream chunk stage output snapshots.",
                },
                repos_quarantine,
            ],
            input_name="chunks",
            input_repo="chunk",
            pipeline_name="embed",
            pipeline_description="Deterministic mini-embed-v1 embedding inference (GPU placement).",
            cmd=embed_cmd,
            env=gpu_env,
            quality=embed_quality,
            datum_timeout="2m",
            job_timeout="10m",
            resources=gpu_resources,
            placement="gpu",
            resource_name="gpu-embed",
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

        expected_names = {
            "extract": "local-doc-intel-extract",
            "normalize": "local-doc-intel-normalize",
            "chunk": "local-doc-intel-chunk",
            "embed": "local-doc-intel-embed",
            "embed-gpu": "local-doc-intel-embed-gpu",
        }
        for key, path in paths.items():
            report = self.cli_json("validate", str(path), "--json", addr=False)
            if not report.get("valid"):
                raise DriverError(
                    f"projects.validate.{key}",
                    f"generated project {path.name} failed validation: {report!r}",
                )
            self.expect(f"projects.validate.{key}", report.get("project"), expected_names[key], "project name")
            self.expect(
                f"projects.validate.{key}",
                (report.get("summary") or {}).get("pipelines"),
                1,
                "validated pipeline count",
            )
            self.pass_check(f"projects.validate.{key}", "valid")
        return paths

    # -- contract and apply helpers --------------------------------------

    def validate_and_apply_contract(self) -> None:
        expected = self.outcomes["contract"]
        report = self.cli_json("contract", "validate", "-f", str(self.contract_path), "--json", addr=False)
        self.expect("contract.validate", report.get("valid"), True, "valid")
        self.expect("contract.validate", report.get("name"), expected["name"], "contract name")
        self.expect("contract.validate", report.get("hash"), expected["hash"], "canonical hash")
        self.pass_check("contract.validate", f"{expected['name']} hash={expected['hash']}")

        rec = self.cli_json("contract", "apply", "-f", str(self.contract_path), "--json")
        self.expect("contract.apply", rec.get("name"), expected["name"], "applied contract name")
        self.expect("contract.apply", rec.get("version"), expected["version"], "assigned contract version")
        self.expect("contract.apply", rec.get("hash"), expected["hash"], "applied contract hash")
        self.contract_result = {
            "name": rec.get("name"),
            "version": rec.get("version"),
            "hash": rec.get("hash"),
        }
        self.pass_check("contract.apply", f"{rec.get('name')}@{rec.get('version')}")

        binding = self.cli_json(
            "contract",
            "bind",
            "--contract",
            expected["name"],
            "--repo",
            "embed",
            "--branch",
            "master",
            "--path",
            "docs/*/embeddings.jsonl",
            "--json",
        )
        selector = binding.get("selector") or {}
        self.expect("contract.bind", selector.get("repo"), "embed", "selector repo")
        self.expect("contract.bind", selector.get("branch"), "master", "selector branch")
        self.expect(
            "contract.bind",
            selector.get("pathGlob"),
            "docs/*/embeddings.jsonl",
            "selector path glob",
        )
        self.require(
            "contract.bind",
            expected["name"] in str(binding.get("contract", "")),
            f"binding contract {binding.get('contract')!r} does not name {expected['name']!r}",
        )
        resolved = binding.get("resolvedContract") or {}
        if resolved:
            self.expect("contract.bind", resolved.get("name"), expected["name"], "resolved contract name")
            self.expect("contract.bind", resolved.get("version"), expected["version"], "resolved contract version")
        self.pass_check("contract.bind", str(binding.get("id", "")))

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
        self.pass_check(f"projects.apply.{key}", f"project={result.get('project')}")
        return result

    def contract_check(self, repo_ref: str, expected_records: int, check_name: str) -> dict[str, Any]:
        expected = self.outcomes["contract"]
        report = self.cli_json(
            "contract",
            "check",
            repo_ref,
            "--contract",
            expected["name"],
            "--path",
            "docs/*/embeddings.jsonl",
            "--json",
        )
        self.expect(check_name, report.get("outcome"), "pass", "contract outcome")
        self.expect(check_name, report.get("complete"), True, "contract complete")
        self.expect(check_name, report.get("truncated"), False, "contract truncated")
        self.expect(check_name, report.get("gaps"), [], "contract gaps")
        contract = report.get("contract") or {}
        self.expect(check_name, contract.get("name"), expected["name"], "report contract name")
        self.expect(check_name, contract.get("version"), expected["version"], "report contract version")
        self.expect(check_name, contract.get("hash"), expected["hash"], "report contract hash")
        checks = {c.get("kind"): c for c in report.get("checks") or []}
        for kind in ("format", "schema", "compatibility", "expectations"):
            self.require(
                check_name,
                kind in checks and checks[kind].get("status") == "passed",
                f"contract check family {kind!r} not passed: {checks.get(kind)!r}",
            )
        drift = checks.get("drift")
        self.require(
            check_name,
            drift is not None and drift.get("status") == "skipped",
            f"drift check status expected skipped, got {drift!r}",
        )
        profile = report.get("profile") or {}
        self.expect(check_name, profile.get("records"), expected_records, "contract record count")
        self.pass_check(check_name, f"records={expected_records}")
        return report

    # -- branch/job helpers ----------------------------------------------

    def branch_head(self, repo: str, branch: str) -> str | None:
        branches = self.cli_json("branch", "list", repo, "--json")
        for item in branches or []:
            if item.get("branch") == branch:
                return item.get("head")
        return None

    def require_branch_head(self, repo: str, branch: str, check_name: str) -> str:
        head = self.branch_head(repo, branch)
        self.require(
            check_name,
            bool(head),
            f"branch {repo}@{branch} does not exist or has no head",
        )
        assert head is not None
        return head

    def fetch(self, repo_ref: str, tag: str) -> Path:
        dest = self.work / "downloads" / tag
        if dest.exists():
            shutil.rmtree(dest)
        dest.parent.mkdir(parents=True, exist_ok=True)
        self.cli("get", repo_ref, "-o", str(dest), timeout=120)
        self.require("download", dest.is_dir(), f"download {repo_ref} did not produce a directory")
        return dest

    def document_ids(self, tree: Path) -> list[str]:
        docs = tree / "docs"
        if not docs.is_dir():
            return []
        return sorted(p.name for p in docs.iterdir() if p.is_dir())

    def jobs(self, pipeline: str) -> list[dict[str, Any]]:
        return self.cli_json("job", "list", pipeline, "--json")

    def find_new_job(self, pipeline: str, check_name: str, timeout: float = 30.0) -> dict[str, Any]:
        known = self.known_jobs[pipeline]
        deadline = time.monotonic() + timeout
        while True:
            jobs = self.jobs(pipeline)
            new_jobs = [j for j in jobs if j.get("id") not in known]
            terminal = [
                j
                for j in new_jobs
                if j.get("state") in ("success", "failure", "failed", "killed")
            ]
            if terminal:
                # Newest first when the listing supplies started timestamps.
                terminal.sort(key=lambda j: j.get("started", ""), reverse=True)
                job = terminal[0]
                known.add(job["id"])
                return job
            if time.monotonic() >= deadline:
                current = ", ".join(f"{j.get('id')}:{j.get('state')}" for j in jobs)
                raise DriverError(
                    check_name,
                    f"no new terminal job appeared for pipeline {pipeline!r} within {timeout}s; "
                    f"known={sorted(known)} current=[{current}]",
                )
            time.sleep(0.1)

    def inspect_job(self, job_id: str, check_name: str) -> dict[str, Any]:
        job = self.cli_json("job", "inspect", job_id, "--json")
        self.expect(check_name, job.get("id"), job_id, "inspected job id")
        return job

    def check_quality_report(self, job: dict[str, Any], check_name: str, required_checks: list[str]) -> None:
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
        for name, chk in checks.items():
            self.expect(check_name + f".{name}", chk.get("passed"), True, f"check {name} passed")

    def verify_embedded_dataset(
        self,
        tree: Path,
        *,
        expected_documents: list[str],
        expected_records: int,
        check_name: str,
    ) -> None:
        docs = self.document_ids(tree)
        self.expect(check_name, docs, expected_documents, "embedding document set")
        records: list[dict[str, Any]] = []
        chunk_ids: set[str] = set()
        for doc_id in docs:
            path = tree / "docs" / doc_id / "embeddings.jsonl"
            self.require(check_name, path.is_file(), f"{doc_id}: missing embeddings.jsonl")
            manifest = tree / "docs" / doc_id / "embeddings.manifest.json"
            self.require(check_name, manifest.is_file(), f"{doc_id}: missing embeddings.manifest.json")
            for line in path.read_text(encoding="utf-8").splitlines():
                if not line.strip():
                    continue
                records.append(json.loads(line))
        self.expect(check_name, len(records), expected_records, "embedding record count")
        dim = self.outcomes["contract"]["embeddingDimensionality"]
        for record in records:
            model = record.get("model") or {}
            self.expect(check_name, model.get("name"), "mini-embed-v1", "record model name")
            self.expect(check_name, model.get("revision"), "v1", "record model revision")
            self.expect(check_name, model.get("dim"), dim, "record model dim")
            self.expect(check_name, len(record.get("vector") or []), dim, "record vector dimension")
            chunk_id = record.get("chunkId")
            self.require(check_name, isinstance(chunk_id, str) and chunk_id, "record missing chunkId")
            self.require(check_name, chunk_id not in chunk_ids, f"duplicate chunkId {chunk_id}")
            chunk_ids.add(chunk_id)
        self.pass_check(check_name, f"documents={len(docs)} records={len(records)} dim={dim}")

    # -- phase 1: raw-1 v1 ------------------------------------------------

    def publish_snapshot(self, snapshot: str, check_name: str) -> str:
        snapshot_dir = self.work / "snapshots" / snapshot
        proc = self.cli(
            "watch",
            "--once",
            "--delete",
            "--state",
            str(self.work / "documents-watch.json"),
            str(snapshot_dir),
            "documents-raw@master",
            timeout=120,
        )
        match = re.search(r"^published ([0-9a-f]{16})\b", proc.stdout, re.MULTILINE)
        self.require(
            check_name,
            bool(match),
            f"watch did not publish a commit for {snapshot}: {proc.stdout.strip()!r}",
        )
        assert match is not None
        commit = match.group(1)
        expected = self.outcomes["snapshots"][snapshot]
        tree = self.fetch("documents-raw@master", f"documents-raw-{snapshot}")
        digest = tree_digest(tree)
        self.digests["snapshots"][snapshot] = digest
        self.expect(
            check_name,
            digest,
            expected["treeSha256"],
            f"{snapshot} documents-raw tree digest",
        )
        docs = self.document_ids(tree)
        self.expect(check_name, docs, expected["documents"], f"{snapshot} document set")
        self.pass_check(check_name, f"commit={commit} tree={digest}")
        return commit

    def publish_raw_1(self) -> None:
        raw1_docs = self.outcomes["snapshots"]["raw-1"]["documents"]
        expected_stage = self.outcomes["stages"]["raw-1"]
        publish_commit = self.publish_snapshot("raw-1", "v1.snapshot.raw-1")
        self.commits["documents-raw@raw-1"] = publish_commit

        self.cli("flush", "commit", "documents-raw@master", "--timeout", "5m", timeout=330)
        job = self.find_new_job("extract", "v1.job.extract")
        self.expect("v1.job.extract", job.get("state"), "success", "extract job state")
        job = self.inspect_job(job["id"], "v1.job.extract")
        self.expect("v1.job.extract", job.get("state"), "success", "extract job state")
        self.expect("v1.job.extract", job.get("processed"), 3, "extract processed datums")
        self.expect("v1.job.extract", job.get("failed") or 0, 0, "extract failed datums")
        self.check_quality_report(job, "v1.quality.extract", ["extract-contract"])

        stages = [
            ("extract", "extract-contract", 3, "extract"),
            ("normalize", "normalize-contract", 3, "normalize"),
            ("chunk", "chunk-contract", 3, "chunk"),
            ("embed", "embed-contract", 3, "embed"),
        ]
        for index, (stage, contract_check, count, expected_key) in enumerate(stages):
            if index > 0:
                self.cli("flush", "commit", f"{stages[index - 1][0]}@master", "--timeout", "5m", timeout=330)
                job = self.find_new_job(stage, f"v1.job.{stage}")
                self.expect(f"v1.job.{stage}", job.get("state"), "success", f"{stage} job state")
                job = self.inspect_job(job["id"], f"v1.job.{stage}")
                self.expect(f"v1.job.{stage}", job.get("state"), "success", f"{stage} job state")
                self.expect(f"v1.job.{stage}", job.get("processed"), count, f"{stage} processed datums")
                self.expect(f"v1.job.{stage}", job.get("failed") or 0, 0, f"{stage} failed datums")
                self.check_quality_report(job, f"v1.quality.{stage}", [contract_check])
            candidate_commit = self.require_branch_head(stage, "candidate", f"v1.candidate.{stage}")
            self.expect(
                f"v1.candidate.{stage}",
                candidate_commit,
                job.get("outputCommit"),
                f"{stage} candidate head == job outputCommit",
            )
            tree = self.fetch(f"{stage}@candidate", f"v1-{stage}")
            digest = tree_digest(tree)
            self.digests["stages"].setdefault("raw-1", {})[expected_key] = digest
            self.expect(
                f"v1.tree.{stage}",
                digest,
                expected_stage[expected_key],
                f"{stage} raw-1 tree digest",
            )
            if stage == "embed":
                self.contract_check("embed@candidate", self.outcomes["contract"]["records"]["raw-1"], "v1.contract.embed")
                self.verify_embedded_dataset(
                    tree,
                    expected_documents=raw1_docs,
                    expected_records=self.outcomes["contract"]["records"]["raw-1"],
                    check_name="v1.embed.records",
                )
            proc = self.cli("branch", "create", stage, "master", candidate_commit)
            self.require(
                f"v1.branch.{stage}",
                f"created branch {stage}@master" in proc.stdout,
                f"branch create output unexpected: {proc.stdout.strip()!r}",
            )
            self.expect(
                f"v1.branch.{stage}",
                self.branch_head(stage, "master"),
                candidate_commit,
                f"{stage}@master head",
            )
            self.pass_check(f"v1.stage.{stage}", f"commit={candidate_commit} tree={digest}")
        self.commits["v1.extract"] = self.require_branch_head("extract", "master", "v1.commits")
        self.commits["v1.normalize"] = self.require_branch_head("normalize", "master", "v1.commits")
        self.commits["v1.chunk"] = self.require_branch_head("chunk", "master", "v1.commits")
        self.commits["v1.embed"] = self.require_branch_head("embed", "master", "v1.commits")
        tree = self.fetch("embed@master", "v1-embed-master")
        self.expect(
            "v1.embed.master",
            tree_digest(tree),
            expected_stage["embed"],
            "embed@master v1 tree digest",
        )
        self.pass_check("v1.embed.master", self.commits["v1.embed"])

    # -- phase 2: degraded failure and quarantine ------------------------

    def publish_degraded(self) -> None:
        expected = self.outcomes["degraded"]
        pre_extract_candidate = self.require_branch_head("extract", "candidate", "degraded.pre")
        pre_extract_master = self.require_branch_head("extract", "master", "degraded.pre")
        pre_masters = {
            stage: self.require_branch_head(stage, "master", "degraded.pre")
            for stage in ("extract", "normalize", "chunk", "embed")
        }
        pre_candidates = {
            stage: self.require_branch_head(stage, "candidate", "degraded.pre")
            for stage in ("extract", "normalize", "chunk", "embed")
        }
        pre_jobs = {pipeline: {j["id"] for j in self.jobs(pipeline)} for pipeline in self.known_jobs}

        self.publish_snapshot("degraded", "degraded.snapshot")
        self.cli("flush", "commit", "documents-raw@master", "--timeout", "5m", timeout=330)

        job = self.find_new_job("extract", "degraded.job.extract")
        self.expect("degraded.job.extract", job.get("state"), "failure", "degraded extract job state")
        job = self.inspect_job(job["id"], "degraded.job.extract")
        self.expect("degraded.job.extract", job.get("state"), "failure", "degraded extract job state")
        processed = int(job.get("processed") or 0)
        skipped = int(job.get("skipped") or 0)
        failed = int(job.get("failed") or 0)
        self.expect("degraded.job.extract", failed, 2, "degraded failed datums")
        self.expect(
            "degraded.job.extract",
            processed + skipped + failed,
            9,
            "degraded total datums (processed + skipped + failed)",
        )
        self.expect("degraded.job.extract", processed + skipped, 7, "degraded successful datums (processed + skipped)")
        self.pass_check("degraded.job.extract", f"processed={processed} skipped={skipped} failed={failed}")

        quality = job.get("quality") or {}
        self.expect("degraded.quality", quality.get("state"), "quarantined", "quality state")
        self.expect("degraded.quality", quality.get("passed"), False, "quality passed")
        self.expect("degraded.quality", quality.get("quarantined"), True, "quality quarantined")
        failed_checks = quality.get("failedChecks") or []
        for name in ("maxFailureRatio", "extract-contract"):
            self.require(
                "degraded.quality",
                name in failed_checks,
                f"failedChecks missing {name!r}: {failed_checks!r}",
            )
        qev = quality.get("quarantine") or {}
        self.expect("degraded.quarantine", qev.get("enabled"), True, "quarantine enabled")
        self.expect("degraded.quarantine", qev.get("policy"), "quarantine", "quarantine policy")
        self.expect("degraded.quarantine", qev.get("attempted"), True, "quarantine attempted")
        self.expect("degraded.quarantine", qev.get("repository"), "quarantine", "quarantine repository")
        self.expect("degraded.quarantine", qev.get("branch"), "quarantine-out", "quarantine branch")
        self.expect("degraded.quarantine", qev.get("pathPrefix"), ".quarantine", "quarantine pathPrefix")
        self.require(
            "degraded.quarantine",
            bool(qev.get("commit")),
            f"quarantine evidence missing commit: {qev!r}",
        )
        self.require(
            "degraded.quarantine",
            not qev.get("error"),
            f"quarantine write reported an error: {qev.get('error')!r}",
        )
        quarantine_commit = qev["commit"]
        self.pass_check("degraded.quarantine", f"commit={quarantine_commit}")

        report = job.get("qualityReport")
        self.require("degraded.qualityReport", isinstance(report, dict), "degraded job has no qualityReport")
        assert isinstance(report, dict)
        self.expect("degraded.qualityReport", report.get("passed"), False, "qualityReport.passed")
        self.expect("degraded.qualityReport", report.get("quarantined"), True, "qualityReport.quarantined")
        checks = {c.get("name"): c for c in report.get("checks") or []}
        ratio = checks.get("maxFailureRatio")
        self.require("degraded.ratio", isinstance(ratio, dict) and ratio.get("passed") is False, "maxFailureRatio check not failed")
        observed = ratio.get("observed") or {}
        self.expect("degraded.ratio", observed.get("datums"), 9, "total datums")
        self.expect("degraded.ratio", observed.get("failedDatums"), 2, "failed datums")
        self.require(
            "degraded.ratio",
            "2 of 9 datums failed" in str(ratio.get("reason", "")),
            f"maxFailureRatio reason unexpected: {ratio.get('reason')!r}",
        )
        self.require(
            "degraded.ratio",
            "0.2222" in str(ratio.get("reason", "")) and "0.0000" in str(ratio.get("reason", "")),
            f"maxFailureRatio reason lacks expected ratio/limit: {ratio.get('reason')!r}",
        )
        contract_check = checks.get("extract-contract")
        self.require(
            "degraded.contractCheck",
            isinstance(contract_check, dict) and contract_check.get("passed") is False,
            "extract-contract check not failed",
        )
        self.expect("degraded.contractCheck", contract_check.get("exitCode"), 1, "extract-contract exit code")
        logs = str(contract_check.get("logs", ""))
        self.require(
            "degraded.contractCheck",
            expected["qualityFailureDocument"] in logs,
            f"extract-contract logs missing {expected['qualityFailureDocument']!r}: {logs!r}",
        )
        self.require(
            "degraded.contractCheck",
            expected["qualityFailureReason"] in logs and "(0.4200 < 0.8500)" in logs,
            f"extract-contract logs missing deterministic confidence failure: {logs!r}",
        )
        self.require(
            "degraded.contractCheck",
            "FAILED with 1 error(s)" in logs,
            f"extract-contract logs missing FAILED summary: {logs!r}",
        )
        for name in ("minFiles", "minDatums", "requiredPaths"):
            self.require(
                "degraded.otherChecks",
                name in checks and checks[name].get("passed") is True,
                f"{name} check should pass on the degraded staged payload: {checks.get(name)!r}",
            )
        self.pass_check("degraded.qualityReport", "maxFailureRatio+extract-contract failed; quarantine evidence present")

        explain = self.cli_json("explain", "job", job["id"], "--json")
        by_id = {
            str(d.get("datumId", "")).rsplit("/", 1)[-1]: d
            for d in explain.get("datumResults") or []
            if d.get("datumId")
        }
        self.expect("degraded.datums", len(by_id), 9, "datum count")
        for doc_id, reason in expected["failedDatums"].items():
            self.require("degraded.datums", doc_id in by_id, f"missing datum {doc_id}")
            datum = by_id[doc_id]
            self.expect("degraded.datums", datum.get("outcome"), "failed", f"{doc_id} outcome")
            datum_reason = str(datum.get("reason", ""))
            self.require(
                "degraded.datums",
                reason in datum_reason and "status 2" in datum_reason,
                f"{doc_id} reason expected exit 2/{reason}, got {datum_reason!r}",
            )
            self.expect(
                "degraded.datums",
                datum.get("outputFiles") or [],
                [],
                f"{doc_id} partial output files",
            )
        for doc_id in expected["successfulDatums"]:
            self.require("degraded.datums", doc_id in by_id, f"missing datum {doc_id}")
            outcome = by_id[doc_id].get("outcome")
            self.require(
                "degraded.datums",
                outcome in ("success", "skipped"),
                f"{doc_id} outcome expected success/skipped, got {outcome!r}",
            )
        self.expect(
            "degraded.datums",
            by_id[expected["qualityFailureDocument"]].get("outcome"),
            "success",
            f"{expected['qualityFailureDocument']} outcome",
        )
        self.pass_check("degraded.datums", "2 failed (corrupt_pdf/encrypted_pdf), 7 succeeded")

        # Quarantine branch contains the seven-datum staged payload under the prefix.
        q_branch_head = self.require_branch_head("quarantine", "quarantine-out", "degraded.quarantineBranch")
        self.expect("degraded.quarantineBranch", q_branch_head, quarantine_commit, "quarantine branch head")
        q_tree = self.fetch("quarantine@quarantine-out", "degraded-quarantine")
        files = [p for p in q_tree.rglob("*") if p.is_file() and not p.is_symlink()]
        prefix = ".quarantine/"
        for path in files:
            rel = path.relative_to(q_tree).as_posix()
            self.require(
                "degraded.quarantinePayload",
                rel.startswith(prefix),
                f"quarantine file {rel!r} is outside {prefix!r}",
            )
        payload_digest = tree_digest(q_tree, strip_prefix=".quarantine")
        self.digests["degraded"] = {"stagedPayload": payload_digest}
        self.expect(
            "degraded.quarantinePayload",
            payload_digest,
            expected["stagedPayloadTreeSha256"],
            "degraded quarantine staged payload digest",
        )
        payload_docs_root = q_tree / ".quarantine" / "docs"
        payload_docs = sorted(p.name for p in payload_docs_root.iterdir() if p.is_dir()) if payload_docs_root.is_dir() else []
        self.expect(
            "degraded.quarantinePayload",
            payload_docs,
            expected["successfulDatums"],
            "quarantined staged document set",
        )
        for doc_id in expected["failedDatums"]:
            self.require(
                "degraded.quarantinePayload",
                not (payload_docs_root / doc_id).exists(),
                f"failed datum {doc_id} left a quarantined output directory",
            )
        self.pass_check("degraded.quarantinePayload", f"digest={payload_digest} docs={len(payload_docs)}")

        # Producer/state invariants: candidate/master unchanged, no downstream jobs.
        self.expect(
            "degraded.candidate",
            self.branch_head("extract", "candidate"),
            pre_extract_candidate,
            "extract@candidate after degraded failure",
        )
        for stage in ("extract", "normalize", "chunk", "embed"):
            self.expect(
                f"degraded.master.{stage}",
                self.branch_head(stage, "master"),
                pre_masters[stage],
                f"{stage}@master after degraded failure",
            )
            if stage != "extract":
                self.expect(
                    f"degraded.candidate.{stage}",
                    self.branch_head(stage, "candidate"),
                    pre_candidates[stage],
                    f"{stage}@candidate after degraded failure",
                )
            post_ids = {j["id"] for j in self.jobs(stage)}
            expected_jobs = set(pre_jobs[stage])
            if stage == "extract":
                expected_jobs.add(job["id"])
            self.expect(
                f"degraded.noDownstream.{stage}",
                post_ids,
                expected_jobs,
                f"{stage} job set after degraded failure",
            )
        self.pass_check("degraded.state", "extract candidate/master and downstream state unchanged")

        # Promotion of the failed/quarantined producer revision is refused.
        failed_commit = job.get("outputCommit")
        self.require(
            "degraded.refusedPromotion",
            isinstance(failed_commit, str) and bool(failed_commit),
            f"failed extract job has no outputCommit: {job.get('outputCommit')!r}",
        )
        proc = self.cli(
            "promote",
            "plan",
            f"extract@{failed_commit}",
            "--to",
            "extract@master",
            "--validation-policy",
            "require",
            "--json",
            check=False,
            timeout=120,
        )
        combined = proc.stdout + "\n" + proc.stderr
        refused = proc.returncode != 0 and (
            "validation_failed" in combined or "validation_unavailable" in combined
        )
        if not refused:
            # A plan may be returned on stdout with blocking entries before the
            # non-zero error envelope; accept either structured form.
            blocking_codes: list[str] = []
            for blob in (proc.stdout, proc.stderr):
                try:
                    doc = json.loads(blob)
                except (json.JSONDecodeError, TypeError):
                    continue
                if isinstance(doc, dict):
                    for entry in doc.get("blocking") or []:
                        if isinstance(entry, dict) and entry.get("code"):
                            blocking_codes.append(str(entry["code"]))
                    err = doc.get("error")
                    if isinstance(err, dict):
                        if err.get("reason"):
                            blocking_codes.append(str(err["reason"]))
                        for entry in err.get("blocking") or []:
                            if isinstance(entry, dict) and entry.get("code"):
                                blocking_codes.append(str(entry["code"]))
            refused = proc.returncode != 0 and any(
                "validation_failed" in code or "validation_unavailable" in code
                for code in blocking_codes
            )
        self.require(
            "degraded.refusedPromotion",
            refused,
            "promotion plan of the failed producer was not refused with "
            f"validation_failed/validation_unavailable (exit={proc.returncode}): "
            f"stdout={proc.stdout[-1000:]!r} stderr={proc.stderr[-1000:]!r}",
        )
        self.expect(
            "degraded.refusedPromotion",
            self.branch_head("extract", "master"),
            pre_extract_master,
            "extract@master after refused promotion",
        )
        self.pass_check("degraded.refusedPromotion", f"source={failed_commit} refused")

    # -- phase 3: raw-3 recovery and v2 promotions -----------------------

    def promote_stage_v2(self, stage: str, v1_head: str, v2_source: str) -> dict[str, Any]:
        key = f"local-doc-intel-{stage}-v2"
        plan = self.cli_json(
            "promote",
            "plan",
            f"{stage}@candidate",
            "--to",
            f"{stage}@master",
            "--validation-policy",
            "require",
            "--json",
        )
        self.expect(f"v2.plan.{stage}", plan.get("action"), "promote", "plan action")
        self.expect(f"v2.plan.{stage}", plan.get("dryRun"), True, "plan dryRun")
        self.expect(f"v2.plan.{stage}", plan.get("applyable"), True, "plan applyable")
        self.expect(f"v2.plan.{stage}", plan.get("blocking"), [], "plan blocking")
        self.expect(f"v2.plan.{stage}", plan.get("expectedDestinationHead"), v1_head, "plan expectedDestinationHead")
        self.expect(f"v2.plan.{stage}", plan.get("resultRevision"), v2_source, "plan resultRevision")
        validation = plan.get("validation") or {}
        self.expect(f"v2.plan.{stage}", validation.get("outcome"), "passed", "plan validation outcome")
        plan_hash = plan.get("planHash")
        self.require(
            f"v2.plan.{stage}",
            isinstance(plan_hash, str) and re.fullmatch(r"[0-9a-f]{64}", plan_hash) is not None,
            f"plan hash invalid: {plan_hash!r}",
        )
        rec = self.cli_json(
            "promote",
            "apply",
            f"{stage}@candidate",
            "--to",
            f"{stage}@master",
            "--expect-head",
            v1_head,
            "--expect-plan",
            plan_hash,
            "--validation-policy",
            "require",
            "--idempotency-key",
            key,
            "--json",
        )
        self.expect(f"v2.promote.{stage}", rec.get("action"), "promote", "record action")
        self.expect(f"v2.promote.{stage}", rec.get("status"), "completed", "record status")
        self.expect(f"v2.promote.{stage}", rec.get("idempotencyKey"), key, "record idempotencyKey")
        self.expect(f"v2.promote.{stage}", rec.get("error"), None, "record error")
        result = rec.get("result") or {}
        self.expect(f"v2.promote.{stage}", result.get("applied"), True, "result.applied")
        self.expect(f"v2.promote.{stage}", result.get("branchMoved"), True, "result.branchMoved")
        destination = rec.get("destination") or {}
        self.expect(f"v2.promote.{stage}", destination.get("priorHead"), v1_head, "destination.priorHead")
        self.expect(f"v2.promote.{stage}", destination.get("resultingHead"), v2_source, "destination.resultingHead")
        self.expect(f"v2.promote.{stage}", rec.get("resultRevision"), v2_source, "record resultRevision")
        rec_validation = rec.get("validation") or {}
        self.expect(f"v2.promote.{stage}", rec_validation.get("outcome"), "passed", "record validation outcome")
        for check in rec_validation.get("checks") or []:
            if check.get("required") and check.get("status") in ("failed", "unavailable"):
                raise DriverError(
                    f"v2.promote.{stage}",
                    f"required validation check failed: {check!r}",
                )
        self.expect(
            f"v2.promote.{stage}",
            self.branch_head(stage, "master"),
            v2_source,
            f"{stage}@master head after promotion",
        )
        inspected = self.cli_json("promote", "inspect", rec["id"], "--json")
        self.expect(f"v2.inspect.{stage}", inspected.get("id"), rec.get("id"), "inspected promotion id")
        self.expect(f"v2.inspect.{stage}", inspected.get("action"), "promote", "inspected action")
        self.expect(f"v2.inspect.{stage}", inspected.get("status"), "completed", "inspected status")
        self.promotions[stage] = {
            "id": rec.get("id"),
            "planHash": plan_hash,
            "priorHead": v1_head,
            "resultRevision": v2_source,
        }
        self.pass_check(f"v2.promote.{stage}", f"id={rec.get('id')} {v1_head}->{v2_source}")
        return rec

    def publish_raw_3(self) -> None:
        raw3_docs = self.outcomes["snapshots"]["raw-3"]["documents"]
        expected_stage = self.outcomes["stages"]["raw-3"]
        v1_heads = {
            stage: self.require_branch_head(stage, "master", "v2.pre")
            for stage in ("extract", "normalize", "chunk", "embed")
        }

        self.publish_snapshot("raw-3", "v2.snapshot.raw-3")
        self.cli("flush", "commit", "documents-raw@master", "--timeout", "5m", timeout=330)

        job = self.find_new_job("extract", "v2.job.extract")
        self.expect("v2.job.extract", job.get("state"), "success", "extract recovery job state")
        job = self.inspect_job(job["id"], "v2.job.extract")
        self.expect("v2.job.extract", job.get("state"), "success", "extract recovery job state")
        processed = int(job.get("processed") or 0)
        skipped = int(job.get("skipped") or 0)
        failed = int(job.get("failed") or 0)
        self.expect("v2.job.extract", failed, 0, "extract failed datums")
        self.expect("v2.job.extract", processed + skipped, 5, "extract successful datums (processed + skipped)")
        self.require("v2.job.extract", processed >= 1, "extract recovery should process at least one changed datum")
        self.pass_check("v2.job.extract", f"processed={processed} skipped={skipped}")
        self.check_quality_report(job, "v2.quality.extract", ["extract-contract"])

        stages = [
            ("extract", "extract-contract", 5, "extract"),
            ("normalize", "normalize-contract", 5, "normalize"),
            ("chunk", "chunk-contract", 5, "chunk"),
            ("embed", "embed-contract", 5, "embed"),
        ]
        for index, (stage, contract_check, count, expected_key) in enumerate(stages):
            if index > 0:
                prev = stages[index - 1][0]
                self.cli("flush", "commit", f"{prev}@master", "--timeout", "5m", timeout=330)
                job = self.find_new_job(stage, f"v2.job.{stage}")
                self.expect(f"v2.job.{stage}", job.get("state"), "success", f"{stage} job state")
                job = self.inspect_job(job["id"], f"v2.job.{stage}")
                self.expect(f"v2.job.{stage}", job.get("state"), "success", f"{stage} job state")
                stage_processed = int(job.get("processed") or 0)
                stage_skipped = int(job.get("skipped") or 0)
                self.expect(f"v2.job.{stage}", job.get("failed") or 0, 0, f"{stage} failed datums")
                self.expect(
                    f"v2.job.{stage}",
                    stage_processed + stage_skipped,
                    count,
                    f"{stage} successful datums (processed + skipped)",
                )
                self.check_quality_report(job, f"v2.quality.{stage}", [contract_check])
            candidate = self.require_branch_head(stage, "candidate", f"v2.candidate.{stage}")
            self.expect(
                f"v2.candidate.{stage}",
                candidate,
                job.get("outputCommit"),
                f"{stage} candidate head == job outputCommit",
            )
            tree = self.fetch(f"{stage}@candidate", f"v2-{stage}")
            digest = tree_digest(tree)
            self.digests["stages"].setdefault("raw-3", {})[expected_key] = digest
            self.expect(
                f"v2.tree.{stage}",
                digest,
                expected_stage[expected_key],
                f"{stage} raw-3 tree digest",
            )
            if stage == "embed":
                self.contract_check(
                    "embed@candidate",
                    self.outcomes["contract"]["records"]["raw-3"],
                    "v2.contract.embed",
                )
                self.verify_embedded_dataset(
                    tree,
                    expected_documents=raw3_docs,
                    expected_records=self.outcomes["contract"]["records"]["raw-3"],
                    check_name="v2.embed.records",
                )
            self.promote_stage_v2(stage, v1_heads[stage], candidate)
        self.commits["v2.extract"] = self.require_branch_head("extract", "master", "v2.commits")
        self.commits["v2.normalize"] = self.require_branch_head("normalize", "master", "v2.commits")
        self.commits["v2.chunk"] = self.require_branch_head("chunk", "master", "v2.commits")
        self.commits["v2.embed"] = self.require_branch_head("embed", "master", "v2.commits")
        tree = self.fetch("embed@master", "v2-embed-master")
        self.expect(
            "v2.embed.master",
            tree_digest(tree),
            expected_stage["embed"],
            "embed@master v2 tree digest",
        )
        self.verify_embedded_dataset(
            tree,
            expected_documents=raw3_docs,
            expected_records=self.outcomes["contract"]["records"]["raw-3"],
            check_name="v2.embed.master.records",
        )
        self.pass_check("v2.embed.master", self.commits["v2.embed"])

    # -- phase 4: rollback ------------------------------------------------

    def rollback_embed(self) -> None:
        v1_commit = self.commits["v1.embed"]
        v2_commit = self.commits["v2.embed"]
        v1_docs = self.outcomes["snapshots"]["raw-1"]["documents"]
        v2_docs = self.outcomes["snapshots"]["raw-3"]["documents"]
        v1_digest = self.outcomes["stages"]["raw-1"]["embed"]
        v2_digest = self.outcomes["stages"]["raw-3"]["embed"]
        before_upstream = {
            stage: self.require_branch_head(stage, "master", "rollback.pre")
            for stage in ("extract", "normalize", "chunk")
        }

        plan = self.cli_json("promote", "rollback", "embed@master", "--dry-run", "--json")
        self.expect("rollback.plan", plan.get("action"), "rollback", "rollback plan action")
        self.expect("rollback.plan", plan.get("applyable"), True, "rollback plan applyable")
        self.expect("rollback.plan", plan.get("expectedDestinationHead"), v2_commit, "rollback plan expected head")
        self.expect("rollback.plan", plan.get("resultRevision"), v1_commit, "rollback plan result revision")
        self.expect("rollback.plan", plan.get("blocking"), [], "rollback plan blocking")
        self.require(
            "rollback.plan",
            plan.get("downstreamPolicy") in (None, "", "none"),
            f"rollback plan downstreamPolicy expected none, got {plan.get('downstreamPolicy')!r}",
        )
        plan_hash = plan.get("planHash")
        self.require(
            "rollback.plan",
            isinstance(plan_hash, str) and re.fullmatch(r"[0-9a-f]{64}", plan_hash) is not None,
            f"rollback plan hash invalid: {plan_hash!r}",
        )
        self.pass_check("rollback.plan", f"planHash={plan_hash}")

        rec = self.cli_json(
            "promote",
            "rollback",
            "embed@master",
            "--expect-head",
            v2_commit,
            "--expect-plan",
            plan_hash,
            "--downstream",
            "none",
            "--idempotency-key",
            "local-doc-intel-rollback-v1",
            "--json",
        )
        self.expect("rollback.apply", rec.get("action"), "rollback", "rollback record action")
        self.expect("rollback.apply", rec.get("status"), "completed", "rollback record status")
        self.expect("rollback.apply", rec.get("idempotencyKey"), "local-doc-intel-rollback-v1", "rollback idempotency key")
        self.expect("rollback.apply", rec.get("error"), None, "rollback record error")
        self.expect("rollback.apply", rec.get("downstreamPolicy"), "none", "rollback downstreamPolicy")
        result = rec.get("result") or {}
        self.expect("rollback.apply", result.get("applied"), True, "rollback result.applied")
        self.expect("rollback.apply", result.get("branchMoved"), True, "rollback result.branchMoved")
        self.expect("rollback.apply", result.get("toHead"), v1_commit, "rollback result.toHead")
        destination = rec.get("destination") or {}
        self.expect("rollback.apply", destination.get("priorHead"), v2_commit, "rollback destination.priorHead")
        self.expect("rollback.apply", destination.get("resultingHead"), v1_commit, "rollback destination.resultingHead")
        self.expect("rollback.apply", rec.get("resultRevision"), v1_commit, "rollback record resultRevision")
        self.expect("rollback.apply", rec.get("rollbackOf"), self.promotions["embed"]["id"], "rollbackOf promotion id")
        self.promotions["rollback"] = {"id": rec.get("id"), "planHash": plan_hash}
        self.pass_check("rollback.apply", f"id={rec.get('id')} {v2_commit}->{v1_commit}")

        self.expect(
            "rollback.master",
            self.branch_head("embed", "master"),
            v1_commit,
            "embed@master head after rollback",
        )
        restored = self.fetch("embed@master", "rollback-embed-master")
        restored_digest = tree_digest(restored)
        self.expect("rollback.master", restored_digest, v1_digest, "embed@master restored v1 tree digest")
        self.expect("rollback.master", self.document_ids(restored), v1_docs, "embed@master restored document set")
        self.verify_embedded_dataset(
            restored,
            expected_documents=v1_docs,
            expected_records=self.outcomes["contract"]["records"]["raw-1"],
            check_name="rollback.master.records",
        )
        self.pass_check("rollback.master", f"digest={restored_digest}")

        preserved = self.fetch(f"embed@{v2_commit}", "rollback-v2-commit")
        preserved_digest = tree_digest(preserved)
        self.expect("rollback.v2Preserved", preserved_digest, v2_digest, "v2 commit tree digest")
        self.expect("rollback.v2Preserved", self.document_ids(preserved), v2_docs, "v2 commit document set")
        self.pass_check("rollback.v2Preserved", f"commit={v2_commit} digest={preserved_digest}")

        inspected = self.cli_json("promote", "inspect", rec["id"], "--json")
        self.expect("rollback.inspect", inspected.get("id"), rec.get("id"), "inspected rollback id")
        self.expect("rollback.inspect", inspected.get("action"), "rollback", "inspected rollback action")
        self.expect("rollback.inspect", inspected.get("status"), "completed", "inspected rollback status")
        listing = self.cli_json("promote", "list", "--destination", "embed@master", "--json")
        records = listing.get("promotions") or []
        by_id = {r.get("id"): r for r in records}
        self.require(
            "rollback.audit",
            self.promotions["embed"]["id"] in by_id and by_id[self.promotions["embed"]["id"]].get("action") == "promote",
            f"promote record missing from destination list: {list(by_id)}",
        )
        self.require(
            "rollback.audit",
            rec.get("id") in by_id and by_id[rec.get("id")].get("action") == "rollback",
            f"rollback record missing from destination list: {list(by_id)}",
        )
        self.pass_check("rollback.audit", f"promote={self.promotions['embed']['id']} rollback={rec.get('id')}")

        second = self.cli("promote", "rollback", "embed@master", "--dry-run", "--json", check=False, timeout=120)
        combined = second.stdout + "\n" + second.stderr
        self.require(
            "rollback.refusedSecond",
            second.returncode != 0
            and "rollback_unavailable" in combined
            and ("already_rolled_back" in combined or "already rolled back" in combined),
            "second rollback was not refused with rollback_unavailable (already rolled back) "
            f"(exit={second.returncode}): stdout={second.stdout[-1000:]!r} stderr={second.stderr[-1000:]!r}",
        )
        self.pass_check("rollback.refusedSecond", "rollback_unavailable (already rolled back)")

        for stage, head in before_upstream.items():
            self.expect(
                f"rollback.upstream.{stage}",
                self.branch_head(stage, "master"),
                head,
                f"{stage}@master unchanged by rollback",
            )
        self.pass_check("rollback.upstream", "extract/normalize/chunk masters unchanged")

    # -- phase 5: optional GPU placement check ---------------------------

    def gpu_placement_check(self, gpu_project: Path) -> None:
        pre_embed_jobs = {j["id"] for j in self.jobs("embed")}
        pre_embed_candidate = self.branch_head("embed", "candidate")
        apply_result = self.apply_project("embed-gpu", gpu_project)
        updated = {p.get("name"): p for p in apply_result.get("updatedPipelines") or []}
        self.require(
            "gpu.apply",
            "embed" in updated,
            f"GPU project apply did not update pipeline embed; result={apply_result!r}",
        )
        self.require(
            "gpu.apply",
            int(updated["embed"].get("version") or 0) >= 2,
            f"embed pipeline version did not advance: {updated['embed']!r}",
        )
        self.pass_check("gpu.apply", f"embed v{updated['embed'].get('version')}")
        expected_reason = 'no execution host bearing placement label "gpu" with 1 free GPUs'
        deadline = time.monotonic() + 30.0
        explain: dict[str, Any] = {}
        while time.monotonic() < deadline:
            explain = self.cli_json("explain", "pipeline", "embed", "--json")
            placement = explain.get("placement") or {}
            if placement.get("label") == "gpu" and str(explain.get("reason", "")) == expected_reason:
                break
            time.sleep(0.1)
        placement = explain.get("placement") or {}
        self.expect("gpu.placement", placement.get("label"), "gpu", "placement label")
        self.expect("gpu.placement", placement.get("gpuRequest"), 1, "placement gpuRequest")
        self.expect("gpu.placement", placement.get("gpuPerDatum"), 1, "placement gpuPerDatum")
        self.expect("gpu.placement", placement.get("cpuRequest"), 4, "placement cpuRequest")
        self.expect("gpu.placement", placement.get("memoryRequest"), "8G", "placement memoryRequest")
        self.expect(
            "gpu.placement",
            explain.get("eligibleWorkers") or [],
            [],
            "eligible workers without a GPU worker",
        )
        self.expect(
            "gpu.placement",
            explain.get("availableWorkers") or [],
            [],
            "available workers without a GPU worker",
        )
        reason = str(explain.get("reason", ""))
        self.expect(
            "gpu.placement",
            reason,
            expected_reason,
            "placement waiting reason",
        )
        post_embed_jobs = self.jobs("embed")
        new_jobs = [j for j in post_embed_jobs if j.get("id") not in pre_embed_jobs]
        for item in new_jobs:
            self.require(
                "gpu.noExecution",
                item.get("state") != "success",
                f"embed job unexpectedly executed after GPU placement update: {item!r}",
            )
        self.expect(
            "gpu.noExecution",
            self.branch_head("embed", "candidate"),
            pre_embed_candidate,
            "embed@candidate after GPU placement update",
        )
        self.gpu_result = {
            "placementLabel": placement.get("label"),
            "gpuRequest": placement.get("gpuRequest"),
            "reason": reason,
        }
        self.pass_check("gpu.placement", reason)

    # -- orchestration ----------------------------------------------------

    def execute(self) -> None:
        self.prepare_staging()
        self.verify_reference_assets()

        # Materialize the three checked-in snapshots from the unchanged
        # reference ingest script and verify their digests.
        for snapshot in ("raw-1", "raw-3", "degraded"):
            out = self.work / "snapshots" / snapshot
            proc = self.run_python(
                self.reference / "scripts" / "ingest.py",
                "--fixtures",
                str(self.reference / "fixtures"),
                "--snapshot",
                snapshot,
                "--out",
                str(out),
                "--json",
            )
            report = json.loads(proc.stdout)
            expected = self.outcomes["snapshots"][snapshot]
            self.expect(f"snapshots.ingest.{snapshot}", report.get("treeSha256"), expected["treeSha256"], f"{snapshot} ingest tree digest")
            doc_ids = sorted(item.get("documentId") for item in report.get("documents") or [])
            self.expect(f"snapshots.ingest.{snapshot}", doc_ids, expected["documents"], f"{snapshot} ingest document set")
            self.digests["snapshots"][snapshot] = report.get("treeSha256")
            self.pass_check(f"snapshots.ingest.{snapshot}", f"tree={report.get('treeSha256')}")

        projects = self.write_projects()
        self.start_daemon()
        self.validate_and_apply_contract()
        for key in ("extract", "normalize", "chunk", "embed"):
            self.apply_project(key, projects[key])

        self.publish_raw_1()
        self.publish_degraded()
        self.publish_raw_3()
        self.rollback_embed()
        self.gpu_placement_check(projects["embed-gpu"])

        for path in (self.reference, self.local_example):
            if path.is_dir():
                for cache in path.rglob("__pycache__"):
                    shutil.rmtree(cache, ignore_errors=True)

    def summary(self, ok: bool) -> dict[str, Any]:
        data: dict[str, Any] = {
            "schemaVersion": SCHEMA_VERSION,
            "example": "local-document-intelligence",
            "ok": ok,
            "checks": self.checks,
            "digests": self.digests,
            "contract": self.contract_result,
            "commits": self.commits,
            "promotions": self.promotions,
            "gpu": self.gpu_result,
        }
        if self.error is not None:
            data["error"] = {"check": self.error.check, "message": self.error.message}
        if self.args.keep_work:
            data["workDir"] = str(self.work)
            if self.stage_root is not None:
                data["stagingDir"] = str(self.stage_root)
        return data

    def cleanup(self) -> None:
        self.stop_daemon()
        if not self.args.keep_work:
            shutil.rmtree(self.work, ignore_errors=True)
            if self.stage_root is not None:
                shutil.rmtree(self.stage_root, ignore_errors=True)
        for path in (self.reference, self.local_example):
            if path.is_dir():
                for cache in path.rglob("__pycache__"):
                    shutil.rmtree(cache, ignore_errors=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="run the local document-intelligence example end-to-end")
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
    except Exception as exc:  # pragma: no cover - defensive: report unexpected errors clearly
        driver.error = DriverError("driver", f"{exc.__class__.__name__}: {exc}")
    finally:
        driver.cleanup()

    summary = driver.summary(ok)
    if args.json:
        print(json.dumps(summary, indent=2, sort_keys=True))
    else:
        for check in driver.checks:
            detail = f": {check['detail']}" if check.get("detail") else ""
            print(f"local-document-intelligence: {check['name']}{detail}")
        if ok:
            print("local-document-intelligence: OK")
    if not ok and driver.error is not None:
        if not args.json:
            print(f"local-document-intelligence: FAIL: {driver.error.check}: {driver.error.message}", file=sys.stderr)
        else:
            print(f"local-document-intelligence: FAIL: {driver.error.check}: {driver.error.message}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
