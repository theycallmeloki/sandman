"""Job query/wait/cancel, logs, datums, and artifact namespace."""

from __future__ import annotations

from dataclasses import replace
import errno
import json
import math
import os
from pathlib import Path
from typing import Any, Iterable, Iterator

from .. import streaming as _streaming
from ..errors import (
    BadRequestError,
    InvalidArgumentError,
    OperationTimeoutError,
    ProtocolError,
)
from ..models.artifacts import (
    ArtifactDeclaration,
    ArtifactFetch,
    JobArtifact,
    JobArtifacts,
    JobArtifactsPage,
)
from ..models.common import (
    encode_file_path,
    encode_path_segment,
    expect_mapping,
    validate_file_path,
)
from ..models.jobs import (
    DatumInfo,
    DatumPage,
    FlushResult,
    Job,
    JobPage,
    JobQuery,
    LogQuery,
    LogResult,
)
from ..models.replay import ReproducibilityManifest, ReproduceExport, ReplayResult
from ..streaming import (
    DEFAULT_CHUNK_SIZE,
    FileReader,
    LogStream,
    download_stream,
    read_stream_bytes,
)

DEFAULT_WAIT_TIMEOUT = 300.0
DEFAULT_FLUSH_TIMEOUT = 60.0
_LONG_POLL_MARGIN = 30.0


def _validate_positive_finite(value: Any, label: str) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise InvalidArgumentError(f"{label} must be a positive finite number")
    number = float(value)
    if not math.isfinite(number) or number <= 0:
        raise InvalidArgumentError(f"{label} must be a positive finite number")
    return number


def _format_go_duration(seconds: float) -> str:
    if float(seconds).is_integer():
        return f"{int(seconds)}s"
    text = f"{seconds:.9f}".rstrip("0").rstrip(".")
    return f"{text}s"


def _job_segment(job_id: str) -> str:
    return encode_path_segment(job_id, label="job id")


def _artifact_job_segment(job_id: str) -> str:
    if not isinstance(job_id, str) or job_id == "":
        raise InvalidArgumentError("job id must be a non-empty string")
    if (
        job_id in (".", "..")
        or job_id.startswith(".")
        or any(ch in job_id for ch in ("/", "\\", "\x00"))
    ):
        raise InvalidArgumentError(f"invalid job id {job_id!r}")
    return encode_path_segment(job_id, label="job id")


