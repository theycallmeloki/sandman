"""Bounded-memory upload/download helpers, progress reporting, and readers."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime, timezone
import errno
import hashlib
import json
import os
from pathlib import Path
import tempfile
import time
from typing import Any, Callable, Iterable, Iterator, Mapping

from .errors import (
    IntegrityError,
    InvalidArgumentError,
    ProtocolError,
    UsageError,
)
from .models.commits import FileFetch


class _CallbackAbort(Exception):
    """Internal wrapper so user callback exceptions are never retried as I/O errors."""

    def __init__(self, original: BaseException) -> None:
        super().__init__(str(original))
        self.original = original

DEFAULT_CHUNK_SIZE = 1 << 20
UPLOAD_CHUNK_SIZE = DEFAULT_CHUNK_SIZE
MAX_BUFFERED_BYTES = 64 * 1024 * 1024
_PROGRESS_INTERVAL_SECONDS = 0.1


@dataclass(frozen=True)
class Progress:
    """Progress snapshot passed to optional transfer callbacks."""

    transferred: int
    total: int | None
    started_at: datetime
    elapsed: float
    bytes_per_second: float | None


class _ProgressMeter:
    def __init__(
        self,
        callback: Callable[[Progress], Any] | None,
        total: int | None,
    ) -> None:
        self._callback = callback
        self._total = total
        self._transferred = 0
        self._started_wall = datetime.now(timezone.utc)
        self._started = time.monotonic()
        self._last_emit = 0.0
        self._emitted_any = False
        self._last_emitted_transferred = -1

    @property
    def transferred(self) -> int:
        return self._transferred

    def update(self, count: int) -> None:
        if count <= 0:
            return
        self._transferred += count
        if self._callback is None:
            return
        now = time.monotonic()
        reached_total = self._total is not None and self._transferred >= self._total
        if (
            not self._emitted_any
            or now - self._last_emit >= _PROGRESS_INTERVAL_SECONDS
            or reached_total
        ):
            self._emit(now)

    def finish(self) -> None:
        if self._callback is None:
            return
        if self._last_emitted_transferred != self._transferred:
            self._emit(time.monotonic())

    def _emit(self, now: float) -> None:
        elapsed = max(0.0, now - self._started)
        rate = self._transferred / elapsed if elapsed > 0 else None
        try:
            self._callback(
                Progress(
                    transferred=self._transferred,
                    total=self._total,
                    started_at=self._started_wall,
                    elapsed=elapsed,
                    bytes_per_second=rate,
                )
            )
        except BaseException as exc:
            raise _CallbackAbort(exc) from exc
        self._last_emit = now
        self._emitted_any = True
        self._last_emitted_transferred = self._transferred


class _Throttle:
    def __init__(self, max_bytes_per_second: float | None) -> None:
        if max_bytes_per_second is None:
            self._rate: float | None = None
            self._start: float | None = None
            self._total = 0
            return
        if isinstance(max_bytes_per_second, bool) or not isinstance(
            max_bytes_per_second, (int, float)
        ):
            raise InvalidArgumentError("max_bytes_per_second must be a positive number")
        rate = float(max_bytes_per_second)
        if rate != rate or rate in (float("inf"), float("-inf")) or rate <= 0:
            raise InvalidArgumentError("max_bytes_per_second must be a positive finite number")
        self._rate = rate
        self._start = None
        self._total = 0

    def wait(self, count: int) -> None:
        if self._rate is None or count <= 0:
            return
        now = time.monotonic()
        if self._start is None:
            self._start = now
        self._total += count
        target = self._start + (self._total / self._rate)
        delay = target - time.monotonic()
        if delay > 0:
            time.sleep(delay)


def _validate_chunk_size(chunk_size: Any, label: str = "chunk_size") -> int:
    if isinstance(chunk_size, bool) or not isinstance(chunk_size, int) or chunk_size <= 0:
        raise InvalidArgumentError(f"{label} must be a positive integer")
    return chunk_size


def make_upload_factory(
    source_factory: Callable[[], Any],
    *,
    close_source: bool = False,
    content_length: int | None = None,
    progress_total: int | None = None,
    progress: Callable[[Progress], Any] | None = None,
    max_bytes_per_second: float | None = None,
    chunk_size: int = UPLOAD_CHUNK_SIZE,
) -> Callable[[], Iterator[bytes]]:
    """Wrap a source factory into a fresh chunk iterator per attempt."""

    chunk_size = _validate_chunk_size(chunk_size)
    if content_length is not None:
        if (
            isinstance(content_length, bool)
            or not isinstance(content_length, int)
            or content_length < 0
        ):
            raise InvalidArgumentError("size must be a non-negative integer")
    # Validate the throttle configuration eagerly, before any request.
    _Throttle(max_bytes_per_second)

    def factory() -> Iterator[bytes]:
        meter = _ProgressMeter(progress, progress_total)
        throttle = _Throttle(max_bytes_per_second)
        return _iter_upload_source(
            source_factory(),
            close_source=close_source,
            expected_size=content_length,
            meter=meter,
            throttle=throttle,
            chunk_size=chunk_size,
        )

    return factory


def _iter_upload_source(
    source: Any,
    *,
    close_source: bool,
    expected_size: int | None,
    meter: _ProgressMeter,
    throttle: _Throttle,
    chunk_size: int,
) -> Iterator[bytes]:
    sent = 0

    def account(block: bytes) -> bytes:
        nonlocal sent
        sent += len(block)
        if expected_size is not None and sent > expected_size:
            raise InvalidArgumentError(
                f"upload source exceeds declared size {expected_size}"
            )
        throttle.wait(len(block))
        meter.update(len(block))
        return block

    try:
        if isinstance(source, (bytes, bytearray, memoryview)):
            view = memoryview(source)
            for offset in range(0, len(view), chunk_size):
                block = bytes(view[offset : offset + chunk_size])
                if block:
                    yield account(block)
        elif hasattr(source, "read"):
            while True:
                block = source.read(chunk_size)
                if block is None:
                    break
                if isinstance(block, (bytearray, memoryview)):
                    block = bytes(block)
                if not isinstance(block, bytes):
                    raise InvalidArgumentError("upload file-like must return bytes")
                if not block:
                    break
                yield account(block)
        else:
            try:
                iterator = iter(source)
            except TypeError as exc:
                raise InvalidArgumentError(
                    "upload source must be bytes, a binary file-like, or an iterable of bytes"
                ) from exc
            buffer = bytearray()
            for item in iterator:
                if isinstance(item, (bytearray, memoryview)):
                    item = bytes(item)
                if not isinstance(item, bytes):
                    raise InvalidArgumentError("upload source must yield bytes")
                if not item:
                    continue
                view = memoryview(item)
                while len(view) > 0:
                    if len(buffer) < chunk_size:
                        take = min(len(view), chunk_size - len(buffer))
                        buffer.extend(view[:take])
                        view = view[take:]
                        if len(buffer) == chunk_size:
                            yield account(bytes(buffer))
                            buffer.clear()
                    else:  # pragma: no cover - buffer is flushed at chunk_size
                        yield account(bytes(buffer))
                        buffer.clear()
                    if len(view) > chunk_size:
                        while len(view) > chunk_size:
                            yield account(bytes(view[:chunk_size]))
                            view = view[chunk_size:]
                        if len(view) > 0:
                            buffer.extend(view)
                            view = view[:0]
            if buffer:
                yield account(bytes(buffer))
        if expected_size is not None and sent != expected_size:
            raise InvalidArgumentError(
                f"upload source produced {sent} bytes, expected {expected_size}"
            )
        meter.finish()
    finally:
        if close_source and hasattr(source, "close"):
            try:
                source.close()
            except Exception:
                pass


class FileReader:
    """Lazy chunked reader for one commit file."""

    def __init__(
        self,
        stream: Any,
        *,
        path: str,
        size: int | None = None,
        digest: str | None = None,
        default_chunk_size: int = DEFAULT_CHUNK_SIZE,
    ) -> None:
        self._stream = stream
        self.path = path
        self.size = size
        self.digest = digest
        self._default_chunk_size = _validate_chunk_size(default_chunk_size)
        self._closed = False

    @property
    def content_type(self) -> str | None:
        return getattr(self._stream, "content_type", None)

    @property
    def content_disposition(self) -> str | None:
        return getattr(self._stream, "content_disposition", None)

    @property
    def content_encoding(self) -> str | None:
        return getattr(self._stream, "content_encoding", None)

    def iter_chunks(self, chunk_size: int | None = None) -> Iterator[bytes]:
        size = (
            self._default_chunk_size
            if chunk_size is None
            else _validate_chunk_size(chunk_size)
        )
        if self._closed:
            raise InvalidArgumentError("file reader is closed")
        gen = self._stream.iter_chunks(size)
        try:
            for chunk in gen:
                yield chunk
        finally:
            try:
                gen.close()
            finally:
                self._closed = True

    def read(self) -> bytes:
        """Convenience buffering read, refused above MAX_BUFFERED_BYTES."""

        if self.size is not None and self.size > MAX_BUFFERED_BYTES:
            self.close()
            raise UsageError(
                f"file size {self.size} exceeds MAX_BUFFERED_BYTES ({MAX_BUFFERED_BYTES}); use iter_chunks() or download()"
            )
        buf = bytearray()
        try:
            for chunk in self.iter_chunks():
                buf.extend(chunk)
                if len(buf) > MAX_BUFFERED_BYTES:
                    raise UsageError(
                        f"response exceeds MAX_BUFFERED_BYTES ({MAX_BUFFERED_BYTES}); use iter_chunks() or download()"
                    )
        finally:
            self.close()
        return bytes(buf)

    def close(self) -> None:
        if not self._closed:
            self._closed = True
        self._stream.close()

    def __iter__(self) -> Iterator[bytes]:
        return self.iter_chunks()

    def __enter__(self) -> "FileReader":
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        self.close()


def download_stream(
    stream: Any,
    *,
    path: str,
    destination: str | os.PathLike[str],
    overwrite: bool = False,
    progress: Callable[[Progress], Any] | None = None,
    expected_size: int | None = None,
    expected_digest: str | None = None,
) -> FileFetch:
    """Stream a response to a temp file, verify when known, and atomically publish."""

    dest = Path(os.fspath(destination)).expanduser()
    if dest.exists() and not overwrite:
        try:
            stream.close()
        except Exception:
            pass
        raise FileExistsError(errno.EEXIST, "File exists", str(dest))
    declared_size: int | None = expected_size
    if declared_size is None:
        header_length = getattr(stream, "content_length", None)
        if isinstance(header_length, int) and header_length >= 0:
            declared_size = header_length
    parent = dest.parent if str(dest.parent) else Path(".")
    fd = -1
    tmp_path: str | None = None
    file_obj = None
    hasher = hashlib.sha256()
    size = 0
    meter = _ProgressMeter(progress, declared_size)
    try:
        try:
            fd, tmp_path = tempfile.mkstemp(
                prefix=f".{dest.name}.", suffix=".tmp", dir=str(parent)
            )
            file_obj = os.fdopen(fd, "wb")
            fd = -1
        except BaseException:
            if fd >= 0:
                try:
                    os.close(fd)
                except OSError:
                    pass
            raise
        for chunk in stream.iter_chunks():
            file_obj.write(chunk)
            hasher.update(chunk)
            size += len(chunk)
            meter.update(len(chunk))
        expected = declared_size
        if expected is not None and size != expected:
            raise IntegrityError(
                f"downloaded {size} bytes from {path!r}, expected {expected}",
                expected_size=expected,
                actual_size=size,
            )
        digest = hasher.hexdigest()
        if expected_digest is not None and digest.lower() != expected_digest.lower():
            raise IntegrityError(
                f"digest mismatch for {path!r}: expected {expected_digest}, got {digest}",
                expected_digest=expected_digest,
                actual_digest=digest,
            )
        meter.update(0)
        meter.finish()
        file_obj.flush()
        os.fsync(file_obj.fileno())
        file_obj.close()
        file_obj = None
        if not overwrite and dest.exists():
            raise FileExistsError(errno.EEXIST, "File exists", str(dest))
        os.replace(tmp_path, dest)
        tmp_path = None
        return FileFetch(
            path=path,
            destination=str(dest),
            size=size,
            digest=digest,
            content_type=getattr(stream, "content_type", None),
            content_disposition=getattr(stream, "content_disposition", None),
            content_encoding=getattr(stream, "content_encoding", None),
            verified=True,
        )
    except _CallbackAbort as exc:
        raise exc.original from exc.__cause__
    finally:
        try:
            stream.close()
        except Exception:
            pass
        if file_obj is not None:
            try:
                file_obj.close()
            except Exception:
                pass
        if tmp_path is not None:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass


def read_stream_bytes(
    stream: Any,
    *,
    endpoint: str = "response",
    max_bytes: int = MAX_BUFFERED_BYTES,
    chunk_size: int = 64 * 1024,
) -> bytes:
    """Read a bounded response stream into memory, refusing oversized bodies."""

    _validate_chunk_size(chunk_size)
    declared = getattr(stream, "content_length", None)
    if isinstance(declared, int) and declared >= 0 and declared > max_bytes:
        stream.close()
        raise UsageError(
            f"response from {endpoint} declares {declared} bytes, exceeding "
            f"MAX_BUFFERED_BYTES ({max_bytes}); use the streaming API"
        )
    chunks: list[bytes] = []
    total = 0
    try:
        for chunk in stream.iter_chunks(chunk_size):
            total += len(chunk)
            if total > max_bytes:
                raise UsageError(
                    f"response from {endpoint} exceeds MAX_BUFFERED_BYTES ({max_bytes}); "
                    "use the streaming API"
                )
            chunks.append(chunk)
    finally:
        stream.close()
    return b"".join(chunks)


class LogStream:
    """Lazy NDJSON live-log stream yielding decoded ``str`` log lines.

    The stream is an iterator and a context manager; closing it cancels the
    underlying HTTP connection. It never buffers the complete response.
    """

    def __init__(self, stream: Any, *, chunk_size: int = 64 * 1024) -> None:
        self._stream = stream
        self._chunk_size = _validate_chunk_size(chunk_size)
        self._closed = False

    @property
    def closed(self) -> bool:
        return self._closed

    def __iter__(self) -> Iterator[str]:
        return self.iter_lines()

    def iter_lines(self) -> Iterator[str]:
        if self._closed:
            raise InvalidArgumentError("log stream is closed")
        buffer = bytearray()
        try:
            for chunk in self._stream.iter_chunks(self._chunk_size):
                buffer.extend(chunk)
                while True:
                    index = buffer.find(b"\n")
                    if index < 0:
                        break
                    raw = bytes(buffer[:index])
                    del buffer[: index + 1]
                    line = _decode_log_line(raw)
                    if line is not None:
                        yield line
            if buffer:
                line = _decode_log_line(bytes(buffer))
                if line is not None:
                    yield line
        finally:
            self.close()

    def close(self) -> None:
        if self._closed:
            return
        self._closed = True
        try:
            self._stream.close()
        except Exception:
            pass

    def __enter__(self) -> "LogStream":
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        self.close()


def _decode_log_line(raw: bytes) -> str | None:
    try:
        text = raw.rstrip(b"\r").decode("utf-8", errors="strict") if raw else ""
    except UnicodeDecodeError as exc:
        raise ProtocolError("invalid UTF-8 in NDJSON log line") from exc
    if not text.strip():
        return None
    try:
        document = json.loads(text)
    except ValueError as exc:
        raise ProtocolError("invalid NDJSON log line") from exc
    if not isinstance(document, Mapping):
        raise ProtocolError("NDJSON log line must be a JSON object")
    line = document.get("line")
    if not isinstance(line, str):
        raise ProtocolError("NDJSON log object is missing a string 'line' field")
    return line
