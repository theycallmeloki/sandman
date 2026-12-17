from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from sandman import (
    BadRequestError,
    BasicAuth,
    CommitConflictError,
    CommitStateError,
    ConflictError,
    InvalidArgumentError,
    NotFoundError,
    OperationTimeoutError,
    ProtocolError,
    RebaseRequest,
    RebaseResult,
    RecoverRequest,
    RecoverResult,
    RetryPolicy,
    Sandman,
    ServerError,
    UnsupportedFeatureError,
    UsageError,
)

try:
    from tests.fake_sandman import FakeSandmanBackend
    from tests.helpers import FakeServer
except ImportError:  # pragma: no cover
    from fake_sandman import FakeSandmanBackend
    from helpers import FakeServer


class FakeClientTestCase(unittest.TestCase):
    def setUp(self) -> None:
        self.backend = FakeSandmanBackend()
        self.server = FakeServer(self.backend).__enter__()
        self.addCleanup(self.server.__exit__, None, None, None)
        self.client = Sandman(addr=self.server.url)
        self.addCleanup(self.client.close)

    def tearDown(self) -> None:
        self.assertEqual(self.server.errors, [])


class RepoAndBranchTests(FakeClientTestCase):
    def test_repo_lifecycle_and_typed_responses(self) -> None:
        self.assertEqual(self.client.repos.list(), [])
        handle = self.client.repos.create("raw")
        self.assertIsNotNone(handle)
        self.assertEqual(handle.name, "raw")
        repo = handle.inspect()
        self.assertEqual(repo.name, "raw")
        self.assertEqual(repo.size_bytes, 0)
        self.assertEqual(repo.branches, ())

        opened = self.client.repos.open("raw")
        self.assertEqual(opened.name, "raw")
        self.assertEqual([r.name for r in self.client.repos.list()], ["raw"])

        # open_or_create GETs first and does not POST an existing repo.
        before = len(self.server.requests)
        same = self.client.repos.open_or_create("raw")
        self.assertEqual(same.name, "raw")
        self.assertEqual([r.method for r in self.server.requests[before:]], ["GET"])

        # Missing repo: typed NotFoundError with envelope.
        with self.assertRaises(NotFoundError) as ctx:
            self.client.repos.open("missing")
        self.assertEqual(ctx.exception.status, 404)
        self.assertEqual(ctx.exception.code, "not_found")
        self.assertEqual(ctx.exception.exit_code, 1)
        self.assertEqual(
            ctx.exception.to_error_envelope()["error"]["status"], 404
        )
        # open_or_create GETs then POSTs for a missing repo.
        before = len(self.server.requests)
        created = self.client.repos.open_or_create("second")
        self.assertEqual(created.name, "second")
        methods = [r.method for r in self.server.requests[before:]]
        self.assertEqual(methods, ["GET", "POST"])

        # Duplicate create maps 400 to BadRequestError.
        with self.assertRaises(BadRequestError) as dup:
            self.client.repos.create("raw")
        self.assertEqual(dup.exception.status, 400)

        # delete force passes ?force=1.
        before = len(self.server.requests)
        self.client.repos.delete("second", force=True)
        self.assertEqual(self.server.requests[before].query_one("force"), "1")
        with self.assertRaises(NotFoundError):
            self.client.repos.delete("second")

    def test_branches_head_history_and_delete(self) -> None:
        repo = self.client.repos.create("raw")
        with repo.commit(description="base") as tx:
            tx.put_text("a.txt", "one")
        base = tx.id
        self.assertEqual(repo.head_commit_id(), base)
        self.assertEqual(repo.head().id, base)
        self.assertEqual(repo.branch("master").head, base)
        self.assertEqual(repo.inspect().branches, ("master",))

        # New branch at base and a commit on it.
        repo.create_branch("dev", base)
        self.assertIn("dev", [b.branch for b in repo.branches()])
        dev_commit = self.client.commits.open("raw", branch="dev")
        dev_commit.put_text("b.txt", "two")
        dev_commit.finish()
        self.assertEqual(repo.head_commit_id("dev"), dev_commit.id)
        history = repo.history("dev")
        self.assertEqual([c.id for c in history], [base, dev_commit.id])
        # brief=1 is used for parent inspections.
        brief_requests = [
            r for r in self.server.requests if r.method == "GET" and r.query_one("brief") == "1"
        ]
        self.assertTrue(brief_requests)
        repo.delete_branch("dev")
        self.assertNotIn("dev", [b.branch for b in repo.branches()])
        with self.assertRaises(BadRequestError):
            repo.delete_branch("master")

    def test_open_file_and_history_and_diff(self) -> None:
        repo = self.client.repos.create("raw")
        with repo.commit() as tx:
            tx.put_text("dir/a.txt", "alpha")
            tx.put_text("dir/b.log", "bravo")
            tx.put_text("top.txt", "top")
        first = tx.id
        files = self.client.commits.list_files(first)
        self.assertEqual([f.path for f in files], ["dir/a.txt", "dir/b.log", "top.txt"])
        self.assertEqual(files[0].size, 5)
        globbed = self.client.commits.list_files(first, glob="dir/*")
        self.assertEqual([f.path for f in globbed], ["dir/a.txt", "dir/b.log"])
        self.assertEqual(self.server.requests[-1].query_one("glob"), "dir/*")
        self.assertEqual(self.client.commits.get_bytes(first, "dir/a.txt"), b"alpha")
        with self.client.commits.open_file(first, "dir/a.txt") as reader:
            chunks = list(reader.iter_chunks(chunk_size=2))
        self.assertEqual(b"".join(chunks), b"alpha")
        self.assertEqual(len(chunks), 3)

        # file_history walks ancestry newest-first.
        third = repo.commit()
        third.delete_file("top.txt")
        third.put_text("dir/a.txt", "alpha2")
        third.put_text("top.txt", "top2")
        third.finish()
        history = self.client.commits.file_history(third.id, "dir/a.txt")
        self.assertEqual([h.size for h in history], [6, 5])
        self.assertEqual(self.server.requests[-1].query_one("history"), "1")
        self.assertEqual(self.server.requests[-1].query_one("limit"), "-1")

        diff = self.client.commits.diff(first)
        self.assertEqual(diff.commit_id, first)
        self.assertTrue(diff.finished)
        self.assertTrue(diff.clean)


