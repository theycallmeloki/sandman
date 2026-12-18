"""Replay, reproduce export, and reproducibility manifest models."""

from __future__ import annotations

from dataclasses import dataclass, field, replace
from datetime import datetime
from typing import Any, Mapping

from ..errors import OperationFailedError
from .common import (
    MANIFEST_SCHEMA_VERSION,
    REPLAY_SCHEMA_VERSION,
    REPRODUCE_SCHEMA_VERSION,
    check_schema_version,
    decode_bool,
    decode_float,
    decode_int,
    decode_object_list,
    decode_optional_int,
    decode_optional_str,
    decode_str_tuple,
    decode_timestamp,
    encode_timestamp,
    expect_mapping,
)


class ReplayMode:
    FULL = "full"
    FAILED_ONLY = "failed-only"


class SideEffectPolicyVersion:
    VERSION = 1


class DedupMode:
    LIVE = "live"
    ISOLATED = "isolated"


@dataclass(frozen=True)
class SideEffectPolicy:
    """Effective durable side-effect policy for one job execution."""

    version: int = 1
    historical: bool = False
    output_branch_isolated: bool = False
    output_branch: str | None = None
    egress_enabled: bool = False
    stats_enabled: bool = False
    dedup_mode: str = ""
    downstream_enabled: bool = False
    pipeline_state_mutations_enabled: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "SideEffectPolicy":
        doc = expect_mapping(document, "side-effect policy")
        return cls(
            version=decode_int(doc.get("version"), 0),
            historical=decode_bool(doc.get("historical"), False),
            output_branch_isolated=decode_bool(doc.get("outputBranchIsolated"), False),
            output_branch=decode_optional_str(doc.get("outputBranch")) or None,
            egress_enabled=decode_bool(doc.get("egressEnabled"), False),
            stats_enabled=decode_bool(doc.get("statsEnabled"), False),
            dedup_mode=decode_optional_str(doc.get("dedupMode")) or "",
            downstream_enabled=decode_bool(doc.get("downstreamEnabled"), False),
            pipeline_state_mutations_enabled=decode_bool(
                doc.get("pipelineStateMutationsEnabled"), False
            ),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "version": self.version,
            "historical": self.historical,
            "outputBranchIsolated": self.output_branch_isolated,
            "egressEnabled": self.egress_enabled,
            "statsEnabled": self.stats_enabled,
            "dedupMode": self.dedup_mode,
            "downstreamEnabled": self.downstream_enabled,
            "pipelineStateMutationsEnabled": self.pipeline_state_mutations_enabled,
        }
        if self.output_branch is not None and self.output_branch != "":
            out["outputBranch"] = self.output_branch
        return out


