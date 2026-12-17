"""Shared stdlib HTTP transport: TLS, timeouts, retries, streaming, redaction."""

from __future__ import annotations

from collections.abc import Callable, Iterator, Mapping
import http.client
import json
import random
import socket
import ssl
import threading
import time
from typing import Any
from urllib.parse import urlencode, urlsplit

from .config import Config
from .errors import (
    ConfigurationError,
    DaemonUnreachableError,
    InvalidArgumentError,
    ProtocolError,
    TransportTimeoutError,
    UsageError,
    error_from_http,
    parse_retry_after,
    redact_text,
)
from .streaming import (
    DEFAULT_CHUNK_SIZE,
    MAX_BUFFERED_BYTES,
    _CallbackAbort,
    make_upload_factory,
)

_ERROR_BODY_LIMIT = 64 * 1024
_READ_BLOCK = 64 * 1024
_REDIRECT_STATUSES = frozenset({301, 302, 303, 307, 308})  # daemon never redirects


class HTTPHeaders(Mapping[str, str]):
    """Case-insensitive read-only header view preserving the original names."""

    def __init__(self, pairs: list[tuple[str, str]] | Mapping[str, str] | None = None) -> None:
        self._items: list[tuple[str, str]] = []
        self._lower: dict[str, str] = {}
        if pairs is None:
            return
        if isinstance(pairs, Mapping):
            iterable = pairs.items()
        else:
            iterable = pairs
        for name, value in iterable:
            key = str(name).lower()
            if key in self._lower:
                self._lower[key] = f"{self._lower[key]}, {value}"
            else:
                self._lower[key] = str(value)
                self._items.append((str(name), str(value)))

    def __getitem__(self, key: str) -> str:
        return self._lower[key.lower()]

    def __iter__(self) -> Iterator[str]:
        return (name for name, _ in self._items)

    def __len__(self) -> int:
        return len(self._items)

    def get(self, key: str, default: Any = None) -> Any:  # type: ignore[override]
        return self._lower.get(key.lower(), default)

    def raw(self) -> list[tuple[str, str]]:
        return list(self._items)


class StreamResponse:
    """Open streaming HTTP response owned by the caller until closed."""

    def __init__(
        self,
        transport: "HttpTransport",
        connection: http.client.HTTPConnection,
        response: http.client.HTTPResponse,
        *,
        headers: HTTPHeaders,
        method: str,
        path: str,
        endpoint: str | None,
    ) -> None:
        self._transport = transport
        self._conn: http.client.HTTPConnection | None = connection
        self._resp: http.client.HTTPResponse | None = response
        self.headers = headers
        self.method = method
        self.path = path
        self._endpoint = endpoint or path
        self._closed = False

    @property
    def status(self) -> int:
        return self._resp.status if self._resp is not None else 0

    @property
    def content_type(self) -> str | None:
        return self.headers.get("Content-Type")

    @property
    def content_disposition(self) -> str | None:
        return self.headers.get("Content-Disposition")

    @property
    def content_encoding(self) -> str | None:
        return self.headers.get("Content-Encoding")

    @property
    def content_length(self) -> int | None:
        raw = self.headers.get("Content-Length")
        if raw is None:
            return None
        try:
            value = int(raw)
        except (TypeError, ValueError):
            return None
        return value if value >= 0 else None

    def iter_chunks(self, chunk_size: int = DEFAULT_CHUNK_SIZE) -> Iterator[bytes]:
        if self._resp is None:
            return
        if isinstance(chunk_size, bool) or not isinstance(chunk_size, int) or chunk_size <= 0:
            raise InvalidArgumentError("chunk_size must be a positive integer")
        try:
            while True:
                if self._resp is None:
                    break
                try:
                    chunk = self._resp.read(chunk_size)
                except (socket.timeout, TimeoutError) as exc:
                    self.close()
                    raise TransportTimeoutError(
                        redact_text(
                            f"{self.method} {self._endpoint} timed out while reading the response",
                            self._transport._config.secrets,
                        )
                    ) from exc
                except (OSError, http.client.HTTPException) as exc:
                    self.close()
                    raise DaemonUnreachableError(
                        redact_text(
                            f"connection lost while reading {self._endpoint}: {exc}",
                            self._transport._config.secrets,
                        )
                    ) from exc
                if not chunk:
                    break
                yield chunk
        finally:
            self.close()

    def close(self) -> None:
        if self._closed:
            return
        self._closed = True
        resp = self._resp
        conn = self._conn
        self._resp = None
        self._conn = None
        if resp is not None:
            try:
                resp.close()
            except Exception:
                pass
        if conn is not None:
            try:
                conn.close()
            except Exception:
                pass

    def __enter__(self) -> "StreamResponse":
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        self.close()


