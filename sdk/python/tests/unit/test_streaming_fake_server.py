from __future__ import annotations

from datetime import datetime, timezone
import hashlib
import os
from pathlib import Path
import tempfile
import tracemalloc
import unittest
from unittest import mock

from sandman import (
    InvalidArgumentError,
    NotFoundError,
    Progress,
    Sandman,
    UsageError,
)
from sandman.errors import IntegrityError
from sandman.streaming import MAX_BUFFERED_BYTES, download_stream

try:
    from tests.fake_sandman import FakeSandmanBackend
    from tests.helpers import FakeServer
except ImportError:  # pragma: no cover
    from fake_sandman import FakeSandmanBackend
    from helpers import FakeServer


class BoomError(RuntimeError):
    pass


def _new_client(addr: str) -> Sandman:
    client = Sandman(addr=addr)
    return client


class UploadDownloadTests(unittest.TestCase):
    def setUp(self) -> None:
        self.backend = FakeSandmanBackend()
        self.server = FakeServer(self.backend).__enter__()
        self.addCleanup(self.server.__exit__, None, None, None)
        self.client = _new_client(self.server.url)
        self.addCleanup(self.client.close)
        self.repo = self.client.repos.create("raw")
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def tearDown(self) -> None:
        self.assertEqual(self.server.errors, [])

    def test_put_stream_chunked_progress_and_size(self) -> None:
        total = 2 * 1024 * 1024 + 123
        block = b"x" * 8192

        def chunks():
            remaining = total
            while remaining > 0:
                piece = block[: min(len(block), remaining)]
                remaining -= len(piece)
                yield piece

        events: list[Progress] = []
        tx = self.repo.commit()
        tx.put_stream("big/gen.bin", chunks(), progress=events.append)
        put_req = [r for r in self.server.requests if r.method == "PUT"][-1]
        self.assertTrue(put_req.chunked)
        self.assertGreater(put_req.chunks_observed, 1)
        self.assertEqual(put_req.body_size, total)
        self.assertEqual(put_req.body_sha256, hashlib.sha256(b"x" * total).hexdigest())
        self.assertGreaterEqual(len(events), 1)
        self.assertLess(len(events), 20)  # callbacks are throttled, not per chunk
        self.assertEqual(events[-1].transferred, total)
        self.assertIsNone(events[-1].total)
        self.assertIsInstance(events[-1].started_at, datetime)
        self.assertIsNotNone(events[-1].started_at.tzinfo)
        self.assertGreaterEqual(events[-1].elapsed, 0)
        self.assertTrue(
            events[-1].bytes_per_second is None or events[-1].bytes_per_second >= 0
        )

        # Known size uses Content-Length and reports total in progress.
        events2: list[Progress] = []
        tx.put_stream("sized.bin", b"hello world", size=11, progress=events2.append)
        sized_req = [r for r in self.server.requests if r.method == "PUT"][-1]
        self.assertFalse(sized_req.chunked)
        self.assertEqual(sized_req.headers.get("content-length"), "11")
        self.assertEqual(sized_req.body, b"hello world")
        self.assertEqual(events2[-1].transferred, 11)
        self.assertEqual(events2[-1].total, 11)
        tx.abandon()

    def test_put_file_streams_chunked(self) -> None:
        path = Path(self.tmp.name) / "local.bin"
        payload = os.urandom(512 * 1024)
        path.write_bytes(payload)
        events: list[Progress] = []
        tx = self.repo.commit()
        tx.put_file(path, "nested/local.bin", progress=events.append)
        req = [r for r in self.server.requests if r.method == "PUT"][-1]
        self.assertTrue(req.chunked)
        self.assertEqual(req.body_sha256, hashlib.sha256(payload).hexdigest())
        self.assertEqual(req.body_size, len(payload))
        self.assertTrue(events)
        self.assertEqual(events[-1].transferred, len(payload))
        self.assertEqual(events[-1].total, len(payload))
        self.assertEqual(tx.get_bytes("nested/local.bin"), payload)
        tx.abandon()

    def test_progress_callback_exception_aborts_upload_and_download(self) -> None:
        tx = self.repo.commit()

        def bad_progress(progress: Progress) -> None:
            raise BoomError("progress abort")

        with self.assertRaises(BoomError):
            tx.put_stream("abort.bin", b"0123456789" * 1000, progress=bad_progress)
        # The commit remains usable after the failed upload.
        tx.put_bytes("ok.txt", b"ok")
        self.assertEqual(tx.get_bytes("ok.txt"), b"ok")
        tx.finish()

        dest = Path(self.tmp.name) / "download.bin"
        with self.assertRaises(BoomError):
            self.client.commits.download(
                tx.id, "ok.txt", dest, progress=bad_progress
            )
        self.assertFalse(dest.exists())
        leftovers = [p.name for p in dest.parent.iterdir() if ".tmp" in p.name]
        self.assertEqual(leftovers, [])

    def test_append_stream_and_throttle_validation(self) -> None:
        tx = self.repo.commit()
        tx.append_stream("log.txt", b"one")
        tx.append_stream("log.txt", b"two")
        self.assertEqual(tx.get_bytes("log.txt"), b"onetwo")
        before = len(self.server.requests)
        for bad in (0, -1, "fast", True, float("nan")):
            with self.subTest(bad=bad):
                with self.assertRaises(InvalidArgumentError):
                    tx.put_stream("bad.bin", b"x", max_bytes_per_second=bad)
        self.assertEqual(len(self.server.requests), before)
        # A tiny file at a huge rate still transfers.
        tx.put_stream("fast.bin", b"abc", max_bytes_per_second=1e9)
        self.assertEqual(tx.get_bytes("fast.bin"), b"abc")
        tx.abandon()

    def test_download_atomic_errors_and_fetch_metadata(self) -> None:
        payload = b"download me exactly"
        with self.repo.commit() as tx:
            tx.put_bytes("dir/file.bin", payload)
        commit_id = tx.id
        dest = Path(self.tmp.name) / "out.bin"

        # overwrite=False refuses an existing destination before any request.
        dest.write_bytes(b"existing")
        before = len(self.server.requests)
        with self.assertRaises(FileExistsError) as exists_ctx:
            self.client.commits.download(commit_id, "dir/file.bin", dest)
        self.assertIn(str(dest), str(exists_ctx.exception))
        self.assertEqual(len(self.server.requests), before)
        self.assertEqual(dest.read_bytes(), b"existing")

        fetch = self.client.commits.download(commit_id, "dir/file.bin", dest, overwrite=True)
        self.assertEqual(dest.read_bytes(), payload)
        self.assertEqual(fetch.path, "dir/file.bin")
        self.assertEqual(fetch.destination, str(dest))
        self.assertEqual(fetch.size, len(payload))
        self.assertEqual(fetch.digest, hashlib.sha256(payload).hexdigest())
        self.assertTrue(fetch.verified)
        self.assertEqual(fetch.content_disposition, 'attachment; filename="file.bin"')
        leftovers = [p.name for p in dest.parent.iterdir() if p.name.endswith(".tmp")]
        self.assertEqual(leftovers, [])
        self.assertEqual(
            self.server.requests[-1].query_one("download"), "true"
        )

        # Failed overwrite leaves the previous target untouched.
        with self.assertRaises(BoomError):
            self.client.commits.download(
                commit_id,
                "dir/file.bin",
                dest,
                overwrite=True,
                progress=lambda p: (_ for _ in ()).throw(BoomError("abort")),
            )
        self.assertEqual(dest.read_bytes(), payload)
        leftovers = [p.name for p in dest.parent.iterdir() if p.name.endswith(".tmp")]
        self.assertEqual(leftovers, [])

        # Missing remote file raises typed NotFoundError and writes nothing.
        missing_dest = Path(self.tmp.name) / "missing.bin"
        with self.assertRaises(NotFoundError):
            self.client.commits.download(commit_id, "nope.bin", missing_dest)
        self.assertFalse(missing_dest.exists())

    def test_open_file_reader_and_buffering_cap(self) -> None:
        with self.repo.commit() as tx:
            tx.put_bytes("file.txt", b"abcdefghij")
        commit_id = tx.id

        # Reader streaming yields chunks; read() is the documented convenience.
        reader = self.client.commits.open_file(commit_id, "file.txt", chunk_size=4)
        self.assertEqual(reader.size, 10)
        self.assertEqual(list(reader.iter_chunks()), [b"abcd", b"efgh", b"ij"])
        with self.client.commits.open_file(commit_id, "file.txt") as reader2:
            self.assertEqual(reader2.read(), b"abcdefghij")
        with self.assertRaises(InvalidArgumentError):
            self.client.commits.open_file(commit_id, "file.txt", chunk_size=0)
        reader3 = self.client.commits.open_file(commit_id, "file.txt")
        with self.assertRaises(InvalidArgumentError):
            list(reader3.iter_chunks(chunk_size=-1))
        reader3.close()

    def test_reader_and_get_bytes_refuse_oversized_buffering(self) -> None:
        huge = MAX_BUFFERED_BYTES + 1

        def app(ctx):
            if ctx.path == "/api/v1/repos":
                ctx.send_json(200, [])
                return
            if ctx.path.endswith("/files/huge.bin"):
                # Declared size is enough to trigger the buffering guard.
                ctx.send_bytes(200, b"", headers={"Content-Length": str(huge)})
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(UsageError) as ctx:
                client.commits.get_bytes("c1", "huge.bin")
            self.assertIn("MAX_BUFFERED_BYTES", ctx.exception.message)
            reader = client.commits.open_file("c1", "huge.bin")
            self.assertEqual(reader.size, huge)
            with self.assertRaises(UsageError):
                reader.read()
            reader.close()

        # Unknown-size streaming responses stop at the buffering cap too.
        payload = b"z" * 2048

        def chunked_app(ctx):
            if ctx.path.endswith("/files/unknown.bin"):
                ctx.send_chunked([payload[i : i + 512] for i in range(0, len(payload), 512)])
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(chunked_app) as srv:
            client = Sandman(addr=srv.url)
            with mock.patch("sandman.streaming.MAX_BUFFERED_BYTES", 1024):
                reader = client.commits.open_file("c1", "unknown.bin")
                self.assertIsNone(reader.size)
                with self.assertRaises(UsageError):
                    reader.read()
                reader.close()

    def test_download_verification_errors_clean_temp_file(self) -> None:
        class FakeStream:
            content_type = "application/octet-stream"
            content_disposition = None
            content_encoding = None
            content_length = 10

            def __init__(self, chunks, length=10):
                self._chunks = list(chunks)
                self.content_length = length
                self.closed = False

            def iter_chunks(self, chunk_size=1 << 20):
                for chunk in self._chunks:
                    yield chunk

            def close(self):
                self.closed = True

        dest_dir = Path(self.tmp.name) / "verify"
        dest_dir.mkdir()
        dest = dest_dir / "target.bin"

        short = FakeStream([b"12345"], length=10)
        with self.assertRaises(IntegrityError) as ctx:
            download_stream(short, path="x", destination=dest)
        self.assertEqual(ctx.exception.expected_size, 10)
        self.assertEqual(ctx.exception.actual_size, 5)
        self.assertTrue(short.closed)
        self.assertFalse(dest.exists())
        self.assertEqual(list(dest_dir.iterdir()), [])

        bad_digest = FakeStream([b"1234567890"], length=10)
        with self.assertRaises(IntegrityError) as ctx2:
            download_stream(
                bad_digest,
                path="x",
                destination=dest,
                expected_digest="0" * 64,
            )
        self.assertEqual(ctx2.exception.expected_digest, "0" * 64)
        self.assertEqual(
            ctx2.exception.actual_digest, hashlib.sha256(b"1234567890").hexdigest()
        )
        self.assertFalse(dest.exists())
        self.assertEqual(list(dest_dir.iterdir()), [])


