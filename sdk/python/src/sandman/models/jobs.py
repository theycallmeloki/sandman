"""Job and flush response models."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime
from typing import Any

from .common import (
    decode_bool,
    decode_float,
    decode_int,
    decode_optional_str,
    decode_str_tuple,
    decode_timestamp,
    encode_timestamp,
    expect_mapping,
)


@dataclass(frozen=True)
class JobProgress:
    total: int = 0
    done: int = 0
    failed: int = 0
    running: int = 0
    queued: int = 0
    avg_process_time: float = 0.0

    @classmethod
    def _from_json(cls, document: Any) -> "JobProgress":
        doc = expect_mapping(document, "job progress")
        return cls(
            total=decode_int(doc.get("total"), 0),
            done=decode_int(doc.get("done"), 0),
            failed=decode_int(doc.get("failed"), 0),
            running=decode_int(doc.get("running"), 0),
            queued=decode_int(doc.get("queued"), 0),
            avg_process_time=decode_float(doc.get("avgProcessTime"), 0.0),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "total": self.total,
            "done": self.done,
            "failed": self.failed,
            "running": self.running,
            "queued": self.queued,
        }
        if self.avg_process_time:
            out["avgProcessTime"] = self.avg_process_time
        return out


@dataclass(frozen=True)
class Job:
    """Job record returned by flush/wait/inspect."""

    id: str
    pipeline: str = ""
    state: str = ""
    reason: str | None = None
    input_commits: tuple[str, ...] = ()
    output_commit: str | None = None
    started: datetime | None = None
    execution_started: datetime | None = None
    finished: datetime | None = None
    image: str | None = None
    image_digest: str | None = None
    version: int = 0
    stats_commit: str | None = None
    processed: int = 0
    recovered: int = 0
    failed: int = 0
    skipped: int = 0
    execution_plan_hash: str | None = None
    progress: JobProgress | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "Job":
        doc = expect_mapping(document, "job")
        progress_raw = doc.get("progress")
        progress = (
            JobProgress._from_json(progress_raw)
            if isinstance(progress_raw, dict)
            else None
        )
        return cls(
            id=str(doc.get("id", "")),
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            state=decode_optional_str(doc.get("state")) or "",
            reason=decode_optional_str(doc.get("reason")),
            input_commits=decode_str_tuple(doc.get("inputCommits")),
            output_commit=decode_optional_str(doc.get("outputCommit")),
            started=decode_timestamp(doc.get("started")),
            execution_started=decode_timestamp(doc.get("executionStarted")),
            finished=decode_timestamp(doc.get("finished")),
            image=decode_optional_str(doc.get("image")),
            image_digest=decode_optional_str(doc.get("imageDigest")),
            version=decode_int(doc.get("version"), 0),
            stats_commit=decode_optional_str(doc.get("statsCommit")),
            processed=decode_int(doc.get("processed"), 0),
            recovered=decode_int(doc.get("recovered"), 0),
            failed=decode_int(doc.get("failed"), 0),
            skipped=decode_int(doc.get("skipped"), 0),
            execution_plan_hash=decode_optional_str(doc.get("executionPlanHash")),
            progress=progress,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"id": self.id, "pipeline": self.pipeline, "state": self.state}
        for key, value in (
            ("reason", self.reason),
            ("outputCommit", self.output_commit),
            ("executionStarted", encode_timestamp(self.execution_started)),
            ("finished", encode_timestamp(self.finished)),
            ("image", self.image),
            ("statsCommit", self.stats_commit),
            ("executionPlanHash", self.execution_plan_hash),
        ):
            if value is not None:
                out[key] = value
        if self.input_commits:
            out["inputCommits"] = list(self.input_commits)
        started = encode_timestamp(self.started)
        if started is not None:
            out["started"] = started
        out["imageDigest"] = self.image_digest
        if self.version:
            out["version"] = self.version
        for key, value in (
            ("processed", self.processed),
            ("recovered", self.recovered),
            ("failed", self.failed),
            ("skipped", self.skipped),
        ):
            if value:
                out[key] = value
        if self.progress is not None:
            out["progress"] = self.progress.to_json()
        return out


@dataclass(frozen=True)
class FlushResult:
    """POST /api/v1/flush response."""

    jobs: tuple[Job, ...] = ()
    timed_out: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "FlushResult":
        doc = expect_mapping(document, "flush result")
        jobs_raw = doc.get("jobs")
        jobs = tuple(Job._from_json(item) for item in (jobs_raw or ()))
        return cls(jobs=jobs, timed_out=decode_bool(doc.get("timedOut"), False))

    def to_json(self) -> dict[str, Any]:
        return {
            "jobs": [job.to_json() for job in self.jobs],
            "timedOut": self.timed_out,
        }
