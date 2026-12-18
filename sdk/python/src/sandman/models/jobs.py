"""Job and flush response models."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Any

from ..errors import InvalidArgumentError, ProtocolError, ValidationError
from .common import (
    JobState,
    decode_bool,
    decode_float,
    decode_int,
    decode_optional_str,
    decode_str_tuple,
    decode_timestamp,
    encode_timestamp,
    expect_mapping,
)
from .pipelines import Input, Transform, format_go_duration
from .quality import JobQuality, QualityReport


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
class WorkerStatus:
    """One live worker's state while its job runs."""

    worker: int = 0
    datum: str | None = None
    started: datetime | None = None
    queue: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "WorkerStatus":
        doc = expect_mapping(document, "worker status")
        return cls(
            worker=decode_int(doc.get("worker"), 0),
            datum=decode_optional_str(doc.get("datum")),
            started=decode_timestamp(doc.get("started")),
            queue=decode_int(doc.get("queue"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"worker": self.worker, "queue": self.queue}
        if self.datum is not None:
            out["datum"] = self.datum
        started = encode_timestamp(self.started)
        if started is not None:
            out["started"] = started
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
    transform: Transform | None = None
    input: Input | None = None
    workers: tuple[WorkerStatus, ...] = ()
    quality: JobQuality | None = None
    quality_report: QualityReport | None = None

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
            transform=Transform._from_json(doc["transform"])
            if isinstance(doc.get("transform"), dict)
            else None,
            input=Input._from_json(doc["input"])
            if isinstance(doc.get("input"), dict)
            else None,
            workers=tuple(
                WorkerStatus._from_json(item) for item in (doc.get("workers") or ())
            ),
            quality=JobQuality._from_json(doc["quality"])
            if isinstance(doc.get("quality"), dict)
            else None,
            quality_report=QualityReport._from_json(doc["qualityReport"])
            if isinstance(doc.get("qualityReport"), dict)
            else None,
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
        if self.transform is not None:
            out["transform"] = self.transform.to_json()
        if self.input is not None:
            out["input"] = self.input.to_json()
        if self.workers:
            out["workers"] = [worker.to_json() for worker in self.workers]
        if self.quality is not None:
            out["quality"] = self.quality.to_json()
        if self.quality_report is not None:
            out["qualityReport"] = self.quality_report.to_json()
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


@dataclass
class JobQuery:
    """Bounded job listing filter (GET /api/v1/jobs/query?format=page)."""

    pipeline: str | None = None
    output_commit: str | None = None
    states: list[str] | tuple[str, ...] = field(default_factory=list)
    full: bool = False
    history: int | None = None
    input_commits: list[str] | tuple[str, ...] = field(default_factory=list)
    limit: int = 0
    offset: int = 0
    cursor: str | None = None

    def to_query(self) -> list[tuple[str, str]]:
        items: list[tuple[str, str]] = [("format", "page")]
        for label, value in (
            ("pipeline", self.pipeline),
            ("output_commit", self.output_commit),
        ):
            if value is not None and value != "":
                if not isinstance(value, str):
                    raise InvalidArgumentError(f"{label} must be a string or None")
                items.append(("pipeline" if label == "pipeline" else "outputCommit", value))
        if self.full is not None:
            if not isinstance(self.full, bool):
                raise InvalidArgumentError("full must be a boolean")
            if self.full:
                items.append(("full", "1"))
        if self.history is not None:
            if isinstance(self.history, bool) or not isinstance(self.history, int):
                raise InvalidArgumentError("history must be an integer or None")
            if self.history < -1:
                raise InvalidArgumentError("history must be -1 or a non-negative integer")
            items.append(("history", str(self.history)))
        if isinstance(self.input_commits, str):
            raise InvalidArgumentError("input_commits must be a list of commit ids")
        for commit_id in self.input_commits or ():
            if not isinstance(commit_id, str) or commit_id == "":
                raise InvalidArgumentError("input_commits must contain non-empty strings")
            items.append(("inputCommit", commit_id))
        if isinstance(self.states, str):
            raise InvalidArgumentError("states must be a list of job states")
        for state in self.states or ():
            if not isinstance(state, str) or state not in JobState.ALL:
                raise InvalidArgumentError(
                    f"invalid job state {state!r}; expected one of {sorted(JobState.ALL)}"
                )
            items.append(("state", state))
        if isinstance(self.limit, bool) or not isinstance(self.limit, int):
            raise InvalidArgumentError("limit must be a non-negative integer")
        if self.limit < 0:
            raise InvalidArgumentError("limit must be a non-negative integer")
        if self.limit:
            items.append(("limit", str(self.limit)))
        if isinstance(self.offset, bool) or not isinstance(self.offset, int):
            raise InvalidArgumentError("offset must be a non-negative integer")
        if self.offset < 0:
            raise InvalidArgumentError("offset must be a non-negative integer")
        if self.cursor is not None:
            if not isinstance(self.cursor, str):
                raise InvalidArgumentError("cursor must be a string or None")
            if self.cursor == "":
                raise InvalidArgumentError("cursor must not be empty")
        if self.cursor and self.offset:
            raise InvalidArgumentError("cursor and offset are mutually exclusive")
        if self.offset:
            items.append(("offset", str(self.offset)))
        if self.cursor:
            items.append(("cursor", self.cursor))
        return items


@dataclass(frozen=True)
class JobPage:
    """One bounded page of jobs returned by GET /api/v1/jobs/query."""

    jobs: tuple[Job, ...] = ()
    total: int = 0
    limit: int = 0
    offset: int = 0
    next_cursor: str | None = None
    has_more: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "JobPage":
        doc = expect_mapping(document, "job page")
        jobs_raw = doc.get("jobs")
        if jobs_raw is None:
            jobs_raw = []
        if not isinstance(jobs_raw, (list, tuple)):
            raise ProtocolError("job page jobs field must be a JSON array")
        return cls(
            jobs=tuple(Job._from_json(item) for item in jobs_raw),
            total=decode_int(doc.get("total"), len(jobs_raw)),
            limit=decode_int(doc.get("limit"), 0),
            offset=decode_int(doc.get("offset"), 0),
            next_cursor=decode_optional_str(doc.get("nextCursor")) or None,
            has_more=decode_bool(doc.get("hasMore"), False),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "jobs": [job.to_json() for job in self.jobs],
            "total": self.total,
            "limit": self.limit,
            "offset": self.offset,
            "hasMore": self.has_more,
        }
        if self.next_cursor is not None:
            out["nextCursor"] = self.next_cursor
        return out


@dataclass
class LogQuery:
    """Bounded log query filter (GET /api/v1/logs)."""

    pipeline: str | None = None
    job_id: str | None = None
    job: str | None = None
    datum_path: str | None = None
    datum: str | None = None
    since: float | int | str | None = None
    until: float | int | str | None = None
    limit: int | None = None
    offset: int = 0
    tail: int | None = None
    timeout: float | int | str | None = None

    def to_query(self, *, follow: bool = False) -> list[tuple[str, str]]:
        items: list[tuple[str, str]] = []
        for key, value in (
            ("pipeline", self.pipeline),
            ("datumPath", self.datum_path),
            ("datum", self.datum),
        ):
            if value is not None:
                if not isinstance(value, str):
                    raise InvalidArgumentError(f"{key} must be a string or None")
                if value != "":
                    items.append((key, value))
        job_value = self.job_id
        if self.job is not None:
            if self.job_id is not None and self.job != self.job_id:
                raise InvalidArgumentError("set either job_id or job, not both")
            job_value = self.job
        if job_value is not None:
            if not isinstance(job_value, str):
                raise InvalidArgumentError("job_id must be a string or None")
            if job_value != "":
                items.append(("job", job_value))
        for key, value, positive in (
            ("since", self.since, False),
            ("until", self.until, False),
        ):
            if value is not None:
                try:
                    encoded = format_go_duration(value, key, positive=positive)
                except ValidationError as exc:
                    raise InvalidArgumentError(str(exc)) from exc
                items.append((key, encoded))
        if self.limit is not None:
            if isinstance(self.limit, bool) or not isinstance(self.limit, int) or self.limit < 0:
                raise InvalidArgumentError("limit must be a non-negative integer or None")
            items.append(("limit", str(self.limit)))
        if isinstance(self.offset, bool) or not isinstance(self.offset, int) or self.offset < 0:
            raise InvalidArgumentError("offset must be a non-negative integer")
        if self.offset:
            items.append(("offset", str(self.offset)))
        if self.tail is not None:
            if isinstance(self.tail, bool) or not isinstance(self.tail, int) or self.tail <= 0:
                raise InvalidArgumentError("tail must be a positive integer or None")
            items.append(("tail", str(self.tail)))
        if self.timeout is not None:
            try:
                encoded_timeout = format_go_duration(
                    self.timeout, "timeout", positive=True
                )
            except ValidationError as exc:
                raise InvalidArgumentError(str(exc)) from exc
            items.append(("timeout", encoded_timeout))
        if follow:
            items.append(("follow", "1"))
        return items


@dataclass(frozen=True)
class LogResult:
    """Bounded log query result plus truncation metadata."""

    lines: tuple[str, ...] = ()
    truncated: bool = False
    reason: str | None = None

    @classmethod
    def _from_json(
        cls,
        document: Any,
        *,
        truncated: bool = False,
        reason: str | None = None,
    ) -> "LogResult":
        doc = expect_mapping(document, "log result")
        raw = doc.get("lines")
        if raw is None:
            raw = []
        if not isinstance(raw, (list, tuple)):
            raise ProtocolError("log result lines field must be a JSON array")
        lines: list[str] = []
        for item in raw:
            if not isinstance(item, str):
                raise ProtocolError("log result lines must be strings")
            lines.append(item)
        return cls(lines=tuple(lines), truncated=bool(truncated), reason=reason)

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "lines": list(self.lines),
            "truncated": self.truncated,
        }
        if self.reason is not None:
            out["reason"] = self.reason
        return out


@dataclass(frozen=True)
class DatumFile:
    """One datum input/output file reference."""

    name: str = ""
    path: str = ""
    hash: str | None = None
    size: int | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "DatumFile":
        doc = expect_mapping(document, "datum file")
        return cls(
            name=str(doc.get("name", "")),
            path=str(doc.get("path", "")),
            hash=decode_optional_str(doc.get("hash")),
            size=decode_int(doc.get("size"), 0) if doc.get("size") is not None else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"name": self.name, "path": self.path}
        if self.hash is not None:
            out["hash"] = self.hash
        if self.size is not None:
            out["size"] = self.size
        return out


@dataclass(frozen=True)
class DatumInfo:
    """One datum's record for a job."""

    id: str
    state: str = ""
    input_hash: str | None = None
    input_files: tuple[DatumFile, ...] = ()
    output_files: tuple[DatumFile, ...] = ()
    output_commit: str | None = None
    carried_from_job: str | None = None
    carried_from_output_commit: str | None = None
    execution_identity: Any = None
    tries: int = 0
    process_time: float = 0.0
    started: datetime | None = None
    finished: datetime | None = None
    worker: int = 0
    reason: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "DatumInfo":
        doc = expect_mapping(document, "datum")
        return cls(
            id=str(doc.get("id", "")),
            state=decode_optional_str(doc.get("state")) or "",
            input_hash=decode_optional_str(doc.get("inputHash")),
            input_files=tuple(
                DatumFile._from_json(item) for item in (doc.get("inputFiles") or ())
            ),
            output_files=tuple(
                DatumFile._from_json(item) for item in (doc.get("outputFiles") or ())
            ),
            output_commit=decode_optional_str(doc.get("outputCommit")),
            carried_from_job=decode_optional_str(doc.get("carriedFromJob")),
            carried_from_output_commit=decode_optional_str(
                doc.get("carriedFromOutputCommit")
            ),
            execution_identity=doc.get("executionIdentity"),
            tries=decode_int(doc.get("tries"), 0),
            process_time=decode_float(doc.get("processTime"), 0.0),
            started=decode_timestamp(doc.get("started")),
            finished=decode_timestamp(doc.get("finished")),
            worker=decode_int(doc.get("worker"), 0),
            reason=decode_optional_str(doc.get("reason")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"id": self.id, "state": self.state}
        for key, value in (
            ("inputHash", self.input_hash),
            ("outputCommit", self.output_commit),
            ("carriedFromJob", self.carried_from_job),
            ("carriedFromOutputCommit", self.carried_from_output_commit),
            ("reason", self.reason),
            ("executionIdentity", self.execution_identity),
        ):
            if value is not None:
                out[key] = value
        if self.input_files:
            out["inputFiles"] = [item.to_json() for item in self.input_files]
        if self.output_files:
            out["outputFiles"] = [item.to_json() for item in self.output_files]
        if self.tries:
            out["tries"] = self.tries
        if self.process_time:
            out["processTime"] = self.process_time
        started = encode_timestamp(self.started)
        if started is not None:
            out["started"] = started
        finished = encode_timestamp(self.finished)
        if finished is not None:
            out["finished"] = finished
        if self.worker:
            out["worker"] = self.worker
        return out


@dataclass(frozen=True)
class DatumPage:
    """Paginated datum listing."""

    datums: tuple[DatumInfo, ...] = ()
    total_pages: int = 0
    page: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "DatumPage":
        doc = expect_mapping(document, "datum page")
        raw = doc.get("datums")
        if raw is None:
            raw = []
        if not isinstance(raw, (list, tuple)):
            raise ProtocolError("datum page datums field must be a JSON array")
        return cls(
            datums=tuple(DatumInfo._from_json(item) for item in raw),
            total_pages=decode_int(doc.get("totalPages"), 0),
            page=decode_int(doc.get("page"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "datums": [datum.to_json() for datum in self.datums],
            "totalPages": self.total_pages,
            "page": self.page,
        }
