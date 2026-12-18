"""Quality report, check evidence, quarantine, and job/pipeline quality status models."""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Mapping

from .common import (
    QUALITY_REPORT_SCHEMA_VERSION,
    check_schema_version,
    decode_bool,
    decode_float,
    decode_int,
    decode_object_list,
    decode_optional_int,
    decode_optional_str,
    decode_str_tuple,
    expect_mapping,
)


class QualityState:
    """Open-ended quality gate outcome states recorded on jobs/pipelines."""

    PASSED = "passed"
    FAILED = "failed"
    QUARANTINED = "quarantined"
    QUARANTINE_FAILED = "quarantine_failed"
    UNAVAILABLE = "unavailable"


class QualityPolicy:
    """Effective quarantine policy values."""

    QUARANTINE = "quarantine"
    FAIL = "fail"
    DISABLED = "disabled"


class QualityCheckType:
    BUILTIN = "builtin"
    COMMAND = "command"


class QualityCheckStatus:
    PASSED = "passed"
    FAILED = "failed"


@dataclass(frozen=True)
class QualityQuarantineEvidence:
    """Resolved quarantine policy and write outcome for a quality evaluation."""

    enabled: bool = False
    policy: str = ""
    attempted: bool = False
    repository: str | None = None
    branch: str | None = None
    path_prefix: str | None = None
    commit: str | None = None
    error: str | None = None
    historical: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "QualityQuarantineEvidence":
        doc = expect_mapping(document, "quality quarantine evidence")
        return cls(
            enabled=decode_bool(doc.get("enabled"), False),
            policy=decode_optional_str(doc.get("policy")) or "",
            attempted=decode_bool(doc.get("attempted"), False),
            repository=decode_optional_str(doc.get("repository")),
            branch=decode_optional_str(doc.get("branch")),
            path_prefix=decode_optional_str(doc.get("pathPrefix")),
            commit=decode_optional_str(doc.get("commit")),
            error=decode_optional_str(doc.get("error")),
            historical=decode_bool(doc.get("historical"), False),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "enabled": self.enabled,
            "policy": self.policy,
            "attempted": self.attempted,
        }
        for key, value in (
            ("repository", self.repository),
            ("branch", self.branch),
            ("pathPrefix", self.path_prefix),
            ("commit", self.commit),
            ("error", self.error),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.historical:
            out["historical"] = True
        return out


@dataclass(frozen=True)
class QualityArtifact:
    """Captured structured evidence from a custom quality check."""

    path: str = ""
    size: int = 0
    json: Any = None
    text: str | None = None
    truncated: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "QualityArtifact":
        doc = expect_mapping(document, "quality artifact")
        return cls(
            path=decode_optional_str(doc.get("path")) or "",
            size=decode_int(doc.get("size"), 0),
            json=doc.get("json"),
            text=decode_optional_str(doc.get("text")),
            truncated=decode_bool(doc.get("truncated"), False),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"path": self.path, "size": self.size}
        if self.json is not None:
            out["json"] = self.json
        if self.text is not None:
            out["text"] = self.text
        if self.truncated:
            out["truncated"] = True
        return out


@dataclass(frozen=True)
class QualityCheckResult:
    """One built-in or custom check's structured pass/fail evidence."""

    name: str = ""
    type: str = ""
    builtin: str | None = None
    status: str = ""
    passed: bool = False
    observed: Mapping[str, Any] = field(default_factory=dict)
    limit: Mapping[str, Any] = field(default_factory=dict)
    details: Mapping[str, Any] = field(default_factory=dict)
    reason: str | None = None
    duration: str = ""
    duration_ms: float = 0.0
    exit_code: int | None = None
    timeout: bool = False
    crashed: bool = False
    logs: str | None = None
    logs_truncated: bool = False
    artifact: QualityArtifact | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "QualityCheckResult":
        doc = expect_mapping(document, "quality check")
        observed = doc.get("observed")
        limit = doc.get("limit")
        details = doc.get("details")
        artifact = doc.get("artifact")
        return cls(
            name=decode_optional_str(doc.get("name")) or "",
            type=decode_optional_str(doc.get("type")) or "",
            builtin=decode_optional_str(doc.get("builtin")),
            status=decode_optional_str(doc.get("status")) or "",
            passed=decode_bool(doc.get("passed"), False),
            observed=dict(observed) if isinstance(observed, Mapping) else {},
            limit=dict(limit) if isinstance(limit, Mapping) else {},
            details=dict(details) if isinstance(details, Mapping) else {},
            reason=decode_optional_str(doc.get("reason")),
            duration=decode_optional_str(doc.get("duration")) or "",
            duration_ms=decode_float(doc.get("durationMs"), 0.0),
            exit_code=decode_optional_int(doc.get("exitCode")),
            timeout=decode_bool(doc.get("timeout"), False),
            crashed=decode_bool(doc.get("crashed"), False),
            logs=decode_optional_str(doc.get("logs")),
            logs_truncated=decode_bool(doc.get("logsTruncated"), False),
            artifact=QualityArtifact._from_json(artifact)
            if isinstance(artifact, Mapping)
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "name": self.name,
            "type": self.type,
            "status": self.status,
            "passed": self.passed,
            "duration": self.duration,
            "durationMs": self.duration_ms,
        }
        if self.builtin:
            out["builtin"] = self.builtin
        if self.observed:
            out["observed"] = dict(self.observed)
        if self.limit:
            out["limit"] = dict(self.limit)
        if self.details:
            out["details"] = dict(self.details)
        if self.reason is not None and self.reason != "":
            out["reason"] = self.reason
        if self.exit_code is not None:
            out["exitCode"] = self.exit_code
        if self.timeout:
            out["timeout"] = True
        if self.crashed:
            out["crashed"] = True
        if self.logs is not None and self.logs != "":
            out["logs"] = self.logs
        if self.logs_truncated:
            out["logsTruncated"] = True
        if self.artifact is not None:
            out["artifact"] = self.artifact.to_json()
        return out


@dataclass(frozen=True)
class QualityReport:
    """Durable structured quality report (GET /api/v1/jobs/{id}/quality)."""

    schema_version: int = QUALITY_REPORT_SCHEMA_VERSION
    job_id: str = ""
    pipeline: str = ""
    output_commit: str | None = None
    passed: bool = False
    quarantined: bool = False
    checks: tuple[QualityCheckResult, ...] = ()
    quarantine: QualityQuarantineEvidence | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "QualityReport":
        doc = expect_mapping(document, "quality report")
        version = check_schema_version(doc, "quality_report")
        quarantine = doc.get("quarantine")
        return cls(
            schema_version=version,
            job_id=decode_optional_str(doc.get("jobId")) or "",
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            output_commit=decode_optional_str(doc.get("outputCommit")) or None,
            passed=decode_bool(doc.get("passed"), False),
            quarantined=decode_bool(doc.get("quarantined"), False),
            checks=tuple(
                QualityCheckResult._from_json(item)
                for item in decode_object_list(doc.get("checks"), "quality checks")
            ),
            quarantine=QualityQuarantineEvidence._from_json(quarantine)
            if isinstance(quarantine, Mapping)
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "jobId": self.job_id,
            "pipeline": self.pipeline,
            "passed": self.passed,
            "quarantined": self.quarantined,
            "checks": [check.to_json() for check in self.checks],
        }
        if self.output_commit is not None and self.output_commit != "":
            out["outputCommit"] = self.output_commit
        if self.quarantine is not None:
            out["quarantine"] = self.quarantine.to_json()
        return out


@dataclass(frozen=True)
class JobQuality:
    """Compact durable quality-gate outcome embedded on job and pipeline records."""

    state: str = ""
    passed: bool = False
    quarantined: bool = False
    policy: str | None = None
    reason: str | None = None
    failed_checks: tuple[str, ...] = ()
    quarantine: QualityQuarantineEvidence | None = None
    report_available: bool = True
    report_error: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "JobQuality":
        doc = expect_mapping(document, "job quality")
        quarantine = doc.get("quarantine")
        return cls(
            state=decode_optional_str(doc.get("state")) or "",
            passed=decode_bool(doc.get("passed"), False),
            quarantined=decode_bool(doc.get("quarantined"), False),
            policy=decode_optional_str(doc.get("policy")) or None,
            reason=decode_optional_str(doc.get("reason")) or None,
            failed_checks=decode_str_tuple(doc.get("failedChecks")),
            quarantine=QualityQuarantineEvidence._from_json(quarantine)
            if isinstance(quarantine, Mapping)
            else None,
            report_available=decode_bool(doc.get("reportAvailable"), True),
            report_error=decode_optional_str(doc.get("reportError")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "state": self.state,
            "passed": self.passed,
            "quarantined": self.quarantined,
            "reportAvailable": self.report_available,
        }
        if self.policy is not None and self.policy != "":
            out["policy"] = self.policy
        if self.reason is not None and self.reason != "":
            out["reason"] = self.reason
        if self.failed_checks:
            out["failedChecks"] = list(self.failed_checks)
        if self.quarantine is not None:
            out["quarantine"] = self.quarantine.to_json()
        if self.report_error is not None and self.report_error != "":
            out["reportError"] = self.report_error
        return out


__all__ = [
    "JobQuality",
    "QualityArtifact",
    "QualityCheckResult",
    "QualityCheckStatus",
    "QualityCheckType",
    "QualityPolicy",
    "QualityQuarantineEvidence",
    "QualityReport",
    "QualityState",
]
