"""Lightweight local fake HTTP server for deterministic unit tests."""

from __future__ import annotations

from dataclasses import dataclass, field
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import threading
from typing import Any, Callable, Iterable, Iterator
from urllib.parse import parse_qs, urlsplit


@dataclass
class RecordedRequest:
    method: str
    target: str
    path: str
    query: dict[str, list[str]]
    headers: dict[str, str]
    body: bytes | None
    body_size: int
    body_sha256: str
    chunked: bool
    chunks_observed: int

    def query_one(self, name: str) -> str | None:
        values = self.query.get(name)
        return values[-1] if values else None


class RequestContext:
    def __init__(self, handler: "_Handler", method: str) -> None:
        self._handler = handler
        self.method = method
        self.target = handler.path
        parsed = urlsplit(handler.path)
        self.path = parsed.path
        self.query = parse_qs(parsed.query, keep_blank_values=True)
        self.headers: dict[str, str] = {
            key.lower(): value for key, value in handler.headers.items()
        }
        self._chunked = self.headers.get("transfer-encoding", "").lower() == "chunked"
        self._body: bytes | None = None
        self._body_size = 0
        self._body_hash = hashlib.sha256()
        self._chunks_observed = 0
        self._consumed = False
        self._response_started = False
        self._recorded = False

    def query_one(self, name: str) -> str | None:
        values = self.query.get(name)
        return values[-1] if values else None

    def read_body(self, *, store: bool = True) -> bytes:
        if self._body is not None:
            return self._body
        buf = bytearray()
        if self._chunked:
            while True:
                line = self._handler.rfile.readline(65536)
                if not line:
                    break
                token = line.split(b";", 1)[0].strip()
                if not token:
                    continue
                size = int(token, 16)
                if size == 0:
                    while True:
                        trailer = self._handler.rfile.readline(65536)
                        if trailer in (b"\r\n", b"\n", b""):
                            break
                    break
                self._chunks_observed += 1
                remaining = size
                while remaining > 0:
                    piece = self._handler.rfile.read(min(remaining, 64 * 1024))
                    if not piece:
                        remaining = 0
                        break
                    remaining -= len(piece)
                    self._body_hash.update(piece)
                    self._body_size += len(piece)
                    if store:
                        buf.extend(piece)
                self._handler.rfile.read(2)  # CRLF after chunk data
        else:
            length = int(self.headers.get("content-length", "0") or "0")
            remaining = length
            saw_chunk = False
            while remaining > 0:
                piece = self._handler.rfile.read(min(remaining, 64 * 1024))
                if not piece:
                    break
                if not saw_chunk:
                    self._chunks_observed += 1
                    saw_chunk = True
                remaining -= len(piece)
                self._body_hash.update(piece)
                self._body_size += len(piece)
                if store:
                    buf.extend(piece)
        self._consumed = True
        if store:
            self._body = bytes(buf)
            return self._body
        return b""

    def drain_body(self) -> None:
        if not self._consumed:
            self.read_body(store=False)

    def body_size(self) -> int:
        self.drain_body()
        return self._body_size

    def body_sha256(self) -> str:
        self.drain_body()
        return self._body_hash.hexdigest()

    # ---- response helpers ----

    def _assert_not_started(self) -> None:
        if self._response_started:
            raise RuntimeError("response already started")

    def _record_now(self) -> None:
        if self._recorded:
            return
        self._recorded = True
        server: FakeServer = self._handler.server.fake_server  # type: ignore[attr-defined]
        record = self.record()
        with server._record_lock:
            server.requests.append(record)

    def send_json(self, status: int, payload: Any, *, headers: dict[str, str] | None = None) -> None:
        data = json.dumps(payload, separators=(",", ":")).encode("utf-8")
        merged = {"Content-Type": "application/json"}
        if headers:
            merged.update(headers)
        self.send_bytes(status, data, headers=merged)

    def send_bytes(
        self,
        status: int,
        data: bytes,
        *,
        headers: dict[str, str] | None = None,
    ) -> None:
        self._assert_not_started()
        self._record_now()
        self._response_started = True
        self._handler.send_response(status)
        merged = {"Content-Length": str(len(data))}
        if headers:
            merged.update(headers)
        for name, value in merged.items():
            self._handler.send_header(name, value)
        self._handler.end_headers()
        self._handler.wfile.write(data)
        try:
            self._handler.wfile.flush()
        except Exception:
            pass

    def send_empty(self, status: int = 204, *, headers: dict[str, str] | None = None) -> None:
        self._assert_not_started()
        self._record_now()
        self._response_started = True
        self._handler.send_response(status)
        if headers:
            for name, value in headers.items():
                self._handler.send_header(name, value)
        self._handler.send_header("Content-Length", "0")
        self._handler.end_headers()

    def send_error_json(self, status: int, message: str, **extra: Any) -> None:
        payload: dict[str, Any] = {"error": message}
        payload.update(extra)
        self.send_json(status, payload)

    def send_redirect(self, status: int, location: str) -> None:
        self.send_empty(status, headers={"Location": location})

    def send_chunked(
        self,
        chunks: Iterable[bytes],
        *,
        status: int = 200,
        headers: dict[str, str] | None = None,
    ) -> None:
        self._assert_not_started()
        self._record_now()
        self._response_started = True
        self._handler.send_response(status)
        merged = {"Transfer-Encoding": "chunked"}
        if headers:
            merged.update(headers)
        for name, value in merged.items():
            self._handler.send_header(name, value)
        self._handler.end_headers()
        try:
            for chunk in chunks:
                if not chunk:
                    continue
                self._handler.wfile.write(f"{len(chunk):x}\r\n".encode("ascii"))
                self._handler.wfile.write(chunk)
                self._handler.wfile.write(b"\r\n")
                self._handler.wfile.flush()
            self._handler.wfile.write(b"0\r\n\r\n")
            self._handler.wfile.flush()
        except (BrokenPipeError, ConnectionResetError):
            pass

    def record(self) -> RecordedRequest:
        self.drain_body()
        return RecordedRequest(
            method=self.method,
            target=self.target,
            path=self.path,
            query=self.query,
            headers=dict(self.headers),
            body=self._body,
            body_size=self._body_size,
            body_sha256=self._body_hash.hexdigest(),
            chunked=self._chunked,
            chunks_observed=self._chunks_observed,
        )


