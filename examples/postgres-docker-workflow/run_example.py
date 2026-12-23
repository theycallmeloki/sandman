#!/usr/bin/env python3
"""End-to-end PostgreSQL Docker workflow example driver and verifier.

Exercises a real PostgreSQL server in a disposable Docker container:

  1. opt-in Docker/image checks, clean skip reporting when unavailable;
  2. a disposable loopback PostgreSQL container on a random local port and
     an ephemeral least-privilege read-only reporter role;
  3. a disposable loopback process-backend daemon and temporary state;
  3. Phase 1: initial cursor ingestion (v1), curated dataset, quality gate,
     path-scoped contract check, and curated@master bootstrap, then a no-op
     rerun;
  4. Phase 2: real ALTER TABLE schema change (int4 -> int8) blocking ingestion with
     schema_changed, read-only investigation, explicit checkpoint reset, and
     fresh-baseline recovery that leaves the curated dataset unchanged;
  5. Phase 3: incremental update carrying a non-positive amount through
     transformation, rejected by the pipeline quality gate, quarantined as
     evidence, investigated read-only, recovered from repaired source data,
     and validated by quality and contract checks;
  6. Phase 4: reviewed promotion plan/apply with audit evidence onto
     curated@master.

Exit 0 only when every assertion passes (or the Docker/PostgreSQL
prerequisites are unavailable and skipping is allowed); otherwise exit
non-zero naming the failing check and the expected/actual digest or field.
--json emits one schema-versioned JSON summary on stdout.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import secrets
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
CONNECTOR_NAME = "orders-postgres"
PIPELINE_NAME = "curate"
RAW_REPO = "orders-raw"
QUARANTINE_REPO = "quarantine"
DEFAULT_DOCKER_IMAGE = "postgres:17-alpine"


class DriverError(Exception):
    """A failed assertion or command, carrying the check name."""

    def __init__(self, check: str, message: str) -> None:
        super().__init__(message)
        self.check = check
        self.message = message


class DriverUnavailable(DriverError):
    """Docker/PostgreSQL prerequisites are unavailable; opt-in skip allowed."""

    def __init__(self, check: str, message: str) -> None:
        super().__init__(check, message)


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
        self.example = self.local_root / "examples" / "postgres-docker-workflow"
        self.outcomes_path = (
            Path(args.outcomes).resolve()
            if args.outcomes
            else self.example / "expected" / "outcomes.json"
        )
        self.sandman = self._resolve_sandman(args.sandman)
        self.outcomes = json.loads(self.outcomes_path.read_text(encoding="utf-8"))
        self.env = self._clean_env()
        self.docker_image = args.docker_image
        self.work = Path(tempfile.mkdtemp(prefix="postgres-docker-example."))
        self.state_dir = self.work / "daemon-state"
        self.stage_root: Path | None = None
        self.exec_example = self.example
        self.checks: list[dict[str, Any]] = []
        self.digests: dict[str, Any] = {"raw": {}, "curated": {}}
        self.commits: dict[str, Any] = {}
        self.promotions: dict[str, Any] = {}
        self.contract_result: dict[str, Any] = {}
        self.quarantine_result: dict[str, Any] = {}
        self.schema_result: dict[str, Any] = {}
        self.docker_result: dict[str, Any] = {}
        self.daemon_proc: subprocess.Popen[bytes] | None = None
        self.daemon_log_path = self.work / "daemon.log"
        self.daemon_log = None
        self.addr = ""
        self.container_name = ""
        self.container_started = False
        self.pg_port = 0
        self.postgres_password = secrets.token_hex(24)
        self.reporter_password = secrets.token_hex(24)
        self.connector_work_path = self.work / "connectors" / "orders-postgres.yaml"
        self.known_jobs: dict[str, set[str]] = {PIPELINE_NAME: set()}
        self.error: DriverError | None = None
        self.skipped = False
        self.skip_reason = ""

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
            "postgres-docker-workflow: no executable sandman CLI found; "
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
        """Expose the example assets through a non-/tmp path when needed.

        The process backend rewrites container-style /tmp path arguments to
        the job temp directory, so a checkout under /tmp must be reachable
        through a stable non-/tmp symlink in generated project commands.
        """
        path = str(self.example)
        if not path.startswith("/tmp/"):
            self.exec_example = self.example
            return
        for parent in ("/dev/shm", str(Path.home()), "/var/tmp"):
            if not parent or parent.startswith("/tmp") or not os.path.isdir(parent):
                continue
            if not os.access(parent, os.W_OK):
                continue
            try:
                base = Path(tempfile.mkdtemp(prefix="postgres-docker-stage.", dir=parent))
            except OSError:
                continue
            link = base / "postgres-docker-workflow"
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
        input_text: str | None = None,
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
                input=input_text,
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

    def run_python(
        self,
        script: Path,
        *args: str,
        check: bool = True,
        timeout: float = DEFAULT_TIMEOUT,
        cwd: Path | None = None,
    ) -> subprocess.CompletedProcess[str]:
        try:
            proc = subprocess.run(
                [sys.executable, str(script), *[str(a) for a in args]],
                cwd=str(cwd or self.work),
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
        if check and proc.returncode != 0:
            raise DriverError(
                "python",
                f"python script failed with exit {proc.returncode}: {script}\n"
                f"stdout: {proc.stdout[-2000:]}\nstderr: {proc.stderr[-2000:]}",
            )
        return proc

    # -- daemon and Docker PostgreSQL lifecycle --------------------------

    @staticmethod
    def free_port() -> int:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.bind(("127.0.0.1", 0))
            return int(sock.getsockname()[1])

    def docker(
        self,
        *args: str,
        check: bool = True,
        timeout: float = 120.0,
        input_text: str | None = None,
        env: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        argv = ["docker", *[str(part) for part in args]]
        try:
            proc = subprocess.run(
                argv,
                env=env or self.env,
                capture_output=True,
                text=True,
                input=input_text,
                timeout=timeout,
            )
        except subprocess.TimeoutExpired as exc:
            raise DriverError(
                "docker.timeout",
                f"docker command timed out after {timeout}s: {' '.join(argv)}",
            ) from exc
        if check and proc.returncode != 0:
            raise DriverError(
                "docker",
                f"docker command failed with exit {proc.returncode}: {' '.join(argv)}\n"
                f"stdout: {proc.stdout[-1500:]}\nstderr: {proc.stderr[-1500:]}",
            )
        return proc

    def ensure_docker(self) -> None:
        """Opt-in prerequisite check; unavailable Docker/Postgres skips cleanly."""
        if shutil.which("docker") is None:
            raise DriverUnavailable(
                "docker.cli",
                "docker CLI not found on PATH; PostgreSQL Docker workflow is opt-in",
            )
        version = self.docker("version", "--format", "{{.Server.Version}}", check=False, timeout=20)
        if version.returncode != 0 or not version.stdout.strip():
            detail = (version.stderr or version.stdout).strip().splitlines()
            reason = detail[-1] if detail else "docker version failed"
            raise DriverUnavailable(
                "docker.daemon",
                f"Docker daemon is not reachable ({reason}); PostgreSQL Docker workflow is opt-in",
            )
        inspect = self.docker("image", "inspect", self.docker_image, check=False, timeout=30)
        if inspect.returncode != 0:
            pulled = self.docker("pull", self.docker_image, check=False, timeout=300)
            if pulled.returncode != 0:
                detail = (pulled.stderr or pulled.stdout).strip().splitlines()
                reason = detail[-1] if detail else "docker pull failed"
                raise DriverUnavailable(
                    "docker.image",
                    f"PostgreSQL image {self.docker_image!r} is not available locally and "
                    f"could not be pulled ({reason}); PostgreSQL Docker workflow is opt-in",
                )
            self.pass_check("docker.image.pull", self.docker_image)
        server_version = version.stdout.strip().splitlines()[0]
        self.docker_result = {
            "available": True,
            "client": "docker",
            "image": self.docker_image,
            "serverVersion": server_version,
        }
        self.pass_check("docker.ready", f"server={server_version} image={self.docker_image}")

    def psql(
        self,
        sql: str,
        *,
        user: str = "postgres",
        password: str | None = None,
        check: bool = True,
        timeout: float = 60.0,
    ) -> subprocess.CompletedProcess[str]:
        env = dict(self.env)
        # psql inside the container uses its local socket for the bootstrap
        # superuser; the reporter connects over loopback TCP with SCRAM.
        argv: list[str] = ["exec", "-i"]
        if user != "postgres":
            argv += ["-e", "PGPASSWORD"]
            if password is not None:
                env["PGPASSWORD"] = password
        argv += [self.container_name, "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1"]
        if user != "postgres":
            argv += ["-h", "127.0.0.1"]
        argv += ["-U", user, "-d", "analytics", "-At"]
        return self.docker(*argv, check=check, timeout=timeout, input_text=sql, env=env)

    def apply_fixture(self, name: str, *, check: bool = True) -> subprocess.CompletedProcess[str]:
        sql = (self.example / "fixtures" / name).read_text(encoding="utf-8")
        return self.psql(sql, check=check)

    def assert_source_schema(self, kind: str, check_name: str) -> list[str]:
        sql = (
            "SELECT column_name || '|' || data_type FROM information_schema.columns "
            "WHERE table_schema = 'public' AND table_name = 'orders' ORDER BY ordinal_position;"
        )
        proc = self.psql(sql)
        rows = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
        amount_type = "integer" if kind == "v1" else "bigint"
        expected = [
            "id|integer",
            "updated_at|timestamp with time zone",
            "customer_id|text",
            "status|text",
            f"amount_cents|{amount_type}",
        ]
        self.expect(check_name, rows, expected, "real PostgreSQL orders schema")
        self.schema_result[kind] = rows
        return rows

    def start_postgres(self) -> None:
        self.pg_port = self.free_port()
        self.container_name = (
            f"sandman-pg-docker-{os.getpid()}-{secrets.token_hex(4)}"
        )
        env_file = self.work / "postgres.env"
        env_file.write_text(
            "\n".join(
                [
                    "POSTGRES_USER=postgres",
                    f"POSTGRES_PASSWORD={self.postgres_password}",
                    "POSTGRES_DB=analytics",
                ]
            )
            + "\n",
            encoding="utf-8",
        )
        os.chmod(env_file, 0o600)
        run = self.docker(
            "run",
            "-d",
            "--name",
            self.container_name,
            "--label",
            "sandman.example=postgres-docker-workflow",
            "-p",
            f"127.0.0.1:{self.pg_port}:5432",
            "--env-file",
            str(env_file),
            self.docker_image,
            timeout=60,
        )
        self.container_started = True
        self.require(
            "postgres.start",
            bool(run.stdout.strip()),
            f"docker run returned no container id: {run.stdout!r}",
        )
        self.pass_check(
            "postgres.start",
            f"image={self.docker_image} 127.0.0.1:{self.pg_port}",
        )

        deadline = time.monotonic() + 60.0
        last = ""
        while time.monotonic() < deadline:
            status = self.docker(
                "inspect", "-f", "{{.State.Running}}", self.container_name,
                check=False, timeout=10,
            )
            if status.stdout.strip() != "true":
                raise DriverError(
                    "postgres.ready",
                    f"PostgreSQL container exited before readiness: {self.docker_logs_tail()}",
                )
            probe = self.docker(
                "exec", self.container_name, "pg_isready", "-U", "postgres", "-d", "analytics",
                check=False, timeout=10,
            )
            last = (probe.stdout + probe.stderr).strip()
            if probe.returncode == 0:
                # pg_isready can succeed against the initdb temporary server
                # before POSTGRES_DB has been created; require a real query.
                sql = self.psql("SELECT 1;", check=False)
                if sql.returncode == 0 and sql.stdout.strip() == "1":
                    break
                last = (sql.stdout + sql.stderr).strip()
            time.sleep(0.25)
        else:
            raise DriverError(
                "postgres.ready",
                f"PostgreSQL container did not become ready: {last}; {self.docker_logs_tail()}",
            )
        self.expect("postgres.ready", self.psql("SELECT 1;").stdout.strip(), "1", "PostgreSQL SELECT 1")
        self.pass_check("postgres.ready", f"127.0.0.1:{self.pg_port} server=17")

        self.apply_fixture("001-schema-v1.sql")
        role_sql = (
            f"CREATE ROLE reporter LOGIN PASSWORD '{self.reporter_password}' "
            "NOSUPERUSER NOCREATEDB NOCREATEROLE;\n"
            "GRANT CONNECT ON DATABASE analytics TO reporter;\n"
            "GRANT USAGE ON SCHEMA public TO reporter;\n"
            "GRANT SELECT ON TABLE orders TO reporter;\n"
        )
        self.psql(role_sql)
        self.pass_check("postgres.role.create", "reporter least-privilege role created")

        self.assert_source_schema("v1", "schema.source.v1")
        self.pass_check("schema.source.v1", "id:int4 updated_at:timestamptz amount_cents:int4")

        role = self.psql(
            "SELECT current_user || '|' || rolsuper::text || '|' || rolcreatedb::text "
            "|| '|' || rolcreaterole::text FROM pg_roles WHERE rolname = current_user;",
            user="reporter",
            password=self.reporter_password,
        )
        self.expect(
            "schema.source.role",
            role.stdout.strip(),
            "reporter|false|false|false",
            "reporter role attributes",
        )
        denied = self.psql(
            "INSERT INTO orders (id, updated_at, customer_id, status, amount_cents) VALUES "
            "(9999, '2026-01-01T00:00:00Z', 'cust-99', 'new', 1);",
            user="reporter",
            password=self.reporter_password,
            check=False,
        )
        self.require(
            "schema.source.readonly",
            denied.returncode != 0 and "permission denied" in (denied.stderr + denied.stdout).lower(),
            f"reporter INSERT was not refused as read-only: exit={denied.returncode} "
            f"stderr={denied.stderr[-500:]!r}",
        )
        self.require(
            "schema.source.readonly",
            self.psql("SELECT count(*) FROM orders;", user="reporter", password=self.reporter_password).stdout.strip()
            == "4",
            "reporter cannot read the four initial rows",
        )
        self.pass_check("schema.source.role", "reporter non-superuser; INSERT denied; SELECT allowed")

    def docker_logs_tail(self, lines: int = 25) -> str:
        if not self.container_name:
            return ""
        proc = self.docker("logs", "--tail", str(lines), self.container_name, check=False, timeout=15)
        text = (proc.stdout + proc.stderr).strip()
        return text[-2000:] if text else "(no container logs)"

    def stop_postgres(self) -> None:
        if self.container_started and self.container_name:
            self.docker("rm", "-f", self.container_name, check=False, timeout=30)
        self.container_started = False

    def start_daemon(self) -> None:
        self.state_dir.mkdir(parents=True, exist_ok=True)
        port = self.free_port()
        self.daemon_log = open(self.daemon_log_path, "wb")
        argv = [
            str(self.sandman),
            "daemon",
            "-state",
            str(self.state_dir),
            "-port",
            str(port),
            "-bind",
            "127.0.0.1",
            "-no-mdns",
            "-name",
            f"data-eng-{os.getpid()}",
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
                    f"{self.log_tail(self.daemon_log_path)}",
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
            f"log: {self.log_tail(self.daemon_log_path)}",
        )

    @staticmethod
    def log_tail(path: Path, lines: int = 25) -> str:
        try:
            text = path.read_text(encoding="utf-8", errors="replace")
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

    # -- offline validation and setup -------------------------------------

    def validate_offline_assets(self) -> None:
        label, name, source_type = ("postgres", "orders-postgres", "postgres")
        path = self.example / "connectors" / f"{name}.yaml"
        report = self.cli_json("connector", "validate", str(path), "--json", addr=False)
        self.expect(f"connector.validate.{label}", report.get("valid"), True, "valid")
        self.expect(f"connector.validate.{label}", report.get("name"), name, "connector name")
        self.expect(f"connector.validate.{label}", report.get("sourceType"), source_type, "sourceType")
        for key in ("specHash", "sourceIdentityHash"):
            value = report.get(key)
            self.require(
                f"connector.validate.{label}",
                isinstance(value, str) and re.fullmatch(r"[0-9a-f]{64}", value) is not None,
                f"{key} is not a 64-hex digest: {value!r}",
            )
        self.pass_check(
            f"connector.validate.{label}",
            f"specHash={report.get('specHash', '')[:12]} identity={report.get('sourceIdentityHash', '')[:12]}",
        )

        expected = self.outcomes["contract"]
        report = self.cli_json(
            "contract", "validate", "-f", str(self.example / "contracts" / "orders-curated-v1.json"), "--json", addr=False
        )
        self.expect("contract.validate", report.get("valid"), True, "valid")
        self.expect("contract.validate", report.get("name"), expected["name"], "contract name")
        self.expect("contract.validate", report.get("hash"), expected["hash"], "canonical hash")
        self.pass_check("contract.validate", f"{expected['name']} hash={expected['hash']}")

    def write_connector_copy(self) -> Path:
        source = self.example / "connectors" / "orders-postgres.yaml"
        text = source.read_text(encoding="utf-8")
        pattern = re.compile(r"(?m)^  port: 5432$")
        text, count = pattern.subn(f"  port: {self.pg_port}", text)
        self.expect("connector.copy.port", count, 1, "substituted port line count")
        self.connector_work_path.parent.mkdir(parents=True, exist_ok=True)
        self.connector_work_path.write_text(text, encoding="utf-8", newline="\n")
        return self.connector_work_path

    def base_env(self) -> dict[str, str]:
        return {
            "PYTHONDONTWRITEBYTECODE": "1",
            "PYTHONHASHSEED": "0",
            "TZ": "UTC",
            "LC_ALL": "C.UTF-8",
            "LANG": "C.UTF-8",
        }

    def project_definition(self) -> dict[str, Any]:
        scripts = self.exec_example / "scripts"
        return {
            "apiVersion": "sandman/v1",
            "kind": "Project",
            "name": "postgres-docker-curate",
            "repos": [
                {
                    "name": RAW_REPO,
                    "description": "Raw NDJSON shards published by the source connector.",
                },
                {
                    "name": QUARANTINE_REPO,
                    "description": "Failed quality-gate outputs retained as evidence.",
                },
            ],
            "images": [{"name": "data-tools", "image": "python:3.12-slim"}],
            "inputs": [
                {
                    "name": "raw_shards",
                    "repo": RAW_REPO,
                    "branch": "master",
                    "glob": "/rows/shards/shard-*.ndjson",
                }
            ],
            "pipelines": [
                {
                    "name": PIPELINE_NAME,
                    "image": "data-tools",
                    "input": "raw_shards",
                    "cmd": ["python3", str(scripts / "curate.py")],
                    "env": self.base_env(),
                    "outputBranch": "candidate",
                    "datumTries": 1,
                    "datumTimeout": "1m",
                    "jobTimeout": "5m",
                    "quality": {
                        "minFiles": 1,
                        "minDatums": 1,
                        "maxFailureRatio": 0,
                        "requiredPaths": ["orders/shard-*.jsonl"],
                        "checks": [
                            {
                                "name": "orders-quality",
                                "command": [
                                    "python3",
                                    str(scripts / "check_orders.py"),
                                    "--root",
                                    ".",
                                ],
                                "timeout": "1m",
                            }
                        ],
                        "quarantine": {
                            "enabled": True,
                            "onFailure": "quarantine",
                            "repository": QUARANTINE_REPO,
                            "branch": "quarantine/out",
                            "pathPrefix": ".quarantine",
                        },
                    },
                }
            ],
        }

    def validate_and_apply_project(self) -> None:
        path = self.work / "projects" / "postgres-docker-workflow.yaml"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(yaml_dump(self.project_definition()) + "\n", encoding="utf-8", newline="\n")
        report = self.cli_json("validate", str(path), "--json", addr=False)
        self.expect("project.validate", report.get("valid"), True, "valid")
        self.expect("project.validate", report.get("project"), "postgres-docker-curate", "project name")
        self.expect("project.validate", (report.get("summary") or {}).get("pipelines"), 1, "pipeline count")
        self.pass_check("project.validate", "postgres-docker-curate")
        applied = self.cli_json("apply", str(path), "--json")
        self.require(
            "project.apply",
            isinstance(applied, dict) and bool(applied.get("project")),
            f"project apply produced no project record: {applied!r}",
        )
        self.expect("project.apply", applied.get("project"), "postgres-docker-curate", "applied project")
        self.pass_check("project.apply", "curate pipeline applied")

    def setup_contract_and_connector(self) -> None:
        expected = self.outcomes["contract"]
        applied = self.cli_json(
            "contract", "apply", "-f", str(self.example / "contracts" / "orders-curated-v1.json"), "--json"
        )
        self.expect("contract.apply", applied.get("name"), expected["name"], "applied contract name")
        self.expect("contract.apply", applied.get("version"), expected["version"], "contract version")
        self.expect("contract.apply", applied.get("hash"), expected["hash"], "applied contract hash")
        self.contract_result = {
            "name": applied.get("name"),
            "version": applied.get("version"),
            "hash": applied.get("hash"),
        }
        self.pass_check("contract.apply", f"{applied.get('name')}@{applied.get('version')}")

        binding = self.cli_json(
            "contract",
            "bind",
            "--contract",
            expected["name"],
            "--repo",
            PIPELINE_NAME,
            "--branch",
            "master",
            "--path",
            "orders/*.jsonl",
            "--json",
        )
        selector = binding.get("selector") or {}
        self.expect("contract.bind", selector.get("repo"), PIPELINE_NAME, "selector repo")
        self.expect("contract.bind", selector.get("branch"), "master", "selector branch")
        self.expect("contract.bind", selector.get("pathGlob"), "orders/*.jsonl", "selector path glob")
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

        self.run(
            ["secret", "create", "pg-password", "-"],
            addr=True,
            input_text=json.dumps({"password": self.reporter_password}) + "\n",
        )
        self.pass_check("secret.create", "pg-password created out of band (ephemeral, redacted)")

        connector_path = self.write_connector_copy()
        info = self.cli_json("connector", "create", str(connector_path), "--json")
        self.expect("connector.create", info.get("name"), CONNECTOR_NAME, "connector name")
        self.expect("connector.create", info.get("version"), 1, "connector version")
        self.expect("connector.create", info.get("sourceType"), "postgres", "connector sourceType")
        status = self.cli_json("connector", "status", CONNECTOR_NAME, "--json")
        self.expect("connector.status.initial", status.get("state"), "idle", "initial connector state")
        checkpoint = status.get("checkpoint") or {}
        self.expect("connector.status.initial", checkpoint.get("committedHead", ""), "", "initial committedHead")
        self.expect(
            "connector.status.initial",
            checkpoint.get("committedManifestDigest", ""),
            "",
            "initial committedManifestDigest",
        )
        secret_statuses = {s.get("name"): s for s in status.get("secrets") or []}
        self.require(
            "connector.status.initial",
            "pg-password" in secret_statuses,
            f"secret pg-password missing from status: {status.get('secrets')!r}",
        )
        self.expect(
            "connector.status.initial",
            secret_statuses["pg-password"].get("resolved"),
            True,
            "pg-password resolved",
        )
        self.expect(
            "connector.status.initial",
            secret_statuses["pg-password"].get("outcome"),
            "resolved",
            "pg-password outcome",
        )
        self.pass_check(
            "connector.create",
            f"version=1 spec={info.get('specHash', '')[:12]} secret=resolved",
        )

    # -- generic verification helpers -------------------------------------

    def branch_head(self, repo: str, branch: str) -> str | None:
        branches = self.cli_json("branch", "list", repo, "--json")
        if isinstance(branches, dict):
            branches = branches.get("branches") or []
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

    def jobs(self, pipeline: str) -> list[dict[str, Any]]:
        return self.cli_json("job", "list", pipeline, "--json")

    def find_new_job(self, pipeline: str, check_name: str, timeout: float = 60.0) -> dict[str, Any]:
        known = self.known_jobs[pipeline]
        deadline = time.monotonic() + timeout
        while True:
            jobs = self.jobs(pipeline)
            new_jobs = [j for j in jobs if j.get("id") not in known]
            terminal = [
                j
                for j in new_jobs
                if j.get("state") in ("success", "failure", "failed", "killed", "skipped")
            ]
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

    def flush_commit(self, repo_ref: str) -> None:
        self.cli("flush", "commit", repo_ref, "--timeout", "5m", timeout=330)

    def run_connector(self, check_name: str, expect_success: bool) -> tuple[subprocess.CompletedProcess[str], dict[str, Any]]:
        proc = self.cli(
            "connector", "run", CONNECTOR_NAME, "--wait", "--json", check=False, timeout=120
        )
        if expect_success and proc.returncode != 0:
            raise DriverError(
                check_name,
                f"connector run failed unexpectedly (exit {proc.returncode}): "
                f"stdout={proc.stdout[-1500:]!r} stderr={proc.stderr[-1500:]!r}",
            )
        if not expect_success and proc.returncode == 0:
            raise DriverError(
                check_name,
                f"connector run succeeded unexpectedly: stdout={proc.stdout[-1500:]!r}",
            )
        try:
            run = json.loads(proc.stdout)
        except json.JSONDecodeError as exc:
            raise DriverError(
                check_name,
                f"connector run did not emit JSON: stdout={proc.stdout[-1500:]!r} stderr={proc.stderr[-1500:]!r}",
            ) from exc
        if not isinstance(run, dict):
            raise DriverError(check_name, f"connector run JSON is not an object: {run!r}")
        return proc, run

    def connector_status(self) -> dict[str, Any]:
        return self.cli_json("connector", "status", CONNECTOR_NAME, "--json")

    def verify_raw(self, ref: str, state_key: str, tag: str, check_name: str) -> tuple[Path, dict[str, Any]]:
        tree = self.fetch(ref, tag)
        digest = tree_digest(tree)
        expected = self.outcomes["states"][state_key]
        self.digests["raw"][state_key] = digest
        self.expect(f"{check_name}.tree", digest, expected["rawTreeSha256"], f"{state_key} raw tree digest")
        manifest_path = tree / ".sandman" / "connector-manifest.json"
        self.require(check_name, manifest_path.is_file(), f"{state_key} raw tree has no connector manifest")
        manifest_bytes = manifest_path.read_bytes()
        manifest_digest = sha256_hex(manifest_bytes)
        self.digests["raw"][f"{state_key}.manifest"] = manifest_digest
        if "rawManifestSha256" in expected:
            self.expect(
                check_name,
                manifest_digest,
                expected["rawManifestSha256"],
                f"{state_key} raw manifest digest",
            )
        manifest = json.loads(manifest_bytes)
        self.expect(check_name, manifest.get("provider"), "postgres", "manifest provider")
        self.expect(check_name, manifest.get("mode"), "cursor", "manifest mode")
        fingerprint_key = "v1" if state_key == "v1" else "schemaChange"
        expected_fp = self.outcomes["schemaFingerprints"][fingerprint_key]
        if "schemaFingerprint" in expected:
            expected_fp = expected["schemaFingerprint"]
        self.expect(check_name, manifest.get("schemaFingerprint"), expected_fp, "manifest schemaFingerprint")
        self.pass_check(
            check_name,
            f"tree={digest} manifest={manifest_digest[:12]} rows={manifest.get('rowCount')}",
        )
        return tree, manifest

    def verify_curated(
        self,
        ref: str,
        state_key: str,
        tag: str,
        expected_records: int,
        check_name: str,
    ) -> Path:
        tree = self.fetch(ref, tag)
        digest = tree_digest(tree)
        expected = self.outcomes["states"][state_key]
        self.digests["curated"][state_key] = digest
        self.expect(f"{check_name}.tree", digest, expected["curatedTreeSha256"], f"{state_key} curated tree digest")
        files = sorted(
            p.relative_to(tree).as_posix()
            for p in tree.rglob("*")
            if p.is_file() and not p.is_symlink()
        )
        self.require(
            check_name,
            bool(files) and all(f.startswith("orders/shard-") and f.endswith(".jsonl") for f in files),
            f"curated tree contains unexpected files: {files!r}",
        )
        shard_hashes = expected.get("curatedShardSha256")
        if shard_hashes:
            self.expect(check_name, sorted(files), sorted(shard_hashes.keys()), "curated shard file set")
            for rel, want in shard_hashes.items():
                got = sha256_hex((tree / rel).read_bytes())
                self.expect(f"{check_name}.shard", got, want, f"{rel} digest")
        records = 0
        for rel in files:
            for line in (tree / rel).read_text(encoding="utf-8").splitlines():
                if line.strip():
                    json.loads(line)
                    records += 1
        self.expect(f"{check_name}.records", records, expected_records, "curated record count")
        proc = self.run_python(
            self.exec_example / "scripts" / "check_orders.py", "--root", str(tree), check=False
        )
        self.expect(f"{check_name}.quality", proc.returncode, 0, "check_orders exit code")
        self.require(
            f"{check_name}.quality",
            "check_orders: OK" in proc.stdout,
            f"check_orders did not print OK: stdout={proc.stdout!r} stderr={proc.stderr!r}",
        )
        self.pass_check(f"{check_name}", f"tree={digest} files={len(files)} records={records}")
        return tree

    def contract_check_pass(
        self, repo_ref: str, path_glob: str, expected_records: int, check_name: str
    ) -> dict[str, Any]:
        expected = self.outcomes["contract"]
        report = self.cli_json(
            "contract",
            "check",
            repo_ref,
            "--contract",
            expected["name"],
            "--path",
            path_glob,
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

    def contract_check_failure(
        self, repo_ref: str, path_glob: str, check_name: str
    ) -> dict[str, Any]:
        expected = self.outcomes["contract"]
        report = self.cli_json(
            "contract",
            "check",
            repo_ref,
            "--contract",
            expected["name"],
            "--path",
            path_glob,
            "--json",
        )
        self.expect(check_name, report.get("outcome"), "fail", "contract outcome")
        self.expect(check_name, report.get("complete"), True, "contract complete")
        self.expect(check_name, report.get("truncated"), False, "contract truncated")
        contract = report.get("contract") or {}
        self.expect(check_name, contract.get("name"), expected["name"], "report contract name")
        self.expect(check_name, contract.get("version"), expected["version"], "report contract version")
        self.expect(check_name, contract.get("hash"), expected["hash"], "report contract hash")
        checks = {c.get("kind"): c for c in report.get("checks") or []}
        self.require(
            check_name,
            "schema" in checks and checks["schema"].get("status") == "failed",
            f"contract schema check expected failed: {checks.get('schema')!r}",
        )
        findings = report.get("findings") or []
        matches = [
            f
            for f in findings
            if isinstance(f, dict)
            and f.get("code") == "schema_constraint_violation"
            and (
                f.get("field") == "amountCents"
                or "amountCents" in json.dumps(f, sort_keys=True)
            )
        ]
        self.require(
            check_name,
            bool(matches),
            f"contract report has no schema_constraint_violation on amountCents: {findings!r}",
        )
        profile = report.get("profile") or {}
        self.pass_check(
            check_name,
            f"outcome=fail schema=failed records={profile.get('records')}",
        )
        return report

    # -- pipeline job verification ----------------------------------------

    def check_passing_job(
        self,
        job_id: str,
        check_name: str,
        *,
        processed: int | None = None,
        skipped: int | None = None,
    ) -> dict[str, Any]:
        job = self.cli_json("job", "inspect", job_id, "--json")
        self.expect(check_name, job.get("id"), job_id, "job id")
        self.expect(check_name, job.get("state"), "success", "job state")
        self.expect(check_name, int(job.get("failed") or 0), 0, "job failed datums")
        if processed is not None:
            self.expect(check_name, int(job.get("processed") or 0), processed, "job processed datums")
        if skipped is not None:
            self.expect(check_name, int(job.get("skipped") or 0), skipped, "job skipped datums")
        quality = job.get("quality") or {}
        self.expect(check_name, quality.get("state"), "passed", "job quality state")
        self.expect(check_name, quality.get("passed"), True, "job quality passed")
        self.expect(check_name, quality.get("quarantined"), False, "job quality quarantined")
        self.expect(check_name, quality.get("failedChecks") or [], [], "job quality failedChecks")
        report = job.get("qualityReport")
        self.require(check_name, isinstance(report, dict), f"job {job_id} has no qualityReport")
        assert isinstance(report, dict)
        self.expect(check_name, report.get("passed"), True, "qualityReport.passed")
        self.expect(check_name, report.get("quarantined"), False, "qualityReport.quarantined")
        checks = {c.get("name"): c for c in report.get("checks") or []}
        for name in ("minFiles", "minDatums", "maxFailureRatio", "requiredPaths", "orders-quality"):
            self.require(
                check_name,
                name in checks,
                f"qualityReport missing check {name!r}; have {sorted(checks)}",
            )
            self.expect(f"{check_name}.{name}", checks[name].get("status"), "passed", f"check {name} status")
            self.expect(f"{check_name}.{name}", checks[name].get("passed"), True, f"check {name} passed")
        for name, chk in checks.items():
            self.expect(f"{check_name}.{name}", chk.get("passed"), True, f"check {name} passed")
        self.pass_check(
            check_name,
            f"processed={job.get('processed') or 0} skipped={job.get('skipped') or 0} quality=passed",
        )
        return job

    def verify_quality_failure_job(self, job_id: str, check_name: str) -> dict[str, Any]:
        expected = self.outcomes["states"]["qualityFailure"]
        job = self.cli_json("job", "inspect", job_id, "--json")
        self.expect(check_name, job.get("id"), job_id, "failed job id")
        self.expect(check_name, job.get("state"), "failure", "failed job state")
        self.expect(check_name, int(job.get("processed") or 0), 2, "failed job processed datums")
        self.expect(check_name, int(job.get("skipped") or 0), 2, "failed job skipped datums")
        self.expect(check_name, int(job.get("failed") or 0), 0, "failed job failed datums")

        quality = job.get("quality") or {}
        self.expect(check_name, quality.get("state"), "quarantined", "quality state")
        self.expect(check_name, quality.get("passed"), False, "quality passed")
        self.expect(check_name, quality.get("quarantined"), True, "quality quarantined")
        failed_checks = quality.get("failedChecks") or []
        self.require(
            check_name,
            "orders-quality" in failed_checks,
            f"failedChecks missing orders-quality: {failed_checks!r}",
        )
        self.require(
            check_name,
            "maxFailureRatio" not in failed_checks,
            f"maxFailureRatio must not be a failed check (all datums ran): {failed_checks!r}",
        )
        qev = quality.get("quarantine") or {}
        self.expect(check_name, qev.get("enabled"), True, "quarantine enabled")
        self.expect(check_name, qev.get("policy"), "quarantine", "quarantine policy")
        self.expect(check_name, qev.get("attempted"), True, "quarantine attempted")
        self.expect(check_name, qev.get("repository"), QUARANTINE_REPO, "quarantine repository")
        self.expect(check_name, qev.get("branch"), "quarantine-out", "quarantine branch")
        self.expect(check_name, qev.get("pathPrefix"), ".quarantine", "quarantine pathPrefix")
        self.require(check_name, bool(qev.get("commit")), f"quarantine evidence missing commit: {qev!r}")
        self.require(check_name, not qev.get("error"), f"quarantine write reported an error: {qev.get('error')!r}")
        quarantine_commit = qev["commit"]

        report = job.get("qualityReport")
        self.require(check_name, isinstance(report, dict), "failed job has no qualityReport")
        assert isinstance(report, dict)
        self.expect(check_name, report.get("passed"), False, "qualityReport.passed")
        self.expect(check_name, report.get("quarantined"), True, "qualityReport.quarantined")
        checks = {c.get("name"): c for c in report.get("checks") or []}
        for name in ("minFiles", "minDatums", "maxFailureRatio", "requiredPaths"):
            self.require(
                check_name,
                name in checks and checks[name].get("passed") is True,
                f"built-in check {name} should pass: {checks.get(name)!r}",
            )
        custom = checks.get("orders-quality")
        self.require(
            check_name,
            isinstance(custom, dict) and custom.get("passed") is False,
            f"orders-quality check not failed: {custom!r}",
        )
        self.expect(check_name, custom.get("exitCode"), 1, "orders-quality exit code")
        logs = str(custom.get("logs", ""))
        self.require(
            check_name,
            expected["failureLine"] in logs,
            f"orders-quality logs missing {expected['failureLine']!r}: {logs!r}",
        )
        self.require(
            check_name,
            "check_orders: FAILED with 1 error(s)" in logs,
            f"orders-quality logs missing FAILED summary: {logs!r}",
        )
        self.pass_check(
            check_name,
            f"orders-quality failed; quarantine commit={quarantine_commit}",
        )

        recovery = job.get("recovery") or {}
        self.check_recovery_summary(recovery, f"{check_name}.recovery")

        explain = self.cli_json("explain", "job", job_id, "--json")
        self.expect(f"{check_name}.explain", explain.get("id"), job_id, "explained job id")
        self.check_recovery_summary(explain.get("recovery") or {}, f"{check_name}.explain.recovery")

        # Quality-check output is recorded in the quality report's check logs;
        # the transform job log itself may be empty because every datum ran
        # successfully. Inspect the job log as a read-only investigation step
        # and keep the deterministic check_orders evidence assertion on the
        # quality report above.
        logs_proc = self.cli("logs", job_id)
        combined_logs = logs_proc.stdout + logs_proc.stderr
        if expected["failureLine"] not in combined_logs:
            self.require(
                f"{check_name}.logs",
                "check_orders: FAILED with 1 error(s)" in logs,
                f"quality report logs missing deterministic failure lines: {logs!r}",
            )
        self.pass_check(
            f"{check_name}.logs",
            "job log inspected; quality-check failure lines retained in qualityReport",
        )

        datums = self.cli_json("datum", "list", job_id, "--json")
        self.require(
            f"{check_name}.datums",
            isinstance(datums, list) and len(datums) == 4,
            f"expected 4 datums, got {datums!r}",
        )
        datum_ids = sorted(str(d.get("id")) for d in datums if isinstance(d, dict))
        self.expect(
            f"{check_name}.datums",
            datum_ids,
            [
                "rows/shards/shard-02.ndjson",
                "rows/shards/shard-03.ndjson",
                "rows/shards/shard-12.ndjson",
                "rows/shards/shard-15.ndjson",
            ],
            "failed job datum input set",
        )
        self.pass_check(f"{check_name}.datums", "4 input shard datums listed; quality gate rejected output")

        return {
            "job": job,
            "quarantineCommit": quarantine_commit,
            "qualityReport": report,
        }

    def check_recovery_summary(self, recovery: dict[str, Any], check_name: str) -> None:
        failure = recovery.get("failure") or {}
        self.expect(check_name, failure.get("category"), "quality_rejected", "recovery failure category")
        output = recovery.get("output") or {}
        self.expect(check_name, output.get("state"), "abandoned", "recovery output state")
        promotion = recovery.get("promotion") or {}
        self.expect(check_name, promotion.get("status"), "blocked", "recovery promotion status")
        codes = [
            r.get("code")
            for r in promotion.get("reasons") or []
            if isinstance(r, dict)
        ]
        self.require(
            check_name,
            "quality_rejected" in codes,
            f"recovery promotion reasons missing quality_rejected: {codes!r}",
        )
        self.pass_check(
            check_name,
            "failure=quality_rejected output=abandoned promotion=blocked(quality_rejected)",
        )

    # -- phases -----------------------------------------------------------

    def phase1_initial(self) -> None:
        expected_v1 = self.outcomes["states"]["v1"]
        _proc, run = self.run_connector("v1.connector.run", expect_success=True)
        self.expect("v1.connector.run", run.get("state"), "succeeded", "run state")
        raw_commit = run.get("targetCommit")
        self.require("v1.connector.run", isinstance(raw_commit, str) and bool(raw_commit), "missing targetCommit")
        self.expect("v1.connector.run", run.get("branchHeadBefore", ""), "", "branchHeadBefore")
        counts = run.get("counts") or {}
        self.expect("v1.connector.run", counts.get("rows"), 4, "counts.rows")
        self.expect("v1.connector.run", counts.get("added"), 4, "counts.added")
        self.expect("v1.connector.run", counts.get("files"), 3, "counts.files")
        self.commits["v1.raw"] = raw_commit
        self.pass_check("v1.connector.run", f"commit={raw_commit} rows=4 files=3")

        self.verify_raw(f"{RAW_REPO}@master", "v1", "raw-v1", "v1.raw.tree")

        self.flush_commit(f"{RAW_REPO}@master")
        job = self.find_new_job(PIPELINE_NAME, "v1.job.curate")
        self.expect("v1.job.curate", job.get("state"), "success", "curate job state")
        inspected = self.check_passing_job(job["id"], "v1.job.curate", processed=3, skipped=0)
        self.commits["v1.job"] = inspected.get("outputCommit")
        candidate = self.require_branch_head(PIPELINE_NAME, "candidate", "v1.candidate")
        self.expect("v1.candidate", candidate, inspected.get("outputCommit"), "candidate head == job outputCommit")
        self.commits["v1.curate"] = candidate
        self.verify_curated(
            f"{PIPELINE_NAME}@candidate",
            "v1",
            "curated-v1",
            self.outcomes["contract"]["records"]["v1"],
            "v1.curated.tree",
        )
        self.contract_check_pass(
            f"{PIPELINE_NAME}@candidate",
            "orders/*.jsonl",
            self.outcomes["contract"]["records"]["v1"],
            "v1.contract.check",
        )
        proc = self.cli("branch", "create", PIPELINE_NAME, "master", candidate)
        self.require(
            "v1.branch.bootstrap",
            f"created branch {PIPELINE_NAME}@master" in proc.stdout,
            f"branch create output unexpected: {proc.stdout.strip()!r}",
        )
        self.expect("v1.branch.bootstrap", self.branch_head(PIPELINE_NAME, "master"), candidate, "curate@master head")
        self.pass_check("v1.branch.bootstrap", candidate)

        # No-op rerun on unchanged source: no new commit, branch or job.
        post_jobs = {j["id"] for j in self.jobs(PIPELINE_NAME)}
        _proc, rerun = self.run_connector("v1.noop.run", expect_success=True)
        self.expect("v1.noop.run", rerun.get("state"), "succeeded", "no-op run state")
        self.expect("v1.noop.run", rerun.get("targetCommit", ""), "", "no-op targetCommit")
        self.expect(
            "v1.noop.run",
            self.branch_head(RAW_REPO, "master"),
            raw_commit,
            "raw branch head after no-op",
        )
        status = self.connector_status()
        self.expect(
            "v1.noop.run",
            (status.get("checkpoint") or {}).get("committedHead"),
            raw_commit,
            "checkpoint head after no-op",
        )
        self.expect(
            "v1.noop.run",
            {j["id"] for j in self.jobs(PIPELINE_NAME)},
            post_jobs,
            "curate job set after no-op",
        )
        self.pass_check("v1.noop.run", "no commit, checkpoint unchanged, no downstream job")
        self.pass_check("phase1", "v1 curated dataset and contract verified")

    def phase2_schema_change(self) -> None:
        pre_raw = self.require_branch_head(RAW_REPO, "master", "schema.pre")
        pre_candidate = self.require_branch_head(PIPELINE_NAME, "candidate", "schema.pre")
        pre_master = self.require_branch_head(PIPELINE_NAME, "master", "schema.pre")
        pre_jobs = {j["id"] for j in self.jobs(PIPELINE_NAME)}

        self.apply_fixture("002-schema-change.sql")
        self.assert_source_schema("schemaChange", "schema.source.change")
        self.pass_check("schema.source.change", "real ALTER TABLE amount_cents int4 -> int8")
        proc, run = self.run_connector("schema.run", expect_success=False)
        self.expect("schema.run", proc.returncode, 1, "schema-change CLI exit code")
        self.expect("schema.run", run.get("state"), "failed", "run state")
        error = run.get("error") or {}
        self.expect("schema.run", error.get("code"), "schema_changed", "run error code")
        self.expect("schema.run", error.get("retryable"), False, "run error retryable")
        self.expect("schema.run", run.get("targetCommit", ""), "", "failed run targetCommit")
        self.pass_check("schema.run", "failed with schema_changed (retryable=false)")

        runs = self.cli_json("connector", "runs", CONNECTOR_NAME, "--limit", "10", "--json")
        run_list = runs.get("runs") or []
        matching = [r for r in run_list if r.get("runId") == run.get("runId")]
        self.require("schema.runs", bool(matching), f"failed run {run.get('runId')} missing from run history")
        self.expect("schema.runs", matching[0].get("state"), "failed", "history run state")
        self.expect("schema.runs", (matching[0].get("error") or {}).get("code"), "schema_changed", "history run error code")
        self.pass_check("schema.runs", f"run={run.get('runId')}")

        status = self.connector_status()
        checkpoint = status.get("checkpoint") or {}
        self.expect("schema.checkpoint", checkpoint.get("committedHead"), pre_raw, "checkpoint head after schema failure")
        self.expect("schema.checkpoint", self.branch_head(RAW_REPO, "master"), pre_raw, "raw head after schema failure")
        self.expect("schema.checkpoint", self.branch_head(PIPELINE_NAME, "candidate"), pre_candidate, "candidate after schema failure")
        self.expect("schema.checkpoint", self.branch_head(PIPELINE_NAME, "master"), pre_master, "master after schema failure")
        self.expect(
            "schema.checkpoint",
            {j["id"] for j in self.jobs(PIPELINE_NAME)},
            pre_jobs,
            "curate job set after schema failure",
        )
        self.pass_check("schema.checkpoint", "checkpoint and branch heads unchanged; no downstream job")

        # Read-only investigation commands.
        inspected = self.cli_json("connector", "inspect", CONNECTOR_NAME, "--json")
        self.expect("schema.inspect", inspected.get("name"), CONNECTOR_NAME, "connector inspect name")
        self.expect("schema.inspect", inspected.get("sourceType"), "postgres", "connector inspect sourceType")
        raw_tree = self.fetch(f"{RAW_REPO}@{pre_raw}", "raw-inspect")
        manifest = json.loads((raw_tree / ".sandman" / "connector-manifest.json").read_bytes())
        self.expect(
            "schema.inspect",
            manifest.get("schemaFingerprint"),
            self.outcomes["schemaFingerprints"]["v1"],
            "committed manifest schema fingerprint",
        )
        self.pass_check("schema.inspect", "prior schema fingerprint retained; new source schema differs")

        # Explicit checkpoint reset records history and clears checkpoint/manifests.
        reset = self.cli_json(
            "connector", "reset-checkpoint", CONNECTOR_NAME, "--confirm", "--json"
        )
        reset_cp = reset.get("checkpoint") or {}
        self.expect("schema.reset", reset_cp.get("committedHead", ""), "", "reset committedHead")
        self.expect(
            "schema.reset",
            reset_cp.get("committedManifestDigest", ""),
            "",
            "reset committedManifestDigest",
        )
        history_path = self.state_dir / "connectors" / CONNECTOR_NAME / "resets.jsonl"
        self.require("schema.reset", history_path.is_file(), f"reset history missing: {history_path}")
        history = [
            json.loads(line)
            for line in history_path.read_text(encoding="utf-8").splitlines()
            if line.strip()
        ]
        self.require("schema.reset", len(history) >= 1, "reset history is empty")
        last = history[-1]
        self.expect("schema.reset", last.get("previousCommittedHead"), pre_raw, "reset history previous head")
        self.expect(
            "schema.reset",
            last.get("previousCommittedManifestDigest"),
            self.outcomes["states"]["v1"]["rawManifestSha256"],
            "reset history previous manifest digest",
        )
        self.expect("schema.reset", self.branch_head(RAW_REPO, "master"), pre_raw, "produced raw commit preserved")
        self.pass_check("schema.reset", f"history head={pre_raw}")

        # Fresh baseline on the widened schema.
        _proc, fresh = self.run_connector("schema.fresh.run", expect_success=True)
        self.expect("schema.fresh.run", fresh.get("state"), "succeeded", "fresh baseline state")
        fresh_commit = fresh.get("targetCommit")
        self.require("schema.fresh.run", isinstance(fresh_commit, str) and bool(fresh_commit), "missing fresh targetCommit")
        self.expect("schema.fresh.run", fresh.get("branchHeadBefore"), pre_raw, "fresh branchHeadBefore")
        counts = fresh.get("counts") or {}
        self.expect("schema.fresh.run", counts.get("rows"), 4, "fresh counts.rows")
        self.expect("schema.fresh.run", counts.get("added"), 4, "fresh counts.added")
        self.expect("schema.fresh.run", counts.get("files"), 3, "fresh counts.files")
        self.commits["schemaChange.raw"] = fresh_commit
        self.pass_check("schema.fresh.run", f"commit={fresh_commit} rows=4 files=3")

        self.verify_raw(f"{RAW_REPO}@master", "schemaChange", "raw-schema-change", "schema.raw.tree")

        self.flush_commit(f"{RAW_REPO}@master")
        job = self.find_new_job(PIPELINE_NAME, "schema.job.curate")
        self.expect("schema.job.curate", job.get("state"), "success", "post-baseline curate job state")
        self.check_passing_job(job["id"], "schema.job.curate", processed=0, skipped=3)
        self.expect(
            "schema.job.curate",
            self.branch_head(PIPELINE_NAME, "master"),
            pre_master,
            "curate@master after fresh baseline",
        )
        candidate_now = self.require_branch_head(PIPELINE_NAME, "candidate", "schema.candidate")
        self.commits["schemaChange.candidate"] = candidate_now
        self.verify_curated(
            f"{PIPELINE_NAME}@candidate",
            "schemaChange",
            "curated-schema-change",
            self.outcomes["contract"]["records"]["v1"],
            "schema.curated.tree",
        )
        self.pass_check("phase2", "schema_changed drill recovered as fresh baseline; curated dataset unchanged")

    def phase3_quality_failure_and_recovery(self) -> None:
        pre_raw = self.require_branch_head(RAW_REPO, "master", "quality.pre")
        pre_candidate = self.require_branch_head(PIPELINE_NAME, "candidate", "quality.pre")
        pre_master = self.require_branch_head(PIPELINE_NAME, "master", "quality.pre")
        pre_jobs = {j["id"] for j in self.jobs(PIPELINE_NAME)}

        self.apply_fixture("003-quality-failure.sql")
        self.expect(
            "quality.source.update",
            self.psql("SELECT count(*) FROM orders;").stdout.strip(),
            "5",
            "source row count after quality-failure update",
        )
        self.pass_check("quality.source.update", "row 1002 updated; row 1005 inserted with amount 0")
        _proc, run = self.run_connector("quality.connector.run", expect_success=True)
        self.expect("quality.connector.run", run.get("state"), "succeeded", "incremental run state")
        failure_commit = run.get("targetCommit")
        self.require(
            "quality.connector.run",
            isinstance(failure_commit, str) and bool(failure_commit),
            "missing incremental targetCommit",
        )
        self.expect("quality.connector.run", run.get("branchHeadBefore"), pre_raw, "incremental branchHeadBefore")
        counts = run.get("counts") or {}
        self.expect("quality.connector.run", counts.get("rows"), 2, "incremental counts.rows")
        self.expect("quality.connector.run", counts.get("added"), 1, "incremental counts.added")
        self.expect("quality.connector.run", counts.get("modified"), 1, "incremental counts.modified")
        self.expect("quality.connector.run", counts.get("files"), 2, "incremental counts.files")
        self.commits["qualityFailure.raw"] = failure_commit
        self.pass_check("quality.connector.run", f"commit={failure_commit} rows=2 +1 ~1 files=2")

        self.verify_raw(f"{RAW_REPO}@master", "qualityFailure", "raw-quality-failure", "quality.raw.tree")

        self.flush_commit(f"{RAW_REPO}@master")
        job = self.find_new_job(PIPELINE_NAME, "quality.job.curate")
        self.expect("quality.job.curate", job.get("state"), "failure", "failed quality job state")
        details = self.verify_quality_failure_job(job["id"], "quality.job.curate")
        quarantine_commit = details["quarantineCommit"]
        self.commits["quality.job"] = job["id"]

        # State invariants: candidate/master unchanged, no downstream job.
        self.expect(
            "quality.state",
            self.branch_head(PIPELINE_NAME, "candidate"),
            pre_candidate,
            "candidate after failed quality gate",
        )
        self.expect(
            "quality.state",
            self.branch_head(PIPELINE_NAME, "master"),
            pre_master,
            "master after failed quality gate",
        )
        self.expect(
            "quality.state",
            {j["id"] for j in self.jobs(PIPELINE_NAME)},
            pre_jobs | {job["id"]},
            "curate job set after failed quality gate",
        )
        self.pass_check("quality.state", "candidate/master unchanged; failed revision not published")

        # Quarantine branch and payload.
        q_head = self.require_branch_head(QUARANTINE_REPO, "quarantine-out", "quality.quarantineBranch")
        self.expect("quality.quarantineBranch", q_head, quarantine_commit, "quarantine branch head")
        q_tree = self.fetch(f"{QUARANTINE_REPO}@quarantine-out", "quality-quarantine")
        q_files = sorted(
            p.relative_to(q_tree).as_posix()
            for p in q_tree.rglob("*")
            if p.is_file() and not p.is_symlink()
        )
        self.require(
            "quality.quarantinePayload",
            bool(q_files) and all(rel.startswith(".quarantine/") for rel in q_files),
            f"quarantine files outside .quarantine: {q_files!r}",
        )
        payload_digest = tree_digest(q_tree, strip_prefix=".quarantine")
        self.digests["quarantine"] = payload_digest
        self.expect(
            "quality.quarantinePayload",
            payload_digest,
            self.outcomes["quarantine"]["payloadTreeSha256"],
            "quarantine staged payload digest",
        )
        payload_root = q_tree / ".quarantine"
        payload_orders = sorted(
            p.name for p in (payload_root / "orders").glob("shard-*.jsonl")
        ) if (payload_root / "orders").is_dir() else []
        self.expect(
            "quality.quarantinePayload",
            payload_orders,
            ["shard-02.jsonl", "shard-03.jsonl", "shard-12.jsonl", "shard-15.jsonl"],
            "quarantine payload shard files",
        )
        q_records = 0
        for rel in payload_orders:
            for line in (payload_root / "orders" / rel).read_text(encoding="utf-8").splitlines():
                if line.strip():
                    json.loads(line)
                    q_records += 1
        self.expect("quality.quarantinePayload", q_records, 5, "quarantine payload record count")
        q_check = self.run_python(
            self.exec_example / "scripts" / "check_orders.py",
            "--root",
            str(payload_root),
            check=False,
        )
        expected_failure = self.outcomes["states"]["qualityFailure"]["failureLine"]
        self.expect("quality.quarantinePayload", q_check.returncode, 1, "quarantine check_orders exit code")
        self.require(
            "quality.quarantinePayload",
            expected_failure in q_check.stderr
            and "check_orders: FAILED with 1 error(s)" in q_check.stderr,
            f"quarantine check_orders stderr unexpected: {q_check.stderr!r}",
        )
        self.quarantine_result = {
            "repository": QUARANTINE_REPO,
            "branch": "quarantine-out",
            "pathPrefix": ".quarantine",
            "commit": quarantine_commit,
            "payloadTreeSha256": payload_digest,
        }
        self.pass_check(
            "quality.quarantinePayload",
            f"digest={payload_digest} files=4 records=5",
        )

        self.contract_check_failure(
            f"{QUARANTINE_REPO}@quarantine-out",
            ".quarantine/orders/*.jsonl",
            "quality.quarantineContract",
        )

        # Recover from repaired source data; no quality/contract edits.
        self.apply_fixture("004-recovered.sql")
        self.expect(
            "recovered.source.update",
            self.psql("SELECT amount_cents FROM orders WHERE id = 1005;").stdout.strip(),
            "1299",
            "repaired source amount for row 1005",
        )
        self.pass_check("recovered.source.update", "row 1005 repaired to amount 1299")
        _proc, recovered = self.run_connector("recovered.connector.run", expect_success=True)
        self.expect("recovered.connector.run", recovered.get("state"), "succeeded", "recovery run state")
        recovered_commit = recovered.get("targetCommit")
        self.require(
            "recovered.connector.run",
            isinstance(recovered_commit, str) and bool(recovered_commit),
            "missing recovery targetCommit",
        )
        self.expect(
            "recovered.connector.run",
            recovered.get("branchHeadBefore"),
            failure_commit,
            "recovery branchHeadBefore",
        )
        counts = recovered.get("counts") or {}
        self.expect("recovered.connector.run", counts.get("rows"), 1, "recovery counts.rows")
        self.expect("recovered.connector.run", counts.get("added") or 0, 0, "recovery counts.added")
        self.expect("recovered.connector.run", counts.get("modified"), 1, "recovery counts.modified")
        self.expect("recovered.connector.run", counts.get("files"), 1, "recovery counts.files")
        self.commits["recovered.raw"] = recovered_commit
        self.pass_check("recovered.connector.run", f"commit={recovered_commit} rows=1 ~1 files=1")

        self.verify_raw(f"{RAW_REPO}@master", "recovered", "raw-recovered", "recovered.raw.tree")

        self.flush_commit(f"{RAW_REPO}@master")
        job = self.find_new_job(PIPELINE_NAME, "recovered.job.curate")
        self.expect("recovered.job.curate", job.get("state"), "success", "recovery curate job state")
        inspected = self.check_passing_job(job["id"], "recovered.job.curate", processed=1, skipped=3)
        candidate = self.require_branch_head(PIPELINE_NAME, "candidate", "recovered.candidate")
        self.expect("recovered.candidate", candidate, inspected.get("outputCommit"), "candidate == job outputCommit")
        self.commits["v2.curate"] = candidate
        self.verify_curated(
            f"{PIPELINE_NAME}@candidate",
            "recovered",
            "curated-recovered",
            self.outcomes["contract"]["records"]["v2"],
            "recovered.curated.tree",
        )
        self.contract_check_pass(
            f"{PIPELINE_NAME}@candidate",
            "orders/*.jsonl",
            self.outcomes["contract"]["records"]["v2"],
            "recovered.contract.check",
        )
        self.expect(
            "recovered.state",
            self.branch_head(PIPELINE_NAME, "master"),
            pre_master,
            "curate@master unchanged before promotion",
        )
        self.pass_check("phase3", "quality failure quarantined and recovered; v2 candidate validated")

    def phase4_promotion(self) -> None:
        v1_head = self.commits["v1.curate"]
        v2_source = self.commits["v2.curate"]
        expected_key = "data-engineering-orders-v2"
        plan = self.cli_json(
            "promote",
            "plan",
            f"{PIPELINE_NAME}@candidate",
            "--to",
            f"{PIPELINE_NAME}@master",
            "--validation-policy",
            "require",
            "--json",
        )
        self.expect("promote.plan", plan.get("action"), "promote", "plan action")
        self.expect("promote.plan", plan.get("dryRun"), True, "plan dryRun")
        self.expect("promote.plan", plan.get("applyable"), True, "plan applyable")
        self.expect("promote.plan", plan.get("blocking"), [], "plan blocking")
        self.expect("promote.plan", plan.get("expectedDestinationHead"), v1_head, "plan expectedDestinationHead")
        self.expect("promote.plan", plan.get("resultRevision"), v2_source, "plan resultRevision")
        validation = plan.get("validation") or {}
        self.expect("promote.plan", validation.get("outcome"), "passed", "plan validation outcome")
        plan_hash = plan.get("planHash")
        self.require(
            "promote.plan",
            isinstance(plan_hash, str) and re.fullmatch(r"[0-9a-f]{64}", plan_hash) is not None,
            f"plan hash invalid: {plan_hash!r}",
        )
        self.pass_check("promote.plan", f"planHash={plan_hash}")

        rec = self.cli_json(
            "promote",
            "apply",
            f"{PIPELINE_NAME}@candidate",
            "--to",
            f"{PIPELINE_NAME}@master",
            "--expect-head",
            v1_head,
            "--expect-plan",
            plan_hash,
            "--validation-policy",
            "require",
            "--idempotency-key",
            expected_key,
            "--json",
        )
        self.expect("promote.apply", rec.get("action"), "promote", "record action")
        self.expect("promote.apply", rec.get("status"), "completed", "record status")
        self.expect("promote.apply", rec.get("idempotencyKey"), expected_key, "record idempotencyKey")
        self.expect("promote.apply", rec.get("error"), None, "record error")
        result = rec.get("result") or {}
        self.expect("promote.apply", result.get("applied"), True, "result.applied")
        self.expect("promote.apply", result.get("branchMoved"), True, "result.branchMoved")
        destination = rec.get("destination") or {}
        self.expect("promote.apply", destination.get("priorHead"), v1_head, "destination.priorHead")
        self.expect("promote.apply", destination.get("resultingHead"), v2_source, "destination.resultingHead")
        self.expect("promote.apply", rec.get("resultRevision"), v2_source, "record resultRevision")
        rec_validation = rec.get("validation") or {}
        self.expect("promote.apply", rec_validation.get("outcome"), "passed", "record validation outcome")
        for check in rec_validation.get("checks") or []:
            if check.get("required") and check.get("status") in ("failed", "unavailable"):
                raise DriverError("promote.apply", f"required validation check failed: {check!r}")
        self.expect(
            "promote.apply",
            self.branch_head(PIPELINE_NAME, "master"),
            v2_source,
            "curate@master head after promotion",
        )
        self.pass_check("promote.apply", f"id={rec.get('id')} {v1_head}->{v2_source}")

        inspected = self.cli_json("promote", "inspect", rec["id"], "--json")
        self.expect("promote.inspect", inspected.get("id"), rec.get("id"), "inspected promotion id")
        self.expect("promote.inspect", inspected.get("action"), "promote", "inspected action")
        self.expect("promote.inspect", inspected.get("status"), "completed", "inspected status")
        listing = self.cli_json(
            "promote", "list", "--destination", f"{PIPELINE_NAME}@master", "--json"
        )
        records = listing.get("promotions") or listing.get("records") or []
        by_id = {r.get("id"): r for r in records if isinstance(r, dict)}
        self.require(
            "promote.list",
            rec.get("id") in by_id and by_id[rec.get("id")].get("status") == "completed",
            f"promotion record missing from destination list: {list(by_id)}",
        )
        self.pass_check("promote.audit", f"id={rec.get('id')} inspect+list completed")

        self.verify_curated(
            f"{PIPELINE_NAME}@master",
            "recovered",
            "curated-master-v2",
            self.outcomes["contract"]["records"]["v2"],
            "promote.master.tree",
        )
        self.promotions[PIPELINE_NAME] = {
            "id": rec.get("id"),
            "planHash": plan_hash,
            "priorHead": v1_head,
            "resultRevision": v2_source,
        }
        self.pass_check("phase4", f"v2 promoted to {PIPELINE_NAME}@master")

    # -- orchestration ----------------------------------------------------

    def execute(self) -> None:
        self.ensure_docker()
        self.prepare_staging()
        self.validate_offline_assets()
        self.start_postgres()
        self.start_daemon()
        self.setup_contract_and_connector()
        self.validate_and_apply_project()

        self.phase1_initial()
        self.phase2_schema_change()
        self.phase3_quality_failure_and_recovery()
        self.phase4_promotion()

        for path in (self.example, self.exec_example):
            if path.is_dir():
                for cache in path.rglob("__pycache__"):
                    shutil.rmtree(cache, ignore_errors=True)

    def summary(self, ok: bool) -> dict[str, Any]:
        data: dict[str, Any] = {
            "schemaVersion": SCHEMA_VERSION,
            "example": "postgres-docker-workflow",
            "connector": {
                "profile": "postgres",
                "name": CONNECTOR_NAME,
                "source": "docker",
            },
            "docker": self.docker_result,
            "skipped": self.skipped,
            "ok": ok,
            "checks": self.checks,
            "schema": self.schema_result,
            "digests": self.digests,
            "contract": self.contract_result,
            "commits": self.commits,
            "promotions": self.promotions,
            "quarantine": self.quarantine_result,
        }
        if self.skip_reason:
            data["skipReason"] = self.skip_reason
        if self.error is not None:
            data["error"] = {"check": self.error.check, "message": self.error.message}
        if self.args.keep_work:
            data["workDir"] = str(self.work)
            if self.stage_root is not None:
                data["stagingDir"] = str(self.stage_root)
        return data

    def cleanup(self) -> None:
        self.stop_daemon()
        self.stop_postgres()
        if not self.args.keep_work:
            shutil.rmtree(self.work, ignore_errors=True)
            if self.stage_root is not None:
                shutil.rmtree(self.stage_root, ignore_errors=True)
            self.stage_root = None
        for path in (self.example, self.exec_example):
            if path.is_dir():
                for cache in path.rglob("__pycache__"):
                    shutil.rmtree(cache, ignore_errors=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="run the opt-in PostgreSQL Docker workflow example end-to-end"
    )
    parser.add_argument("--sandman", default=None, help="path to the sandman CLI binary")
    parser.add_argument("--outcomes", default=None, help="expected outcomes manifest path")
    parser.add_argument(
        "--docker-image",
        default=DEFAULT_DOCKER_IMAGE,
        help=f"PostgreSQL Docker image (default {DEFAULT_DOCKER_IMAGE})",
    )
    parser.add_argument(
        "--require-docker",
        action="store_true",
        help="fail instead of skipping when Docker or the PostgreSQL image is unavailable",
    )
    parser.add_argument("--json", action="store_true", help="emit one schema-versioned JSON summary")
    parser.add_argument("--keep-work", action="store_true", help="keep the temporary work directory and state")
    args = parser.parse_args(argv)

    driver = Driver(args)
    ok = False
    try:
        driver.execute()
        ok = True
    except DriverUnavailable as exc:
        if args.require_docker:
            driver.error = exc
        else:
            driver.skipped = True
            driver.skip_reason = exc.message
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
        if driver.skipped:
            print(f"postgres-docker-workflow: SKIP: {driver.skip_reason}")
        else:
            for check in driver.checks:
                detail = f": {check['detail']}" if check.get("detail") else ""
                print(f"postgres-docker-workflow: {check['name']}{detail}")
            if ok:
                print("postgres-docker-workflow: OK")
    if not ok and driver.error is not None:
        print(
            f"postgres-docker-workflow: FAIL: {driver.error.check}: {driver.error.message}",
            file=sys.stderr,
        )
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