def _iter_pattern(total: int, block: int = 512 * 1024):
    index = 0
    remaining = total
    while remaining > 0:
        size = min(block, remaining)
        # Deterministic, non-sparse pattern mixed with the block index.
        seed = f"blk-{index:06d}-".encode("ascii")
        fill = (seed * ((size // len(seed)) + 1))[:size]
        remaining -= size
        index += 1
        yield fill


def _pattern_digest(total: int) -> tuple[str, int]:
    digest = hashlib.sha256()
    seen = 0
    for chunk in _iter_pattern(total):
        digest.update(chunk)
        seen += len(chunk)
    return digest.hexdigest(), seen


class LargeStreamingTests(unittest.TestCase):
    def test_large_file_upload_and_download_are_bounded(self) -> None:
        mb = int(os.environ.get("SANDMAN_TEST_LARGE_MB", "12"))
        total = mb * 1024 * 1024
        expected_digest, expected_size = _pattern_digest(total)
        backend = FakeSandmanBackend()
        upload_ok = {"done": False}

        def app(ctx):
            if ctx.method == "PUT" and ctx.path.endswith(
                ("/files/big.bin", "/files/big-stream.bin")
            ):
                ctx.read_body(store=False)
                upload_ok["done"] = True
                ctx.send_json(200, {"ok": "true"})
                return
            if ctx.method == "GET" and ctx.path.endswith("/files/big.bin"):
                ctx.send_chunked(
                    _iter_pattern(total),
                    headers={"Content-Type": "application/octet-stream"},
                )
                return
            backend(ctx)

        with tempfile.TemporaryDirectory() as workdir:
            with FakeServer(app, stream_requests=True) as srv:
                client = Sandman(addr=srv.url)
                self.addCleanup(client.close)
                repo = client.repos.create("raw")
                local = Path(workdir) / "big.bin"
                with open(local, "wb") as f:
                    for chunk in _iter_pattern(total):
                        f.write(chunk)

                tx = repo.commit()
                tracemalloc.start()
                try:
                    tx.put_file(local, "big.bin")
                    upload_peak = tracemalloc.get_traced_memory()[1]
                finally:
                    tracemalloc.stop()
                self.assertTrue(upload_ok["done"])
                put_req = [
                    r for r in srv.requests
                    if r.method == "PUT" and r.path.endswith("/files/big.bin")
                ][-1]
                self.assertTrue(put_req.chunked)
                self.assertGreater(put_req.chunks_observed, 1)
                self.assertEqual(put_req.body_size, expected_size)
                self.assertEqual(put_req.body_sha256, expected_digest)
                self.assertLess(
                    upload_peak,
                    total // 2,
                    f"upload peak {upload_peak} should be below half of {total}",
                )

                # A generator upload also streams chunked with bounded memory.
                tracemalloc.start()
                try:
                    tx.put_stream("big-stream.bin", _iter_pattern(total))
                    stream_peak = tracemalloc.get_traced_memory()[1]
                finally:
                    tracemalloc.stop()
                stream_req = [
                    r for r in srv.requests
                    if r.method == "PUT" and r.path.endswith("/files/big-stream.bin")
                ][-1]
                self.assertTrue(stream_req.chunked)
                self.assertGreater(stream_req.chunks_observed, 1)
                self.assertEqual(stream_req.body_sha256, expected_digest)
                self.assertLess(stream_peak, total // 2)
                tx.finish()

                dest = Path(workdir) / "big-download.bin"
                tracemalloc.start()
                try:
                    fetch = client.commits.download(
                        tx.id, "big.bin", dest, overwrite=True
                    )
                    download_peak = tracemalloc.get_traced_memory()[1]
                finally:
                    tracemalloc.stop()
                self.assertEqual(fetch.size, expected_size)
                self.assertEqual(fetch.digest, expected_digest)
                self.assertEqual(dest.stat().st_size, expected_size)
                got = hashlib.sha256()
                with open(dest, "rb") as f:
                    while True:
                        chunk = f.read(1024 * 1024)
                        if not chunk:
                            break
                        got.update(chunk)
                self.assertEqual(got.hexdigest(), expected_digest)
                self.assertLess(
                    download_peak,
                    total // 2,
                    f"download peak {download_peak} should be below half of {total}",
                )


if __name__ == "__main__":
    unittest.main()
