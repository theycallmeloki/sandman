from __future__ import annotations

import base64
import hashlib
import http.client
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import time
import tracemalloc
import unittest
import uuid

from sandman import (
    ArtifactDeclaration,
    AuthenticationError,
    BadRequestError,
    BasicAuth,
    CommitStateError,
    ConflictError,
    Input,
    InvalidArgumentError,
    JobQuery,
    LogQuery,
    NotFoundError,
    OperationTimeoutError,
    PipelineSpec,
    Sandman,
    Transform,
)


REPO_ROOT = Path(__file__).resolve().parents[4]
INTEGRATION_ENABLED = os.environ.get("SANDMAN_TEST_INTEGRATION", "").lower() in {
    "1",
    "true",
    "yes",
}
AUTH_USER = "sdk-ops"
AUTH_PASSWORD = "py-sdk-it-sentinel-password"


def _find_daemon_binary() -> Path | None:
    configured = os.environ.get("SANDMAN_TEST_DAEMON") or os.environ.get("SANDMAN_BIN")
    if configured:
        path = Path(configured).expanduser()
        return path if path.is_file() and os.access(path, os.X_OK) else None
    candidate = REPO_ROOT / "sandman"
    if candidate.is_file() and os.access(candidate, os.X_OK):
        return candidate
    return None


def _free_port() -> int:
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]
    sock.close()
    return port


def _basic_header(user: str, password: str) -> str:
    token = base64.b64encode(f"{user}:{password}".encode("utf-8")).decode("ascii")
    return f"Basic {token}"


class RealDaemonHarness:
    def __init__(self, binary: Path) -> None:
        self.binary = binary
        self.state_dir = tempfile.mkdtemp(prefix="sandman-py-sdk-it-")
        self.log_path = Path(self.state_dir) / "daemon.log"
        self.pass_file = Path(self.state_dir) / "auth.pass"
        self.pass_file.write_text(AUTH_PASSWORD + "\n", encoding="utf-8")
        os.chmod(self.pass_file, 0o600)
        self.port = _free_port()
        self.addr = f"127.0.0.1:{self.port}"
        self.url = f"http://{self.addr}"
        self.process: subprocess.Popen[bytes] | None = None
        self._log_handle = None

    def start(self) -> None:
        env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith("SANDMAN_")
        }
        self._log_handle = open(self.log_path, "wb")
        args = [
            str(self.binary),
            "daemon",
            "-port",
            str(self.port),
            "-state",
            self.state_dir,
            "-name",
            f"py-sdk-it-{os.getpid()}-{uuid.uuid4().hex[:6]}",
            "-runner",
            "process",
            "-auth-user",
            AUTH_USER,
            "-auth-password-file",
            str(self.pass_file),
        ]
        self.process = subprocess.Popen(
            args,
            env=env,
            stdout=self._log_handle,
            stderr=subprocess.STDOUT,
            stdin=subprocess.DEVNULL,
        )
        deadline = time.monotonic() + float(
            os.environ.get("SANDMAN_TEST_TIMEOUT_SECONDS", "20")
        )
        last_error = ""
        while time.monotonic() < deadline:
            if self.process.poll() is not None:
                self._log_handle.flush()
                log = self.log_path.read_text(encoding="utf-8", errors="replace")[-4000:]
                raise RuntimeError(
                    f"daemon exited with {self.process.returncode}:\n{log}"
                )
            try:
                conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=1.0)
                conn.request(
                    "GET",
                    "/api/v1/version",
                    headers={"Authorization": _basic_header(AUTH_USER, AUTH_PASSWORD)},
                )
                resp = conn.getresponse()
                resp.read()
                conn.close()
                if resp.status == 200:
                    return
                last_error = f"HTTP {resp.status}"
            except OSError as exc:
                last_error = str(exc)
            time.sleep(0.05)
        self.stop()
        log = self.log_path.read_text(encoding="utf-8", errors="replace")[-4000:]
        raise RuntimeError(f"daemon did not become ready ({last_error}):\n{log}")

    def stop(self) -> None:
        if self.process is not None:
            if self.process.poll() is None:
                self.process.terminate()
                try:
                    self.process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    self.process.kill()
                    self.process.wait(timeout=5)
            self.process = None
        if self._log_handle is not None:
            try:
                self._log_handle.close()
            except Exception:
                pass
            self._log_handle = None
        shutil.rmtree(self.state_dir, ignore_errors=True)


class RealDaemonIntegrationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        if not INTEGRATION_ENABLED and not os.environ.get("SANDMAN_TEST_DAEMON"):
            raise unittest.SkipTest(
                "real-daemon integration tests are opt-in: set SANDMAN_TEST_INTEGRATION=1 "
                "(requires a sandman binary at the repo root or SANDMAN_TEST_DAEMON=/path/to/sandman)"
            )
        binary = _find_daemon_binary()
        if binary is None:
            raise unittest.SkipTest(
                "no sandman daemon binary found; build with `go build -o sandman .` "
                "or set SANDMAN_TEST_DAEMON=/path/to/sandman"
            )
        cls.harness = RealDaemonHarness(binary)
        cls.harness.start()

    @classmethod
    def tearDownClass(cls) -> None:
        harness = getattr(cls, "harness", None)
        if harness is not None:
            harness.stop()

    def setUp(self) -> None:
        self.client = Sandman(
            addr=self.harness.addr,
            auth=BasicAuth(AUTH_USER, password_file=self.harness.pass_file),
        )
        self.addCleanup(self.client.close)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.repo_name = f"it-{uuid.uuid4().hex[:10]}"

    def _cleanup_repo(self, name: str) -> None:
        try:
            self.client.repos.delete(name, force=True)
        except Exception:
            pass

    def _new_repo(self) -> tuple[object, str]:
        name = self.repo_name
        self.addCleanup(self._cleanup_repo, name)
        return self.client.repos.create(name), name

    def test_version_auth_and_redaction(self) -> None:
        version = self.client.system.version().version
        self.assertTrue(version)
        self.assertEqual(self.client.server_version(), version)
        self.assertEqual(self.client.sdk_version, "0.1.0")
        self.assertNotIn(AUTH_PASSWORD, repr(self.client))
        log_text = self.harness.log_path.read_text(encoding="utf-8", errors="replace")
        self.assertNotIn(AUTH_PASSWORD, log_text)

        # Wrong and missing credentials map to AuthenticationError, redacted.
        wrong_secret = "wrong-sentinel-secret"
        wrong = Sandman(
            addr=self.harness.url,
            auth=BasicAuth(AUTH_USER, password=wrong_secret),
        )
        with self.assertRaises(AuthenticationError) as ctx:
            wrong.repos.list()
        self.assertEqual(ctx.exception.status, 401)
        self.assertEqual(ctx.exception.code, "unauthorized")
        self.assertEqual(ctx.exception.exit_code, 1)
        self.assertIsNotNone(ctx.exception.www_authenticate)
        self.assertNotIn(wrong_secret, ctx.exception.message)
        self.assertNotIn(wrong_secret, str(ctx.exception.to_error_envelope()))

        anonymous = Sandman(addr=self.harness.url)
        with self.assertRaises(AuthenticationError):
            anonymous.repos.list()

    def test_repo_commit_branch_and_file_lifecycle(self) -> None:
        repo, name = self._new_repo()
        self.assertEqual(repo.name, name)
        with self.assertRaises(BadRequestError):
            self.client.repos.create(name)
        inspected = repo.inspect()
        self.assertEqual(inspected.name, name)
        self.assertIn(name, [r.name for r in self.client.repos.list()])
        self.assertEqual(self.client.repos.open(name).name, name)
        self.assertEqual(self.client.repos.open_or_create(name).name, name)

        local = Path(self.tmp.name) / "upload item.csv"
        local.write_bytes(b"a,b\n1,2\n")
        with repo.commit(description="integration commit") as tx:
            tx.put_bytes("dir/a b.txt", b"bytes-data")
            tx.put_text("dir/unicode-ü.txt", "héllo")
            tx.put_file(local, "dir/upload item.csv")
            tx.put_stream("stream.bin", (b"ab" for _ in range(4)))
            tx.append_stream("log.txt", b"one,")
            tx.append_stream("log.txt", b"two")
            tx.put_text("delete-me.txt", "gone")
            tx.delete_file("delete-me.txt")
            self.assertEqual(tx.get_bytes("dir/a b.txt"), b"bytes-data")
            self.assertEqual(tx.get_bytes("dir/unicode-ü.txt"), "héllo".encode())
            self.assertEqual(tx.get_bytes("dir/upload item.csv"), b"a,b\n1,2\n")
            self.assertEqual(tx.get_bytes("stream.bin"), b"abababab")
            self.assertEqual(tx.get_bytes("log.txt"), b"one,two")
            self.assertEqual(
                {f.path for f in tx.list_files()},
                {
                    "dir/a b.txt",
                    "dir/unicode-ü.txt",
                    "dir/upload item.csv",
                    "stream.bin",
                    "log.txt",
                },
            )
        commit_id = tx.id
        self.assertTrue(tx.is_finished)
        finished = self.client.commits.inspect(commit_id)
        self.assertTrue(finished.finished)
        self.assertEqual(finished.description, "integration commit")
        self.assertEqual(repo.head_commit_id(), commit_id)
        self.assertIsNotNone(finished.created_at)
        self.assertIsNotNone(finished.created_at.tzinfo)

        # Download to a file and verify the typed result and bytes.
        dest = Path(self.tmp.name) / "downloaded.bin"
        fetch = self.client.commits.download(commit_id, "stream.bin", dest)
        self.assertEqual(dest.read_bytes(), b"abababab")
        self.assertEqual(fetch.size, 8)
        self.assertEqual(fetch.digest, hashlib.sha256(b"abababab").hexdigest())
        with self.assertRaises(FileExistsError):
            self.client.commits.download(commit_id, "stream.bin", dest)
        fetch2 = self.client.commits.download(commit_id, "stream.bin", dest, overwrite=True)
        self.assertEqual(fetch2.digest, fetch.digest)

        with self.client.commits.open_file(commit_id, "stream.bin", chunk_size=3) as reader:
            self.assertEqual(b"".join(reader.iter_chunks()), b"abababab")
        with self.assertRaises(NotFoundError):
            self.client.commits.get_bytes(commit_id, "missing.txt")

        # Branches and history.
        repo.create_branch("dev", commit_id)
        self.assertEqual(repo.branch("dev").head, commit_id)
        self.assertIn("dev", [b.branch for b in repo.branches()])
        dev_tx = self.client.commits.open(name, branch="dev")
        dev_tx.put_text("dev.txt", "dev branch")
        dev_tx.finish()
        history = repo.history("dev")
        self.assertEqual([c.id for c in history], [commit_id, dev_tx.id])
        repo.delete_branch("dev")
        with self.assertRaises(NotFoundError):
            repo.branch("dev")

        # Copy across commits and file history.
        copy_tx = repo.commit()
        copy_tx.copy_from("copied.txt", commit_id, "stream.bin")
        self.assertEqual(copy_tx.get_bytes("copied.txt"), b"abababab")
        copy_tx.finish()
        hist = self.client.commits.file_history(copy_tx.id, "copied.txt")
        self.assertEqual(len(hist), 1)
        self.assertEqual(hist[0].size, 8)

        with self.assertRaises(NotFoundError):
            self.client.commits.inspect("0000000000000000")
        repo.delete(force=True)
        with self.assertRaises(NotFoundError):
            repo.inspect()

    def test_commit_abandon_and_stale_head_conflict(self) -> None:
        repo, _ = self._new_repo()
        with repo.commit() as base_tx:
            base_tx.put_text("base.txt", "base")
        base_id = base_tx.id

        # Body exception abandons the open commit and propagates.
        with self.assertRaises(ValueError):
            with repo.commit() as failed_tx:
                failed_tx.put_text("partial.txt", "oops")
                failed_id = failed_tx.id
                raise ValueError("boom in body")
        with self.assertRaises(NotFoundError):
            self.client.commits.inspect(failed_id)

        # Stale-head conflict leaves the open commit addressable.
        first = repo.commit(description="first")
        second = repo.commit(description="second")
        second.put_text("second.txt", "wins")
        second.finish()
        self.assertEqual(repo.head_commit_id(), second.id)
        first.put_text("first.txt", "loses")
        with self.assertRaises(ConflictError) as ctx:
            first.finish()
        conflict = ctx.exception
        self.assertEqual(conflict.status, 409)
        self.assertEqual(conflict.repo, repo.name)
        self.assertEqual(conflict.branch, "master")
        self.assertEqual(conflict.expected_head, base_id)
        self.assertEqual(conflict.actual_head, second.id)
        self.assertTrue(first.is_open)
        self.assertFalse(first.is_finished)
        still_open = self.client.commits.inspect(first.id)
        self.assertFalse(still_open.finished)
        self.assertEqual(repo.head_commit_id(), second.id)
        first.abandon()
        self.assertFalse(first.is_open)
        with self.assertRaises(CommitStateError):
            first.finish()
        with self.assertRaises(CommitStateError):
            first.put_text("x", "y")

        # Explicitly empty commits decode with empty=True.
        empty_tx = self.client.commits.open(repo.name)
        finished_empty = empty_tx.finish(empty=True)
        self.assertTrue(finished_empty.empty)
        self.assertTrue(self.client.commits.inspect(empty_tx.id).empty)

    def test_large_file_streaming_bounded_client_memory(self) -> None:
        mb = int(os.environ.get("SANDMAN_TEST_LARGE_MB", "8"))
        total = mb * 1024 * 1024

        def chunks():
            remaining = total
            index = 0
            while remaining > 0:
                size = min(512 * 1024, remaining)
                seed = f"blk-{index:06d}-".encode("ascii")
                fill = (seed * ((size // len(seed)) + 1))[:size]
                index += 1
                remaining -= size
                yield fill

        expected = hashlib.sha256()
        for chunk in chunks():
            expected.update(chunk)
        expected_digest = expected.hexdigest()

        repo, _ = self._new_repo()
        local = Path(self.tmp.name) / "large.bin"
        with open(local, "wb") as handle:
            for chunk in chunks():
                handle.write(chunk)
        self.assertEqual(local.stat().st_size, total)

        tx = repo.commit(description="large stream")
        tracemalloc.start()
        try:
            tx.put_file(local, "large.bin")
            upload_peak = tracemalloc.get_traced_memory()[1]
        finally:
            tracemalloc.stop()
        self.assertLess(
            upload_peak,
            total // 2,
            f"put_file peak {upload_peak} bytes should be below half of {total}",
        )
        tx.finish()
        files = {f.path: f for f in self.client.commits.list_files(tx.id)}
        self.assertIn("large.bin", files)
        self.assertEqual(files["large.bin"].size, total)

        dest = Path(self.tmp.name) / "large-download.bin"
        tracemalloc.start()
        try:
            fetch = self.client.commits.download(tx.id, "large.bin", dest)
            download_peak = tracemalloc.get_traced_memory()[1]
        finally:
            tracemalloc.stop()
        self.assertLess(
            download_peak,
            total // 2,
            f"download peak {download_peak} bytes should be below half of {total}",
        )
        self.assertEqual(fetch.size, total)
        self.assertEqual(fetch.digest, expected_digest)
        got = hashlib.sha256()
        with open(dest, "rb") as handle:
            while True:
                piece = handle.read(1024 * 1024)
                if not piece:
                    break
                got.update(piece)
        self.assertEqual(got.hexdigest(), expected_digest)


    def test_pipeline_run_logs_and_artifacts_against_real_daemon(self) -> None:
        repo, repo_name = self._new_repo()
        pipeline_name = f"pipe-{uuid.uuid4().hex[:10]}"

        def cleanup_pipeline() -> None:
            try:
                self.client.pipelines.stop(pipeline_name)
            except Exception:
                pass
            try:
                self.client.pipelines.delete(pipeline_name, force=True)
            except Exception:
                pass

        self.addCleanup(cleanup_pipeline)

        spec = PipelineSpec(
            name=pipeline_name,
            description="integration pipeline",
            input=Input(name="training_files", repo=repo_name, glob="/*.csv"),
            transform=Transform(
                image="python:3.12-slim",
                cmd=[
                    "sh",
                    "-c",
                    "echo hello-log-line; echo report-data > report.txt",
                ],
            ),
            output_branch="master",
        )
        # Create the pipeline over an empty repo so no job starts yet.
        self.client.pipelines.create(spec)
        self.assertIn(
            pipeline_name,
            [info.name for info in self.client.pipelines.list()],
        )
        inspected = self.client.pipelines.inspect(pipeline_name)
        self.assertEqual(inspected.name, pipeline_name)
        self.assertIsNotNone(inspected.transform)
        self.assertEqual(inspected.input.repo, repo_name)

        # Invalid/duplicate spec is a typed API error, not a transport error.
        with self.assertRaises(BadRequestError) as dup_ctx:
            self.client.pipelines.create(spec)
        self.assertEqual(dup_ctx.exception.status, 400)
        self.assertEqual(dup_ctx.exception.code, "api_error")

        # Stop/start are lifecycle operations over the HTTP API.
        self.client.pipelines.stop(pipeline_name)
        self.assertTrue(self.client.pipelines.inspect(pipeline_name).stopped)
        self.client.pipelines.start(pipeline_name)
        self.assertFalse(self.client.pipelines.inspect(pipeline_name).stopped)

        # Committing input triggers the pipeline's normal job.
        with repo.commit(description="pipeline input") as tx:
            tx.put_text("input.csv", "a,b\n1,2\n")
        input_commit = tx.id

        # The trigger watcher is asynchronous: await the spawned job.
        deadline = time.monotonic() + 10.0
        triggered = []
        while time.monotonic() < deadline:
            triggered = list(
                self.client.jobs.iter(
                    JobQuery(pipeline=pipeline_name), page_size=10
                )
            )
            if triggered:
                break
            time.sleep(0.05)
        self.assertTrue(triggered, "pipeline commit did not trigger a job")
        job = triggered[0]
        terminal = self.client.jobs.wait(job.id, timeout=30.0)
        self.assertEqual(terminal.id, job.id)
        self.assertEqual(terminal.state, "success", terminal.reason)

        logs = self.client.jobs.logs(LogQuery(job_id=job.id, limit=100))
        self.assertIn("hello-log-line", logs.lines)

        # Artifact declaration on the terminal job captures out/report.txt.
        self.client.jobs.declare_artifacts(
            job.id, ArtifactDeclaration(paths=["report.txt"], source="out")
        )
        manifest = self.client.jobs.artifacts(job.id)
        self.assertEqual(manifest.schema_version, 1)
        by_path = {artifact.path: artifact for artifact in manifest.artifacts}
        self.assertIn("report.txt", by_path)
        artifact = by_path["report.txt"]
        self.assertEqual(artifact.availability, "available")
        self.assertEqual(artifact.size, len(b"report-data\n"))

        dest = Path(self.tmp.name) / "report.txt"
        fetch = self.client.jobs.download_artifact(job.id, "report.txt", dest)
        self.assertEqual(dest.read_bytes(), b"report-data\n")
        self.assertEqual(fetch.digest, artifact.digest)
        self.assertTrue(fetch.verified)

        with self.assertRaises(NotFoundError):
            self.client.jobs.artifact_bytes(job.id, "missing.txt")

        # Job query pagination includes the triggered job.
        page = self.client.jobs.list(JobQuery(pipeline=pipeline_name, limit=1))
        self.assertGreaterEqual(page.total, 1)

        # A manual run is a new job distinct from the triggered job.
        manual_job = self.client.pipelines.run(
            pipeline_name, provenance=[input_commit]
        )
        self.assertEqual(manual_job.pipeline, pipeline_name)
        manual_terminal = self.client.jobs.wait(manual_job.id, timeout=30.0)
        self.assertEqual(manual_terminal.id, manual_job.id)
        self.assertIn(manual_terminal.state, {"success", "failure"})

        # Cancelling a terminal job is either idempotent or a typed error.
        try:
            self.client.jobs.cancel(job.id)
        except (BadRequestError, ConflictError):
            pass

        self.client.pipelines.delete(pipeline_name, force=True)
        with self.assertRaises(NotFoundError):
            self.client.pipelines.inspect(pipeline_name)

    def test_flush_wait_and_validation_against_real_daemon(self) -> None:
        repo, _ = self._new_repo()
        with repo.commit() as tx:
            tx.put_text("a.txt", "a")
        commit_id = tx.id

        result = self.client.jobs.flush(commit_id, timeout=5.0)
        self.assertEqual(result.jobs, ())
        self.assertFalse(result.timed_out)

        with self.assertRaises(OperationTimeoutError) as timeout_ctx:
            self.client.jobs.flush("0000000000000000", timeout=0.2)
        self.assertEqual(timeout_ctx.exception.code, "operation_failed")
        self.assertEqual(timeout_ctx.exception.jobs, ())

        with self.assertRaises(NotFoundError):
            self.client.jobs.wait("0000000000000000", timeout=0.1)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.wait("0000000000000000", timeout=0)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.flush(commit_id, timeout=0)
        with self.assertRaises(InvalidArgumentError):
            self.client.commits.get_bytes(commit_id, "../escape")
        with self.assertRaises(InvalidArgumentError):
            with repo.commit() as bad_tx:
                bad_tx.put_bytes("/absolute", b"x")


if __name__ == "__main__":
    unittest.main()