@dataclass(frozen=True)
class ExecutionIdentity:
    """Version-aware cache-equivalence identity of one execution."""

    pipeline_version: int = 0
    spec_commit: str = ""
    transform_hash: str = ""
    image_digest: str = ""
    exec_config_hash: str = ""

    @classmethod
    def _from_json(cls, document: Any) -> "ExecutionIdentity":
        doc = expect_mapping(document, "execution identity")
        return cls(
            pipeline_version=decode_int(doc.get("pipelineVersion"), 0),
            spec_commit=decode_optional_str(doc.get("specCommit")) or "",
            transform_hash=decode_optional_str(doc.get("transformHash")) or "",
            image_digest=decode_optional_str(doc.get("imageDigest")) or "",
            exec_config_hash=decode_optional_str(doc.get("execConfigHash")) or "",
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key, value in (
            ("pipelineVersion", self.pipeline_version),
            ("specCommit", self.spec_commit),
            ("transformHash", self.transform_hash),
            ("imageDigest", self.image_digest),
            ("execConfigHash", self.exec_config_hash),
        ):
            if value:
                out[key] = value
        return out


@dataclass(frozen=True)
class ReplayCarriedFile:
    path: str = ""
    hash: str = ""
    size: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "ReplayCarriedFile":
        doc = expect_mapping(document, "carried output file")
        return cls(
            path=decode_optional_str(doc.get("path")) or "",
            hash=decode_optional_str(doc.get("hash")) or "",
            size=decode_int(doc.get("size"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        return {"path": self.path, "hash": self.hash, "size": self.size}


@dataclass(frozen=True)
class ReplayCarriedOutput:
    datum_id: str = ""
    original_job_id: str = ""
    original_output_commit: str | None = None
    outcome: str | None = None
    files: tuple[ReplayCarriedFile, ...] = ()
    identity: ExecutionIdentity = ExecutionIdentity()
    verified: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "ReplayCarriedOutput":
        doc = expect_mapping(document, "replay carried output")
        identity = doc.get("identity")
        return cls(
            datum_id=decode_optional_str(doc.get("datumId")) or "",
            original_job_id=decode_optional_str(doc.get("originalJobId")) or "",
            original_output_commit=decode_optional_str(doc.get("originalOutputCommit")) or None,
            outcome=decode_optional_str(doc.get("outcome")) or None,
            files=tuple(
                ReplayCarriedFile._from_json(item)
                for item in decode_object_list(doc.get("files"), "carried output files")
            ),
            identity=ExecutionIdentity._from_json(identity)
            if isinstance(identity, Mapping)
            else ExecutionIdentity(),
            verified=decode_bool(doc.get("verified"), False),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "datumId": self.datum_id,
            "originalJobId": self.original_job_id,
            "files": [item.to_json() for item in self.files],
            "identity": self.identity.to_json(),
            "verified": self.verified,
        }
        if self.original_output_commit is not None and self.original_output_commit != "":
            out["originalOutputCommit"] = self.original_output_commit
        if self.outcome is not None and self.outcome != "":
            out["outcome"] = self.outcome
        return out


@dataclass(frozen=True)
class ManifestInput:
    """One explicit input binding recorded on a job manifest."""

    path: tuple[int, ...] = ()
    key: str = ""
    name: str | None = None
    repo: str | None = None
    branch: str | None = None
    commit: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestInput":
        doc = expect_mapping(document, "manifest input")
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
        out: dict[str, Any] = {}
        if self.path:
            out["path"] = list(self.path)
        out["key"] = self.key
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
class ManifestWorker:
    identity: str | None = None
    kind: str | None = None
    labels: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestWorker":
        doc = expect_mapping(document, "manifest worker")
        return cls(
            identity=decode_optional_str(doc.get("identity")) or None,
            kind=decode_optional_str(doc.get("kind")) or None,
            labels=decode_str_tuple(doc.get("labels")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.identity is not None and self.identity != "":
            out["identity"] = self.identity
        if self.kind is not None and self.kind != "":
            out["kind"] = self.kind
        if self.labels:
            out["labels"] = list(self.labels)
        return out


@dataclass(frozen=True)
class ManifestRuntime:
    daemon_version: str | None = None
    go_version: str | None = None
    os: str | None = None
    arch: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestRuntime":
        doc = expect_mapping(document, "manifest runtime")
        return cls(
            daemon_version=decode_optional_str(doc.get("daemonVersion")) or None,
            go_version=decode_optional_str(doc.get("goVersion")) or None,
            os=decode_optional_str(doc.get("os")) or None,
            arch=decode_optional_str(doc.get("arch")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key, value in (
            ("daemonVersion", self.daemon_version),
            ("goVersion", self.go_version),
            ("os", self.os),
            ("arch", self.arch),
        ):
            if value is not None and value != "":
                out[key] = value
        return out


@dataclass(frozen=True)
class ManifestTransform:
    hash: str | None = None
    image: str | None = None
    cmd: tuple[str, ...] = ()
    workdir: str | None = None
    user: str | None = None
    accept_return_code: int = 0
    datum_tries: int = 0
    datum_timeout: str | None = None
    job_timeout: str | None = None
    env_names: tuple[str, ...] = ()
    secret_names: tuple[str, ...] = ()
    secret_env_names: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestTransform":
        doc = expect_mapping(document, "manifest transform")
        return cls(
            hash=decode_optional_str(doc.get("hash")) or None,
            image=decode_optional_str(doc.get("image")) or None,
            cmd=decode_str_tuple(doc.get("cmd")),
            workdir=decode_optional_str(doc.get("workdir")) or None,
            user=decode_optional_str(doc.get("user")) or None,
            accept_return_code=decode_int(doc.get("acceptReturnCode"), 0),
            datum_tries=decode_int(doc.get("datumTries"), 0),
            datum_timeout=decode_optional_str(doc.get("datumTimeout")) or None,
            job_timeout=decode_optional_str(doc.get("jobTimeout")) or None,
            env_names=decode_str_tuple(doc.get("envNames")),
            secret_names=decode_str_tuple(doc.get("secretNames")),
            secret_env_names=decode_str_tuple(doc.get("secretEnvNames")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key, value in (
            ("hash", self.hash),
            ("image", self.image),
            ("workdir", self.workdir),
            ("user", self.user),
            ("datumTimeout", self.datum_timeout),
            ("jobTimeout", self.job_timeout),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.cmd:
            out["cmd"] = list(self.cmd)
        if self.accept_return_code:
            out["acceptReturnCode"] = self.accept_return_code
        if self.datum_tries:
            out["datumTries"] = self.datum_tries
        if self.env_names:
            out["envNames"] = list(self.env_names)
        if self.secret_names:
            out["secretNames"] = list(self.secret_names)
        if self.secret_env_names:
            out["secretEnvNames"] = list(self.secret_env_names)
        return out


@dataclass(frozen=True)
class ManifestDatumSummary:
    count: int = 0
    processed: int = 0
    recovered: int = 0
    failed: int = 0
    skipped: int = 0
    retried: int = 0
    max_tries: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestDatumSummary":
        doc = expect_mapping(document, "manifest datum summary")
        return cls(
            count=decode_int(doc.get("count"), 0),
            processed=decode_int(doc.get("processed"), 0),
            recovered=decode_int(doc.get("recovered"), 0),
            failed=decode_int(doc.get("failed"), 0),
            skipped=decode_int(doc.get("skipped"), 0),
            retried=decode_int(doc.get("retried"), 0),
            max_tries=decode_int(doc.get("maxTries"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "count": self.count,
            "processed": self.processed,
            "recovered": self.recovered,
            "failed": self.failed,
            "skipped": self.skipped,
        }
        if self.retried:
            out["retried"] = self.retried
        if self.max_tries:
            out["maxTries"] = self.max_tries
        return out


@dataclass(frozen=True)
class ManifestDatumFile:
    path: str = ""
    hash: str = ""
    size: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestDatumFile":
        doc = expect_mapping(document, "manifest datum file")
        return cls(
            path=decode_optional_str(doc.get("path")) or "",
            hash=decode_optional_str(doc.get("hash")) or "",
            size=decode_int(doc.get("size"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        return {"path": self.path, "hash": self.hash, "size": self.size}


@dataclass(frozen=True)
class ManifestDatumResult:
    datum_id: str = ""
    outcome: str = ""
    input_hash: str | None = None
    input_files: tuple[ManifestDatumFile, ...] = ()
    output_files: tuple[ManifestDatumFile, ...] = ()
    output_commit: str | None = None
    carried_from_job: str | None = None
    carried_from_output_commit: str | None = None
    execution_identity: ExecutionIdentity | None = None
    tries: int = 0
    started: datetime | None = None
    finished: datetime | None = None
    process_time: float = 0.0
    reason: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestDatumResult":
        doc = expect_mapping(document, "manifest datum result")
        identity = doc.get("executionIdentity")
        return cls(
            datum_id=decode_optional_str(doc.get("datumId")) or "",
            outcome=decode_optional_str(doc.get("outcome")) or "",
            input_hash=decode_optional_str(doc.get("inputHash")) or None,
            input_files=tuple(
                ManifestDatumFile._from_json(item)
                for item in decode_object_list(doc.get("inputFiles"), "input files")
            ),
            output_files=tuple(
                ManifestDatumFile._from_json(item)
                for item in decode_object_list(doc.get("outputFiles"), "output files")
            ),
            output_commit=decode_optional_str(doc.get("outputCommit")) or None,
            carried_from_job=decode_optional_str(doc.get("carriedFromJob")) or None,
            carried_from_output_commit=decode_optional_str(
                doc.get("carriedFromOutputCommit")
            )
            or None,
            execution_identity=ExecutionIdentity._from_json(identity)
            if isinstance(identity, Mapping)
            else None,
            tries=decode_int(doc.get("tries"), 0),
            started=decode_timestamp(doc.get("started")),
            finished=decode_timestamp(doc.get("finished")),
            process_time=decode_float(doc.get("processTime"), 0.0),
            reason=decode_optional_str(doc.get("reason")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "datumId": self.datum_id,
            "outcome": self.outcome,
            "inputFiles": [item.to_json() for item in self.input_files],
            "outputFiles": [item.to_json() for item in self.output_files],
        }
        for key, value in (
            ("inputHash", self.input_hash),
            ("outputCommit", self.output_commit),
            ("carriedFromJob", self.carried_from_job),
            ("carriedFromOutputCommit", self.carried_from_output_commit),
            ("started", encode_timestamp(self.started)),
            ("finished", encode_timestamp(self.finished)),
            ("reason", self.reason),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.execution_identity is not None:
            out["executionIdentity"] = self.execution_identity.to_json()
        if self.tries:
            out["tries"] = self.tries
        if self.process_time:
            out["processTime"] = self.process_time
        return out


@dataclass(frozen=True)
class ManifestAttempt:
    number: int = 0
    job_id: str = ""
    started: datetime | None = None
    finished: datetime | None = None
    state: str | None = None
    reason: str | None = None
    retried_datums: int = 0

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestAttempt":
        doc = expect_mapping(document, "manifest attempt")
        return cls(
            number=decode_int(doc.get("number"), 0),
            job_id=decode_optional_str(doc.get("jobId")) or "",
            started=decode_timestamp(doc.get("started")),
            finished=decode_timestamp(doc.get("finished")),
            state=decode_optional_str(doc.get("state")) or None,
            reason=decode_optional_str(doc.get("reason")) or None,
            retried_datums=decode_int(doc.get("retriedDatums"), 0),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"number": self.number, "jobId": self.job_id}
        for key, value in (
            ("started", encode_timestamp(self.started)),
            ("finished", encode_timestamp(self.finished)),
            ("state", self.state),
            ("reason", self.reason),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.retried_datums:
            out["retriedDatums"] = self.retried_datums
        return out


@dataclass(frozen=True)
class ManifestTimestamps:
    queued: datetime | None = None
    execution_started: datetime | None = None
    finished: datetime | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ManifestTimestamps":
        doc = expect_mapping(document, "manifest timestamps")
        return cls(
            queued=decode_timestamp(doc.get("queued")),
            execution_started=decode_timestamp(doc.get("executionStarted")),
            finished=decode_timestamp(doc.get("finished")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key, value in (
            ("queued", encode_timestamp(self.queued)),
            ("executionStarted", encode_timestamp(self.execution_started)),
            ("finished", encode_timestamp(self.finished)),
        ):
            if value is not None:
                out[key] = value
        return out


@dataclass(frozen=True)
class PlanSideEffects:
    egress: bool = False
    downstream: bool = False
    live_dedup: bool = False
    stats: bool = False
    health: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "PlanSideEffects":
        doc = expect_mapping(document, "plan side effects")
        return cls(
            egress=decode_bool(doc.get("egress"), False),
            downstream=decode_bool(doc.get("downstream"), False),
            live_dedup=decode_bool(doc.get("liveDedup"), False),
            stats=decode_bool(doc.get("stats"), False),
            health=decode_bool(doc.get("health"), False),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "egress": self.egress,
            "downstream": self.downstream,
            "liveDedup": self.live_dedup,
            "stats": self.stats,
            "health": self.health,
        }


@dataclass(frozen=True)
class PlanMismatch:
    field: str = ""
    plan: str = ""
    manifest: str = ""

    @classmethod
    def _from_json(cls, document: Any) -> "PlanMismatch":
        doc = expect_mapping(document, "plan mismatch")
        return cls(
            field=decode_optional_str(doc.get("field")) or "",
            plan=decode_optional_str(doc.get("plan")) or "",
            manifest=decode_optional_str(doc.get("manifest")) or "",
        )

    def to_json(self) -> dict[str, Any]:
        return {"field": self.field, "plan": self.plan, "manifest": self.manifest}


@dataclass(frozen=True)
class PlanComparison:
    plan_hash: str = ""
    mode: str = ""
    matches: bool = True
    mismatches: tuple[PlanMismatch, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "PlanComparison":
        doc = expect_mapping(document, "plan comparison")
        return cls(
            plan_hash=decode_optional_str(doc.get("planHash")) or "",
            mode=decode_optional_str(doc.get("mode")) or "",
            matches=decode_bool(doc.get("matches"), False),
            mismatches=tuple(
                PlanMismatch._from_json(item)
                for item in decode_object_list(doc.get("mismatches"), "plan mismatches")
            ),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "planHash": self.plan_hash,
            "mode": self.mode,
            "matches": self.matches,
            "mismatches": [item.to_json() for item in self.mismatches],
        }


@dataclass(frozen=True)
class ExecutionPlanSummary:
    schema_version: int = 1
    hash: str = ""
    mode: str = ""
    pipeline: str = ""
    pipeline_version: int = 0
    spec_commit: str = ""
    image: str | None = None
    image_digest: str | None = None
    output_branch: str = ""
    cache_policy: str = ""
    cache_namespace: str | None = None
    side_effects: PlanSideEffects = PlanSideEffects()
    transform_hash: str = ""
    bindings: tuple[ManifestInput, ...] = ()
    replay_of: str | None = None
    replay_only_datums: tuple[str, ...] = ()
    backfill_id: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ExecutionPlanSummary":
        doc = expect_mapping(document, "execution plan summary")
        side_effects = doc.get("sideEffects")
        return cls(
            schema_version=decode_int(doc.get("schemaVersion"), 1),
            hash=decode_optional_str(doc.get("hash")) or "",
            mode=decode_optional_str(doc.get("mode")) or "",
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            pipeline_version=decode_int(doc.get("pipelineVersion"), 0),
            spec_commit=decode_optional_str(doc.get("specCommit")) or "",
            image=decode_optional_str(doc.get("image")) or None,
            image_digest=decode_optional_str(doc.get("imageDigest")) or None,
            output_branch=decode_optional_str(doc.get("outputBranch")) or "",
            cache_policy=decode_optional_str(doc.get("cachePolicy")) or "",
            cache_namespace=decode_optional_str(doc.get("cacheNamespace")) or None,
            side_effects=PlanSideEffects._from_json(side_effects)
            if isinstance(side_effects, Mapping)
            else PlanSideEffects(),
            transform_hash=decode_optional_str(doc.get("transformHash")) or "",
            bindings=tuple(
                ManifestInput._from_json(item)
                for item in decode_object_list(doc.get("bindings"), "plan bindings")
            ),
            replay_of=decode_optional_str(doc.get("replayOf")) or None,
            replay_only_datums=decode_str_tuple(doc.get("replayOnlyDatums")),
            backfill_id=decode_optional_str(doc.get("backfillId")) or None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "hash": self.hash,
            "mode": self.mode,
            "pipeline": self.pipeline,
            "pipelineVersion": self.pipeline_version,
            "specCommit": self.spec_commit,
            "imageDigest": self.image_digest,
            "outputBranch": self.output_branch,
            "cachePolicy": self.cache_policy,
            "sideEffects": self.side_effects.to_json(),
            "transformHash": self.transform_hash,
            "bindings": [item.to_json() for item in self.bindings],
        }
        for key, value in (
            ("image", self.image),
            ("cacheNamespace", self.cache_namespace),
            ("replayOf", self.replay_of),
            ("backfillId", self.backfill_id),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.replay_only_datums:
            out["replayOnlyDatums"] = list(self.replay_only_datums)
        return out


@dataclass(frozen=True)
class ReproducibilityManifest:
    """Immutable, redacted per-job reproducibility manifest (schemaVersion 1)."""

    schema_version: int = MANIFEST_SCHEMA_VERSION
    id: str = ""
    job_id: str = ""
    pipeline: str = ""
    pipeline_version: int = 0
    pipeline_version_ref: str | None = None
    state: str = ""
    reason: str | None = None
    input_binding_version: int = 0
    inputs: tuple[ManifestInput, ...] = ()
    input_commits: tuple[str, ...] = ()
    output_commit: str | None = None
    image: str | None = None
    image_digest: str | None = None
    worker: ManifestWorker = ManifestWorker()
    runtime: ManifestRuntime = ManifestRuntime()
    transform: ManifestTransform = ManifestTransform()
    datums: ManifestDatumSummary = ManifestDatumSummary()
    attempts: tuple[ManifestAttempt, ...] = ()
    timestamps: ManifestTimestamps = ManifestTimestamps()
    created_at: datetime | None = None
    replay_of: str | None = None
    replay_mode: str | None = None
    replay_branch: str | None = None
    side_effects: SideEffectPolicy | None = None
    execution_identity: ExecutionIdentity | None = None
    execution_plan_hash: str | None = None
    plan_comparison: PlanComparison | None = None
    datum_results: tuple[ManifestDatumResult, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "ReproducibilityManifest":
        doc = expect_mapping(document, "reproducibility manifest")
        version = check_schema_version(doc, "manifest")
        worker = doc.get("worker")
        runtime = doc.get("runtime")
        transform = doc.get("transform")
        datums = doc.get("datums")
        timestamps = doc.get("timestamps")
        side_effects = doc.get("sideEffects")
        identity = doc.get("executionIdentity")
        comparison = doc.get("planComparison")
        return cls(
            schema_version=version,
            id=decode_optional_str(doc.get("id")) or "",
            job_id=decode_optional_str(doc.get("jobId")) or "",
            pipeline=decode_optional_str(doc.get("pipeline")) or "",
            pipeline_version=decode_int(doc.get("pipelineVersion"), 0),
            pipeline_version_ref=decode_optional_str(doc.get("pipelineVersionRef")) or None,
            state=decode_optional_str(doc.get("state")) or "",
            reason=decode_optional_str(doc.get("reason")) or None,
            input_binding_version=decode_int(doc.get("inputBindingVersion"), 0),
            inputs=tuple(
                ManifestInput._from_json(item)
                for item in decode_object_list(doc.get("inputs"), "manifest inputs")
            ),
            input_commits=decode_str_tuple(doc.get("inputCommits")),
            output_commit=decode_optional_str(doc.get("outputCommit")) or None,
            image=decode_optional_str(doc.get("image")) or None,
            image_digest=decode_optional_str(doc.get("imageDigest")) or None,
            worker=ManifestWorker._from_json(worker)
            if isinstance(worker, Mapping)
            else ManifestWorker(),
            runtime=ManifestRuntime._from_json(runtime)
            if isinstance(runtime, Mapping)
            else ManifestRuntime(),
            transform=ManifestTransform._from_json(transform)
            if isinstance(transform, Mapping)
            else ManifestTransform(),
            datums=ManifestDatumSummary._from_json(datums)
            if isinstance(datums, Mapping)
            else ManifestDatumSummary(),
            attempts=tuple(
                ManifestAttempt._from_json(item)
                for item in decode_object_list(doc.get("attempts"), "manifest attempts")
            ),
            timestamps=ManifestTimestamps._from_json(timestamps)
            if isinstance(timestamps, Mapping)
            else ManifestTimestamps(),
            created_at=decode_timestamp(doc.get("createdAt")),
            replay_of=decode_optional_str(doc.get("replayOf")) or None,
            replay_mode=decode_optional_str(doc.get("replayMode")) or None,
            replay_branch=decode_optional_str(doc.get("replayBranch")) or None,
            side_effects=SideEffectPolicy._from_json(side_effects)
            if isinstance(side_effects, Mapping)
            else None,
            execution_identity=ExecutionIdentity._from_json(identity)
            if isinstance(identity, Mapping)
            else None,
            execution_plan_hash=decode_optional_str(doc.get("executionPlanHash")) or None,
            plan_comparison=PlanComparison._from_json(comparison)
            if isinstance(comparison, Mapping)
            else None,
            datum_results=tuple(
                ManifestDatumResult._from_json(item)
                for item in decode_object_list(doc.get("datumResults"), "datum results")
            ),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "id": self.id,
            "jobId": self.job_id,
            "pipeline": self.pipeline,
            "pipelineVersion": self.pipeline_version,
            "state": self.state,
            "inputs": [item.to_json() for item in self.inputs],
            "imageDigest": self.image_digest,
            "worker": self.worker.to_json(),
            "runtime": self.runtime.to_json(),
            "transform": self.transform.to_json(),
            "datums": self.datums.to_json(),
            "attempts": [item.to_json() for item in self.attempts],
            "timestamps": self.timestamps.to_json(),
            "datumResults": [item.to_json() for item in self.datum_results],
        }
        for key, value in (
            ("pipelineVersionRef", self.pipeline_version_ref),
            ("reason", self.reason),
            ("outputCommit", self.output_commit),
            ("image", self.image),
            ("createdAt", encode_timestamp(self.created_at)),
            ("replayOf", self.replay_of),
            ("replayMode", self.replay_mode),
            ("replayBranch", self.replay_branch),
            ("executionPlanHash", self.execution_plan_hash),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.input_binding_version:
            out["inputBindingVersion"] = self.input_binding_version
        if self.input_commits:
            out["inputCommits"] = list(self.input_commits)
        if self.side_effects is not None:
            out["sideEffects"] = self.side_effects.to_json()
        if self.execution_identity is not None:
            out["executionIdentity"] = self.execution_identity.to_json()
        if self.plan_comparison is not None:
            out["planComparison"] = self.plan_comparison.to_json()
        return out


@dataclass(frozen=True)
class ReproduceExport:
    """Versioned reproduce export returned by GET /api/v1/jobs/{id}/reproduce."""

    schema_version: int = REPRODUCE_SCHEMA_VERSION
    exported_at: datetime | None = None
    manifest: ReproducibilityManifest = ReproducibilityManifest()
    missing_fields: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "ReproduceExport":
        doc = expect_mapping(document, "reproduce export")
        version = check_schema_version(doc, "reproduce")
        manifest = doc.get("manifest")
        return cls(
            schema_version=version,
            exported_at=decode_timestamp(doc.get("exportedAt")),
            manifest=ReproducibilityManifest._from_json(manifest)
            if isinstance(manifest, Mapping)
            else ReproducibilityManifest(),
            missing_fields=decode_str_tuple(doc.get("missingFields")),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "schemaVersion": self.schema_version,
            "exportedAt": encode_timestamp(self.exported_at) or "",
            "manifest": self.manifest.to_json(),
            "missingFields": list(self.missing_fields),
        }


@dataclass(frozen=True)
class ReplayResult:
    """Outcome of POST /api/v1/jobs/{id}/replay (and CLI --json schema v1)."""

    schema_version: int = REPLAY_SCHEMA_VERSION
    job_id: str | None = None
    pipeline: str | None = None
    state: str | None = None
    reason: str | None = None
    replay_of: str = ""
    mode: str = ReplayMode.FULL
    deduplicated: bool = False
    output_commit: str | None = None
    output_branch: str | None = None
    attempt: int = 0
    replayed: int = 0
    skipped: int = 0
    unreplayable: int = 0
    unreplayable_reasons: tuple[str, ...] = ()
    pipeline_version: int | None = None
    spec_commit: str | None = None
    cache_policy: str | None = None
    cache_reason: str | None = None
    executed: int | None = None
    carried: int | None = None
    identity: ExecutionIdentity | None = None
    carried_outputs: tuple[ReplayCarriedOutput, ...] = ()
    side_effects: SideEffectPolicy | None = None
    execution_plan_hash: str | None = None
    execution_plan: ExecutionPlanSummary | None = None
    plan_comparison: PlanComparison | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ReplayResult":
        doc = expect_mapping(document, "replay result")
        version = check_schema_version(doc, "replay", default=REPLAY_SCHEMA_VERSION)
        identity = doc.get("identity")
        side_effects = doc.get("sideEffects")
        execution_plan = doc.get("executionPlan")
        plan_comparison = doc.get("planComparison")
        return cls(
            schema_version=version,
            job_id=decode_optional_str(doc.get("jobId")) or None,
            pipeline=decode_optional_str(doc.get("pipeline")) or None,
            state=decode_optional_str(doc.get("state")) or None,
            reason=decode_optional_str(doc.get("reason")) or None,
            replay_of=decode_optional_str(doc.get("replayOf")) or "",
            mode=decode_optional_str(doc.get("mode")) or ReplayMode.FULL,
            deduplicated=decode_bool(doc.get("deduplicated"), False),
            output_commit=decode_optional_str(doc.get("outputCommit")) or None,
            output_branch=decode_optional_str(doc.get("outputBranch")) or None,
            attempt=decode_int(doc.get("attempt"), 0),
            replayed=decode_int(doc.get("replayed"), 0),
            skipped=decode_int(doc.get("skipped"), 0),
            unreplayable=decode_int(doc.get("unreplayable"), 0),
            unreplayable_reasons=decode_str_tuple(doc.get("unreplayableReasons")),
            pipeline_version=decode_optional_int(doc.get("pipelineVersion")),
            spec_commit=decode_optional_str(doc.get("specCommit")) or None,
            cache_policy=decode_optional_str(doc.get("cachePolicy")) or None,
            cache_reason=decode_optional_str(doc.get("cacheReason")) or None,
            executed=decode_optional_int(doc.get("executed")),
            carried=decode_optional_int(doc.get("carried")),
            identity=ExecutionIdentity._from_json(identity)
            if isinstance(identity, Mapping)
            else None,
            carried_outputs=tuple(
                ReplayCarriedOutput._from_json(item)
                for item in decode_object_list(doc.get("carriedOutputs"), "carried outputs")
            ),
            side_effects=SideEffectPolicy._from_json(side_effects)
            if isinstance(side_effects, Mapping)
            else None,
            execution_plan_hash=decode_optional_str(doc.get("executionPlanHash")) or None,
            execution_plan=ExecutionPlanSummary._from_json(execution_plan)
            if isinstance(execution_plan, Mapping)
            else None,
            plan_comparison=PlanComparison._from_json(plan_comparison)
            if isinstance(plan_comparison, Mapping)
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "replayOf": self.replay_of,
            "mode": self.mode,
            "deduplicated": self.deduplicated,
            "replayed": self.replayed,
            "skipped": self.skipped,
            "unreplayable": self.unreplayable,
        }
        for key, value in (
            ("jobId", self.job_id),
            ("pipeline", self.pipeline),
            ("state", self.state),
            ("reason", self.reason),
            ("outputCommit", self.output_commit),
            ("outputBranch", self.output_branch),
            ("specCommit", self.spec_commit),
            ("cachePolicy", self.cache_policy),
            ("cacheReason", self.cache_reason),
            ("executionPlanHash", self.execution_plan_hash),
        ):
            if value is not None and value != "":
                out[key] = value
        if self.attempt:
            out["attempt"] = self.attempt
        if self.unreplayable_reasons:
            out["unreplayableReasons"] = list(self.unreplayable_reasons)
        if self.pipeline_version is not None:
            out["pipelineVersion"] = self.pipeline_version
        if self.executed is not None:
            out["executed"] = self.executed
        if self.carried is not None:
            out["carried"] = self.carried
        if self.identity is not None:
            out["identity"] = self.identity.to_json()
        if self.carried_outputs:
            out["carriedOutputs"] = [item.to_json() for item in self.carried_outputs]
        if self.side_effects is not None:
            out["sideEffects"] = self.side_effects.to_json()
        if self.execution_plan is not None:
            out["executionPlan"] = self.execution_plan.to_json()
        if self.plan_comparison is not None:
            out["planComparison"] = self.plan_comparison.to_json()
        return out

    def with_job(self, job: Any) -> "ReplayResult":
        """Merge terminal job state fields (state/reason/outputCommit)."""

        return replace(
            self,
            state=getattr(job, "state", None) or None,
            reason=getattr(job, "reason", None) or None,
            output_commit=getattr(job, "output_commit", None) or None,
        )

    def require_success(self) -> "ReplayResult":
        """Raise OperationFailedError for a failed/killed replay or unreplayable items."""

        if self.unreplayable > 0:
            reasons = "; ".join(self.unreplayable_reasons)
            message = (
                f"replay of {self.replay_of}: {self.unreplayable} item(s) cannot be reconstructed"
            )
            if reasons:
                message += f": {reasons}"
            raise OperationFailedError(
                message,
                details={
                    "replayOf": self.replay_of,
                    "unreplayable": self.unreplayable,
                    "unreplayableReasons": list(self.unreplayable_reasons),
                },
                result=self,
            )
        if self.state in ("failure", "killed"):
            message = f"replay job {self.job_id} {self.state}"
            if self.reason:
                message += f": {self.reason}"
            raise OperationFailedError(
                message,
                details={
                    "replayOf": self.replay_of,
                    "jobId": self.job_id,
                    "state": self.state,
                    "reason": self.reason,
                },
                result=self,
            )
        return self


__all__ = [
    "DedupMode",
    "ExecutionIdentity",
    "ExecutionPlanSummary",
    "ManifestAttempt",
    "ManifestDatumFile",
    "ManifestDatumResult",
    "ManifestDatumSummary",
    "ManifestInput",
    "ManifestRuntime",
    "ManifestTimestamps",
    "ManifestTransform",
    "ManifestWorker",
    "PlanComparison",
    "PlanMismatch",
    "PlanSideEffects",
    "ReplayCarriedFile",
    "ReplayCarriedOutput",
    "ReplayMode",
    "ReplayResult",
    "ReproduceExport",
    "ReproducibilityManifest",
    "SideEffectPolicy",
    "SideEffectPolicyVersion",
]
