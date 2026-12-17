"""Job flush/wait behavior needed by commit workflows."""

from __future__ import annotations

import math
from typing import Any, Iterable

from ..errors import (
    BadRequestError,
    InvalidArgumentError,
    OperationTimeoutError,
)
from ..models.common import encode_path_segment
from ..models.jobs import FlushResult, Job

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


class JobsAPI:
    """client.jobs namespace (flush/wait/get foundation)."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def get(self, job_id: str, *, timeout: float | None = None) -> Job:
        segment = encode_path_segment(job_id, label="job id")
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}",
            timeout=timeout,
            endpoint="jobs.inspect",
        )
        return Job._from_json(doc)

    def wait(
        self,
        job_id: str,
        *,
        timeout: float | None = None,
        request_timeout: float | None = None,
    ) -> Job:
        segment = encode_path_segment(job_id, label="job id")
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