class CommitTransactionTests(FakeClientTestCase):
    def test_context_manager_finishes_clean_body_and_abandons_on_error(self) -> None:
        repo = self.client.repos.create("raw")
        with repo.commit(description="ingest", branch="master") as tx:
            self.assertTrue(tx.is_open)
            self.assertIsNotNone(tx.id)
            tx.put_text("a.txt", "hello")
            tx.put_bytes("b.bin", b"\x00\x01\x02")
            tx.put_text("empty.txt", "")
        self.assertTrue(tx.is_finished)
        self.assertFalse(tx.is_open)
        inspected = self.client.commits.inspect(tx.id)
        self.assertTrue(inspected.finished)
        self.assertEqual(inspected.description, "ingest")
        self.assertEqual(repo.head_commit_id(), tx.id)
        # Lifecycle guards after finish.
        with self.assertRaises(CommitStateError):
            tx.put_bytes("x", b"y")
        with self.assertRaises(CommitStateError):
            tx.finish()
        with self.assertRaises(CommitStateError):
            tx.abandon()
        with self.assertRaises(CommitStateError):
            with tx:
                pass

        # Body exception abandons the open commit and propagates the error.
        before_requests = len(self.server.requests)
        with self.assertRaises(ValueError):
            with repo.commit() as failed_tx:
                failed_tx.put_text("partial.txt", "oops")
                failed_id = failed_tx.id
                raise ValueError("body failed")
        self.assertFalse(failed_tx.is_open)
        with self.assertRaises(NotFoundError):
            self.client.commits.inspect(failed_id)
        new_requests = self.server.requests[before_requests:]
        self.assertIn("DELETE", [r.method for r in new_requests])
        finish_requests = [
            r for r in new_requests if r.path.endswith("/finish")
        ]
        self.assertEqual(finish_requests, [])

    def test_abandon_failure_never_masks_body_exception(self) -> None:
        repo = self.client.repos.create("raw")
        self.backend.fail_delete_commits = True
        with self.assertRaises(ValueError) as ctx:
            with repo.commit() as tx:
                raise ValueError("original body error")
        self.assertEqual(str(ctx.exception), "original body error")
        self.assertTrue(tx.is_open)
        # The open commit is still addressable.
        self.assertFalse(self.client.commits.inspect(tx.id).finished)

    def test_stale_head_conflict_leaves_commit_open(self) -> None:
        repo = self.client.repos.create("raw")
        with repo.commit() as base_tx:
            base_tx.put_text("base.txt", "base")
        base_id = base_tx.id

        tx = repo.commit(description="first")
        first_tx_id = tx.id
        second = repo.commit(description="second")
        second.put_text("second.txt", "wins")
        second.finish()
        self.assertEqual(repo.head_commit_id(), second.id)

        tx.put_text("first.txt", "loses")
        with self.assertRaises(ConflictError) as ctx:
            tx.finish()
        conflict = ctx.exception
        self.assertEqual(conflict.status, 409)
        self.assertEqual(conflict.repo, "raw")
        self.assertEqual(conflict.branch, "master")
        self.assertEqual(conflict.expected_head, base_id)
        self.assertEqual(conflict.actual_head, second.id)
        self.assertEqual(conflict.code, "api_error")
        self.assertIn("stale branch head", conflict.message)
        # No automatic retry or rebase, and the commit stays open for recovery.
        self.assertTrue(tx.is_open)
        self.assertFalse(tx.is_finished)
        self.assertEqual(tx.id, first_tx_id)
        still_open = self.client.commits.inspect(tx.id)
        self.assertFalse(still_open.finished)
        self.assertEqual(repo.head_commit_id(), second.id)
        self.assertFalse(
            any(
                r.method == "DELETE" and tx.id in r.path
                for r in self.server.requests
            )
        )
        # Context-manager clean exit also propagates ConflictError without abandoning.
        tx2 = repo.commit()
        tx3 = repo.commit()
        tx3.put_text("ahead.txt", "ahead")
        tx3.finish()
        with self.assertRaises(ConflictError):
            with tx2:
                tx2.put_text("x", "y")
        self.assertTrue(tx2.is_open)
        self.assertFalse(self.client.commits.inspect(tx2.id).finished)

    def test_explicit_lifecycle_and_empty_flag(self) -> None:
        repo = self.client.repos.create("raw")
        tx = repo.commit(description="desc")
        tx.put_text("x", "one")
        finished = tx.finish(description="final desc", empty=True)
        self.assertTrue(finished.finished)
        self.assertEqual(finished.description, "final desc")
        self.assertTrue(finished.empty)
        self.assertEqual(tx.description, "final desc")

        tx2 = repo.commit()
        tx2.abandon()
        self.assertFalse(tx2.is_open)
        with self.assertRaises(CommitStateError):
            tx2.abandon()
        with self.assertRaises(CommitStateError):
            tx2.put_text("x", "y")

        # repo.commit(empty=True) uses empty on clean context-manager exit.
        with repo.commit(branch="master", empty=True) as empty_tx:
            pass
        self.assertTrue(self.client.commits.inspect(empty_tx.id).empty)

    def test_start_commit_repo_defaults_branch(self) -> None:
        self.client.repos.create("raw")
        tx = self.client.commits.open("raw", branch="", description=None)
        self.assertEqual(tx.branch, "master")
        self.assertEqual(tx.repo, "raw")
        self.assertTrue(tx.is_open)
        tx.finish()