def _validate_non_negative_int(value: Any, label: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        raise InvalidArgumentError(f"{label} must be a non-negative integer")
    return value


def _validate_positive_int(value: Any, label: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or value <= 0:
        raise InvalidArgumentError(f"{label} must be a positive integer")
    return value


class JobsAPI:
    """client.jobs namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    # ---- inspect / query / lifecycle ----

    def get(self, job_id: str, *, timeout: float | None = None) -> Job:
        segment = _job_segment(job_id)
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}",
            timeout=timeout,
            endpoint="jobs.inspect",
        )
        return Job._from_json(doc)

    def list(
        self,
        query: JobQuery | None = None,
        *,
        timeout: float | None = None,
    ) -> JobPage:
        if query is not None and not isinstance(query, JobQuery):
            raise InvalidArgumentError("query must be a JobQuery or None")
        q = query if query is not None else JobQuery()
        params = q.to_query()
        doc = self._client._json(
            "GET",
            "/api/v1/jobs/query",
            query=params,
            timeout=timeout,
            endpoint="jobs.list",
        )
        if isinstance(doc, list):
            jobs = tuple(Job._from_json(item) for item in doc)
            return JobPage(
                jobs=jobs,
                total=len(jobs),
                limit=len(jobs),
                offset=0,
                has_more=False,
            )
        return JobPage._from_json(doc)

    def iter(
        self,
        query: JobQuery | None = None,
        *,
        page_size: int = 100,
        timeout: float | None = None,
    ) -> Iterator[Job]:
        if query is not None and not isinstance(query, JobQuery):
            raise InvalidArgumentError("query must be a JobQuery or None")
        size = _validate_positive_int(page_size, "page_size")
        base = query if query is not None else JobQuery()
        # Validate the caller's filter eagerly before returning the iterator.
        base.to_query()
        return self._iter_jobs(base, size, timeout)

    def _iter_jobs(
        self,
        base: JobQuery,
        page_size: int,
        timeout: float | None,
    ) -> Iterator[Job]:
        current = replace(base, limit=page_size)
        seen_cursors: set[str] = set()
        if current.cursor:
            seen_cursors.add(current.cursor)
        while True:
            page = self.list(current, timeout=timeout)
            if not page.jobs:
                return
            # A server repeating the cursor it just received is not making
            # progress; stop before yielding the duplicated page again.
            if (
                current.cursor is not None
                and page.has_more
                and page.next_cursor == current.cursor
            ):
                return
            for job in page.jobs:
                yield job
            if not page.has_more:
                return
            if page.next_cursor:
                if page.next_cursor in seen_cursors:
                    return
                seen_cursors.add(page.next_cursor)
                current = replace(current, cursor=page.next_cursor, offset=0)
            else:
                next_offset = current.offset + len(page.jobs)
                if next_offset <= current.offset:
                    return
                current = replace(current, cursor=None, offset=next_offset)

    def wait(
        self,
        job_id: str,
        *,
        timeout: float | None = None,
        request_timeout: float | None = None,
    ) -> Job:
        segment = _job_segment(job_id)
        server_timeout = (
            DEFAULT_WAIT_TIMEOUT
            if timeout is None
            else _validate_positive_finite(timeout, "timeout")
        )
        if request_timeout is not None:
            http_timeout = _validate_positive_finite(request_timeout, "request_timeout")
        else:
            http_timeout = server_timeout + _LONG_POLL_MARGIN
        try:
            doc = self._client._json(
                "GET",
                f"/api/v1/jobs/{segment}/wait",
                query={"timeout": _format_go_duration(server_timeout)},
                timeout=http_timeout,
                endpoint="jobs.wait",
            )
        except BadRequestError as exc:
            lowered = exc.message.lower()
            if "did not settle" in lowered or "timed out" in lowered or "timeout" in lowered:
                raise OperationTimeoutError(
                    exc.message,
                    status=exc.status,
                    details={"jobId": job_id},
                ) from exc
            raise
        return Job._from_json(doc)

    def reproduce(
        self,
        job_id: str,
        *,
        timeout: float | None = None,
    ) -> ReproduceExport:
        segment = _job_segment(job_id)
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}/reproduce",
            timeout=timeout,
            endpoint="jobs.reproduce",
        )
        return ReproduceExport._from_json(doc)

    def manifest(
        self,
        job_id: str,
        *,
        timeout: float | None = None,
    ) -> ReproducibilityManifest:
        segment = _job_segment(job_id)
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}/manifest",
            timeout=timeout,
            endpoint="jobs.manifest",
        )
        return ReproducibilityManifest._from_json(doc)

    def replay(
        self,
        job_id: str,
        *,
        failed_only: bool = False,
        wait: bool = False,
        timeout: float = DEFAULT_WAIT_TIMEOUT,
    ) -> ReplayResult:
        segment = _job_segment(job_id)
        if not isinstance(failed_only, bool):
            raise InvalidArgumentError("failed_only must be a boolean")
        if not isinstance(wait, bool):
            raise InvalidArgumentError("wait must be a boolean")
        wait_timeout = _validate_positive_finite(timeout, "timeout")
        doc = self._client._json(
            "POST",
            f"/api/v1/jobs/{segment}/replay",
            json_body={"failedOnly": failed_only},
            timeout=None if wait else wait_timeout,
            endpoint="jobs.replay",
        )
        result = ReplayResult._from_json(doc)
        if wait and result.job_id:
            job = self.wait(result.job_id, timeout=wait_timeout)
            result = result.with_job(job)
        return result

    def cancel(self, job_id: str, *, timeout: float | None = None) -> None:
        segment = _job_segment(job_id)
        self._client._json(
            "POST",
            f"/api/v1/jobs/{segment}/cancel",
            timeout=timeout,
            endpoint="jobs.cancel",
        )

    def stop(self, job_id: str, *, timeout: float | None = None) -> None:
        segment = _job_segment(job_id)
        self._client._json(
            "POST",
            f"/api/v1/jobs/{segment}/stop",
            timeout=timeout,
            endpoint="jobs.stop",
        )

    def delete(self, job_id: str, *, timeout: float | None = None) -> None:
        segment = _job_segment(job_id)
        self._client._json(
            "DELETE",
            f"/api/v1/jobs/{segment}",
            timeout=timeout,
            endpoint="jobs.delete",
        )

    def flush(
        self,
        commit_ids: str | Iterable[str],
        *,
        timeout: float = DEFAULT_FLUSH_TIMEOUT,
        request_timeout: float | None = None,
    ) -> FlushResult:
        server_timeout = _validate_positive_finite(timeout, "timeout")
        if isinstance(commit_ids, str):
            ids = [commit_ids]
        else:
            try:
                ids = list(commit_ids)
            except TypeError as exc:
                raise InvalidArgumentError(
                    "commit_ids must be a commit id string or an iterable of commit ids"
                ) from exc
        if not ids:
            raise InvalidArgumentError("commit_ids must not be empty")
        for commit_id in ids:
            if not isinstance(commit_id, str) or commit_id == "":
                raise InvalidArgumentError("commit ids must be non-empty strings")
        if request_timeout is not None:
            http_timeout = _validate_positive_finite(request_timeout, "request_timeout")
        else:
            http_timeout = server_timeout + _LONG_POLL_MARGIN
        doc = self._client._json(
            "POST",
            "/api/v1/flush",
            json_body={
                "commits": ids,
                "timeout": _format_go_duration(server_timeout),
            },
            timeout=http_timeout,
            retry_safe=False,
            endpoint="flush",
        )
        result = FlushResult._from_json(doc)
        if result.timed_out:
            raise OperationTimeoutError(
                f"flush timeout: {len(result.jobs)} job(s) not terminal",
                details={"timedOut": True, "jobCount": len(result.jobs)},
                jobs=result.jobs,
                result=result,
            )
        return result

    # ---- logs ----

    def logs(
        self,
        query: LogQuery | None = None,
        *,
        timeout: float | None = None,
    ) -> LogResult:
        if query is not None and not isinstance(query, LogQuery):
            raise InvalidArgumentError("query must be a LogQuery or None")
        q = query if query is not None else LogQuery()
        params = q.to_query()
        stream = self._client._stream(
            "GET",
            "/api/v1/logs",
            query=params or None,
            timeout=timeout,
            endpoint="logs.get",
        )
        headers = stream.headers
        body = read_stream_bytes(
            stream,
            endpoint="logs.get",
            max_bytes=_streaming.MAX_BUFFERED_BYTES,
        )
        truncated = (
            (headers.get("X-Sandman-Logs-Truncated") or "").strip().lower() == "true"
        )
        reason = headers.get("X-Sandman-Logs-Truncated-Reason") or None
        if not body.strip():
            return LogResult(lines=(), truncated=truncated, reason=reason)
        try:
            document = json.loads(body.decode("utf-8"))
        except (UnicodeDecodeError, ValueError) as exc:
            raise ProtocolError("invalid JSON response from logs.get") from exc
        return LogResult._from_json(document, truncated=truncated, reason=reason)

    def follow_logs(
        self,
        query: LogQuery | None = None,
        *,
        timeout: float | None = None,
    ) -> LogStream:
        if query is not None and not isinstance(query, LogQuery):
            raise InvalidArgumentError("query must be a LogQuery or None")
        q = query if query is not None else LogQuery()
        params = q.to_query(follow=True)
        stream = self._client._stream(
            "GET",
            "/api/v1/logs",
            query=params,
            timeout=timeout,
            endpoint="logs.follow",
        )
        return LogStream(stream)

    # ---- artifacts ----

    def declare_artifacts(
        self,
        job_id: str,
        declaration: ArtifactDeclaration,
        *,
        timeout: float | None = None,
    ) -> JobArtifacts:
        if not isinstance(declaration, ArtifactDeclaration):
            raise InvalidArgumentError("declaration must be an ArtifactDeclaration")
        segment = _artifact_job_segment(job_id)
        body = declaration.to_json()
        doc = self._client._json(
            "POST",
            f"/api/v1/jobs/{segment}/artifacts",
            json_body=body,
            timeout=timeout,
            endpoint="jobs.artifacts.declare",
        )
        return JobArtifacts._from_json(doc)

    def artifacts(
        self,
        job_id: str,
        *,
        timeout: float | None = None,
    ) -> JobArtifacts:
        segment = _artifact_job_segment(job_id)
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}/artifacts",
            timeout=timeout,
            endpoint="jobs.artifacts.list",
        )
        return JobArtifacts._from_json(doc)

    def artifacts_page(
        self,
        job_id: str,
        *,
        limit: int = 100,
        offset: int = 0,
        timeout: float | None = None,
    ) -> JobArtifactsPage:
        segment = _artifact_job_segment(job_id)
        limit_value = _validate_non_negative_int(limit, "limit")
        offset_value = _validate_non_negative_int(offset, "offset")
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}/artifacts",
            query=[("limit", str(limit_value)), ("offset", str(offset_value))],
            timeout=timeout,
            endpoint="jobs.artifacts.list",
        )
        mapping = expect_mapping(doc, "job artifacts page")
        if "total" in mapping:
            return JobArtifactsPage._from_json(mapping)
        # Older daemons ignore pagination parameters and return the manifest;
        # slice it locally so output stays bounded.
        manifest = JobArtifacts._from_json(mapping)
        all_artifacts = manifest.artifacts
        total = len(all_artifacts)
        start = min(offset_value, total)
        end = total
        if limit_value > 0 and start + limit_value < end:
            end = start + limit_value
        sliced = all_artifacts[start:end]
        has_more = end < total
        next_offset = end if has_more else None
        sliced_manifest = JobArtifacts(
            schema_version=manifest.schema_version,
            job_id=manifest.job_id,
            pipeline=manifest.pipeline,
            output_commit=manifest.output_commit,
            declarations=manifest.declarations,
            artifacts=tuple(sliced),
            captured_at=manifest.captured_at,
        )
        return JobArtifactsPage._from_manifest(
            sliced_manifest,
            total=total,
            offset=offset_value,
            limit=limit_value,
            has_more=has_more,
            next_offset=next_offset,
        )

    def iter_artifacts(
        self,
        job_id: str,
        *,
        page_size: int = 100,
        timeout: float | None = None,
    ) -> Iterator[JobArtifact]:
        _artifact_job_segment(job_id)
        size = _validate_positive_int(page_size, "page_size")
        return self._iter_artifacts(job_id, size, timeout)

    def _iter_artifacts(
        self,
        job_id: str,
        page_size: int,
        timeout: float | None,
    ) -> Iterator[JobArtifact]:
        offset = 0
        seen_offsets: set[int] = set()
        while True:
            if offset in seen_offsets:
                return
            seen_offsets.add(offset)
            page = self.artifacts_page(
                job_id, limit=page_size, offset=offset, timeout=timeout
            )
            if not page.artifacts:
                return
            for artifact in page.artifacts:
                yield artifact
            if not page.has_more:
                return
            next_offset = (
                page.next_offset
                if page.next_offset is not None
                else offset + len(page.artifacts)
            )
            if next_offset <= offset:
                return
            offset = next_offset

    def artifact_bytes(
        self,
        job_id: str,
        path: str,
        *,
        timeout: float | None = None,
    ) -> bytes:
        segment = _artifact_job_segment(job_id)
        encoded = encode_file_path(path)
        return self._client._bytes(
            "GET",
            f"/api/v1/jobs/{segment}/artifacts/{encoded}",
            timeout=timeout,
            max_bytes=_streaming.MAX_BUFFERED_BYTES,
            endpoint="jobs.artifacts.get",
        )

    def open_artifact(
        self,
        job_id: str,
        path: str,
        *,
        chunk_size: int = DEFAULT_CHUNK_SIZE,
        timeout: float | None = None,
    ) -> FileReader:
        segment = _artifact_job_segment(job_id)
        encoded = encode_file_path(path)
        if isinstance(chunk_size, bool) or not isinstance(chunk_size, int) or chunk_size <= 0:
            raise InvalidArgumentError("chunk_size must be a positive integer")
        stream = self._client._stream(
            "GET",
            f"/api/v1/jobs/{segment}/artifacts/{encoded}",
            timeout=timeout,
            endpoint="jobs.artifacts.get",
        )
        digest = stream.headers.get("X-Sandman-Artifact-Digest")
        return FileReader(
            stream,
            path=path,
            size=stream.content_length,
            digest=digest if digest else None,
            default_chunk_size=chunk_size,
        )

    def download_artifact(
        self,
        job_id: str,
        path: str,
        destination: str | os.PathLike[str],
        *,
        overwrite: bool = False,
        progress: Any = None,
        timeout: float | None = None,
    ) -> ArtifactFetch:
        segment = _artifact_job_segment(job_id)
        encoded = encode_file_path(path)
        if not isinstance(overwrite, bool):
            raise InvalidArgumentError("overwrite must be a boolean")
        dest = Path(os.fspath(destination)).expanduser()
        if dest.exists() and not overwrite:
            raise FileExistsError(errno.EEXIST, "File exists", str(dest))
        stream = self._client._stream(
            "GET",
            f"/api/v1/jobs/{segment}/artifacts/{encoded}",
            timeout=timeout,
            endpoint="jobs.artifacts.get",
        )
        digest_header = stream.headers.get("X-Sandman-Artifact-Digest")
        expected_digest = digest_header.strip() if isinstance(digest_header, str) else None
        if expected_digest == "":
            expected_digest = None
        expected_size = stream.content_length
        header_verified = expected_digest is not None or expected_size is not None
        try:
            fetch = download_stream(
                stream,
                path=path,
                destination=dest,
                overwrite=overwrite,
                progress=progress,
                expected_size=expected_size,
                expected_digest=expected_digest,
            )
        except BaseException:
            try:
                stream.close()
            except Exception:
                pass
            raise
        return ArtifactFetch(
            path=path,
            destination=fetch.destination,
            size=fetch.size,
            digest=fetch.digest,
            content_type=fetch.content_type,
            content_disposition=fetch.content_disposition,
            content_encoding=fetch.content_encoding,
            verified=header_verified,
        )

    # ---- datums ----

    def datums(
        self,
        job_id: str,
        *,
        limit: int = 0,
        page: int = 0,
        timeout: float | None = None,
    ) -> DatumPage:
        segment = _job_segment(job_id)
        limit_value = _validate_non_negative_int(limit, "limit")
        page_value = _validate_non_negative_int(page, "page")
        query: list[tuple[str, str]] = []
        if limit_value > 0:
            query.append(("limit", str(limit_value)))
        if page_value > 0:
            query.append(("page", str(page_value)))
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}/datums",
            query=query or None,
            timeout=timeout,
            endpoint="jobs.datums",
        )
        return DatumPage._from_json(doc)

    def iter_datums(
        self,
        job_id: str,
        *,
        page_size: int = 100,
        timeout: float | None = None,
    ) -> Iterator[DatumInfo]:
        _job_segment(job_id)
        size = _validate_positive_int(page_size, "page_size")
        return self._iter_datums(job_id, size, timeout)

    def _iter_datums(
        self,
        job_id: str,
        page_size: int,
        timeout: float | None,
    ) -> Iterator[DatumInfo]:
        page_index = 0
        while True:
            page = self.datums(
                job_id, limit=page_size, page=page_index, timeout=timeout
            )
            if page.datums:
                for datum in page.datums:
                    yield datum
            if page.total_pages <= 0 or page_index + 1 >= page.total_pages:
                return
            page_index += 1

    def datum(
        self,
        job_id: str,
        datum_id: str,
        *,
        timeout: float | None = None,
    ) -> DatumInfo:
        job_segment = _job_segment(job_id)
        datum_segment = encode_path_segment(datum_id, label="datum id")
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{job_segment}/datums/{datum_segment}",
            timeout=timeout,
            endpoint="jobs.datum",
        )
        return DatumInfo._from_json(doc)

    def restart_datum(
        self,
        job_id: str,
        datum_id: str,
        *,
        timeout: float | None = None,
    ) -> None:
        job_segment = _job_segment(job_id)
        datum_segment = encode_path_segment(datum_id, label="datum id")
        self._client._json(
            "POST",
            f"/api/v1/jobs/{job_segment}/datums/{datum_segment}/restart",
            timeout=timeout,
            endpoint="jobs.restart",
        )


__all__ = ["JobsAPI"]
