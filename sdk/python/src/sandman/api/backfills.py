"""Backfill planning, execution, progress, and cancellation namespace."""

from __future__ import annotations

import math
import time
from typing import Any

from ..errors import (
    InvalidArgumentError,
    OperationTimeoutError,
    UnsupportedFeatureError,
)
from ..models.backfills import (
    BackfillHistoricalJob,
    BackfillPipelineSnapshot,
    BackfillPlan,
    BackfillPlanRequest,
    BackfillRecord,
    BackfillRequest,
    BackfillState,
)
from ..models.common import encode_path_segment

DEFAULT_BACKFILL_WAIT_TIMEOUT = 300.0


def _segment(value: str, label: str) -> str:
    if not isinstance(value, str) or value == "":
        raise InvalidArgumentError(f"{label} must be a non-empty string")
    return encode_path_segment(value, label=label)


def _positive_finite(value: Any, label: str) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise InvalidArgumentError(f"{label} must be a positive finite number")
    number = float(value)
    if not math.isfinite(number) or number <= 0:
        raise InvalidArgumentError(f"{label} must be a positive finite number")
    return number


class BackfillsAPI:
    """client.backfills namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def plan(
        self,
        request: BackfillRequest | BackfillPlanRequest,
        *,
        timeout: float | None = None,
    ) -> BackfillPlan:
        if not isinstance(request, (BackfillRequest, BackfillPlanRequest)):
            raise InvalidArgumentError("request must be a BackfillRequest")
        endpoint = "/api/v1/backfills/plan"
        try:
            doc = self._client._json(
                "POST",
                endpoint,
                json_body=request.to_json(),
                timeout=timeout,
                endpoint="backfills.plan",
            )
        except UnsupportedFeatureError as exc:
            raise UnsupportedFeatureError(
                str(exc)
                or "backfill planning is not supported by this daemon; "
                "use `sandman backfill plan` or upgrade the daemon",
                feature="backfill_plan",
                endpoint=endpoint,
                status=exc.status,
                details=exc.details,
            ) from exc
        return BackfillPlan._from_json(doc)

    def execute(
        self,
        request: BackfillRequest,
        *,
        wait: bool = False,
        timeout: float | None = None,
        poll_interval: float = 1.0,
    ) -> BackfillRecord:
        if not isinstance(request, BackfillRequest):
            raise InvalidArgumentError("request must be a BackfillRequest")
        if not isinstance(wait, bool):
            raise InvalidArgumentError("wait must be a boolean")
        doc = self._client._json(
            "POST",
            "/api/v1/backfills",
            json_body=request.to_json(),
            timeout=timeout,
            endpoint="backfills.create",
        )
        record = BackfillRecord._from_json(doc)
        if wait:
            return self.wait(record.id, timeout=timeout, poll_interval=poll_interval)
        return record

    def create(
        self,
        request: BackfillRequest,
        *,
        timeout: float | None = None,
    ) -> BackfillRecord:
        return self.execute(request, wait=False, timeout=timeout)

    def list(self, *, timeout: float | None = None) -> list[BackfillRecord]:
        doc = self._client._json(
            "GET",
            "/api/v1/backfills",
            timeout=timeout,
            endpoint="backfills.list",
        )
        if not isinstance(doc, list):
            raise InvalidArgumentError("backfill list response must be a JSON array")
        return [BackfillRecord._from_json(item) for item in doc]

    def status(
        self,
        backfill_id: str,
        *,
        timeout: float | None = None,
    ) -> BackfillRecord:
        segment = _segment(backfill_id, "backfill id")
        doc = self._client._json(
            "GET",
            f"/api/v1/backfills/{segment}",
            timeout=timeout,
            endpoint="backfills.inspect",
        )
        return BackfillRecord._from_json(doc)

    def cancel(
        self,
        backfill_id: str,
        *,
        timeout: float | None = None,
    ) -> BackfillRecord:
        segment = _segment(backfill_id, "backfill id")
        doc = self._client._json(
            "POST",
            f"/api/v1/backfills/{segment}/cancel",
            timeout=timeout,
            endpoint="backfills.cancel",
        )
        return BackfillRecord._from_json(doc)

    def wait(
        self,
        backfill_id: str,
        *,
        timeout: float | None = None,
        poll_interval: float = 1.0,
    ) -> BackfillRecord:
        deadline_timeout = (
            DEFAULT_BACKFILL_WAIT_TIMEOUT
            if timeout is None
            else _positive_finite(timeout, "timeout")
        )
        interval = _positive_finite(poll_interval, "poll_interval")
        deadline = time.monotonic() + deadline_timeout
        while True:
            record = self.status(backfill_id)
            if record.state in BackfillState.TERMINAL:
                return record
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise OperationTimeoutError(
                    f"backfill {backfill_id} did not settle within {deadline_timeout:g}s",
                    details={
                        "backfillId": backfill_id,
                        "state": record.state,
                        "progress": record.progress.to_json(),
                    },
                    result=record,
                )
            time.sleep(min(interval, remaining))

    def job_bindings(
        self,
        pipeline: str,
        commit: str,
        *,
        timeout: float | None = None,
    ) -> list[BackfillHistoricalJob]:
        if not isinstance(pipeline, str) or pipeline == "":
            raise InvalidArgumentError("pipeline must be a non-empty string")
        if not isinstance(commit, str) or commit == "":
            raise InvalidArgumentError("commit must be a non-empty string")
        doc = self._client._json(
            "GET",
            "/api/v1/backfills/job-bindings",
            query=[("pipeline", pipeline), ("commit", commit)],
            timeout=timeout,
            endpoint="backfills.job_bindings",
        )
        if not isinstance(doc, list):
            raise InvalidArgumentError("job bindings response must be a JSON array")
        return [BackfillHistoricalJob._from_json(item) for item in doc]

    def pipeline_snapshot(
        self,
        name: str,
        *,
        destination_branch: str = "backfill",
        timeout: float | None = None,
    ) -> BackfillPipelineSnapshot:
        segment = _segment(name, "pipeline name")
        if not isinstance(destination_branch, str) or destination_branch == "":
            raise InvalidArgumentError("destination_branch must be a non-empty string")
        query = [("destinationBranch", destination_branch)] if destination_branch else None
        doc = self._client._json(
            "GET",
            f"/api/v1/backfills/pipeline-snapshots/{segment}",
            query=query,
            timeout=timeout,
            endpoint="backfills.pipeline_snapshot",
        )
        return BackfillPipelineSnapshot._from_json(doc)