class FileOperationTests(FakeClientTestCase):
    def setUp(self) -> None:
        super().setUp()
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.repo = self.client.repos.create("raw")

    def test_put_get_copy_delete_and_append(self) -> None:
        local = Path(self.tmp.name) / "local file with spaces.txt"
        local.write_bytes(b"from local file\n")
        with self.repo.commit() as tx:
            tx.put_bytes("dir/a b.txt", b"bytes-data")
            tx.put_text("dir/unicode-ü.txt", "héllo wörld")
            tx.put_file(local, "dir/copied name.txt")
            tx.put_file(local)  # default remote path is basename
            tx.put_stream("gen.bin", (b"ab" for _ in range(3)))
            tx.put_stream("sized.bin", b"12345", size=5)
            with self.assertRaises(InvalidArgumentError):
                tx.put_stream("bad.bin", b"123", size=2)
            with self.assertRaises(InvalidArgumentError):
                tx.put_stream("badstr.bin", "text")
            tx.append_stream("log.txt", b"one,")
            tx.append_stream("log.txt", (chunk for chunk in [b"two,", b"three"]))
            tx.put_bytes("to-delete.txt", b"gone")
            tx.delete_file("to-delete.txt")
            # copy_from across commits is tested below.
            self.assertEqual(tx.get_bytes("dir/a b.txt"), b"bytes-data")
            self.assertEqual(tx.get_bytes("log.txt"), b"one,two,three")
            listed = {f.path for f in tx.list_files()}
            self.assertIn("dir/a b.txt", listed)
            self.assertIn("dir/unicode-ü.txt", listed)
            self.assertIn(local.name, listed)

        second = self.repo.commit()
        second.put_text("src.txt", "source content")
        second.delete_file("src.txt")
        second.finish()

        # Need a commit with source content to copy from.
        third = self.repo.commit()
        third.put_text("source.txt", "copied content")
        third.finish()

        with self.repo.commit() as copy_tx:
            copy_tx.copy_from("dest.txt", third.id, "source.txt")
            self.assertEqual(copy_tx.get_bytes("dest.txt"), b"copied content")
            with self.assertRaises(BadRequestError):
                copy_tx.copy_from("dest.txt", third.id, "source.txt")
            copy_tx.copy_from("dest.txt", third.id, "source.txt", overwrite=True)
            copy_tx.delete_file("dest.txt")
            with self.assertRaises(NotFoundError):
                copy_tx.get_bytes("dest.txt")
            # copy request carried the raw source commit id and path.
        copy_requests = [
            r for r in self.server.requests
            if r.method == "POST" and r.path.endswith("/files/dest.txt")
        ]
        self.assertTrue(copy_requests)
        self.assertEqual(json.loads(copy_requests[0].body), {"srcCommit": third.id, "srcPath": "source.txt"})
        self.assertIsNone(copy_requests[0].query_one("overwrite"))
        self.assertEqual(copy_requests[2].query_one("overwrite"), "1")

        # Path encoding preserves separators and percent-encodes segments.
        encoded_paths = [
            r.path
            for r in self.server.requests
            if r.method == "PUT"
        ]
        self.assertTrue(any("dir/a%20b.txt" in p for p in encoded_paths))
        self.assertTrue(any("dir/unicode-%C3%BC.txt" in p for p in encoded_paths))
        # Generated stream without size is sent chunked.
        gen_put = [
            r for r in self.server.requests
            if r.method == "PUT" and r.path.endswith("/gen.bin")
        ][0]
        self.assertTrue(gen_put.chunked)
        sized_put = [
            r for r in self.server.requests
            if r.method == "PUT" and r.path.endswith("/sized.bin")
        ][0]
        self.assertFalse(sized_put.chunked)
        self.assertEqual(sized_put.headers.get("content-length"), "5")
        # append=1 query on both append_stream calls.
        append_puts = [
            r for r in self.server.requests
            if r.method == "PUT" and r.path.endswith("/log.txt")
        ]
        self.assertEqual([r.query_one("append") for r in append_puts], ["1", "1"])

    def test_invalid_paths_fail_before_network(self) -> None:
        tx = self.repo.commit()
        before = len(self.server.requests)
        for bad in ("", "/x", "x/", "a//b", "../x", "a/./b", "a\\b", "a\x00b"):
            with self.subTest(bad=bad):
                with self.assertRaises(UsageError):
                    tx.put_bytes(bad, b"x")
        with self.assertRaises(UsageError):
            tx.get_bytes("../x")
        with self.assertRaises(UsageError):
            self.client.commits.get_bytes(tx.id, "/abs")
        with self.assertRaises(InvalidArgumentError):
            tx.put_bytes("ok", "not-bytes")
        self.assertEqual(len(self.server.requests), before)
        tx.abandon()

    def test_get_bytes_missing_and_file_not_found(self) -> None:
        with self.repo.commit() as tx:
            tx.put_text("a.txt", "a")
        with self.assertRaises(NotFoundError):
            self.client.commits.get_bytes(tx.id, "missing.txt")
        with self.assertRaises(NotFoundError):
            self.client.commits.get_bytes("0000000000000000", "a.txt")

    def test_inspect_brief_and_delete_commit(self) -> None:
        with self.repo.commit() as tx:
            tx.put_text("a", "b")
        brief = self.client.commits.inspect(tx.id, brief=True)
        self.assertEqual(brief.id, tx.id)
        self.assertEqual(self.server.requests[-1].query_one("brief"), "1")
        self.client.commits.delete(tx.id)
        with self.assertRaises(NotFoundError):
            self.client.commits.inspect(tx.id)


class FlushWaitAndRetryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.backend = FakeSandmanBackend()
        self.server = FakeServer(self.backend).__enter__()
        self.addCleanup(self.server.__exit__, None, None, None)
        self.client = Sandman(
            addr=self.server.url,
            retries=RetryPolicy(max_attempts=3, base_delay=0, jitter=False),
        )
        self.addCleanup(self.client.close)

    def tearDown(self) -> None:
        self.assertEqual(self.server.errors, [])

    def test_flush_success_timeout_and_validation(self) -> None:
        result = self.client.jobs.flush("c1")
        self.assertEqual(result.jobs, ())
        self.assertFalse(result.timed_out)
        body = json.loads(self.server.requests[-1].body)
        self.assertEqual(body, {"commits": ["c1"], "timeout": "60s"})
        self.assertEqual(self.server.requests[-1].path, "/api/v1/flush")

        result = self.client.jobs.flush(["c1", "c2"], timeout=1.5)
        body = json.loads(self.server.requests[-1].body)
        self.assertEqual(body["commits"], ["c1", "c2"])
        self.assertEqual(body["timeout"], "1.5s")

        self.backend.flush_jobs = [
            {"id": "j1", "pipeline": "p", "state": "running"},
            {"id": "j2", "pipeline": "q", "state": "success"},
        ]
        self.backend.flush_timed_out = True
        with self.assertRaises(OperationTimeoutError) as ctx:
            self.client.jobs.flush("c1", timeout=0.5)
        self.assertEqual(ctx.exception.code, "operation_failed")
        self.assertEqual(ctx.exception.exit_code, 1)
        self.assertEqual([j.id for j in ctx.exception.jobs], ["j1", "j2"])
        self.assertTrue(ctx.exception.result.timed_out)
        self.assertIn("flush timeout", ctx.exception.message)

        before = len(self.server.requests)
        for bad in (0, -1, float("nan"), float("inf"), True):
            with self.subTest(bad=bad):
                with self.assertRaises(InvalidArgumentError):
                    self.client.jobs.flush("c1", timeout=bad)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.flush([])
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.flush([""])
        self.assertEqual(len(self.server.requests), before)

    def test_wait_success_timeout_and_validation(self) -> None:
        job_doc = {
            "id": "j1",
            "pipeline": "p",
            "state": "success",
            "outputCommit": "c2",
            "inputCommits": ["c1"],
            "started": "2026-12-17T00:00:00Z",
            "finished": "2026-12-17T00:00:01Z",
            "imageDigest": None,
        }
        self.backend.jobs["j1"] = job_doc
        job = self.client.jobs.wait("j1")
        self.assertEqual(job.id, "j1")
        self.assertEqual(job.state, "success")
        self.assertEqual(job.output_commit, "c2")
        self.assertEqual(self.server.requests[-1].query_one("timeout"), "300s")

        self.client.jobs.wait("j1", timeout=2.5)
        self.assertEqual(self.server.requests[-1].query_one("timeout"), "2.5s")

        inspected = self.client.jobs.get("j1")
        self.assertEqual(inspected.id, "j1")

        self.backend.wait_timeout_ids.add("slow")
        with self.assertRaises(OperationTimeoutError) as ctx:
            self.client.jobs.wait("slow", timeout=0.25)
        self.assertEqual(ctx.exception.code, "operation_failed")
        self.assertEqual(ctx.exception.status, 400)
        self.assertIn("did not settle", ctx.exception.message)
        self.assertEqual(ctx.exception.details["jobId"], "slow")

        self.backend.wait_override = (400, {"error": "bad request body"})
        with self.assertRaises(BadRequestError):
            self.client.jobs.wait("other")
        self.backend.wait_override = None

        with self.assertRaises(NotFoundError):
            self.client.jobs.wait("missing")

        before = len(self.server.requests)
        for bad in (0, -1, float("nan"), float("inf"), True):
            with self.subTest(bad=bad):
                with self.assertRaises(InvalidArgumentError):
                    self.client.jobs.wait("j1", timeout=bad)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.wait("")
        self.assertEqual(len(self.server.requests), before)

    def test_timeout_override_invalid_before_request(self) -> None:
        before = len(self.server.requests)
        with self.assertRaises(InvalidArgumentError):
            self.client.repos.list(timeout=0)
        with self.assertRaises(InvalidArgumentError):
            self.client.repos.list(timeout=-2)
        self.assertEqual(len(self.server.requests), before)

    def test_get_retries_503_then_succeeds(self) -> None:
        attempts = {"count": 0}

        def app(ctx):
            if ctx.path == "/api/v1/repos":
                attempts["count"] += 1
                if attempts["count"] == 1:
                    ctx.send_error_json(503, "temporarily unavailable", headers={"Retry-After": "0"})
                    return
                ctx.send_json(200, [])
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(app) as srv:
            client = Sandman(
                addr=srv.url,
                retries=RetryPolicy(max_attempts=2, base_delay=0, jitter=False),
            )
            self.assertEqual(client.repos.list(), [])
        self.assertEqual(attempts["count"], 2)

    def test_non_safe_methods_and_4xx_are_not_retried(self) -> None:
        counts = {"POST": 0, "GET404": 0, "PUT": 0}

        def app(ctx):
            if ctx.method == "POST" and ctx.path == "/api/v1/flush":
                counts["POST"] += 1
                ctx.send_error_json(503, "down")
                return
            if ctx.path == "/api/v1/repos/missing":
                counts["GET404"] += 1
                ctx.send_error_json(404, 'repo "missing" not found')
                return
            if ctx.method == "PUT":
                counts["PUT"] += 1
                ctx.send_error_json(503, "unavailable")
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(app) as srv:
            client = Sandman(
                addr=srv.url,
                retries=RetryPolicy(max_attempts=3, base_delay=0, jitter=False),
            )
            with self.assertRaises(ServerError):
                client.jobs.flush("c1")
            with self.assertRaises(NotFoundError):
                client.repos.open("missing")
            # A one-shot generator is not replayed.
            repo_holder = {"id": None}

            def put_app(ctx):
                if ctx.method == "PUT":
                    counts["PUT"] += 1
                if ctx.path == "/api/v1/repos":
                    ctx.send_json(200, {"name": "raw"})
                    return
                if ctx.path.endswith("/commits"):
                    ctx.send_json(
                        200,
                        {"id": "c1", "repo": "raw", "branch": "master", "started": True, "finished": False},
                    )
                    return
                ctx.send_error_json(503, "unavailable")

            with FakeServer(put_app) as put_srv:
                put_client = Sandman(
                    addr=put_srv.url,
                    retries=RetryPolicy(max_attempts=3, base_delay=0, jitter=False),
                )
                put_client.repos.create("raw")
                tx = put_client.commits.open("raw")
                with self.assertRaises(ServerError):
                    tx.put_stream("gen.bin", (b"x" for _ in range(3)))
                self.assertEqual(counts["PUT"], 1)
                # Bytes replaces are replayable.
                with self.assertRaises(ServerError):
                    tx.put_bytes("bytes.bin", b"xyz")
                self.assertEqual(counts["PUT"], 4)
                # Appends are never retried.
                before = counts["PUT"]
                with self.assertRaises(ServerError):
                    tx.put_stream("app.bin", b"xyz", append=True)
                self.assertEqual(counts["PUT"], before + 1)
        self.assertEqual(counts["POST"], 1)
        self.assertEqual(counts["GET404"], 1)

    def test_redirect_is_protocol_error(self) -> None:
        def app(ctx):
            ctx.send_redirect(302, "http://elsewhere.invalid/x")

        with FakeServer(app) as srv:
            client = Sandman(
                addr=srv.url,
                retries=RetryPolicy(max_attempts=3, base_delay=0, jitter=False),
            )
            with self.assertRaises(ProtocolError) as ctx:
                client.repos.list()
        self.assertEqual(ctx.exception.status, 302)
        self.assertEqual(len(srv.requests), 1)

    def test_unsupported_endpoint_and_malformed_json(self) -> None:
        def app(ctx):
            if ctx.path == "/api/v1/version":
                ctx.send_error_json(404, "no such endpoint")
                return
            if ctx.path == "/api/v1/repos":
                ctx.send_bytes(200, b"{not-json", headers={"Content-Type": "application/json"})
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(UnsupportedFeatureError) as ctx:
                client.system.version()
            self.assertEqual(ctx.exception.code, "not_found")
            self.assertEqual(ctx.exception.status, 404)
            self.assertEqual(ctx.exception.endpoint, "/api/v1/version")
            with self.assertRaises(ProtocolError):
                client.repos.list()

    def test_auth_attached_to_every_request_and_redacted_from_errors(self) -> None:
        secret = "SENTINEL_AUTH_PASSWORD"
        expected_header = BasicAuth("ops", password=secret)
        token = __import__("base64").b64encode(f"ops:{secret}".encode()).decode()
        observed: list[str] = []

        def app(ctx):
            observed.append(ctx.headers.get("authorization", ""))
            if ctx.path == "/api/v1/repos":
                ctx.send_error_json(500, f"server rejected password={secret} token={token}")
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(app) as srv:
            client = Sandman(addr=srv.url, auth=expected_header)
            with self.assertRaises(ServerError) as ctx:
                client.repos.list()
            self.assertEqual(observed, [f"Basic {token}"])
            self.assertNotIn(secret, ctx.exception.message)
            self.assertNotIn(token, ctx.exception.message)
            self.assertNotIn(secret, repr(client))

    def test_rebase_and_recover_calls(self) -> None:
        seen: list[tuple[str, dict]] = []

        def app(ctx):
            if ctx.path.endswith("/rebase"):
                body = json.loads(ctx.read_body())
                seen.append(("rebase", body))
                if body.get("onto") == "conflict":
                    ctx.send_json(
                        409,
                        {
                            "error": "rebase conflicts",
                            "code": "rebase_conflict",
                            "commitId": "c1",
                            "repo": "raw",
                            "branch": "master",
                            "targetHead": "h2",
                            "conflicts": [{"path": "a", "reason": "type"}],
                            "unresolved": ["a"],
                            "resolution": "rename a",
                            "diff": {"commitId": "c1", "repo": "raw"},
                        },
                    )
                    return
                commit = {
                    "id": "c1",
                    "repo": "raw",
                    "branch": "master",
                    "started": True,
                    "finished": False,
                    "parentId": "h2",
                }
                ctx.send_json(
                    200,
                    {
                        "rebased": True,
                        "commit": commit,
                        "diff": {
                            "commitId": "c1",
                            "repo": "raw",
                            "clean": True,
                            "open": True,
                        },
                    },
                )
                return
            if ctx.path.endswith("/recover"):
                seen.append(("recover", json.loads(ctx.read_body())))
                commit = {
                    "id": "c1",
                    "repo": "raw",
                    "branch": "master",
                    "started": True,
                    "finished": True,
                    "parentId": "h2",
                }
                ctx.send_json(
                    200,
                    {
                        "commit": commit,
                        "diff": {"commitId": "c1", "repo": "raw", "finished": True},
                        "rebased": True,
                    },
                )
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(app) as srv:
            client = Sandman(addr=srv.url)
            result = client.commits.rebase(
                "c1", RebaseRequest(onto="master", expected_head="h2")
            )
            self.assertIsInstance(result, RebaseResult)
            self.assertTrue(result.rebased)
            self.assertEqual(result.commit.parent_id, "h2")
            self.assertEqual(result.diff.commit_id, "c1")
            self.assertEqual(
                seen[-1], ("rebase", {"onto": "master", "expectedHead": "h2"})
            )
            with self.assertRaises(CommitConflictError) as ctx:
                client.commits.rebase("c1", RebaseRequest(onto="conflict"))
            self.assertEqual(ctx.exception.target_head, "h2")
            self.assertEqual(ctx.exception.unresolved, ["a"])
            recovered = client.commits.recover(
                "c1", RecoverRequest(description="retry", expected_head="h2")
            )
            self.assertIsInstance(recovered, RecoverResult)
            self.assertTrue(recovered.commit.finished)
            self.assertTrue(recovered.rebased)
            self.assertEqual(
                seen[-1], ("recover", {"description": "retry", "expectedHead": "h2"})
            )

    def test_closed_client_and_system_reads(self) -> None:
        self.assertEqual(self.client.server_version(), "test-daemon-0.3.27")
        self.assertEqual(self.client.sdk_version, "0.1.0")
        metrics = self.client.system.metrics()
        self.assertIn("sandman_jobs", metrics)
        self.assertEqual(self.client.system.dag(), {"nodes": [], "edges": []})
        self.client.close()
        with self.client as ctx:
            self.assertIs(ctx, self.client)


if __name__ == "__main__":
    unittest.main()