class _Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
        return

    def _dispatch(self, method: str) -> None:
        server: FakeServer = self.server.fake_server  # type: ignore[attr-defined]
        ctx = RequestContext(self, method)
        try:
            if not server.stream_requests:
                ctx.read_body(store=True)
            server.app(ctx)
        except (BrokenPipeError, ConnectionResetError, ConnectionAbortedError):
            return
        except Exception as exc:
            server.errors.append(exc)
            if not ctx._response_started:
                try:
                    ctx.send_error_json(500, f"fake server error: {type(exc).__name__}: {exc}")
                except Exception:
                    pass
        finally:
            try:
                ctx._record_now()
            except Exception:
                pass

    def handle(self) -> None:
        # BrokenPipe/ConnectionReset during request-body reads should not escape
        # to socketserver's default traceback printer.
        try:
            super().handle()
        except (BrokenPipeError, ConnectionResetError, ConnectionAbortedError):
            pass

    def do_GET(self) -> None:  # noqa: N802
        self._dispatch("GET")

    def do_POST(self) -> None:  # noqa: N802
        self._dispatch("POST")

    def do_PUT(self) -> None:  # noqa: N802
        self._dispatch("PUT")

    def do_DELETE(self) -> None:  # noqa: N802
        self._dispatch("DELETE")

    def do_PATCH(self) -> None:  # noqa: N802
        self._dispatch("PATCH")

    def do_HEAD(self) -> None:  # noqa: N802
        self._dispatch("HEAD")

    def do_OPTIONS(self) -> None:  # noqa: N802
        self._dispatch("OPTIONS")


class _Server(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class FakeServer:
    """Context manager running a threaded local HTTP server with a test app."""

    def __init__(
        self,
        app: Callable[[RequestContext], None],
        *,
        stream_requests: bool = False,
    ) -> None:
        self.app = app
        self.stream_requests = stream_requests
        self.requests: list[RecordedRequest] = []
        self.errors: list[Exception] = []
        self._httpd: _Server | None = None
        self._thread: threading.Thread | None = None
        self._lock = threading.Lock()
        self._record_lock = threading.Lock()

    @property
    def url(self) -> str:
        assert self._httpd is not None
        host, port = self._httpd.server_address[:2]
        return f"http://{host}:{port}"

    @property
    def addr(self) -> str:
        assert self._httpd is not None
        host, port = self._httpd.server_address[:2]
        return f"{host}:{port}"

    def __enter__(self) -> "FakeServer":
        self._httpd = _Server(("127.0.0.1", 0), _Handler)
        self._httpd.fake_server = self  # type: ignore[attr-defined]
        self._thread = threading.Thread(
            target=self._httpd.serve_forever,
            kwargs={"poll_interval": 0.01},
            daemon=True,
        )
        self._thread.start()
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        if self._httpd is not None:
            self._httpd.shutdown()
            self._httpd.server_close()
        if self._thread is not None:
            self._thread.join(timeout=2.0)
