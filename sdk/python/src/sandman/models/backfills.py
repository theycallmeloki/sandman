"""Backfill planning, durable record, progress, and item models."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Any, Iterable, Mapping

from ..errors import (
    InvalidArgumentError,
    OperationFailedError,
    ProtocolError,
    UnsupportedFeatureError,
)
from .common import (
    BACKFILL_PLAN_SCHEMA_VERSION,
    BACKFILL_RECORD_SCHEMA_VERSION,
    check_schema_version,
    decode_bool,
    decode_int,
    decode_object_list,
    decode_optional_int,
    decode_optional_str,
    decode_str_tuple,
    decode_timestamp,
    encode_timestamp,
    expect_mapping,
)
from .pipelines import PipelineInfo, ResourceLimits, ResourceRequests
from .replay import SideEffectPolicy


class BackfillState:
    PENDING = "pending"
    RUNNING = "running"
    CANCELLING = "cancelling"
    SUCCEEDED = "succeeded"
    FAILED = "failed"
    CANCELLED = "cancelled"

    TERMINAL = frozenset({SUCCEEDED, FAILED, CANCELLED})
    ALL = frozenset({PENDING, RUNNING, CANCELLING, SUCCEEDED, FAILED, CANCELLED})


class BackfillItemState:
    PENDING = "pending"
    DISPATCHING = "dispatching"
    RUNNING = "running"
    SUCCESS = "success"
    FAILURE = "failure"
    KILLED = "killed"
    SKIPPED = "skipped"


class BackfillFailurePolicy:
    CONTINUE = "continue"
    STOP = "stop"
    ALL = frozenset({CONTINUE, STOP})


class BackfillInputPolicy:
    ORIGINAL = "original"
    EXPLICIT = "explicit"
    CURRENT = "current"
    AS_OF = "as-of"
    SUPPORTED = frozenset({ORIGINAL, EXPLICIT})
    RESERVED = frozenset({CURRENT, AS_OF})


class BackfillDownstreamPolicy:
    NONE = "none"
    DIRECT = "direct"
    ALL_POLICY = "all"
    ALL = frozenset({NONE, DIRECT, ALL_POLICY})


DEFAULT_BACKFILL_DESTINATION_BRANCH = "backfill"


def _normalize_string_list(value: Iterable[str] | None, label: str) -> tuple[str, ...]:
    if value is None:
        return ()
    if isinstance(value, (str, bytes)):
        raise InvalidArgumentError(f"{label} must be a list of strings")
    out: list[str] = []
    for item in value:
        if not isinstance(item, str) or item == "":
            raise InvalidArgumentError(f"{label} entries must be non-empty strings")
        out.append(item)
    return tuple(out)


@dataclass(frozen=True)
class BackfillInputBinding:
    """One input leaf's frozen immutable revision."""

    repo: str = ""
    branch: str = "master"
    commit: str = ""
    path: tuple[int, ...] = ()
    key: str | None = None
    name: str | None = None
    source: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillInputBinding":
        doc = expect_mapping(document, "backfill input binding")
        raw_path = doc.get("path") or ()
        return cls(
            repo=decode_optional_str(doc.get("repo")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            commit=decode_optional_str(doc.get("commit")) or "",
            path=tuple(decode_int(item, 0) for item in raw_path),
            key=decode_optional_str(doc.get("key")) or None,
            name=decode_optional_str(doc.get("name")) or None,
            source=decode_optional_str(doc.get("source")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        if not isinstance(self.repo, str) or self.repo == "":
            raise InvalidArgumentError("backfill input binding repo must be a non-empty string")
        if not isinstance(self.commit, str) or self.commit == "":
            raise InvalidArgumentError("backfill input binding commit must be a non-empty string")
        if not isinstance(self.branch, str) or self.branch == "":
            raise InvalidArgumentError("backfill input binding branch must be a non-empty string")
        out: dict[str, Any] = {}
        if self.path:
            out["path"] = list(self.path)
        if self.key:
            out["key"] = self.key
        if self.name:
            out["name"] = self.name
        out["repo"] = self.repo
        out["branch"] = self.branch
        out["commit"] = self.commit
        if self.source:
            out["source"] = self.source
        return out


@dataclass
class BackfillRequest:
    """Request body accepted by POST /api/v1/backfills (and the plan endpoint)."""

    repo: str
    branches: tuple[str, ...] | list[str] = ()
    from_: str | None = None
    to: str | None = None
    failed_only: bool = False
    max_concurrency: int = 1
    downstream_policy: str = BackfillDownstreamPolicy.NONE
    destination_branch: str = DEFAULT_BACKFILL_DESTINATION_BRANCH
    failure_policy: str = BackfillFailurePolicy.CONTINUE
    input_policy: str | None = None
    input_bindings: tuple[BackfillInputBinding, ...] | list[BackfillInputBinding] = ()

    def validate(self) -> "BackfillRequest":
        if not isinstance(self.repo, str) or self.repo.strip() == "":
            raise InvalidArgumentError("backfill repo must be a non-empty string")
        _normalize_string_list(self.branches, "backfill branches")
        for label, value in (("from_", self.from_), ("to", self.to)):
            if value is not None and not isinstance(value, str):
                raise InvalidArgumentError(f"backfill {label} must be a string or None")
        if not isinstance(self.failed_only, bool):
            raise InvalidArgumentError("backfill failed_only must be a boolean")
        if (
            isinstance(self.max_concurrency, bool)
            or not isinstance(self.max_concurrency, int)
            or self.max_concurrency < 1
        ):
            raise InvalidArgumentError("backfill max_concurrency must be an integer >= 1")
        if self.downstream_policy not in BackfillDownstreamPolicy.ALL:
            raise InvalidArgumentError(
                f"invalid backfill downstream policy {self.downstream_policy!r}; "
                f"expected one of {sorted(BackfillDownstreamPolicy.ALL)}"
            )
        if not isinstance(self.destination_branch, str) or self.destination_branch == "":
            raise InvalidArgumentError(
                "backfill destination_branch must be a non-empty string"
            )
        if self.failure_policy not in BackfillFailurePolicy.ALL:
            raise InvalidArgumentError(
                f"invalid backfill failure policy {self.failure_policy!r}; "
                f"expected one of {sorted(BackfillFailurePolicy.ALL)}"
            )
        policy = self.input_policy
        if policy not in (None, ""):
            if not isinstance(policy, str):
                raise InvalidArgumentError("backfill input_policy must be a string or None")
            if policy in BackfillInputPolicy.RESERVED:
                raise UnsupportedFeatureError(
                    f"backfill input policy {policy!r} is reserved but not implemented yet; "
                    "use 'original' or 'explicit'",
                    feature="backfill_input_policy",
                    endpoint="/api/v1/backfills",
                    reason="reserved_input_policy",
                    details={"inputPolicy": policy},
                )
            if policy not in BackfillInputPolicy.SUPPORTED:
                raise InvalidArgumentError(
                    f"invalid backfill input policy {policy!r}; "
                    "use 'original' or 'explicit'"
                )
        if self.input_bindings is not None:
            if isinstance(self.input_bindings, (str, bytes)) or not isinstance(
                self.input_bindings, (list, tuple)
            ):
                raise InvalidArgumentError(
                    "backfill input_bindings must be a list of BackfillInputBinding"
                )
            for binding in self.input_bindings:
                if not isinstance(binding, BackfillInputBinding):
                    raise InvalidArgumentError(
                        "backfill input_bindings must contain BackfillInputBinding objects"
                    )
        return self

    def to_json(self) -> dict[str, Any]:
        self.validate()
        branches = _normalize_string_list(self.branches, "backfill branches")
        bindings = tuple(self.input_bindings or ())
        policy = self.input_policy or None
        if policy is None and bindings:
            policy = BackfillInputPolicy.EXPLICIT
        out: dict[str, Any] = {"repo": self.repo}
        if branches:
            out["branches"] = list(branches)
        if self.from_:
            out["from"] = self.from_
        if self.to:
            out["to"] = self.to
        if self.failed_only:
            out["failedOnly"] = True
        out["maxConcurrency"] = self.max_concurrency
        out["downstreamPolicy"] = self.downstream_policy
        out["destinationBranch"] = self.destination_branch
        out["failurePolicy"] = self.failure_policy
        if policy is not None:
            out["inputPolicy"] = policy
        if bindings:
            out["inputBindings"] = [binding.to_json() for binding in bindings]
        return out


class BackfillPlanRequest(BackfillRequest):
    """Dry-run planning request (same selectors as BackfillRequest)."""


@dataclass(frozen=True)
class BackfillPipelineSnapshot:
    """Immutable pipeline execution plan frozen at backfill acceptance."""

    name: str = ""
    version: int = 0
    spec_commit: str = ""
    image_digest: str | None = None
    pipeline: PipelineInfo | None = None
    output_branch: str = ""
    resource_requests: ResourceRequests | None = None
    resource_limits: ResourceLimits | None = None
    side_effects: SideEffectPolicy | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillPipelineSnapshot":
        doc = expect_mapping(document, "backfill pipeline snapshot")
        pipeline = doc.get("pipeline")
        requests = doc.get("resourceRequests")
        limits = doc.get("resourceLimits")
        side_effects = doc.get("sideEffects")
        return cls(
            name=decode_optional_str(doc.get("name")) or "",
            version=decode_int(doc.get("version"), 0),
            spec_commit=decode_optional_str(doc.get("specCommit")) or "",
            image_digest=decode_optional_str(doc.get("imageDigest")) or None,
            pipeline=PipelineInfo._from_json(pipeline)
            if isinstance(pipeline, Mapping)
            else None,
            output_branch=decode_optional_str(doc.get("outputBranch")) or "",
            resource_requests=ResourceRequests._from_json(requests)
            if isinstance(requests, Mapping)
            else None,
            resource_limits=ResourceLimits._from_json(limits)
            if isinstance(limits, Mapping)
            else None,
            side_effects=SideEffectPolicy._from_json(side_effects)
            if isinstance(side_effects, Mapping)
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "name": self.name,
            "version": self.version,
            "specCommit": self.spec_commit,
            "imageDigest": self.image_digest,
            "outputBranch": self.output_branch,
        }
        if self.pipeline is not None:
            out["pipeline"] = self.pipeline.to_json()
        if self.resource_requests is not None:
            value = self.resource_requests.to_json()
            if value:
                out["resourceRequests"] = value
        if self.resource_limits is not None:
            value = self.resource_limits.to_json()
            if value:
                out["resourceLimits"] = value
        if self.side_effects is not None:
            out["sideEffects"] = self.side_effects.to_json()
        return out


@dataclass(frozen=True)
class BackfillHistoricalJob:
    """Durable historical job binding evidence used by original input resolution."""

    id: str = ""
    pipeline: str = ""
    state: str | None = None
    started: datetime | None = None
    finished: datetime | None = None
    backfill_id: str | None = None
    replay_of: str | None = None
    input_commits: tuple[str, ...] = ()
    input_bindings: tuple[BackfillInputBinding, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillHistoricalJob":
        doc = expect_mapping(document, "backfill historical job")
        return cls(
            id=decode_optional_str(doc.get("id")) or "",
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            state=decode_optional_str(doc.get("state")) or None,
            started=decode_timestamp(doc.get("started")),
            finished=decode_timestamp(doc.get("finished")),
            backfill_id=decode_optional_str(doc.get("backfillId")) or None,
            replay_of=decode_optional_str(doc.get("replayOf")) or None,
            input_commits=decode_str_tuple(doc.get("inputCommits")),
            input_bindings=tuple(
                BackfillInputBinding._from_json(item)
                for item in decode_object_list(
                    doc.get("inputBindings"), "backfill job bindings"
                )
            ),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"id": self.id, "pipeline": self.pipeline}
        for key, value in (
            ("state", self.state),
            ("started", encode_timestamp(self.started)),
            ("finished", encode_timestamp(self.finished)),
            ("backfillId", self.backfill_id),
            ("replayOf", self.replay_of),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.input_commits:
            out["inputCommits"] = list(self.input_commits)
        if self.input_bindings:
            out["inputBindings"] = [item.to_json() for item in self.input_bindings]
        return out


@dataclass(frozen=True)
class BackfillRevision:
    commit: str = ""
    branch: str = ""
    parent: str | None = None
    description: str | None = None
    created_at: datetime | None = None
    failed_job_count: int | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillRevision":
        doc = expect_mapping(document, "backfill revision")
        return cls(
            commit=decode_optional_str(doc.get("commit")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            parent=decode_optional_str(doc.get("parent")) or None,
            description=decode_optional_str(doc.get("description")) or None,
            created_at=decode_timestamp(doc.get("createdAt")),
            failed_job_count=decode_optional_int(doc.get("failedJobCount")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "commit": self.commit,
            "branch": self.branch,
            "parent": self.parent or "",
            "description": self.description or "",
            "createdAt": encode_timestamp(self.created_at) or "",
        }
        if self.failed_job_count is not None:
            out["failedJobCount"] = self.failed_job_count
        return out


@dataclass(frozen=True)
class BackfillSkippedRevision:
    commit: str = ""
    branch: str = ""
    reason: str = ""

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillSkippedRevision":
        doc = expect_mapping(document, "skipped revision")
        return cls(
            commit=decode_optional_str(doc.get("commit")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            reason=decode_optional_str(doc.get("reason")) or "",
        )

    def to_json(self) -> dict[str, Any]:
        return {"commit": self.commit, "branch": self.branch, "reason": self.reason}


@dataclass(frozen=True)
class BackfillPlannedJob:
    pipeline: str = ""
    revision: str = ""
    branch: str = ""
    input_policy: str | None = None
    input_bindings: tuple[BackfillInputBinding, ...] = ()
    pipeline_version: int = 0
    spec_commit: str = ""
    image_digest: str | None = None
    frozen_pipeline: BackfillPipelineSnapshot | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillPlannedJob":
        doc = expect_mapping(document, "planned job")
        frozen = doc.get("frozenPipeline")
        return cls(
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            revision=decode_optional_str(doc.get("revision")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            input_policy=decode_optional_str(doc.get("inputPolicy")) or None,
            input_bindings=tuple(
                BackfillInputBinding._from_json(item)
                for item in decode_object_list(
                    doc.get("inputBindings"), "planned job bindings"
                )
            ),
            pipeline_version=decode_int(doc.get("pipelineVersion"), 0),
            spec_commit=decode_optional_str(doc.get("specCommit")) or "",
            image_digest=decode_optional_str(doc.get("imageDigest")) or None,
            frozen_pipeline=BackfillPipelineSnapshot._from_json(frozen)
            if isinstance(frozen, Mapping)
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "pipeline": self.pipeline,
            "revision": self.revision,
            "branch": self.branch,
            "inputBindings": [item.to_json() for item in self.input_bindings],
            "pipelineVersion": self.pipeline_version,
            "specCommit": self.spec_commit,
            "imageDigest": self.image_digest,
            "frozenPipeline": self.frozen_pipeline.to_json()
            if self.frozen_pipeline is not None
            else None,
        }
        if self.input_policy:
            out["inputPolicy"] = self.input_policy
        return out


@dataclass(frozen=True)
class BackfillAffectedPipeline:
    name: str = ""
    role: str = ""
    hop: int = 0
    branches: tuple[str, ...] = ()
    estimated_jobs: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillAffectedPipeline":
        doc = expect_mapping(document, "affected pipeline")
        return cls(
            name=decode_optional_str(doc.get("name")) or "",
            role=decode_optional_str(doc.get("role")) or "",
            hop=decode_int(doc.get("hop"), 0),
            branches=decode_str_tuple(doc.get("branches")),
            estimated_jobs=decode_int(doc.get("estimatedJobs"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "name": self.name,
            "role": self.role,
            "hop": self.hop,
            "branches": list(self.branches),
            "estimatedJobs": self.estimated_jobs,
        }


@dataclass(frozen=True)
class BackfillPlan:
    """Stable schemaVersion-2 dry-run backfill plan."""

    schema_version: int = BACKFILL_PLAN_SCHEMA_VERSION
    dry_run: bool = True
    repo: str = ""
    branches: tuple[str, ...] = ()
    from_: str = ""
    to: str = ""
    failed_only: bool = False
    max_concurrency: int = 1
    downstream_policy: str = BackfillDownstreamPolicy.NONE
    destination_branch: str = DEFAULT_BACKFILL_DESTINATION_BRANCH
    failure_policy: str = BackfillFailurePolicy.CONTINUE
    input_policy: str | None = None
    revisions: tuple[BackfillRevision, ...] = ()
    skipped_revisions: tuple[BackfillSkippedRevision, ...] = ()
    excluded_revision_count: int = 0
    affected_pipelines: tuple[BackfillAffectedPipeline, ...] = ()
    planned_jobs: tuple[BackfillPlannedJob, ...] = ()
    estimated_job_count: int = 0
    warnings: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillPlan":
        doc = expect_mapping(document, "backfill plan")
        version = check_schema_version(doc, "backfill_plan")
        return cls(
            schema_version=version,
            dry_run=decode_bool(doc.get("dryRun"), True),
            repo=decode_optional_str(doc.get("repo")) or "",
            branches=decode_str_tuple(doc.get("branches")),
            from_=decode_optional_str(doc.get("from")) or "",
            to=decode_optional_str(doc.get("to")) or "",
            failed_only=decode_bool(doc.get("failedOnly"), False),
            max_concurrency=decode_int(doc.get("maxConcurrency"), 1),
            downstream_policy=decode_optional_str(doc.get("downstreamPolicy"))
            or BackfillDownstreamPolicy.NONE,
            destination_branch=decode_optional_str(doc.get("destinationBranch"))
            or DEFAULT_BACKFILL_DESTINATION_BRANCH,
            failure_policy=decode_optional_str(doc.get("failurePolicy"))
            or BackfillFailurePolicy.CONTINUE,
            input_policy=decode_optional_str(doc.get("inputPolicy")) or None,
            revisions=tuple(
                BackfillRevision._from_json(item)
                for item in decode_object_list(doc.get("revisions"), "plan revisions")
            ),
            skipped_revisions=tuple(
                BackfillSkippedRevision._from_json(item)
                for item in decode_object_list(
                    doc.get("skippedRevisions"), "skipped revisions"
                )
            ),
            excluded_revision_count=decode_int(doc.get("excludedRevisionCount"), 0),
            affected_pipelines=tuple(
                BackfillAffectedPipeline._from_json(item)
                for item in decode_object_list(
                    doc.get("affectedPipelines"), "affected pipelines"
                )
            ),
            planned_jobs=tuple(
                BackfillPlannedJob._from_json(item)
                for item in decode_object_list(doc.get("plannedJobs"), "planned jobs")
            ),
            estimated_job_count=decode_int(doc.get("estimatedJobCount"), 0),
            warnings=decode_str_tuple(doc.get("warnings")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "dryRun": self.dry_run,
            "repo": self.repo,
            "branches": list(self.branches),
            "from": self.from_,
            "to": self.to,
            "failedOnly": self.failed_only,
            "maxConcurrency": self.max_concurrency,
            "downstreamPolicy": self.downstream_policy,
            "destinationBranch": self.destination_branch,
            "failurePolicy": self.failure_policy,
            "revisions": [item.to_json() for item in self.revisions],
            "skippedRevisions": [item.to_json() for item in self.skipped_revisions],
            "excludedRevisionCount": self.excluded_revision_count,
            "affectedPipelines": [item.to_json() for item in self.affected_pipelines],
            "plannedJobs": [item.to_json() for item in self.planned_jobs],
            "estimatedJobCount": self.estimated_job_count,
            "warnings": list(self.warnings),
        }
        if self.input_policy is not None:
            out["inputPolicy"] = self.input_policy
        return out


@dataclass(frozen=True)
class BackfillProgress:
    total: int = 0
    pending: int = 0
    running: int = 0
    success: int = 0
    failure: int = 0
    killed: int = 0
    skipped: int = 0
    running_jobs: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillProgress":
        doc = expect_mapping(document, "backfill progress")
        return cls(
            total=decode_int(doc.get("total"), 0),
            pending=decode_int(doc.get("pending"), 0),
            running=decode_int(doc.get("running"), 0),
            success=decode_int(doc.get("success"), 0),
            failure=decode_int(doc.get("failure"), 0),
            killed=decode_int(doc.get("killed"), 0),
            skipped=decode_int(doc.get("skipped"), 0),
            running_jobs=decode_str_tuple(doc.get("runningJobs")),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "total": self.total,
            "pending": self.pending,
            "running": self.running,
            "success": self.success,
            "failure": self.failure,
            "killed": self.killed,
            "skipped": self.skipped,
            "runningJobs": list(self.running_jobs),
        }


@dataclass(frozen=True)
class BackfillItem:
    pipeline: str = ""
    revision: str = ""
    branch: str = ""
    destination_branch: str = ""
    state: str = ""
    job_id: str | None = None
    output_commit: str | None = None
    provenance: tuple[str, ...] = ()
    reason: str | None = None
    started: datetime | None = None
    finished: datetime | None = None
    input_policy: str | None = None
    input_bindings: tuple[BackfillInputBinding, ...] = ()
    pipeline_version: int = 0
    spec_commit: str | None = None
    image_digest: str | None = None
    frozen_pipeline: BackfillPipelineSnapshot | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillItem":
        doc = expect_mapping(document, "backfill item")
        frozen = doc.get("frozenPipeline")
        return cls(
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            revision=decode_optional_str(doc.get("revision")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            destination_branch=decode_optional_str(doc.get("destinationBranch")) or "",
            state=decode_optional_str(doc.get("state")) or "",
            job_id=decode_optional_str(doc.get("jobId")) or None,
            output_commit=decode_optional_str(doc.get("outputCommit")) or None,
            provenance=decode_str_tuple(doc.get("provenance")),
            reason=decode_optional_str(doc.get("reason")) or None,
            started=decode_timestamp(doc.get("started")),
            finished=decode_timestamp(doc.get("finished")),
            input_policy=decode_optional_str(doc.get("inputPolicy")) or None,
            input_bindings=tuple(
                BackfillInputBinding._from_json(item)
                for item in decode_object_list(
                    doc.get("inputBindings"), "item input bindings"
                )
            ),
            pipeline_version=decode_int(doc.get("pipelineVersion"), 0),
            spec_commit=decode_optional_str(doc.get("specCommit")) or None,
            image_digest=decode_optional_str(doc.get("imageDigest")) or None,
            frozen_pipeline=BackfillPipelineSnapshot._from_json(frozen)
            if isinstance(frozen, Mapping)
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "pipeline": self.pipeline,
            "revision": self.revision,
            "branch": self.branch,
            "destinationBranch": self.destination_branch,
            "state": self.state,
            "provenance": list(self.provenance),
        }
        for key, value in (
            ("jobId", self.job_id),
            ("outputCommit", self.output_commit),
            ("reason", self.reason),
            ("started", encode_timestamp(self.started)),
            ("finished", encode_timestamp(self.finished)),
            ("inputPolicy", self.input_policy),
            ("specCommit", self.spec_commit),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.input_bindings:
            out["inputBindings"] = [item.to_json() for item in self.input_bindings]
        if self.pipeline_version:
            out["pipelineVersion"] = self.pipeline_version
        if self.image_digest is not None:
            out["imageDigest"] = self.image_digest
        if self.frozen_pipeline is not None:
            out["frozenPipeline"] = self.frozen_pipeline.to_json()
        return out


@dataclass(frozen=True)
class BackfillRecord:
    """Stable schemaVersion-2 durable backfill record."""

    schema_version: int = BACKFILL_RECORD_SCHEMA_VERSION
    id: str = ""
    state: str = ""
    repo: str = ""
    branches: tuple[str, ...] = ()
    from_: str = ""
    to: str = ""
    failed_only: bool = False
    max_concurrency: int = 0
    downstream_policy: str = ""
    destination_branch: str = ""
    failure_policy: str = ""
    input_policy: str | None = None
    created_at: datetime | None = None
    started_at: datetime | None = None
    finished_at: datetime | None = None
    cancel_requested: bool = False
    items: tuple[BackfillItem, ...] = ()
    progress: BackfillProgress = BackfillProgress()
    warnings: tuple[str, ...] = ()
    side_effects: SideEffectPolicy | None = None
    frozen_pipelines: tuple[BackfillPipelineSnapshot, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "BackfillRecord":
        doc = expect_mapping(document, "backfill record")
        version = check_schema_version(
            doc,
            "backfill_record",
            default=BACKFILL_RECORD_SCHEMA_VERSION,
        )
        progress = doc.get("progress")
        side_effects = doc.get("sideEffects")
        return cls(
            schema_version=version,
            id=decode_optional_str(doc.get("id")) or "",
            state=decode_optional_str(doc.get("state")) or "",
            repo=decode_optional_str(doc.get("repo")) or "",
            branches=decode_str_tuple(doc.get("branches")),
            from_=decode_optional_str(doc.get("from")) or "",
            to=decode_optional_str(doc.get("to")) or "",
            failed_only=decode_bool(doc.get("failedOnly"), False),
            max_concurrency=decode_int(doc.get("maxConcurrency"), 0),
            downstream_policy=decode_optional_str(doc.get("downstreamPolicy")) or "",
            destination_branch=decode_optional_str(doc.get("destinationBranch")) or "",
            failure_policy=decode_optional_str(doc.get("failurePolicy")) or "",
            input_policy=decode_optional_str(doc.get("inputPolicy")) or None,
            created_at=decode_timestamp(doc.get("createdAt")),
            started_at=decode_timestamp(doc.get("startedAt")),
            finished_at=decode_timestamp(doc.get("finishedAt")),
            cancel_requested=decode_bool(doc.get("cancelRequested"), False),
            items=tuple(
                BackfillItem._from_json(item)
                for item in decode_object_list(doc.get("items"), "backfill items")
            ),
            progress=BackfillProgress._from_json(progress)
            if isinstance(progress, Mapping)
            else BackfillProgress(),
            warnings=decode_str_tuple(doc.get("warnings")),
            side_effects=SideEffectPolicy._from_json(side_effects)
            if isinstance(side_effects, Mapping)
            else None,
            frozen_pipelines=tuple(
                BackfillPipelineSnapshot._from_json(item)
                for item in decode_object_list(
                    doc.get("frozenPipelines"), "frozen pipelines"
                )
            ),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "id": self.id,
            "state": self.state,
            "repo": self.repo,
            "branches": list(self.branches),
            "from": self.from_,
            "to": self.to,
            "failedOnly": self.failed_only,
            "maxConcurrency": self.max_concurrency,
            "downstreamPolicy": self.downstream_policy,
            "destinationBranch": self.destination_branch,
            "failurePolicy": self.failure_policy,
            "createdAt": encode_timestamp(self.created_at) or "",
            "cancelRequested": self.cancel_requested,
            "items": [item.to_json() for item in self.items],
            "progress": self.progress.to_json(),
            "warnings": list(self.warnings),
        }
        for key, value in (
            ("inputPolicy", self.input_policy),
            ("startedAt", encode_timestamp(self.started_at)),
            ("finishedAt", encode_timestamp(self.finished_at)),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.side_effects is not None:
            out["sideEffects"] = self.side_effects.to_json()
        if self.frozen_pipelines:
            out["frozenPipelines"] = [
                item.to_json() for item in self.frozen_pipelines
            ]
        return out

    def require_success(self) -> "BackfillRecord":
        """Raise OperationFailedError when the backfill reached state failed."""

        if self.state == BackfillState.FAILED:
            message = (
                f"backfill {self.id} failed: success={self.progress.success} "
                f"failure={self.progress.failure} killed={self.progress.killed} "
                f"skipped={self.progress.skipped}"
            )
            raise OperationFailedError(
                message,
                details={
                    "backfillId": self.id,
                    "state": self.state,
                    "progress": self.progress.to_json(),
                },
                result=self,
            )
        return self


__all__ = [
    "BackfillAffectedPipeline",
    "BackfillDownstreamPolicy",
    "BackfillFailurePolicy",
    "BackfillHistoricalJob",
    "BackfillInputBinding",
    "BackfillInputPolicy",
    "BackfillItem",
    "BackfillItemState",
    "BackfillPlan",
    "BackfillPlanRequest",
    "BackfillPlannedJob",
    "BackfillPipelineSnapshot",
    "BackfillProgress",
    "BackfillRecord",
    "BackfillRequest",
    "BackfillRevision",
    "BackfillSkippedRevision",
    "BackfillState",
    "DEFAULT_BACKFILL_DESTINATION_BRANCH",
]
