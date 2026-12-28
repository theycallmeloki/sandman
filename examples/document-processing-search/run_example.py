#!/usr/bin/env python3
"""Opt-in end-to-end document processing and search workflow example.

This local example processes a small checked-in corpus of real Markdown and
plain-text documents through:

  1. deterministic corpus ingestion with pinned checksums;
  2. real text extraction (UTF-8 decoding, Markdown structure removal, titles,
     stable failure reasons for invalid/empty/unsupported inputs);
  3. deterministic overlapping word-token chunking;
  4. a content-addressed lexical search index (TF-IDF cosine postings);
  5. sandbox daemon execution of extract -> chunk -> index pipelines with
     quality contracts and branch promotion;
  6. a live stdlib HTTP search API with ranking, validation, error paths, and
     atomic bad-index rejection/reload;
  7. an optional GPU placement declaration check that reports a clean skip
     when no GPU worker exists (never a CPU fallback or fabricated execution).

No network, Docker, Kubernetes, external OCR/model service, or GPU is used.
Optional hardware/network omissions are reported explicitly in the JSON
summary ``skips`` array. Exit 0 only when every implemented assertion passes.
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
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any

SCHEMA_VERSION = 1
DEFAULT_TIMEOUT = 120.0


class DriverError(Exception):
    def __init__(self, check: str, message: str) -> None:
        super().__init__(message)
        self.check = check
        self.message = message


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def tree_digest(root: Path, strip_prefix: str | None = None) -> str:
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
        if len(parts) != 2 or len(parts[0]) != 64:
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
        self.example = Path(__file__).resolve().parent
        self.root = self.example.parents[1]
        self.corpus = self.example / "corpus"
        self.scripts = self.example / "scripts"
        self.outcomes_path = (
            Path(args.outcomes).resolve()
            if args.outcomes
            else self.example / "expected" / "outcomes.json"
        )
        self.sandman = self._resolve_sandman(args.sandman)
        self.outcomes = json.loads(self.outcomes_path.read_text(encoding="utf-8"))
        self.env = self._clean_env()
        self.work = Path(tempfile.mkdtemp(prefix="doc-processing-search."))
        self.stage_root: Path | None = None
        self.exec_example = self.example
        self.checks: list[dict[str, Any]] = []
        self.skips: list[dict[str, Any]] = []
        self.digests: dict[str, Any] = {"snapshot": None, "stages": {}, "localRepeat": {}}
        self.index_result: dict[str, Any] = {}
        self.search_result: dict[str, Any] = {}
        self.gpu_result: dict[str, Any] = {}
        self.commits: dict[str, str] = {}
        self.daemon_proc: subprocess.Popen[bytes] | None = None
        self.daemon_log_path = self.work / "daemon.log"
        self.daemon_log = None
        self.addr = ""
        self.known_jobs: dict[str, set[str]] = {"extract": set(), "chunk": set(), "index": set()}
        self.search_proc: subprocess.Popen[bytes] | None = None
        self.search_log = None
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
        candidates.append(self.root / "sandman")
        for candidate in candidates:
            if candidate.is_file() and os.access(candidate, os.X_OK):
                return candidate.resolve()
        raise SystemExit(
            "document-processing-search: no executable sandman CLI found; "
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
        example_text = str(self.example)
        if not example_text.startswith("/tmp/"):
            self.exec_example = self.example
            return
        for parent in ("/dev/shm", str(Path.home()), "/var/tmp"):
            if not parent or parent.startswith("/tmp") or not os.path.isdir(parent):
                continue
            if not os.access(parent, os.W_OK):
                continue
            try:
                base = Path(tempfile.mkdtemp(prefix="doc-search-stage.", dir=parent))
            except OSError:
                continue
            link = base / "example"
            try:
                os.symlink(self.example, link)
            except OSError:
                shutil.rmtree(base, ignore_errors=True)
                continue
            self.stage_root = base
            self.exec_example = link
            return
        raise DriverError(
            "setup.staging",
            "checkout is under /tmp and no writable non-/tmp staging directory is available",
        )

    # -- assertion/report helpers ----------------------------------------

    def pass_check(self, name: str, detail: str = "") -> None:
        self.checks.append({"name": name, "ok": True, "detail": detail})

    def skip(self, name: str, reason: str, detail: str = "") -> None:
        self.skips.append({"name": name, "status": "skipped", "reason": reason, "detail": detail})

    def require(self, name: str, condition: bool, message: str) -> None:
        if not condition:
            raise DriverError(name, message)

    def expect(self, name: str, actual: Any, expected: Any, what: str) -> None:
        if actual != expected:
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
                cwd=str(cwd or self.root),
                env=self.env,
                capture_output=True,
                text=True,
                timeout=timeout,
            )
        except subprocess.TimeoutExpired as exc:
            raise DriverError("cli.timeout", f"command timed out after {timeout}s: {' '.join(argv)}") from exc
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
                f"command did not emit JSON: {' '.join(args)}\nstdout: {proc.stdout[-2000:]}",
            ) from exc

    def python_proc(self, script: Path, *args: Any, timeout: float = DEFAULT_TIMEOUT) -> subprocess.CompletedProcess[str]:
        try:
            return subprocess.run(
                [sys.executable, str(script), *[str(a) for a in args]],
                cwd=str(self.root),
                env=self.env,
                capture_output=True,
                text=True,
                timeout=timeout,
            )
        except subprocess.TimeoutExpired as exc:
            raise DriverError("python.timeout", f"python script timed out after {timeout}s: {script}") from exc

    def run_python(self, script: Path, *args: Any, timeout: float = DEFAULT_TIMEOUT) -> subprocess.CompletedProcess[str]:
        proc = self.python_proc(script, *args, timeout=timeout)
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
            "-state", str(state),
            "-port", str(port),
            "-bind", "127.0.0.1",
            "-no-mdns",
            "-name", f"doc-search-{os.getpid()}",
            "-runner", "process",
            "-job-retention", "0",
            "-job-view-retention", "0",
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
            f"daemon did not become ready at {self.addr}; last output: {last[-500:]}; log: {self.daemon_log_tail()}",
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

    # -- projects ---------------------------------------------------------

    def base_env(self) -> dict[str, str]:
        return {
            "PYTHONDONTWRITEBYTECODE": "1",
            "PYTHONHASHSEED": "0",
            "TZ": "UTC",
            "LC_ALL": "C.UTF-8",
            "LANG": "C.UTF-8",
        }

    def quality_block(self, required_paths: list[str], check_name: str, check_cmd: list[str]) -> dict[str, Any]:
        return {
            "minFiles": 1,
            "minDatums": 1,
            "maxFailureRatio": 0,
            "requiredPaths": required_paths,
            "checks": [{"name": check_name, "command": check_cmd, "timeout": "1m"}],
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
        quarantine_repo = {
            "name": "quarantine",
            "description": "Failed quality-gate outputs retained as evidence.",
        }
        def stage_project(
            *,
            name: str,
            description: str,
            repos: list[dict[str, str]],
            input_name: str,
            input_repo: str,
            input_glob: str,
            pipeline_name: str,
            pipeline_description: str,
            cmd: list[str],
            env: dict[str, str],
            quality: dict[str, Any],
            datum_timeout: str,
            job_timeout: str,
            project_resources: list[dict[str, Any]] | None = None,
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
            if project_resources:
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
                "images": [{"name": "doc-tools", "image": "python:3.12-slim"}],
                "inputs": [
                    {
                        "name": input_name,
                        "repo": input_repo,
                        "branch": "master",
                        "glob": input_glob,
                    }
                ],
                "pipelines": [pipeline],
            }
            if project_resources:
                project["resources"] = project_resources
            return project

        projects: dict[str, dict[str, Any]] = {}
        projects["extract"] = stage_project(
            name="doc-search-extract",
            description="Local end-to-end example: real Markdown/text extraction.",
            repos=[
                {"name": "documents-source", "description": "Ingested local corpus snapshots."},
                quarantine_repo,
            ],
            input_name="documents",
            input_repo="documents-source",
            input_glob="/docs/*",
            pipeline_name="extract",
            pipeline_description="Real UTF-8 Markdown/text extraction with stable failure reasons.",
            cmd=["python3", str(scripts / "extract.py")],
            env=self.base_env(),
            quality=self.quality_block(
                ["docs/*/extract.json", "docs/*/extract.summary.json"],
                "extract-contract",
                ["python3", str(scripts / "check_extract.py"), "--root", "."],
            ),
            datum_timeout="1m",
            job_timeout="5m",
        )
        chunk_env = {
            **self.base_env(),
            "CHUNKER_VERSION": "chunker-v1",
            "CHUNK_TOKENS": "60",
            "CHUNK_OVERLAP": "15",
            "CHUNK_MIN_TOKENS": "12",
        }
        projects["chunk"] = stage_project(
            name="doc-search-chunk",
            description="Local end-to-end example: deterministic overlapping chunking.",
            repos=[
                {"name": "extract", "description": "Upstream extraction stage outputs."},
                quarantine_repo,
            ],
            input_name="extracted",
            input_repo="extract",
            input_glob="/docs/*",
            pipeline_name="chunk",
            pipeline_description="Deterministic overlapping word-token chunking (60/15).",
            cmd=["python3", str(scripts / "chunk.py")],
            env=chunk_env,
            quality=self.quality_block(
                ["docs/*/chunks.jsonl", "docs/*/chunks.manifest.json"],
                "chunk-contract",
                ["python3", str(scripts / "check_chunk.py"), "--root", "."],
            ),
            datum_timeout="1m",
            job_timeout="5m",
        )
        projects["index"] = stage_project(
            name="doc-search-index",
            description="Local end-to-end example: content-addressed lexical search index.",
            repos=[
                {"name": "chunk", "description": "Upstream chunk stage outputs."},
                quarantine_repo,
            ],
            input_name="chunks",
            input_repo="chunk",
            input_glob="/docs",
            pipeline_name="index",
            pipeline_description="Deterministic TF-IDF cosine lexical index over the whole corpus.",
            cmd=["python3", str(scripts / "build_index.py")],
            env=self.base_env(),
            quality=self.quality_block(
                [
                    "index/manifest.json",
                    "index/documents.jsonl",
                    "index/postings.jsonl",
                    "index/schema.json",
                ],
                "index-contract",
                ["python3", str(scripts / "check_index.py"), "--root", "."],
            ),
            datum_timeout="1m",
            job_timeout="5m",
        )
        gpu_resources = [
            {
                "name": "gpu-index",
                "requests": {"cpu": 2, "memory": "2G", "disk": "2G", "gpu": 1},
                "limits": {"cpu": 4, "memory": "4G"},
            }
        ]
        projects["index-gpu"] = stage_project(
            name="doc-search-index",
            description=(
                "Optional GPU placement declaration to verify clean unplaceable "
                "skip reporting; lexical indexing is CPU-only and has no fallback."
            ),
            repos=[
                {"name": "chunk", "description": "Upstream chunk stage outputs."},
                quarantine_repo,
            ],
            input_name="chunks",
            input_repo="chunk",
            input_glob="/docs",
            pipeline_name="index",
            pipeline_description="Optional GPU-placed index declaration (unplaceable without GPU worker).",
            cmd=["python3", str(scripts / "build_index.py")],
            env=self.base_env(),
            quality=self.quality_block(
                [
                    "index/manifest.json",
                    "index/documents.jsonl",
                    "index/postings.jsonl",
                    "index/schema.json",
                ],
                "index-contract",
                ["python3", str(scripts / "check_index.py"), "--root", "."],
            ),
            datum_timeout="1m",
            job_timeout="5m",
            project_resources=gpu_resources,
            placement="gpu",
            resource_name="gpu-index",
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
            "extract": "doc-search-extract",
            "chunk": "doc-search-chunk",
            "index": "doc-search-index",
            "index-gpu": "doc-search-index",
        }
        for key, path in paths.items():
            report = self.cli_json("validate", str(path), "--json", addr=False)
            if not report.get("valid"):
                raise DriverError(f"projects.validate.{key}", f"generated project {path.name} failed validation: {report!r}")
            self.expect(f"projects.validate.{key}", report.get("project"), expected_names[key], "project name")
            self.expect(f"projects.validate.{key}", (report.get("summary") or {}).get("pipelines"), 1, "pipeline count")
            self.pass_check(f"projects.validate.{key}", "valid")
        return paths

    def apply_project(self, key: str, path: Path) -> dict[str, Any]:
        proc = self.cli("apply", str(path), "--json")
        try:
            result = json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            raise DriverError(f"projects.apply.{key}", f"apply did not emit JSON: {proc.stdout[-1000:]}") from exc
        self.require(f"projects.apply.{key}", bool(result.get("project")), f"apply result has no project: {result!r}")
        self.pass_check(f"projects.apply.{key}", f"project={result.get('project')}")
        return result

    # -- daemon job helpers ----------------------------------------------

    def jobs(self, pipeline: str) -> list[dict[str, Any]]:
        return self.cli_json("job", "list", pipeline, "--json")

    def find_new_job(self, pipeline: str, check_name: str, timeout: float = 30.0) -> dict[str, Any]:
        known = self.known_jobs[pipeline]
        deadline = time.monotonic() + timeout
        while True:
            jobs = self.jobs(pipeline)
            new_jobs = [j for j in jobs if j.get("id") not in known]
            terminal = [j for j in new_jobs if j.get("state") in ("success", "failure", "failed", "killed")]
            if terminal:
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
            self.require(check_name, name in checks, f"qualityReport missing check {name!r}; have {sorted(checks)}")
            self.expect(check_name + f".{name}", checks[name].get("status"), "passed", f"check {name} status")
            self.expect(check_name + f".{name}", checks[name].get("passed"), True, f"check {name} passed")
        for name, chk in checks.items():
            self.expect(check_name + f".{name}", chk.get("passed"), True, f"check {name} passed")

    def branch_head(self, repo: str, branch: str) -> str | None:
        branches = self.cli_json("branch", "list", repo, "--json")
        for item in branches or []:
            if item.get("branch") == branch:
                return item.get("head")
        return None

    def require_branch_head(self, repo: str, branch: str, check_name: str) -> str:
        head = self.branch_head(repo, branch)
        self.require(check_name, bool(head), f"branch {repo}@{branch} does not exist or has no head")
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

    # -- phase 1: offline corpus and local deterministic pipeline ---------

    def verify_corpus(self) -> None:
        manifest = self.corpus / "SHA256SUMS"
        self.require("corpus.checksums", manifest.is_file(), f"missing {manifest}")
        try:
            checked = verify_sha256sums(self.corpus, manifest)
        except (OSError, ValueError) as exc:
            raise DriverError("corpus.checksums", str(exc)) from exc
        self.expect("corpus.checksums", checked, len(self.outcomes["snapshot"]["documents"]), "pinned corpus file count")
        self.pass_check("corpus.checksums", f"{checked} pinned corpus file(s) verified")

    def run_local_pipeline(self) -> dict[str, Path]:
        raw = self.work / "raw"
        report = json.loads(
            self.run_python(self.scripts / "ingest.py", "--corpus", self.corpus, "--out", raw, "--json").stdout
        )
        expected_snapshot = self.outcomes["snapshot"]
        self.expect("snapshot.ingest", report.get("treeSha256"), expected_snapshot["treeSha256"], "snapshot tree digest")
        docs = sorted(item.get("documentId") for item in report.get("documents") or [])
        self.expect("snapshot.ingest", docs, expected_snapshot["documents"], "snapshot document set")
        self.digests["snapshot"] = report.get("treeSha256")
        self.pass_check("snapshot.ingest", f"tree={report.get('treeSha256')}")

        roots: dict[str, Path] = {}
        for run in ("1", "2"):
            out = self.work / f"local-{run}"
            self.run_python(self.scripts / "extract.py", "--input", raw, "--out", out / "extract")
            self.run_python(self.scripts / "check_extract.py", "--root", out / "extract")
            self.run_python(self.scripts / "chunk.py", "--input", out / "extract", "--out", out / "chunk")
            self.run_python(
                self.scripts / "check_chunk.py", "--root", out / "chunk", "--input", out / "extract"
            )
            self.run_python(self.scripts / "build_index.py", "--input", out / "chunk", "--out", out / "index")
            self.run_python(self.scripts / "check_index.py", "--root", out / "index")
            for stage in ("extract", "chunk", "index"):
                digest = tree_digest(out / stage)
                self.expect(f"local.{run}.{stage}", digest, self.outcomes["stages"][stage], f"local {stage} tree digest")
                self.digests["localRepeat"].setdefault(stage, {})[run] = digest
                roots.setdefault(stage, out / stage)
        for stage in ("extract", "chunk", "index"):
            self.expect(
                f"local.deterministic.{stage}",
                self.digests["localRepeat"][stage]["1"],
                self.digests["localRepeat"][stage]["2"],
                f"{stage} byte-identical across two local runs",
            )
            self.digests["stages"][stage] = self.digests["localRepeat"][stage]["1"]
        self.pass_check(
            "local.pipeline",
            "extract/chunk/index deterministic, byte-identical across two runs, and match expected digests",
        )

        titles: dict[str, Any] = {}
        for doc_dir in sorted((roots["extract"] / "docs").iterdir()):
            if doc_dir.is_dir():
                record = json.loads((doc_dir / "extract.json").read_text(encoding="utf-8"))
                titles[doc_dir.name] = record.get("title")
        self.expect("local.titles", titles, expected_snapshot["titles"], "extracted document titles")
        self.pass_check("local.titles", "titles match expected values")
        return roots

    # -- phase 2: failure paths -------------------------------------------

    def failure_checks(self) -> None:
        raw = self.work / "bad-raw"
        docs = raw / "docs"

        def add_doc(doc_id: str, data: bytes, ext: str = "md") -> None:
            doc_dir = docs / doc_id
            doc_dir.mkdir(parents=True, exist_ok=True)
            (doc_dir / f"source.{ext}").write_bytes(data)
            meta = {
                "schemaVersion": 1,
                "documentId": doc_id,
                "sourcePath": f"docs/{doc_id}/source.{ext}",
                "sourceSha256": sha256_hex(data),
                "bytes": len(data),
                "mediaType": "text/markdown" if ext == "md" else "text/plain",
            }
            (doc_dir / "source.json").write_text(json.dumps(meta, sort_keys=True), encoding="utf-8")

        add_doc("good", b"# Good\n\nHello world.\n")
        add_doc("bad-utf8", b"\xff\xfeabc", "txt")
        add_doc("empty-doc", b"   \n\n")
        bad_out = self.work / "bad-extract"
        proc = self.python_proc(self.scripts / "extract.py", "--input", raw, "--out", bad_out)
        self.expect("failure.extract", proc.returncode, 2, "extract exit code")
        for needle in (
            "ERROR reason=invalid_utf8 document=bad-utf8",
            "ERROR reason=empty_document document=empty-doc",
        ):
            self.require("failure.extract", needle in proc.stderr, f"stderr missing {needle!r}: {proc.stderr!r}")
        out_docs = sorted(p.name for p in (bad_out / "docs").iterdir() if p.is_dir())
        self.expect("failure.extract", out_docs, ["good"], "only valid documents produce partial output")
        self.pass_check("failure.extract", "invalid UTF-8 and empty inputs fail closed with named reasons")

        bad_chunks = self.work / "bad-chunks"
        for doc_id in ("a", "b"):
            doc_dir = bad_chunks / "docs" / doc_id
            doc_dir.mkdir(parents=True, exist_ok=True)
            record = {
                "schemaVersion": 1,
                "chunkId": "same-chunk-id",
                "documentId": doc_id,
                "ordinal": 0,
                "text": "hello",
                "contentSha256": sha256_hex(b"hello"),
                "tokenCount": 1,
            }
            chunks_bytes = (json.dumps(record, sort_keys=True, separators=(",", ":")) + "\n").encode("utf-8")
            (doc_dir / "chunks.jsonl").write_bytes(chunks_bytes)
            manifest = {
                "schemaVersion": 1,
                "documentId": doc_id,
                "sourcePath": f"docs/{doc_id}/source.md",
                "title": "T",
                "chunkCount": 1,
                "chunksSha256": sha256_hex(chunks_bytes),
            }
            (doc_dir / "chunks.manifest.json").write_text(json.dumps(manifest), encoding="utf-8")
        bad_index_out = self.work / "bad-index"
        proc = self.python_proc(
            self.scripts / "build_index.py", "--input", bad_chunks, "--out", bad_index_out
        )
        self.expect("failure.index", proc.returncode, 2, "index builder exit code")
        self.require(
            "failure.index", "ERROR reason=duplicate_chunk_id" in proc.stderr, f"stderr: {proc.stderr!r}"
        )
        self.require("failure.index", not (bad_index_out / "index").exists(), "duplicate chunk produced partial index")
        self.pass_check("failure.index", "duplicate chunk IDs fail closed with no partial index")

        tampered = self.work / "tampered-index"
        shutil.copytree(self.work / "local-1" / "index", tampered)
        documents_path = tampered / "index" / "documents.jsonl"
        first_line = documents_path.read_text(encoding="utf-8").splitlines()[0]
        record = json.loads(first_line)
        record["text"] = record["text"] + " tampered"
        lines = [json.dumps(record, sort_keys=True, separators=(",", ":"))] + documents_path.read_text(
            encoding="utf-8"
        ).splitlines()[1:]
        documents_path.write_text("\n".join(lines) + "\n", encoding="utf-8")
        proc = self.python_proc(self.scripts / "check_index.py", "--root", tampered)
        self.expect("failure.checkIndex", proc.returncode, 1, "tampered index check exit code")
        self.require(
            "failure.checkIndex", "index-contract:" in proc.stderr, f"stderr missing contract error: {proc.stderr!r}"
        )
        self.pass_check("failure.checkIndex", "tampered index content is rejected by index-contract")

    # -- phase 3: daemon stages -------------------------------------------

    def verify_fetched_stage(self, stage: str, ref: str, tag: str, check_name: str) -> tuple[Path, str]:
        tree = self.fetch(ref, tag)
        digest = tree_digest(tree)
        self.expect(check_name, digest, self.outcomes["stages"][stage], f"{stage} fetched tree digest")
        self.expect(
            check_name,
            digest,
            tree_digest(self.work / "local-1" / stage),
            f"{stage} daemon tree matches local deterministic tree",
        )
        self.pass_check(check_name, f"commit_tree={digest}")
        return tree, digest

    def run_daemon_stages(self, projects: dict[str, Path]) -> Path:
        self.start_daemon()
        for key in ("extract", "chunk", "index"):
            self.apply_project(key, projects[key])
        raw = self.work / "raw"
        proc = self.cli(
            "watch",
            "--once",
            "--delete",
            "--state", str(self.work / "watch.json"),
            str(raw),
            "documents-source@master",
            timeout=120,
        )
        match = re.search(r"^published ([0-9a-f]{16})\b", proc.stdout, re.MULTILINE)
        self.require("snapshot.publish", bool(match), f"watch did not publish: {proc.stdout.strip()!r}")
        assert match is not None
        published = match.group(1)
        tree = self.fetch("documents-source@master", "documents-source")
        self.expect("snapshot.publish", tree_digest(tree), self.outcomes["snapshot"]["treeSha256"], "published snapshot tree digest")
        self.expect("snapshot.publish", self.document_ids(tree), self.outcomes["snapshot"]["documents"], "published document set")
        self.pass_check("snapshot.publish", f"commit={published} tree={self.outcomes['snapshot']['treeSha256']}")

        stage_specs = [
            ("extract", "documents-source@master", 4, "extract-contract"),
            ("chunk", "extract@master", 4, "chunk-contract"),
            ("index", "chunk@master", 1, "index-contract"),
        ]
        fetched_index = None
        for stage, upstream_ref, expected_processed, contract in stage_specs:
            self.cli("flush", "commit", upstream_ref, "--timeout", "5m", timeout=330)
            check = f"job.{stage}"
            job = self.find_new_job(stage, check)
            self.expect(check, job.get("state"), "success", f"{stage} job state")
            job = self.inspect_job(job["id"], check)
            self.expect(check, job.get("state"), "success", f"{stage} inspected state")
            self.expect(check, job.get("processed"), expected_processed, f"{stage} processed datums")
            self.expect(check, job.get("failed") or 0, 0, f"{stage} failed datums")
            self.check_quality_report(job, f"quality.{stage}", [contract])
            candidate = self.require_branch_head(stage, "candidate", f"candidate.{stage}")
            self.expect(f"candidate.{stage}", candidate, job.get("outputCommit"), f"{stage} candidate == job outputCommit")
            tree, _digest = self.verify_fetched_stage(stage, f"{stage}@candidate", f"stage-{stage}", f"stage.{stage}")
            if stage == "index":
                fetched_index = tree
            proc = self.cli("branch", "create", stage, "master", candidate)
            self.require(
                f"branch.{stage}",
                f"created branch {stage}@master" in proc.stdout,
                f"branch create output unexpected: {proc.stdout.strip()!r}",
            )
            self.expect(f"branch.{stage}", self.branch_head(stage, "master"), candidate, f"{stage}@master head")
            self.commits[stage] = candidate
            self.pass_check(
                f"stage.{stage}",
                f"job={job['id']} processed={expected_processed} candidate={candidate}",
            )
        assert fetched_index is not None
        manifest = json.loads((fetched_index / "index" / "manifest.json").read_text(encoding="utf-8"))
        expected_index = self.outcomes["index"]
        for field in ("indexFormat", "documentCount", "chunkCount", "termCount", "indexDigest", "indexCommit"):
            self.expect("index.manifest", manifest.get(field), expected_index[field], f"index manifest {field}")
        self.index_result = {
            "indexFormat": manifest["indexFormat"],
            "documentCount": manifest["documentCount"],
            "chunkCount": manifest["chunkCount"],
            "termCount": manifest["termCount"],
            "indexDigest": manifest["indexDigest"],
            "indexCommit": manifest["indexCommit"],
        }
        self.pass_check("index.manifest", f"commit={manifest['indexCommit']} terms={manifest['termCount']}")
        return fetched_index

    # -- phase 4: live search API -----------------------------------------

    def http_get(self, base: str, path: str, method: str = "GET") -> tuple[int, Any, bytes]:
        request = urllib.request.Request(base + path, method=method)
        try:
            with urllib.request.urlopen(request, timeout=5) as response:
                raw = response.read()
                try:
                    body = json.loads(raw.decode("utf-8")) if raw else None
                except (UnicodeDecodeError, json.JSONDecodeError):
                    body = raw.decode("utf-8", "replace")
                return response.status, body, raw
        except urllib.error.HTTPError as exc:
            raw = exc.read()
            try:
                body = json.loads(raw.decode("utf-8")) if raw else None
            except (UnicodeDecodeError, json.JSONDecodeError):
                body = raw.decode("utf-8", "replace")
            return exc.code, body, raw

    @staticmethod
    def wait_for(desc: str, predicate, timeout: float = 15.0) -> None:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            try:
                if predicate():
                    return
            except Exception:
                pass
            time.sleep(0.03)
        raise DriverError("search.wait", f"timed out waiting for {desc}")

    def stop_search_api(self) -> None:
        proc = self.search_proc
        if proc is not None:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    try:
                        proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        pass
            self.search_proc = None
        if self.search_log is not None:
            try:
                self.search_log.close()
            except OSError:
                pass
            self.search_log = None

    def search_api_checks(self, fetched_index: Path) -> None:
        root = self.work / "search-root"
        if root.exists():
            shutil.rmtree(root)
        root.mkdir(parents=True, exist_ok=True)
        shutil.copytree(fetched_index / "index", root / "index")
        port = self.free_port()
        base = f"http://127.0.0.1:{port}"
        log_path = self.work / "search-api.log"
        self.search_log = open(log_path, "wb")
        argv = [
            sys.executable,
            str(self.scripts / "search_api.py"),
            "--index-dir", str(root),
            "--host", "127.0.0.1",
            "--port", str(port),
            "--reload-interval-ms", "30",
        ]
        self.search_proc = subprocess.Popen(
            argv,
            cwd=str(self.root),
            env=self.env,
            stdout=self.search_log,
            stderr=subprocess.STDOUT,
        )
        golden = self.outcomes["search"]
        expected_index = self.outcomes["index"]
        tolerance = float(golden["scoreTolerance"])
        reload_info: dict[str, Any] = {}
        try:
            def health_ok() -> bool:
                code, body, _ = self.http_get(base, "/healthz")
                return code == 200 and isinstance(body, dict) and body.get("status") == "ok"

            self.wait_for("healthz ok", health_ok)
            self.pass_check("search.health", "healthz ok")

            code, status, _ = self.http_get(base, "/v1/status")
            self.expect("search.status", code, 200, "status code")
            self.expect("search.status", status.get("state"), "ready", "status state")
            self.expect("search.status", status.get("indexCommit"), expected_index["indexCommit"], "status indexCommit")
            self.expect("search.status", status.get("documentCount"), expected_index["documentCount"], "status documentCount")
            self.expect("search.status", status.get("chunkCount"), expected_index["chunkCount"], "status chunkCount")
            self.expect("search.status", status.get("termCount"), expected_index["termCount"], "status termCount")
            self.pass_check("search.status", f"ready commit={status.get('indexCommit')}")

            code, manifest, _ = self.http_get(base, "/v1/index/manifest")
            self.expect("search.manifest", code, 200, "manifest code")
            self.expect("search.manifest", manifest.get("indexCommit"), expected_index["indexCommit"], "manifest indexCommit")
            self.expect("search.manifest", manifest.get("indexFormat"), expected_index["indexFormat"], "manifest format")
            self.pass_check("search.manifest", "manifest matches expected index identity")

            query_results: dict[str, Any] = {}
            for item in golden["queries"]:
                query = item["query"]
                params = urllib.parse.urlencode({"q": query, "k": golden["k"]})
                code, body, _ = self.http_get(base, "/v1/search?" + params)
                self.expect(f"search.query.{query}", code, 200, "search status code")
                self.expect(f"search.query.{query}", body.get("schemaVersion"), 1, "response schemaVersion")
                self.expect(f"search.query.{query}", body.get("indexCommit"), expected_index["indexCommit"], "response indexCommit")
                self.expect(f"search.query.{query}", body.get("totalMatches"), item["totalMatches"], "totalMatches")
                results = body.get("results") or []
                self.require(f"search.query.{query}", results, "search returned no results")
                scores = [r.get("score") for r in results]
                self.expect(f"search.query.{query}", scores, sorted(scores, reverse=True), "results sorted by score descending")
                for result in results:
                    self.require(
                        f"search.query.{query}",
                        result.get("documentId") in self.outcomes["snapshot"]["documents"],
                        f"unexpected result document: {result!r}",
                    )
                    self.require(
                        f"search.query.{query}",
                        isinstance(result.get("textPreview"), str) and 0 < len(result["textPreview"]) <= 256,
                        f"bad preview: {result!r}",
                    )
                    self.require(
                        f"search.query.{query}",
                        isinstance(result.get("sourcePath"), str) and result["sourcePath"].startswith("docs/"),
                        f"bad sourcePath: {result!r}",
                    )
                top = results[0]
                self.expect(f"search.query.{query}", top.get("documentId"), item["topDocument"], "top document")
                self.expect(f"search.query.{query}", top.get("ordinal"), item["topOrdinal"], "top ordinal")
                self.require(
                    f"search.query.{query}",
                    abs(float(top.get("score", 0.0)) - float(item["topScore"])) <= tolerance,
                    f"top score {top.get('score')!r} != {item['topScore']!r}",
                )
                query_results[query] = top
                self.pass_check(
                    f"search.query.{query}",
                    f"top={top['documentId']}#{top['ordinal']} score={top['score']} matches={body['totalMatches']}",
                )

            # k limit is honored.
            top_query = golden["queries"][0]["query"]
            code, body, _ = self.http_get(base, "/v1/search?" + urllib.parse.urlencode({"q": top_query, "k": 1}))
            self.expect("search.kLimit", code, 200, "k=1 status code")
            self.expect("search.kLimit", len(body.get("results") or []), 1, "k=1 result count")
            self.pass_check("search.kLimit", "k=1 returns exactly one result")

            # minScore filters lower-scoring matches.
            min_q = golden["minScoreQuery"]
            params = urllib.parse.urlencode(
                {"q": min_q["query"], "minScore": min_q["minScore"], "k": 10}
            )
            code, body, _ = self.http_get(base, "/v1/search?" + params)
            self.expect("search.minScore", code, 200, "minScore status code")
            self.expect("search.minScore", body.get("totalMatches"), min_q["totalMatches"], "minScore totalMatches")
            results = body.get("results") or []
            self.expect("search.minScore", results[0].get("documentId"), min_q["topDocument"], "minScore top document")
            for result in results:
                self.require(
                    "search.minScore",
                    float(result["score"]) + 1e-9 >= float(min_q["minScore"]),
                    f"result below minScore: {result!r}",
                )
            self.pass_check(
                "search.minScore",
                f"minScore={min_q['minScore']} returns {len(results)} result(s) all above threshold",
            )

            # Stopword-only query is valid and returns no matches without a fake fallback.
            code, body, _ = self.http_get(
                base, "/v1/search?" + urllib.parse.urlencode({"q": golden["stopwordQuery"]})
            )
            self.expect("search.stopwords", code, 200, "stopword query status code")
            self.expect("search.stopwords", body.get("results"), [], "stopword-only results")
            self.expect("search.stopwords", body.get("totalMatches"), 0, "stopword totalMatches")
            self.pass_check("search.stopwords", "stopword-only query returns no results")

            # Document route and unknown document.
            doc_id = golden["queries"][0]["topDocument"]
            code, document, _ = self.http_get(base, "/v1/documents/" + urllib.parse.quote(doc_id))
            self.expect("search.document", code, 200, "document route status code")
            self.expect("search.document", document.get("documentId"), doc_id, "document id")
            self.expect("search.document", document.get("title"), self.outcomes["snapshot"]["titles"][doc_id], "document title")
            self.require("search.document", document.get("chunks"), "document has no chunks")
            self.expect(
                "search.document",
                document.get("chunkCount"),
                len(document.get("chunks") or []),
                "document chunkCount",
            )
            code, error, _ = self.http_get(base, "/v1/documents/unknown-document")
            self.expect("search.unknownDocument", code, 404, "unknown document status code")
            self.expect("search.unknownDocument", error.get("code"), "document_not_found", "unknown document code")
            self.pass_check("search.document", f"{doc_id} chunks={document['chunkCount']}")

            # Invalid query paths.
            bad_queries = [
                "",
                "q=",
                "q=" + ("x" * 1025),
                "q=hello&k=0",
                "q=hello&k=51",
                "q=hello&k=abc",
                "q=hello&minScore=-1",
                "q=hello&minScore=2",
                "q=hello&minScore=nan",
            ]
            for params_text in bad_queries:
                code, error, _ = self.http_get(
                    base, "/v1/search" + (("?" + params_text) if params_text else "")
                )
                self.expect(
                    f"search.invalid.{params_text[:24]}",
                    (code, (error or {}).get("code"), (error or {}).get("schemaVersion")),
                    (400, "invalid_query", 1),
                    f"invalid query {params_text!r}",
                )
            code, error, _ = self.http_get(base, "/v1/nope")
            self.expect("search.notFound", (code, error.get("code")), (404, "not_found"), "unknown route")
            code, error, _ = self.http_get(base, "/v1/search?q=hello", method="POST")
            self.expect("search.method", (code, error.get("code")), (405, "method_not_allowed"), "POST rejection")
            self.pass_check("search.invalid", f"{len(bad_queries)} invalid queries rejected plus 404/405 paths")

            # Metrics must not leak query or document content.
            code, metrics, _ = self.http_get(base, "/metrics")
            self.expect("search.metrics", code, 200, "metrics status code")
            self.expect("search.metrics", metrics.get("schemaVersion"), 1, "metrics schemaVersion")
            self.expect("search.metrics", metrics.get("index", {}).get("loaded"), True, "metrics index.loaded")
            metrics_text = json.dumps(metrics, sort_keys=True)
            self.require(
                "search.metrics",
                golden["queries"][0]["query"] not in metrics_text,
                "metrics leaked query text",
            )
            self.require(
                "search.metrics",
                "Deployment Checklist" not in metrics_text,
                "metrics leaked document content",
            )
            self.require("search.metrics", metrics.get("errors", {}).get("total", 0) >= len(bad_queries), "metrics error count")
            self.pass_check("search.metrics", f"requests={metrics['requests']['total']} errors={metrics['errors']['total']}")

            # Atomic bad-index rejection keeps serving the previous valid index; restoring recovers.
            index_dir = root / "index"
            manifest_path = index_dir / "manifest.json"
            original_manifest = manifest_path.read_bytes()
            tmp = index_dir / "manifest.json.tmp"
            tmp.write_text('{"schemaVersion": 1}\n', encoding="utf-8")
            os.replace(tmp, manifest_path)

            def health_degraded() -> bool:
                code, body, _ = self.http_get(base, "/healthz")
                return code == 503 and isinstance(body, dict) and body.get("status") == "degraded" and body.get("code") == "index_invalid"

            self.wait_for("healthz degraded on bad index", health_degraded)
            code, degraded_status, _ = self.http_get(base, "/v1/status")
            self.expect("search.reload", code, 200, "degraded status code")
            self.expect("search.reload", degraded_status.get("state"), "degraded", "degraded state")
            self.expect("search.reload", degraded_status.get("code"), "index_invalid", "degraded code")
            self.expect(
                "search.reload",
                degraded_status.get("indexCommit"),
                expected_index["indexCommit"],
                "degraded status keeps last valid index commit",
            )
            code, body, _ = self.http_get(
                base, "/v1/search?" + urllib.parse.urlencode({"q": top_query, "k": 1})
            )
            self.expect("search.reload", code, 200, "search while degraded still serves last valid index")
            self.expect("search.reload", body["results"][0]["documentId"], golden["queries"][0]["topDocument"], "last valid result")
            reload_info["servedWhileDegraded"] = True

            tmp.write_bytes(original_manifest)
            os.replace(tmp, manifest_path)
            self.wait_for("healthz ok after restore", health_ok)
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline:
                code, recovered, _ = self.http_get(base, "/v1/status")
                if code == 200 and recovered.get("state") == "ready":
                    break
                time.sleep(0.03)
            code, recovered, _ = self.http_get(base, "/v1/status")
            self.expect("search.reload", (code, recovered.get("state")), (200, "ready"), "recovered status")
            reload_info["recovered"] = True
            self.pass_check("search.reload", "bad index rejected atomically, last valid index served, valid restore recovered")
        finally:
            self.stop_search_api()
        self.search_result = {
            "queries": sorted(query_results),
            "minScore": min_q["minScore"],
            "reload": reload_info,
        }

    # -- phase 5: optional GPU placement ----------------------------------

    def gpu_placement_check(self, gpu_project: Path) -> None:
        pre_jobs = {j["id"] for j in self.jobs("index")}
        pre_candidate = self.branch_head("index", "candidate")
        apply_result = self.apply_project("index-gpu", gpu_project)
        updated = {p.get("name"): p for p in apply_result.get("updatedPipelines") or []}
        self.require(
            "gpu.apply",
            "index" in updated,
            f"GPU project apply did not update pipeline index; result={apply_result!r}",
        )
        self.require(
            "gpu.apply",
            int(updated["index"].get("version") or 0) >= 2,
            f"index pipeline version did not advance: {updated['index']!r}",
        )
        deadline = time.monotonic() + 30.0
        explain: dict[str, Any] = {}
        while time.monotonic() < deadline:
            explain = self.cli_json("explain", "pipeline", "index", "--json")
            placement = explain.get("placement") or {}
            reason = str(explain.get("reason", ""))
            if placement.get("label") == "gpu" and "gpu" in reason.lower() and "no execution host" in reason.lower():
                break
            time.sleep(0.1)
        placement = explain.get("placement") or {}
        self.expect("gpu.placement", placement.get("label"), "gpu", "placement label")
        self.expect("gpu.placement", placement.get("gpuRequest"), 1, "placement gpuRequest")
        self.expect("gpu.placement", explain.get("eligibleWorkers") or [], [], "eligible workers without GPU worker")
        self.expect("gpu.placement", explain.get("availableWorkers") or [], [], "available workers without GPU worker")
        reason = str(explain.get("reason", ""))
        self.require(
            "gpu.placement",
            "gpu" in reason.lower() and "no execution host" in reason.lower(),
            f"unexpected unplaceable reason: {reason!r}",
        )
        time.sleep(0.3)
        new_jobs = [j for j in self.jobs("index") if j.get("id") not in pre_jobs]
        for item in new_jobs:
            self.expect("gpu.noExecution", item.get("state") == "success", False, f"index job unexpectedly executed: {item!r}")
        self.expect("gpu.noExecution", self.branch_head("index", "candidate"), pre_candidate, "index@candidate unchanged after GPU update")
        self.gpu_result = {
            "placementLabel": placement.get("label"),
            "gpuRequest": placement.get("gpuRequest"),
            "reason": reason,
            "cpuFallbackExecuted": False,
        }
        self.skip("hardware.gpu", "no_gpu_worker", reason)
        self.pass_check("gpu.placement", reason)

    # -- orchestration ----------------------------------------------------

    def execute(self) -> None:
        self.prepare_staging()
        self.skip(
            "network.external",
            "offline_by_design",
            "all services bind ephemeral 127.0.0.1 ports; no outbound network, external OCR/model, or cloud service is required or used",
        )
        self.verify_corpus()
        self.run_local_pipeline()
        self.failure_checks()
        projects = self.write_projects()
        fetched_index = self.run_daemon_stages(projects)
        self.search_api_checks(fetched_index)
        self.gpu_placement_check(projects["index-gpu"])
        self.require("network.loopback", self.addr.startswith("127.0.0.1:"), f"daemon not loopback: {self.addr}")
        self.pass_check("network.loopback", self.addr)

    def summary(self, ok: bool) -> dict[str, Any]:
        data: dict[str, Any] = {
            "schemaVersion": SCHEMA_VERSION,
            "example": "document-processing-search",
            "ok": ok,
            "checks": self.checks,
            "skips": self.skips,
            "digests": self.digests,
            "index": self.index_result,
            "search": self.search_result,
            "gpu": self.gpu_result,
            "commits": self.commits,
        }
        if self.error is not None:
            data["error"] = {"check": self.error.check, "message": self.error.message}
        if self.args.keep_work:
            data["workDir"] = str(self.work)
            if self.stage_root is not None:
                data["stagingDir"] = str(self.stage_root)
        return data

    def cleanup(self) -> None:
        self.stop_search_api()
        self.stop_daemon()
        if not self.args.keep_work:
            shutil.rmtree(self.work, ignore_errors=True)
            if self.stage_root is not None:
                shutil.rmtree(self.stage_root, ignore_errors=True)
        if self.example.is_dir():
            for cache in self.example.rglob("__pycache__"):
                shutil.rmtree(cache, ignore_errors=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="run the opt-in document-processing-search example end-to-end")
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
    except Exception as exc:
        driver.error = DriverError("driver", f"{exc.__class__.__name__}: {exc}")
    finally:
        driver.cleanup()
    summary = driver.summary(ok)
    if args.json:
        print(json.dumps(summary, indent=2, sort_keys=True))
    else:
        for check in driver.checks:
            detail = f": {check['detail']}" if check.get("detail") else ""
            print(f"document-processing-search: {check['name']}{detail}")
        for skip in driver.skips:
            print(f"document-processing-search: SKIP {skip['name']} ({skip['reason']}): {skip['detail']}")
        if ok:
            print("document-processing-search: OK")
    if not ok and driver.error is not None:
        print(f"document-processing-search: FAIL: {driver.error.check}: {driver.error.message}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
