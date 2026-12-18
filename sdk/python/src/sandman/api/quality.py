"""Job quality report and quality-gate enforcement namespace."""

from __future__ import annotations

from typing import Any

from ..errors import (
    InvalidArgumentError,
    QualityGateError,
    UnsupportedFeatureError,
)
from ..models.common import encode_path_segment
from ..models.quality import QualityReport


def _job_segment(job_id: str) -> str:
    if not isinstance(job_id, str) or job_id == "":
        raise InvalidArgumentError("job id must be a non-empty string")
    return encode_path_segment(job_id, label="job id")


class QualityAPI:
    """client.quality namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def report(
        self,
        job_id: str,
        *,
        timeout: float | None = None,
    ) -> QualityReport:
        segment = _job_segment(job_id)
        doc = self._client._json(
            "GET",
            f"/api/v1/jobs/{segment}/quality",
            timeout=timeout,
            endpoint="jobs.quality",
        )
        return QualityReport._from_json(doc)

    def report_for_commit(
        self,
        commit_id: str,
        *,
        timeout: float | None = None,
    ) -> QualityReport:
        if not isinstance(commit_id, str) or commit_id == "":
            raise InvalidArgumentError("commit id must be a non-empty string")
        # The daemon resolves an output commit id to its producing job for
        # both job inspection and the quality report endpoint.
        return self.report(commit_id, timeout=timeout)

    def require_passed(
        self,
        job_id: str,
        *,
        timeout: float | None = None,
    ) -> QualityReport:
        report = self.report(job_id, timeout=timeout)
        if not report.passed or report.quarantined:
            failed = [check.name for check in report.checks if not check.passed]
            message = f"quality gate did not pass for job {job_id}"
            if failed:
                message += f": failed checks: {', '.join(failed)}"
            if report.quarantined:
                message += " (output quarantined)"
            raise QualityGateError(
                message,
                report=report,
                details=report.to_json(),
            )
        return report

    def check(
        self,
        job_id: str,
        *,
        checks: Any = None,
        timeout: float | None = None,
    ) -> QualityReport:
        _ = (checks, timeout)
        segment = _job_segment(job_id)
        raise UnsupportedFeatureError(
            "server-side on-demand quality check triggers are not supported by this daemon",
            feature="quality_check_trigger",
            endpoint=f"/api/v1/jobs/{segment}/quality/check",
        )