def _validate_call_timeout(timeout: Any) -> float | None:
    if timeout is None:
        return None
    if isinstance(timeout, bool) or not isinstance(timeout, (int, float)):
        raise InvalidArgumentError("timeout must be a positive finite number or None")
    value = float(timeout)
    if value != value or value in (float("inf"), float("-inf")) or value <= 0:
        raise InvalidArgumentError("timeout must be a positive finite number or None")
    return value


def _with_query(path: str, query: Mapping[str, Any] | list[tuple[str, Any]] | None) -> str:
    if not query:
        return path
    if isinstance(query, Mapping):
        items = [(key, value) for key, value in query.items() if value is not None]
    else:
        items = [(key, value) for key, value in query if value is not None]
    if not items:
        return path
    encoded = urlencode(
        [(str(key), str(value)) for key, value in items],
        doseq=False,
    )
    joiner = "&" if "?" in path else "?"
    return f"{path}{joiner}{encoded}"


class HttpTransport:
    """One-request-per-connection HTTP/1.1 transport using the standard library.

    Connections are not pooled; each request or stream owns and closes its
    socket, which keeps concurrent calls thread-safe without hidden locks
    around blocking I/O.
    """

    def __init__(self, config: Config, *, http_transport: Any = None) -> None:
        if http_transport is not None:
            raise ConfigurationError(
                "custom http_transport is not supported by the stdlib transport; use addr to reach an HTTP endpoint"
            )
        self._config = config
        parts = urlsplit(config.addr)
        self._scheme = parts.scheme
        self._host = parts.hostname or "127.0.0.1"
        self._port = parts.port
        self._base = config.addr
        self._ssl_context: ssl.SSLContext | None = None
        if self._scheme == "https":
            try:
                if not config.tls.verify:
                    ctx = ssl._create_unverified_context()
                elif config.tls.ca_file:
                    ctx = ssl.create_default_context(cafile=config.tls.ca_file)
                else:
                    ctx = ssl.create_default_context()
                if config.tls.client_cert and config.tls.client_key:
                    ctx.load_cert_chain(
                        certfile=config.tls.client_cert,
                        keyfile=config.tls.client_key,
                    )
                self._ssl_context = ctx
            except (OSError, ssl.SSLError) as exc:
                from .errors import ConfigurationError

                raise ConfigurationError(f"invalid TLS configuration: {exc}") from exc
        self._closed = False
        self._stop_event = threading.Event()

    # ---- connection / request send ----

    def _connect(self, connect_timeout: float | None) -> http.client.HTTPConnection:
        if self._scheme == "https":
            conn: http.client.HTTPConnection = http.client.HTTPSConnection(
                self._host,
                self._port,
                timeout=connect_timeout,
                context=self._ssl_context,
            )
        else:
            conn = http.client.HTTPConnection(
                self._host,
                self._port,
                timeout=connect_timeout,
            )
        try:
            conn.connect()
        except (socket.timeout, TimeoutError) as exc:
            try:
                conn.close()
            except Exception:
                pass
            raise TransportTimeoutError(
                redact_text(
                    f"connection to {self._base} timed out",
                    self._config.secrets,
                )
            ) from exc
        except (ssl.SSLError, OSError, http.client.HTTPException) as exc:
            try:
                conn.close()
            except Exception:
                pass
            raise DaemonUnreachableError(
                redact_text(
                    f"daemon unreachable at {self._base}: {exc}",
                    self._config.secrets,
                )
            ) from exc
        return conn

    def _build_headers(
        self,
        extra: Mapping[str, str] | None,
        *,
        json_content: bool = False,
        content_type: str | None = None,
    ) -> dict[str, str]:
        headers: dict[str, str] = {}
        lower_to_name: dict[str, str] = {}

        def put(name: str, value: str) -> None:
            lowered = name.lower()
            existing = lower_to_name.get(lowered)
            if existing is not None and existing != name:
                headers.pop(existing, None)
            lower_to_name[lowered] = name
            headers[name] = value

        for name, value in self._config.headers.items():
            put(name, value)
        if content_type is not None and "content-type" not in lower_to_name:
            put("Content-Type", content_type)
        elif json_content and "content-type" not in lower_to_name:
            put("Content-Type", "application/json")
        if extra:
            for name, value in extra.items():
                put(str(name), str(value))
        if self._config.auth_header is not None:
            put("Authorization", self._config.auth_header)
        return headers

    def _map_socket_error(self, exc: BaseException, method: str, endpoint: str) -> BaseException:
        if isinstance(exc, (socket.timeout, TimeoutError)):
            return TransportTimeoutError(
                redact_text(
                    f"{method} {endpoint} timed out",
                    self._config.secrets,
                )
            )
        return DaemonUnreachableError(
            redact_text(
                f"daemon unreachable at {self._base} during {method} {endpoint}: {exc}",
                self._config.secrets,
            )
        )

    def _send_once(
        self,
        method: str,
        url_path: str,
        *,
        headers: Mapping[str, str],
        body: Any,
        content_length: int | None,
        connect_timeout: float | None,
        read_timeout: float | None,
        write_timeout: float | None,
        endpoint: str,
    ) -> tuple[http.client.HTTPConnection, http.client.HTTPResponse]:
        conn = self._connect(connect_timeout)
        sock = conn.sock
        try:
            if sock is not None:
                sock.settimeout(write_timeout)
            request_headers = dict(headers)
            if isinstance(body, (bytes, bytearray, memoryview)):
                raw = bytes(body)
                if not any(k.lower() == "content-length" for k in request_headers):
                    request_headers["Content-Length"] = str(len(raw))
                conn.request(method, url_path, body=raw, headers=request_headers)
            elif body is not None:
                if content_length is not None:
                    if not any(k.lower() == "content-length" for k in request_headers):
                        request_headers["Content-Length"] = str(content_length)
                    conn.request(
                        method,
                        url_path,
                        body=body,
                        headers=request_headers,
                        encode_chunked=False,
                    )
                else:
                    conn.request(
                        method,
                        url_path,
                        body=body,
                        headers=request_headers,
                        encode_chunked=True,
                    )
            else:
                conn.request(method, url_path, body=None, headers=request_headers)
        except BaseException as exc:
            try:
                conn.close()
            except Exception:
                pass
            if isinstance(exc, _CallbackAbort):
                raise exc.original from exc.__cause__
            if isinstance(exc, (socket.timeout, TimeoutError, ssl.SSLError, OSError, http.client.HTTPException)):
                mapped = self._map_socket_error(exc, method, endpoint)
                raise mapped from exc
            raise
        try:
            sock = conn.sock
            if sock is not None:
                sock.settimeout(read_timeout)
            resp = conn.getresponse()
        except BaseException as exc:
            try:
                conn.close()
            except Exception:
                pass
            if isinstance(exc, _CallbackAbort):
                raise exc.original from exc.__cause__
            if isinstance(exc, (socket.timeout, TimeoutError, ssl.SSLError, OSError, http.client.HTTPException)):
                mapped = self._map_socket_error(exc, method, endpoint)
                raise mapped from exc
            raise
        return conn, resp

    def _read_response_body(
        self,
        resp: http.client.HTTPResponse,
        *,
        method: str,
        endpoint: str,
        max_bytes: int | None,
    ) -> bytes:
        if max_bytes is not None:
            declared = resp.getheader("Content-Length")
            if declared is not None:
                try:
                    declared_int = int(declared)
                except (TypeError, ValueError):
                    declared_int = None
                if declared_int is not None and declared_int > max_bytes:
                    raise UsageError(
                        f"response from {endpoint} declares {declared_int} bytes, exceeding MAX_BUFFERED_BYTES ({max_bytes}); use the streaming API"
                    )
        chunks: list[bytes] = []
        total = 0
        try:
            while True:
                data = resp.read(_READ_BLOCK)
                if not data:
                    break
                total += len(data)
                if max_bytes is not None and total > max_bytes:
                    raise UsageError(
                        f"response from {endpoint} exceeds MAX_BUFFERED_BYTES ({max_bytes}); use the streaming API"
                    )
                chunks.append(data)
        except UsageError:
            raise
        except (socket.timeout, TimeoutError) as exc:
            raise TransportTimeoutError(
                redact_text(
                    f"{method} {endpoint} timed out while reading the response",
                    self._config.secrets,
                )
            ) from exc
        except (OSError, http.client.HTTPException) as exc:
            raise DaemonUnreachableError(
                redact_text(
                    f"connection lost while reading {endpoint}: {exc}",
                    self._config.secrets,
                )
            ) from exc
        return b"".join(chunks)

    def _read_error_body(self, resp: http.client.HTTPResponse) -> bytes:
        try:
            return resp.read(_ERROR_BODY_LIMIT)
        except Exception:
            return b""

    def _sleep_before_retry(self, attempt: int, retry_after: float | None) -> None:
        policy = self._config.retries
        delay: float | None = None
        if retry_after is not None and policy.respect_retry_after:
            delay = min(max(0.0, retry_after), policy.max_delay)
        if delay is None:
            delay = min(policy.max_delay, policy.base_delay * (2 ** (attempt - 1)))
        if policy.jitter and delay > 0:
            delay = random.uniform(0, delay)
        if delay > 0:
            # Closing the client wakes and interrupts a pending backoff.
            self._stop_event.wait(delay)

    def _execute(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        headers: Mapping[str, str] | None = None,
        json_body: Any = None,
        body_bytes: bytes | None = None,
        body_factory: Callable[[], Any] | None = None,
        content_length: int | None = None,
        timeout: float | None = None,
        retry_safe: bool | None = None,
        endpoint: str | None = None,
        stream: bool = False,
        max_bytes: int | None = MAX_BUFFERED_BYTES,
        content_type: str | None = None,
        json_content: bool = False,
    ) -> Any:
        timeout_value = _validate_call_timeout(timeout)
        read_timeout = timeout_value if timeout_value is not None else self._config.timeouts.read
        write_timeout = timeout_value if timeout_value is not None else self._config.timeouts.write
        connect_timeout = self._config.timeouts.connect
        safe = (
            method in ("GET", "HEAD", "OPTIONS")
            if retry_safe is None
            else bool(retry_safe)
        )
        attempts = self._config.retries.max_attempts if safe else 1
        url_path = _with_query(path, query)
        endpoint_label = endpoint or path
        retry_statuses = set(self._config.retries.retry_statuses)

        serialized_json: bytes | None = None
        if json_body is not None:
            try:
                serialized_json = json.dumps(
                    json_body, separators=(",", ":"), ensure_ascii=False
                ).encode("utf-8")
            except (TypeError, ValueError) as exc:
                raise InvalidArgumentError(f"request body is not JSON-serializable: {exc}") from exc

        last_error: BaseException | None = None
        for attempt in range(1, attempts + 1):
            conn: http.client.HTTPConnection | None = None
            resp: http.client.HTTPResponse | None = None
            try:
                body: Any
                if body_factory is not None:
                    body = body_factory()
                elif serialized_json is not None:
                    body = serialized_json
                elif body_bytes is not None:
                    body = body_bytes
                else:
                    body = None
                request_headers = self._build_headers(
                    headers,
                    json_content=json_content or serialized_json is not None,
                    content_type=content_type,
                )
                conn, resp = self._send_once(
                    method,
                    url_path,
                    headers=request_headers,
                    body=body,
                    content_length=content_length,
                    connect_timeout=connect_timeout,
                    read_timeout=read_timeout,
                    write_timeout=write_timeout,
                    endpoint=endpoint_label,
                )
                status = resp.status
                resp_headers = HTTPHeaders(resp.getheaders())
                if status in retry_statuses and safe and attempt < attempts:
                    retry_after = parse_retry_after(resp_headers.get("Retry-After"))
                    try:
                        resp.close()
                    except Exception:
                        pass
                    try:
                        conn.close()
                    except Exception:
                        pass
                    conn = None
                    resp = None
                    self._sleep_before_retry(attempt, retry_after)
                    continue
                if status >= 400 or 300 <= status < 400:
                    error_body = self._read_error_body(resp)
                    try:
                        resp.close()
                    except Exception:
                        pass
                    try:
                        conn.close()
                    except Exception:
                        pass
                    conn = None
                    resp = None
                    raise error_from_http(
                        status,
                        error_body,
                        headers=resp_headers,
                        endpoint=path,
                        secrets=self._config.secrets,
                    )
                if stream:
                    handle = StreamResponse(
                        self,
                        conn,
                        resp,
                        headers=resp_headers,
                        method=method,
                        path=url_path,
                        endpoint=endpoint_label,
                    )
                    conn = None
                    resp = None
                    return handle
                raw = self._read_response_body(
                    resp,
                    method=method,
                    endpoint=endpoint_label,
                    max_bytes=max_bytes,
                )
                try:
                    resp.close()
                except Exception:
                    pass
                try:
                    conn.close()
                except Exception:
                    pass
                conn = None
                resp = None
                return raw
            except _CallbackAbort as exc:
                if resp is not None:
                    try:
                        resp.close()
                    except Exception:
                        pass
                if conn is not None:
                    try:
                        conn.close()
                    except Exception:
                        pass
                raise exc.original from exc.__cause__
            except (DaemonUnreachableError, TransportTimeoutError) as exc:
                last_error = exc
                if conn is not None:
                    try:
                        conn.close()
                    except Exception:
                        pass
                if resp is not None:
                    try:
                        resp.close()
                    except Exception:
                        pass
                if safe and attempt < attempts:
                    self._sleep_before_retry(attempt, None)
                    continue
                raise
            except BaseException:
                if resp is not None:
                    try:
                        resp.close()
                    except Exception:
                        pass
                if conn is not None:
                    try:
                        conn.close()
                    except Exception:
                        pass
                raise
        if last_error is not None:  # pragma: no cover
            raise last_error
        raise ProtocolError(f"request {method} {endpoint_label} exhausted retries without a result")

    # ---- public transport operations ----

    def request_json(
        self,
        method: str,
        path: str,
        *,
        json_body: Any = None,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        headers: Mapping[str, str] | None = None,
        timeout: float | None = None,
        retry_safe: bool | None = None,
        endpoint: str | None = None,
        max_bytes: int | None = MAX_BUFFERED_BYTES,
    ) -> Any:
        raw = self._execute(
            method,
            path,
            query=query,
            headers=headers,
            json_body=json_body,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
            max_bytes=max_bytes,
            json_content=json_body is not None or method in ("POST", "PUT", "PATCH"),
        )
        assert isinstance(raw, bytes)
        if not raw.strip():
            return None
        try:
            return json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, ValueError) as exc:
            raise ProtocolError(
                f"invalid JSON response from {endpoint or path}"
            ) from exc

    def request_bytes(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        timeout: float | None = None,
        retry_safe: bool | None = None,
        endpoint: str | None = None,
        max_bytes: int | None = MAX_BUFFERED_BYTES,
    ) -> bytes:
        raw = self._execute(
            method,
            path,
            query=query,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
            max_bytes=max_bytes,
        )
        assert isinstance(raw, bytes)
        return raw

    def open_stream(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        headers: Mapping[str, str] | None = None,
        timeout: float | None = None,
        retry_safe: bool | None = None,
        endpoint: str | None = None,
    ) -> StreamResponse:
        handle = self._execute(
            method,
            path,
            query=query,
            headers=headers,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
            stream=True,
        )
        assert isinstance(handle, StreamResponse)
        return handle

    def upload_stream(
        self,
        method: str,
        path: str,
        *,
        source_factory: Callable[[], Any],
        close_source: bool = False,
        content_length: int | None = None,
        progress_total: int | None = None,
        progress: Callable[[Any], Any] | None = None,
        max_bytes_per_second: float | None = None,
        headers: Mapping[str, str] | None = None,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        content_type: str | None = None,
        timeout: float | None = None,
        retry_safe: bool = False,
        endpoint: str | None = None,
    ) -> Any:
        factory = make_upload_factory(
            source_factory,
            close_source=close_source,
            content_length=content_length,
            progress_total=(
                progress_total if progress_total is not None else content_length
            ),
            progress=progress,
            max_bytes_per_second=max_bytes_per_second,
        )
        raw = self._execute(
            method,
            path,
            query=query,
            headers=headers,
            body_factory=factory,
            content_length=content_length,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
            content_type=content_type or "application/octet-stream",
        )
        assert isinstance(raw, bytes)
        if not raw.strip():
            return None
        try:
            return json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, ValueError) as exc:
            raise ProtocolError(
                f"invalid JSON response from {endpoint or path}"
            ) from exc

    def upload_bytes(
        self,
        method: str,
        path: str,
        *,
        data: bytes,
        headers: Mapping[str, str] | None = None,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        content_type: str | None = None,
        timeout: float | None = None,
        retry_safe: bool = False,
        endpoint: str | None = None,
    ) -> Any:
        raw = self._execute(
            method,
            path,
            query=query,
            headers=headers,
            body_bytes=bytes(data),
            content_length=len(data),
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
            content_type=content_type or "application/octet-stream",
        )
        assert isinstance(raw, bytes)
        if not raw.strip():
            return None
        try:
            return json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, ValueError) as exc:
            raise ProtocolError(
                f"invalid JSON response from {endpoint or path}"
            ) from exc

    def close(self) -> None:
        self._closed = True
        self._stop_event.set()
