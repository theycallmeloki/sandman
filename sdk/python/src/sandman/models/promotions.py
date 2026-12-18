"""Dataset promotion plan, apply/rollback record, and audit models (schemaVersion 1)."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime
from typing import Any, Mapping

from ..errors import InvalidArgumentError
from .common import (
    PROMOTION_SCHEMA_VERSION,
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


class PromotionAction:
    PROMOTE = "promote"
    ROLLBACK = "rollback"
    ALL = frozenset({PROMOTE, ROLLBACK})


class PromotionValidationPolicy:
    REQUIRE = "require"
    ADVISORY = "advisory"
    ALL = frozenset({REQUIRE, ADVISORY})


class PromotionStatus:
    OPEN = "open"
    APPLIED = "applied"
    COMPLETED = "completed"
    NOOP = "noop"
    REJECTED = "rejected"
    CONFLICT = "conflict"
    ABORTED = "aborted"


class PromotionValidationOutcome:
    PASSED = "passed"
    FAILED = "failed"
    UNAVAILABLE = "unavailable"
    SKIPPED = "skipped"


PROMOTION_DEFAULT_MAX_DIFF_FILES = 1000
PROMOTION_MAX_DIFF_FILES = 10000
PROMOTION_LIST_DEFAULT_LIMIT = 50
PROMOTION_LIST_MAX_LIMIT = 200


def _norm_action(action: str | None) -> str:
    value = action if action not in (None, "") else PromotionAction.PROMOTE
    if value not in PromotionAction.ALL:
        raise InvalidArgumentError(
            f"invalid promotion action {value!r}; expected 'promote' or 'rollback'"
        )
    return value


def _norm_policy(policy: str | None) -> str:
    value = policy if policy not in (None, "") else PromotionValidationPolicy.REQUIRE
    if value not in PromotionValidationPolicy.ALL:
        raise InvalidArgumentError(
            f"invalid promotion validation policy {value!r}; expected 'require' or 'advisory'"
        )
    return value


def _require_text(value: Any, label: str) -> str:
    if not isinstance(value, str) or value.strip() == "":
        raise InvalidArgumentError(f"promotion {label} must be a non-empty string")
    return value


@dataclass
class PromotionPlanRequest:
    """POST /api/v1/promotions/plan request body."""

    source: str = ""
    destination: str = ""
    action: str = PromotionAction.PROMOTE
    promotion_id: str | None = None
    validation_policy: str = PromotionValidationPolicy.REQUIRE
    allow_empty: bool = False
    max_diff_files: int | None = PROMOTION_DEFAULT_MAX_DIFF_FILES

    def validate(self) -> "PromotionPlanRequest":
        action = _norm_action(self.action)
        _require_text(self.destination, "destination")
        _norm_policy(self.validation_policy)
        if action == PromotionAction.PROMOTE:
            _require_text(self.source, "source")
            if self.promotion_id:
                raise InvalidArgumentError(
                    "promotion_id is only valid for rollback"
                )
        else:
            if self.source not in (None, ""):
                raise InvalidArgumentError("source is not allowed for rollback plans")
        if self.promotion_id is not None and not isinstance(self.promotion_id, str):
            raise InvalidArgumentError("promotion_id must be a string or None")
        if not isinstance(self.allow_empty, bool):
            raise InvalidArgumentError("allow_empty must be a boolean")
        if self.max_diff_files is not None:
            if (
                isinstance(self.max_diff_files, bool)
                or not isinstance(self.max_diff_files, int)
                or self.max_diff_files < 1
                or self.max_diff_files > PROMOTION_MAX_DIFF_FILES
            ):
                raise InvalidArgumentError(
                    f"max_diff_files must be between 1 and {PROMOTION_MAX_DIFF_FILES}"
                )
        return self

    def to_json(self) -> dict[str, Any]:
        self.validate()
        out: dict[str, Any] = {
            "action": _norm_action(self.action),
            "destination": self.destination,
            "validationPolicy": _norm_policy(self.validation_policy),
        }
        if self.source:
            out["source"] = self.source
        if self.promotion_id:
            out["promotionId"] = self.promotion_id
        if self.allow_empty:
            out["allowEmpty"] = True
        if self.max_diff_files is not None:
            out["maxDiffFiles"] = self.max_diff_files
        return out


@dataclass
class PromotionApplyRequest:
    """POST /api/v1/promotions request body for a promotion apply."""

    source: str = ""
    destination: str = ""
    expected_destination_head: str = ""
    action: str = PromotionAction.PROMOTE
    promotion_id: str | None = None
    expected_source_commit: str | None = None
    expected_plan_hash: str | None = None
    validation_policy: str = PromotionValidationPolicy.REQUIRE
    allow_empty: bool = False
    idempotency_key: str | None = None

    def validate(self) -> "PromotionApplyRequest":
        action = _norm_action(self.action)
        _require_text(self.destination, "destination")
        _require_text(self.expected_destination_head, "expected_destination_head")
        _norm_policy(self.validation_policy)
        if action == PromotionAction.PROMOTE:
            _require_text(self.source, "source")
            if self.promotion_id:
                raise InvalidArgumentError(
                    "promotion_id is only valid for rollback"
                )
        else:
            if self.source not in (None, ""):
                raise InvalidArgumentError("source is not allowed for rollback")
        if not isinstance(self.allow_empty, bool):
            raise InvalidArgumentError("allow_empty must be a boolean")
        for label, value in (
            ("promotion_id", self.promotion_id),
            ("expected_source_commit", self.expected_source_commit),
            ("expected_plan_hash", self.expected_plan_hash),
            ("idempotency_key", self.idempotency_key),
        ):
            if value is not None and not isinstance(value, str):
                raise InvalidArgumentError(f"promotion {label} must be a string or None")
        return self

    def to_json(self) -> dict[str, Any]:
        self.validate()
        out: dict[str, Any] = {
            "action": _norm_action(self.action),
            "destination": self.destination,
            "expectedDestinationHead": self.expected_destination_head,
            "validationPolicy": _norm_policy(self.validation_policy),
        }
        if self.source:
            out["source"] = self.source
        if self.promotion_id:
            out["promotionId"] = self.promotion_id
        if self.expected_source_commit:
            out["expectedSourceCommit"] = self.expected_source_commit
        if self.expected_plan_hash:
            out["expectedPlanHash"] = self.expected_plan_hash
        if self.allow_empty:
            out["allowEmpty"] = True
        if self.idempotency_key:
            out["idempotencyKey"] = self.idempotency_key
        return out


@dataclass
class PromotionRollbackRequest:
    """POST /api/v1/promotions body for a rollback apply (action rollback)."""

    destination: str = ""
    expected_destination_head: str = ""
    promotion_id: str | None = None
    expected_plan_hash: str | None = None
    validation_policy: str = PromotionValidationPolicy.REQUIRE
    allow_empty: bool = False

    def validate(self) -> "PromotionRollbackRequest":
        _require_text(self.destination, "destination")
        _require_text(self.expected_destination_head, "expected_destination_head")
        _norm_policy(self.validation_policy)
        for label, value in (
            ("promotion_id", self.promotion_id),
            ("expected_plan_hash", self.expected_plan_hash),
        ):
            if value is not None and not isinstance(value, str):
                raise InvalidArgumentError(f"promotion {label} must be a string or None")
        if not isinstance(self.allow_empty, bool):
            raise InvalidArgumentError("allow_empty must be a boolean")
        return self

    def to_json(self) -> dict[str, Any]:
        self.validate()
        out: dict[str, Any] = {
            "action": PromotionAction.ROLLBACK,
            "destination": self.destination,
            "expectedDestinationHead": self.expected_destination_head,
            "validationPolicy": _norm_policy(self.validation_policy),
        }
        if self.promotion_id:
            out["promotionId"] = self.promotion_id
        if self.expected_plan_hash:
            out["expectedPlanHash"] = self.expected_plan_hash
        if self.allow_empty:
            out["allowEmpty"] = True
        return out


@dataclass(frozen=True)
class PromotionRevision:
    ref: str = ""
    repo: str = ""
    branch: str = ""
    commit: str = ""
    origin_branch: str = ""
    parent: str | None = None
    description: str | None = None
    created_at: datetime | None = None
    finished: bool = False
    empty: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionRevision":
        doc = expect_mapping(document, "promotion revision")
        return cls(
            ref=decode_optional_str(doc.get("ref")) or "",
            repo=decode_optional_str(doc.get("repo")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            commit=decode_optional_str(doc.get("commit")) or "",
            origin_branch=decode_optional_str(doc.get("originBranch")) or "",
            parent=decode_optional_str(doc.get("parent")) or None,
            description=decode_optional_str(doc.get("description")) or None,
            created_at=decode_timestamp(doc.get("createdAt")),
            finished=decode_bool(doc.get("finished"), False),
            empty=decode_bool(doc.get("empty"), False),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "ref": self.ref,
            "repo": self.repo,
            "branch": self.branch,
            "commit": self.commit,
            "originBranch": self.origin_branch,
            "finished": self.finished,
            "empty": self.empty,
        }
        for key, value in (
            ("parent", self.parent),
            ("description", self.description),
            ("createdAt", encode_timestamp(self.created_at)),
        ):
            if value is not None and value != "":
                out[key] = value
        return out


@dataclass(frozen=True)
class PromotionDestination:
    ref: str = ""
    repo: str = ""
    branch: str = ""
    open_commits: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionDestination":
        doc = expect_mapping(document, "promotion destination")
        return cls(
            ref=decode_optional_str(doc.get("ref")) or "",
            repo=decode_optional_str(doc.get("repo")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            open_commits=decode_str_tuple(doc.get("openCommits")),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "ref": self.ref,
            "repo": self.repo,
            "branch": self.branch,
            "openCommits": list(self.open_commits),
        }


@dataclass(frozen=True)
class PromotionBlocking:
    code: str = ""
    message: str = ""
    check_ids: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionBlocking":
        doc = expect_mapping(document, "promotion blocking")
        return cls(
            code=decode_optional_str(doc.get("code")) or "",
            message=decode_optional_str(doc.get("message")) or "",
            check_ids=decode_str_tuple(doc.get("checkIds")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"code": self.code, "message": self.message}
        if self.check_ids:
            out["checkIds"] = list(self.check_ids)
        return out


@dataclass(frozen=True)
class PromotionDiffCounts:
    added: int = 0
    modified: int = 0
    deleted: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionDiffCounts":
        doc = expect_mapping(document, "promotion diff counts")
        return cls(
            added=decode_int(doc.get("added"), 0),
            modified=decode_int(doc.get("modified"), 0),
            deleted=decode_int(doc.get("deleted"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "added": self.added,
            "modified": self.modified,
            "deleted": self.deleted,
        }


@dataclass(frozen=True)
class PromotionDiffFile:
    path: str = ""
    change: str = ""
    base_hash: str | None = None
    new_hash: str | None = None
    base_size: int = 0
    new_size: int = 0
    delta_bytes: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionDiffFile":
        doc = expect_mapping(document, "promotion diff file")
        return cls(
            path=decode_optional_str(doc.get("path")) or "",
            change=decode_optional_str(doc.get("change")) or "",
            base_hash=decode_optional_str(doc.get("baseHash")) or None,
            new_hash=decode_optional_str(doc.get("newHash")) or None,
            base_size=decode_int(doc.get("baseSize"), 0),
            new_size=decode_int(doc.get("newSize"), 0),
            delta_bytes=decode_int(doc.get("deltaBytes"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "path": self.path,
            "change": self.change,
            "baseSize": self.base_size,
            "newSize": self.new_size,
            "deltaBytes": self.delta_bytes,
        }
        if self.base_hash:
            out["baseHash"] = self.base_hash
        if self.new_hash:
            out["newHash"] = self.new_hash
        return out


@dataclass(frozen=True)
class PromotionDiff:
    base_revision: str = ""
    head_revision: str = ""
    base_bytes: int = 0
    head_bytes: int = 0
    delta_bytes: int = 0
    counts: PromotionDiffCounts = PromotionDiffCounts()
    total_changes: int = 0
    truncated: bool = False
    files: tuple[PromotionDiffFile, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionDiff":
        doc = expect_mapping(document, "promotion diff")
        counts = doc.get("counts")
        return cls(
            base_revision=decode_optional_str(doc.get("baseRevision")) or "",
            head_revision=decode_optional_str(doc.get("headRevision")) or "",
            base_bytes=decode_int(doc.get("baseBytes"), 0),
            head_bytes=decode_int(doc.get("headBytes"), 0),
            delta_bytes=decode_int(doc.get("deltaBytes"), 0),
            counts=PromotionDiffCounts._from_json(counts)
            if isinstance(counts, Mapping)
            else PromotionDiffCounts(),
            total_changes=decode_int(doc.get("totalChanges"), 0),
            truncated=decode_bool(doc.get("truncated"), False),
            files=tuple(
                PromotionDiffFile._from_json(item)
                for item in decode_object_list(doc.get("files"), "promotion diff files")
            ),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "baseRevision": self.base_revision,
            "headRevision": self.head_revision,
            "baseBytes": self.base_bytes,
            "headBytes": self.head_bytes,
            "deltaBytes": self.delta_bytes,
            "counts": self.counts.to_json(),
            "totalChanges": self.total_changes,
            "truncated": self.truncated,
            "files": [item.to_json() for item in self.files],
        }


@dataclass(frozen=True)
class PromotionGap:
    item: str = ""
    id: str = ""
    pipeline: str = ""
    reason: str = ""

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionGap":
        doc = expect_mapping(document, "promotion gap")
        return cls(
            item=decode_optional_str(doc.get("item")) or "",
            id=decode_optional_str(doc.get("id")) or "",
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            reason=decode_optional_str(doc.get("reason")) or "",
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "item": self.item,
            "id": self.id,
            "pipeline": self.pipeline,
            "reason": self.reason,
        }


@dataclass(frozen=True)
class PromotionInputBinding:
    path: tuple[int, ...] = ()
    key: str = ""
    name: str | None = None
    repo: str | None = None
    branch: str | None = None
    commit: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionInputBinding":
        doc = expect_mapping(document, "promotion input binding")
        raw_path = doc.get("path") or ()
        return cls(
            path=tuple(decode_int(item, 0) for item in raw_path),
            key=decode_optional_str(doc.get("key")) or "",
            name=decode_optional_str(doc.get("name")) or None,
            repo=decode_optional_str(doc.get("repo")) or None,
            branch=decode_optional_str(doc.get("branch")) or None,
            commit=decode_optional_str(doc.get("commit")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"path": list(self.path), "key": self.key}
        for key, value in (
            ("name", self.name),
            ("repo", self.repo),
            ("branch", self.branch),
            ("commit", self.commit),
        ):
            if value is not None and value != "":
                out[key] = value
        return out


@dataclass(frozen=True)
class PromotionProducerJob:
    job_id: str = ""
    pipeline: str = ""
    pipeline_version: int = 0
    spec_commit: str | None = None
    execution_plan_hash: str = ""
    manifest_id: str = ""
    manifest_available: bool = False
    state: str = ""
    output_commit: str = ""
    image: str | None = None
    image_digest: str | None = None
    input_bindings: tuple[PromotionInputBinding, ...] = ()
    input_commits: tuple[str, ...] = ()
    finished: datetime | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionProducerJob":
        doc = expect_mapping(document, "promotion producer job")
        return cls(
            job_id=decode_optional_str(doc.get("jobId")) or "",
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            pipeline_version=decode_int(doc.get("pipelineVersion"), 0),
            spec_commit=decode_optional_str(doc.get("specCommit")) or None,
            execution_plan_hash=decode_optional_str(doc.get("executionPlanHash")) or "",
            manifest_id=decode_optional_str(doc.get("manifestId")) or "",
            manifest_available=decode_bool(doc.get("manifestAvailable"), False),
            state=decode_optional_str(doc.get("state")) or "",
            output_commit=decode_optional_str(doc.get("outputCommit")) or "",
            image=decode_optional_str(doc.get("image")) or None,
            image_digest=decode_optional_str(doc.get("imageDigest")) or None,
            input_bindings=tuple(
                PromotionInputBinding._from_json(item)
                for item in decode_object_list(
                    doc.get("inputBindings"), "producer input bindings"
                )
            ),
            input_commits=decode_str_tuple(doc.get("inputCommits")),
            finished=decode_timestamp(doc.get("finished")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "jobId": self.job_id,
            "pipeline": self.pipeline,
            "pipelineVersion": self.pipeline_version,
            "executionPlanHash": self.execution_plan_hash,
            "manifestId": self.manifest_id,
            "manifestAvailable": self.manifest_available,
            "state": self.state,
            "outputCommit": self.output_commit,
            "imageDigest": self.image_digest,
            "inputBindings": [item.to_json() for item in self.input_bindings],
            "inputCommits": list(self.input_commits),
        }
        for key, value in (
            ("specCommit", self.spec_commit),
            ("image", self.image),
            ("finished", encode_timestamp(self.finished)),
        ):
            if value is not None and value != "":
                out[key] = value
        return out


@dataclass(frozen=True)
class PromotionProvenance:
    source_commit: str = ""
    recorded_provenance: tuple[str, ...] = ()
    producer_jobs: tuple[PromotionProducerJob, ...] = ()
    complete: bool = False
    unavailable: tuple[PromotionGap, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionProvenance":
        doc = expect_mapping(document, "promotion provenance")
        return cls(
            source_commit=decode_optional_str(doc.get("sourceCommit")) or "",
            recorded_provenance=decode_str_tuple(doc.get("recordedProvenance")),
            producer_jobs=tuple(
                PromotionProducerJob._from_json(item)
                for item in decode_object_list(
                    doc.get("producerJobs"), "producer jobs"
                )
            ),
            complete=decode_bool(doc.get("complete"), False),
            unavailable=tuple(
                PromotionGap._from_json(item)
                for item in decode_object_list(
                    doc.get("unavailable"), "provenance gaps"
                )
            ),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "sourceCommit": self.source_commit,
            "recordedProvenance": list(self.recorded_provenance),
            "producerJobs": [item.to_json() for item in self.producer_jobs],
            "complete": self.complete,
            "unavailable": [item.to_json() for item in self.unavailable],
        }


@dataclass(frozen=True)
class PromotionEvidence:
    job_id: str | None = None
    output_commit: str | None = None
    manifest_id: str | None = None
    check_id: str | None = None
    definition_hash: str | None = None
    exit_code: int | None = None
    state: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionEvidence":
        doc = expect_mapping(document, "promotion evidence")
        return cls(
            job_id=decode_optional_str(doc.get("jobId")) or None,
            output_commit=decode_optional_str(doc.get("outputCommit")) or None,
            manifest_id=decode_optional_str(doc.get("manifestId")) or None,
            check_id=decode_optional_str(doc.get("checkId")) or None,
            definition_hash=decode_optional_str(doc.get("definitionHash")) or None,
            exit_code=decode_optional_int(doc.get("exitCode")),
            state=decode_optional_str(doc.get("state")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key, value in (
            ("jobId", self.job_id),
            ("outputCommit", self.output_commit),
            ("manifestId", self.manifest_id),
            ("checkId", self.check_id),
            ("definitionHash", self.definition_hash),
            ("state", self.state),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.exit_code is not None:
            out["exitCode"] = self.exit_code
        return out


@dataclass(frozen=True)
class PromotionCheck:
    id: str = ""
    kind: str = ""
    pipeline: str | None = None
    required: bool = False
    status: str = ""
    reason: str | None = None
    evidence: PromotionEvidence = PromotionEvidence()

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionCheck":
        doc = expect_mapping(document, "promotion check")
        evidence = doc.get("evidence")
        return cls(
            id=decode_optional_str(doc.get("id")) or "",
            kind=decode_optional_str(doc.get("kind")) or "",
            pipeline=decode_optional_str(doc.get("pipeline")) or None,
            required=decode_bool(doc.get("required"), False),
            status=decode_optional_str(doc.get("status")) or "",
            reason=decode_optional_str(doc.get("reason")) or None,
            evidence=PromotionEvidence._from_json(evidence)
            if isinstance(evidence, Mapping)
            else PromotionEvidence(),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "id": self.id,
            "kind": self.kind,
            "required": self.required,
            "status": self.status,
            "evidence": self.evidence.to_json(),
        }
        if self.pipeline is not None and self.pipeline != "":
            out["pipeline"] = self.pipeline
        if self.reason is not None and self.reason != "":
            out["reason"] = self.reason
        return out


@dataclass(frozen=True)
class PromotionValidation:
    policy: str = ""
    outcome: str = ""
    revision: str = ""
    checks: tuple[PromotionCheck, ...] = ()
    overridden: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionValidation":
        doc = expect_mapping(document, "promotion validation")
        return cls(
            policy=decode_optional_str(doc.get("policy")) or "",
            outcome=decode_optional_str(doc.get("outcome")) or "",
            revision=decode_optional_str(doc.get("revision")) or "",
            checks=tuple(
                PromotionCheck._from_json(item)
                for item in decode_object_list(
                    doc.get("checks"), "promotion checks"
                )
            ),
            overridden=decode_bool(doc.get("overridden"), False),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "policy": self.policy,
            "outcome": self.outcome,
            "revision": self.revision,
            "checks": [item.to_json() for item in self.checks],
            "overridden": self.overridden,
        }


@dataclass(frozen=True)
class PromotionDownstreamEntry:
    pipeline: str = ""
    role: str = ""
    hop: int = 0
    repo: str = ""
    branch: str = ""
    state: str = ""
    stopped: bool = False
    will_trigger: bool = False
    reason: str | None = None
    input_keys: tuple[str, ...] = ()
    estimated_jobs: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionDownstreamEntry":
        doc = expect_mapping(document, "promotion downstream entry")
        return cls(
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            role=decode_optional_str(doc.get("role")) or "",
            hop=decode_int(doc.get("hop"), 0),
            repo=decode_optional_str(doc.get("repo")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            state=decode_optional_str(doc.get("state")) or "",
            stopped=decode_bool(doc.get("stopped"), False),
            will_trigger=decode_bool(doc.get("willTrigger"), False),
            reason=decode_optional_str(doc.get("reason")) or None,
            input_keys=decode_str_tuple(doc.get("inputKeys")),
            estimated_jobs=decode_int(doc.get("estimatedJobs"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "pipeline": self.pipeline,
            "role": self.role,
            "hop": self.hop,
            "repo": self.repo,
            "branch": self.branch,
            "state": self.state,
            "stopped": self.stopped,
            "willTrigger": self.will_trigger,
            "inputKeys": list(self.input_keys),
            "estimatedJobs": self.estimated_jobs,
        }
        if self.reason is not None and self.reason != "":
            out["reason"] = self.reason
        return out


@dataclass(frozen=True)
class PromotionDownstreamSummary:
    direct: int = 0
    downstream: int = 0
    will_trigger: int = 0
    estimated_jobs: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionDownstreamSummary":
        doc = expect_mapping(document, "promotion downstream summary")
        return cls(
            direct=decode_int(doc.get("direct"), 0),
            downstream=decode_int(doc.get("downstream"), 0),
            will_trigger=decode_int(doc.get("willTrigger"), 0),
            estimated_jobs=decode_int(doc.get("estimatedJobs"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "direct": self.direct,
            "downstream": self.downstream,
            "willTrigger": self.will_trigger,
            "estimatedJobs": self.estimated_jobs,
        }


@dataclass(frozen=True)
class PromotionDelivery:
    key: str = ""
    existing: bool = False
    existing_state: str | None = None
    notify: bool = False
    action: str = ""
    reason: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionDelivery":
        doc = expect_mapping(document, "promotion delivery")
        return cls(
            key=decode_optional_str(doc.get("key")) or "",
            existing=decode_bool(doc.get("existing"), False),
            existing_state=decode_optional_str(doc.get("existingState")) or None,
            notify=decode_bool(doc.get("notify"), False),
            action=decode_optional_str(doc.get("action")) or "",
            reason=decode_optional_str(doc.get("reason")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "key": self.key,
            "existing": self.existing,
            "notify": self.notify,
            "action": self.action,
        }
        for key, value in (
            ("existingState", self.existing_state),
            ("reason", self.reason),
        ):
            if value is not None and value != "":
                out[key] = value
        return out


@dataclass(frozen=True)
class PromotionPlan:
    """Deterministic read-only promotion plan document (schemaVersion 1)."""

    schema_version: int = PROMOTION_SCHEMA_VERSION
    dry_run: bool = True
    action: str = PromotionAction.PROMOTE
    plan_hash: str = ""
    validation_policy: str = PromotionValidationPolicy.REQUIRE
    allow_empty: bool = False
    source: PromotionRevision = PromotionRevision()
    destination: PromotionDestination = PromotionDestination()
    expected_destination_head: str = ""
    result_revision: str = ""
    rollback_revision: str | None = None
    rollback_of: str | None = None
    no_changes: bool = False
    applyable: bool = False
    blocking: tuple[PromotionBlocking, ...] = ()
    warnings: tuple[str, ...] = ()
    diff: PromotionDiff = PromotionDiff()
    provenance: PromotionProvenance = PromotionProvenance()
    validation: PromotionValidation = PromotionValidation()
    downstream: tuple[PromotionDownstreamEntry, ...] = ()
    downstream_summary: PromotionDownstreamSummary = PromotionDownstreamSummary()
    delivery: PromotionDelivery = PromotionDelivery()

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionPlan":
        doc = expect_mapping(document, "promotion plan")
        version = check_schema_version(doc, "promotion")
        source = doc.get("source")
        destination = doc.get("destination")
        diff = doc.get("diff")
        provenance = doc.get("provenance")
        validation = doc.get("validation")
        summary = doc.get("downstreamSummary")
        delivery = doc.get("delivery")
        return cls(
            schema_version=version,
            dry_run=decode_bool(doc.get("dryRun"), True),
            action=decode_optional_str(doc.get("action")) or PromotionAction.PROMOTE,
            plan_hash=decode_optional_str(doc.get("planHash")) or "",
            validation_policy=decode_optional_str(doc.get("validationPolicy"))
            or PromotionValidationPolicy.REQUIRE,
            allow_empty=decode_bool(doc.get("allowEmpty"), False),
            source=PromotionRevision._from_json(source)
            if isinstance(source, Mapping)
            else PromotionRevision(),
            destination=PromotionDestination._from_json(destination)
            if isinstance(destination, Mapping)
            else PromotionDestination(),
            expected_destination_head=decode_optional_str(
                doc.get("expectedDestinationHead")
            )
            or "",
            result_revision=decode_optional_str(doc.get("resultRevision")) or "",
            rollback_revision=decode_optional_str(doc.get("rollbackRevision")) or None,
            rollback_of=decode_optional_str(doc.get("rollbackOf")) or None,
            no_changes=decode_bool(doc.get("noChanges"), False),
            applyable=decode_bool(doc.get("applyable"), False),
            blocking=tuple(
                PromotionBlocking._from_json(item)
                for item in decode_object_list(doc.get("blocking"), "promotion blocking")
            ),
            warnings=decode_str_tuple(doc.get("warnings")),
            diff=PromotionDiff._from_json(diff)
            if isinstance(diff, Mapping)
            else PromotionDiff(),
            provenance=PromotionProvenance._from_json(provenance)
            if isinstance(provenance, Mapping)
            else PromotionProvenance(),
            validation=PromotionValidation._from_json(validation)
            if isinstance(validation, Mapping)
            else PromotionValidation(),
            downstream=tuple(
                PromotionDownstreamEntry._from_json(item)
                for item in decode_object_list(
                    doc.get("downstream"), "promotion downstream"
                )
            ),
            downstream_summary=PromotionDownstreamSummary._from_json(summary)
            if isinstance(summary, Mapping)
            else PromotionDownstreamSummary(),
            delivery=PromotionDelivery._from_json(delivery)
            if isinstance(delivery, Mapping)
            else PromotionDelivery(),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "dryRun": self.dry_run,
            "action": self.action,
            "planHash": self.plan_hash,
            "validationPolicy": self.validation_policy,
            "allowEmpty": self.allow_empty,
            "source": self.source.to_json(),
            "destination": self.destination.to_json(),
            "expectedDestinationHead": self.expected_destination_head,
            "resultRevision": self.result_revision,
            "rollbackRevision": self.rollback_revision,
            "noChanges": self.no_changes,
            "applyable": self.applyable,
            "blocking": [item.to_json() for item in self.blocking],
            "warnings": list(self.warnings),
            "diff": self.diff.to_json(),
            "provenance": self.provenance.to_json(),
            "validation": self.validation.to_json(),
            "downstream": [item.to_json() for item in self.downstream],
            "downstreamSummary": self.downstream_summary.to_json(),
            "delivery": self.delivery.to_json(),
        }
        if self.rollback_of:
            out["rollbackOf"] = self.rollback_of
        return out


@dataclass(frozen=True)
class PromotionRecordDestination:
    ref: str = ""
    repo: str = ""
    branch: str = ""
    prior_head: str = ""
    resulting_head: str = ""

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionRecordDestination":
        doc = expect_mapping(document, "promotion record destination")
        return cls(
            ref=decode_optional_str(doc.get("ref")) or "",
            repo=decode_optional_str(doc.get("repo")) or "",
            branch=decode_optional_str(doc.get("branch")) or "",
            prior_head=decode_optional_str(doc.get("priorHead")) or "",
            resulting_head=decode_optional_str(doc.get("resultingHead")) or "",
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "ref": self.ref,
            "repo": self.repo,
            "branch": self.branch,
            "priorHead": self.prior_head,
            "resultingHead": self.resulting_head,
        }


@dataclass(frozen=True)
class PromotionRecordResult:
    applied: bool = False
    branch_moved: bool = False
    from_head: str = ""
    to_head: str = ""
    downstream_triggered: bool = False
    delivery_key: str | None = None
    delivery_action: str | None = None
    delivery_state_at_completion: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionRecordResult":
        doc = expect_mapping(document, "promotion record result")
        return cls(
            applied=decode_bool(doc.get("applied"), False),
            branch_moved=decode_bool(doc.get("branchMoved"), False),
            from_head=decode_optional_str(doc.get("fromHead")) or "",
            to_head=decode_optional_str(doc.get("toHead")) or "",
            downstream_triggered=decode_bool(doc.get("downstreamTriggered"), False),
            delivery_key=decode_optional_str(doc.get("deliveryKey")) or None,
            delivery_action=decode_optional_str(doc.get("deliveryAction")) or None,
            delivery_state_at_completion=decode_optional_str(
                doc.get("deliveryStateAtCompletion")
            )
            or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "applied": self.applied,
            "branchMoved": self.branch_moved,
            "fromHead": self.from_head,
            "toHead": self.to_head,
            "downstreamTriggered": self.downstream_triggered,
        }
        for key, value in (
            ("deliveryKey", self.delivery_key),
            ("deliveryAction", self.delivery_action),
            ("deliveryStateAtCompletion", self.delivery_state_at_completion),
        ):
            if value is not None and value != "":
                out[key] = value
        return out


@dataclass(frozen=True)
class PromotionRecordError:
    code: str = ""
    message: str = ""
    blocking: tuple[PromotionBlocking, ...] = ()
    expected_destination_head: str | None = None
    current_destination_head: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionRecordError":
        doc = expect_mapping(document, "promotion record error")
        return cls(
            code=decode_optional_str(doc.get("code")) or "",
            message=decode_optional_str(doc.get("message")) or "",
            blocking=tuple(
                PromotionBlocking._from_json(item)
                for item in decode_object_list(
                    doc.get("blocking"), "promotion record blocking"
                )
            ),
            expected_destination_head=decode_optional_str(
                doc.get("expectedDestinationHead")
            )
            or None,
            current_destination_head=decode_optional_str(
                doc.get("currentDestinationHead")
            )
            or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"code": self.code, "message": self.message}
        if self.blocking:
            out["blocking"] = [item.to_json() for item in self.blocking]
        for key, value in (
            ("expectedDestinationHead", self.expected_destination_head),
            ("currentDestinationHead", self.current_destination_head),
        ):
            if value is not None and value != "":
                out[key] = value
        return out


@dataclass(frozen=True)
class PromotionRecord:
    """Authoritative persisted promotion audit manifest (schemaVersion 1)."""

    schema_version: int = PROMOTION_SCHEMA_VERSION
    id: str = ""
    action: str = ""
    status: str = ""
    idempotency_key: str = ""
    request_hash: str = ""
    plan_hash: str = ""
    source: PromotionRevision = PromotionRevision()
    destination: PromotionRecordDestination = PromotionRecordDestination()
    expected_destination_head: str = ""
    result_revision: str = ""
    rollback_revision: str | None = None
    rollback_of: str | None = None
    no_changes: bool = False
    diff: PromotionDiff = PromotionDiff()
    provenance: PromotionProvenance = PromotionProvenance()
    validation: PromotionValidation = PromotionValidation()
    downstream: tuple[PromotionDownstreamEntry, ...] = ()
    delivery: PromotionDelivery = PromotionDelivery()
    result: PromotionRecordResult = PromotionRecordResult()
    error: PromotionRecordError | None = None
    created_at: datetime | None = None
    applied_at: datetime | None = None
    completed_at: datetime | None = None
    replayed: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionRecord":
        doc = expect_mapping(document, "promotion record")
        version = check_schema_version(doc, "promotion")
        source = doc.get("source")
        destination = doc.get("destination")
        diff = doc.get("diff")
        provenance = doc.get("provenance")
        validation = doc.get("validation")
        delivery = doc.get("delivery")
        result = doc.get("result")
        error = doc.get("error")
        return cls(
            schema_version=version,
            id=decode_optional_str(doc.get("id")) or "",
            action=decode_optional_str(doc.get("action")) or "",
            status=decode_optional_str(doc.get("status")) or "",
            idempotency_key=decode_optional_str(doc.get("idempotencyKey")) or "",
            request_hash=decode_optional_str(doc.get("requestHash")) or "",
            plan_hash=decode_optional_str(doc.get("planHash")) or "",
            source=PromotionRevision._from_json(source)
            if isinstance(source, Mapping)
            else PromotionRevision(),
            destination=PromotionRecordDestination._from_json(destination)
            if isinstance(destination, Mapping)
            else PromotionRecordDestination(),
            expected_destination_head=decode_optional_str(
                doc.get("expectedDestinationHead")
            )
            or "",
            result_revision=decode_optional_str(doc.get("resultRevision")) or "",
            rollback_revision=decode_optional_str(doc.get("rollbackRevision")) or None,
            rollback_of=decode_optional_str(doc.get("rollbackOf")) or None,
            no_changes=decode_bool(doc.get("noChanges"), False),
            diff=PromotionDiff._from_json(diff)
            if isinstance(diff, Mapping)
            else PromotionDiff(),
            provenance=PromotionProvenance._from_json(provenance)
            if isinstance(provenance, Mapping)
            else PromotionProvenance(),
            validation=PromotionValidation._from_json(validation)
            if isinstance(validation, Mapping)
            else PromotionValidation(),
            downstream=tuple(
                PromotionDownstreamEntry._from_json(item)
                for item in decode_object_list(
                    doc.get("downstream"), "record downstream"
                )
            ),
            delivery=PromotionDelivery._from_json(delivery)
            if isinstance(delivery, Mapping)
            else PromotionDelivery(),
            result=PromotionRecordResult._from_json(result)
            if isinstance(result, Mapping)
            else PromotionRecordResult(),
            error=PromotionRecordError._from_json(error)
            if isinstance(error, Mapping)
            else None,
            created_at=decode_timestamp(doc.get("createdAt")),
            applied_at=decode_timestamp(doc.get("appliedAt")),
            completed_at=decode_timestamp(doc.get("completedAt")),
            replayed=decode_bool(doc.get("replayed"), False),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "id": self.id,
            "action": self.action,
            "status": self.status,
            "idempotencyKey": self.idempotency_key,
            "requestHash": self.request_hash,
            "planHash": self.plan_hash,
            "source": self.source.to_json(),
            "destination": self.destination.to_json(),
            "expectedDestinationHead": self.expected_destination_head,
            "resultRevision": self.result_revision,
            "rollbackRevision": self.rollback_revision,
            "noChanges": self.no_changes,
            "diff": self.diff.to_json(),
            "provenance": self.provenance.to_json(),
            "validation": self.validation.to_json(),
            "downstream": [item.to_json() for item in self.downstream],
            "delivery": self.delivery.to_json(),
            "result": self.result.to_json(),
            "error": self.error.to_json() if self.error is not None else None,
            "createdAt": encode_timestamp(self.created_at) or "",
        }
        for key, value in (
            ("rollbackOf", self.rollback_of),
            ("appliedAt", encode_timestamp(self.applied_at)),
            ("completedAt", encode_timestamp(self.completed_at)),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.replayed:
            out["replayed"] = True
        return out


@dataclass(frozen=True)
class PromotionList:
    schema_version: int = PROMOTION_SCHEMA_VERSION
    promotions: tuple[PromotionRecord, ...] = ()
    truncated: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "PromotionList":
        doc = expect_mapping(document, "promotion list")
        version = check_schema_version(doc, "promotion")
        return cls(
            schema_version=version,
            promotions=tuple(
                PromotionRecord._from_json(item)
                for item in decode_object_list(
                    doc.get("promotions"), "promotion records"
                )
            ),
            truncated=decode_bool(doc.get("truncated"), False),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "schemaVersion": self.schema_version,
            "promotions": [item.to_json() for item in self.promotions],
            "truncated": self.truncated,
        }


# Contract aliases: apply/rollback/inspect/list all return the same audit record.
PromotionApplyResult = PromotionRecord
PromotionRollbackResult = PromotionRecord
PromotionAudit = PromotionRecord


__all__ = [
    "PROMOTION_DEFAULT_MAX_DIFF_FILES",
    "PROMOTION_LIST_DEFAULT_LIMIT",
    "PROMOTION_LIST_MAX_LIMIT",
    "PROMOTION_MAX_DIFF_FILES",
    "PromotionAction",
    "PromotionApplyRequest",
    "PromotionApplyResult",
    "PromotionAudit",
    "PromotionBlocking",
    "PromotionCheck",
    "PromotionDelivery",
    "PromotionDestination",
    "PromotionDiff",
    "PromotionDiffCounts",
    "PromotionDiffFile",
    "PromotionDownstreamEntry",
    "PromotionDownstreamSummary",
    "PromotionEvidence",
    "PromotionGap",
    "PromotionInputBinding",
    "PromotionList",
    "PromotionPlan",
    "PromotionPlanRequest",
    "PromotionProducerJob",
    "PromotionProvenance",
    "PromotionRecord",
    "PromotionRecordDestination",
    "PromotionRecordError",
    "PromotionRecordResult",
    "PromotionRevision",
    "PromotionRollbackRequest",
    "PromotionRollbackResult",
    "PromotionStatus",
    "PromotionValidation",
    "PromotionValidationOutcome",
    "PromotionValidationPolicy",
]
