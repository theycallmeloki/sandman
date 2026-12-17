"""Pipeline specification and inspection models.

``PipelineSpec`` mirrors the wire ``Pipeline`` request document and
``PipelineInfo`` mirrors the server's inspection projection. Both use
camelCase wire names produced by explicit codecs; response decoding ignores
unknown additive fields while request construction rejects unknown Python
keywords through dataclass construction.
"""

from __future__ import annotations

from dataclasses import dataclass, field
import math
from typing import Any, Mapping

from ..errors import ValidationError
from .common import (
    decode_bool,
    decode_float,
    decode_int,
    decode_optional_str,
    expect_mapping,
)


def _check_string(value: Any, label: str, *, allow_empty: bool = True) -> str:
    if not isinstance(value, str):
        raise ValidationError(f"{label} must be a string")
    if not allow_empty and value == "":
        raise ValidationError(f"{label} must be a non-empty string")
    return value


def _optional_string(value: Any, label: str) -> str | None:
    if value is None:
        return None
    return _check_string(value, label)


def _bool(value: Any, label: str) -> bool:
    if not isinstance(value, bool):
        raise ValidationError(f"{label} must be a boolean")
    return value


def _non_negative_int(value: Any, label: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        raise ValidationError(f"{label} must be a non-negative integer")
    return value


def _positive_int(value: Any, label: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or value <= 0:
        raise ValidationError(f"{label} must be a positive integer")
    return value


def _number(value: Any, label: str) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise ValidationError(f"{label} must be a number")
    number = float(value)
    if not math.isfinite(number):
        raise ValidationError(f"{label} must be a finite number")
    return number


def format_go_duration(value: Any, label: str, *, positive: bool = False) -> str:
    """Encode a duration as a Go ``time.ParseDuration`` string.

    Accepts a preformatted duration string, a number of seconds, or a
    ``datetime.timedelta``.
    """

    if isinstance(value, str):
        text = value.strip()
        if not text:
            raise ValidationError(f"{label} must be a non-empty duration")
        return text
    seconds: float
    if hasattr(value, "total_seconds"):
        try:
            seconds = float(value.total_seconds())
        except Exception as exc:  # pragma: no cover - defensive
            raise ValidationError(f"{label} must be a duration") from exc
    elif isinstance(value, (int, float)) and not isinstance(value, bool):
        seconds = float(value)
        if not math.isfinite(seconds):
            raise ValidationError(f"{label} must be a finite duration")
    else:
        raise ValidationError(f"{label} must be a duration string or seconds")
    if positive and seconds <= 0:
        raise ValidationError(f"{label} must be a positive duration")
    if seconds < 0:
        raise ValidationError(f"{label} must not be negative")
    if seconds.is_integer():
        return f"{int(seconds)}s"
    text = f"{seconds:.9f}".rstrip("0").rstrip(".")
    return f"{text}s"


def _string_tuple(value: Any, label: str) -> tuple[str, ...]:
    if value is None:
        return ()
    if isinstance(value, str) or not isinstance(value, (list, tuple)):
        raise ValidationError(f"{label} must be a list of strings")
    out: list[str] = []
    for item in value:
        out.append(_check_string(item, label))
    return tuple(out)


def _string_mapping(value: Any, label: str) -> dict[str, str]:
    if not isinstance(value, Mapping):
        raise ValidationError(f"{label} must be a mapping of strings to strings")
    out: dict[str, str] = {}
    for key, item in value.items():
        if not isinstance(key, str) or not isinstance(item, str):
            raise ValidationError(f"{label} must map strings to strings")
        out[key] = item
    return out


@dataclass
class ResourceRequests:
    """Requested CPU/memory/disk/GPU resources for each datum worker."""

    memory: str | None = None
    cpu: float | int | None = None
    disk: str | None = None
    gpu: int | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ResourceRequests":
        doc = expect_mapping(document, "resource requests")
        return cls(
            memory=decode_optional_str(doc.get("memory")),
            cpu=decode_float(doc.get("cpu"), 0.0) if doc.get("cpu") is not None else None,
            disk=decode_optional_str(doc.get("disk")),
            gpu=decode_int(doc.get("gpu"), 0) if doc.get("gpu") is not None else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.memory not in (None, ""):
            out["memory"] = _check_string(self.memory, "resource_requests.memory")
        if self.cpu is not None:
            cpu = _number(self.cpu, "resource_requests.cpu")
            if cpu < 0:
                raise ValidationError("resource_requests.cpu must not be negative")
            if cpu:
                out["cpu"] = int(cpu) if cpu.is_integer() else cpu
        if self.disk not in (None, ""):
            out["disk"] = _check_string(self.disk, "resource_requests.disk")
        if self.gpu is not None:
            gpu = _non_negative_int(self.gpu, "resource_requests.gpu")
            if gpu:
                out["gpu"] = gpu
        return out


@dataclass
class ResourceLimits:
    """Hard CPU/memory limits for each datum worker."""

    memory: str | None = None
    cpu: float | int | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ResourceLimits":
        doc = expect_mapping(document, "resource limits")
        return cls(
            memory=decode_optional_str(doc.get("memory")),
            cpu=decode_float(doc.get("cpu"), 0.0) if doc.get("cpu") is not None else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.memory not in (None, ""):
            out["memory"] = _check_string(self.memory, "resource_limits.memory")
        if self.cpu is not None:
            cpu = _number(self.cpu, "resource_limits.cpu")
            if cpu < 0:
                raise ValidationError("resource_limits.cpu must not be negative")
            if cpu:
                out["cpu"] = int(cpu) if cpu.is_integer() else cpu
        return out


@dataclass
class SecretMount:
    """One secret key mounted as a file and/or injected as an env var."""

    name: str
    key: str | None = None
    mount_path: str | None = None
    env_var: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "SecretMount":
        doc = expect_mapping(document, "secret mount")
        return cls(
            name=str(doc.get("name", "")),
            key=decode_optional_str(doc.get("key")),
            mount_path=decode_optional_str(doc.get("mountPath")),
            env_var=decode_optional_str(doc.get("envVar")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"name": _check_string(self.name, "secret.name", allow_empty=False)}
        if self.key not in (None, ""):
            out["key"] = _check_string(self.key, "secret.key")
        if self.mount_path not in (None, ""):
            out["mountPath"] = _check_string(self.mount_path, "secret.mount_path")
        if self.env_var not in (None, ""):
            out["envVar"] = _check_string(self.env_var, "secret.env_var")
        return out


@dataclass
class Parallelism:
    """Constant/coefficient parallelism declaration."""

    constant: int | None = None
    coefficient: float | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "Parallelism":
        doc = expect_mapping(document, "parallelism")
        return cls(
            constant=decode_int(doc.get("constant"), 0) if doc.get("constant") is not None else None,
            coefficient=decode_float(doc.get("coefficient"), 0.0)
            if doc.get("coefficient") is not None
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.constant is not None:
            constant = _non_negative_int(self.constant, "parallelism.constant")
            if constant:
                out["constant"] = constant
        if self.coefficient is not None:
            coefficient = _number(self.coefficient, "parallelism.coefficient")
            if coefficient < 0:
                raise ValidationError("parallelism.coefficient must not be negative")
            if coefficient:
                out["coefficient"] = coefficient
        return out


@dataclass
class ChunkSpec:
    """Datum grouping target: number of datums or target chunk size."""

    number: int | None = None
    size_bytes: int | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ChunkSpec":
        doc = expect_mapping(document, "chunk spec")
        return cls(
            number=decode_int(doc.get("number"), 0) if doc.get("number") is not None else None,
            size_bytes=decode_int(doc.get("sizeBytes"), 0)
            if doc.get("sizeBytes") is not None
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.number is not None:
            number = _non_negative_int(self.number, "chunk_spec.number")
            if number:
                out["number"] = number
        if self.size_bytes is not None:
            size = _non_negative_int(self.size_bytes, "chunk_spec.size_bytes")
            if size:
                out["sizeBytes"] = size
        return out


@dataclass
class GitInput:
    """External git repository input (webhook push trigger)."""

    url: str
    branch: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "GitInput":
        doc = expect_mapping(document, "git input")
        return cls(
            url=str(doc.get("url", "")),
            branch=decode_optional_str(doc.get("branch")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"url": _check_string(self.url, "git.url", allow_empty=False)}
        if self.branch not in (None, ""):
            out["branch"] = _check_string(self.branch, "git.branch")
        return out


@dataclass
class Trigger:
    """Size-based accumulation trigger input."""

    size_bytes: int = 0
    branch: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "Trigger":
        doc = expect_mapping(document, "trigger")
        return cls(
            size_bytes=decode_int(doc.get("sizeBytes"), 0),
            branch=decode_optional_str(doc.get("branch")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        size = _non_negative_int(self.size_bytes, "trigger.size_bytes")
        if size:
            out["sizeBytes"] = size
        if self.branch not in (None, ""):
            out["branch"] = _check_string(self.branch, "trigger.branch")
        return out


@dataclass
class Input:
    """Recursive pipeline input (file, cross/join/group/union, cron, git, trigger).

    Unknown fields in a decoded response are ignored; request encoding
    validates nested values and emits camelCase wire names.
    """

    name: str | None = None
    repo: str | None = None
    glob: str | None = None
    branch: str | None = None
    cross: list["Input"] | tuple["Input", ...] = field(default_factory=list)
    join: list["Input"] | tuple["Input", ...] = field(default_factory=list)
    join_on: str | None = None
    outer: bool = False
    group: list["Input"] | tuple["Input", ...] = field(default_factory=list)
    group_by: str | None = None
    union: list["Input"] | tuple["Input", ...] = field(default_factory=list)
    cron: str | None = None
    overwrite: bool = False
    git: GitInput | None = None
    trigger: Trigger | None = None
    lazy: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "Input":
        doc = expect_mapping(document, "input")
        return cls(
            name=decode_optional_str(doc.get("name")),
            repo=decode_optional_str(doc.get("repo")),
            glob=decode_optional_str(doc.get("glob")),
            branch=decode_optional_str(doc.get("branch")),
            cross=tuple(cls._from_json(item) for item in (doc.get("cross") or ())),
            join=tuple(cls._from_json(item) for item in (doc.get("join") or ())),
            join_on=decode_optional_str(doc.get("joinOn")),
            outer=decode_bool(doc.get("outer"), False),
            group=tuple(cls._from_json(item) for item in (doc.get("group") or ())),
            group_by=decode_optional_str(doc.get("groupBy")),
            union=tuple(cls._from_json(item) for item in (doc.get("union") or ())),
            cron=decode_optional_str(doc.get("cron")),
            overwrite=decode_bool(doc.get("overwrite"), False),
            git=GitInput._from_json(doc["git"])
            if isinstance(doc.get("git"), dict)
            else None,
            trigger=Trigger._from_json(doc["trigger"])
            if isinstance(doc.get("trigger"), dict)
            else None,
            lazy=decode_bool(doc.get("lazy"), False),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key, value in (
            ("name", self.name),
            ("repo", self.repo),
            ("glob", self.glob),
            ("branch", self.branch),
            ("joinOn", self.join_on),
            ("groupBy", self.group_by),
            ("cron", self.cron),
        ):
            if value not in (None, ""):
                out[key] = _check_string(value, f"input.{key}")
        if _bool(self.outer, "input.outer"):
            out["outer"] = True
        if _bool(self.overwrite, "input.overwrite"):
            out["overwrite"] = True
        if _bool(self.lazy, "input.lazy"):
            out["lazy"] = True
        for key, value in (
            ("cross", self.cross),
            ("join", self.join),
            ("group", self.group),
            ("union", self.union),
        ):
            items = _input_list(value, key)
            if items:
                out[key] = [item.to_json() for item in items]
        if self.git is not None:
            if not isinstance(self.git, GitInput):
                raise ValidationError("input.git must be a GitInput")
            out["git"] = self.git.to_json()
        if self.trigger is not None:
            if not isinstance(self.trigger, Trigger):
                raise ValidationError("input.trigger must be a Trigger")
            out["trigger"] = self.trigger.to_json()
        return out


def _input_list(value: Any, label: str) -> list[Input]:
    if value is None:
        return []
    if isinstance(value, (str, bytes)) or not isinstance(value, (list, tuple)):
        raise ValidationError(f"input.{label} must be a list of Input values")
    out: list[Input] = []
    for item in value:
        if not isinstance(item, Input):
            raise ValidationError(f"input.{label} must contain Input values")
        out.append(item)
    return out


@dataclass
class Transform:
    """Pipeline transform (execution command and environment)."""

    image: str | None = None
    cmd: list[str] | tuple[str, ...] = field(default_factory=list)
    stdin: list[str] | tuple[str, ...] = field(default_factory=list)
    err_cmd: list[str] | tuple[str, ...] = field(default_factory=list)
    err_stdin: list[str] | tuple[str, ...] = field(default_factory=list)
    env: Mapping[str, str] = field(default_factory=dict)
    user: str | None = None
    workdir: str | None = None
    accept_return_code: int | None = None
    datum_tries: int | None = None
    datum_timeout: str | float | None = None
    job_timeout: str | float | None = None
    pod_spec: str | None = None
    pod_patch: str | None = None
    secrets: list[SecretMount] | tuple[SecretMount, ...] = field(default_factory=list)
    resource_requests: ResourceRequests | None = None
    resource_limits: ResourceLimits | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "Transform":
        doc = expect_mapping(document, "transform")
        secrets_raw = doc.get("secrets") or ()
        return cls(
            image=decode_optional_str(doc.get("image")),
            cmd=tuple(str(item) for item in (doc.get("cmd") or ())),
            stdin=tuple(str(item) for item in (doc.get("stdin") or ())),
            err_cmd=tuple(str(item) for item in (doc.get("errCmd") or ())),
            err_stdin=tuple(str(item) for item in (doc.get("errStdin") or ())),
            env={
                str(key): str(value)
                for key, value in (doc.get("env") or {}).items()
            }
            if isinstance(doc.get("env"), Mapping)
            else {},
            user=decode_optional_str(doc.get("user")),
            workdir=decode_optional_str(doc.get("workdir")),
            accept_return_code=decode_int(doc.get("acceptReturnCode"), 0)
            if doc.get("acceptReturnCode") is not None
            else None,
            datum_tries=decode_int(doc.get("datumTries"), 0)
            if doc.get("datumTries") is not None
            else None,
            datum_timeout=decode_optional_str(doc.get("datumTimeout")),
            job_timeout=decode_optional_str(doc.get("jobTimeout")),
            pod_spec=decode_optional_str(doc.get("podSpec")),
            pod_patch=decode_optional_str(doc.get("podPatch")),
            secrets=tuple(SecretMount._from_json(item) for item in secrets_raw),
            resource_requests=ResourceRequests._from_json(doc["resourceRequests"])
            if isinstance(doc.get("resourceRequests"), dict)
            else None,
            resource_limits=ResourceLimits._from_json(doc["resourceLimits"])
            if isinstance(doc.get("resourceLimits"), dict)
            else None,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.image not in (None, ""):
            out["image"] = _check_string(self.image, "transform.image")
        for key, value in (
            ("cmd", self.cmd),
            ("stdin", self.stdin),
            ("errCmd", self.err_cmd),
            ("errStdin", self.err_stdin),
        ):
            items = _string_tuple(value, f"transform.{key}")
            if items:
                out[key] = list(items)
        if self.env:
            env = _string_mapping(self.env, "transform.env")
            if env:
                out["env"] = env
        for key, value in (
            ("user", self.user),
            ("workdir", self.workdir),
            ("podSpec", self.pod_spec),
            ("podPatch", self.pod_patch),
        ):
            if value not in (None, ""):
                out[key] = _check_string(value, f"transform.{key}")
        if self.accept_return_code is not None:
            code = _non_negative_int(self.accept_return_code, "transform.accept_return_code")
            if code:
                out["acceptReturnCode"] = code
        if self.datum_tries is not None:
            tries = _non_negative_int(self.datum_tries, "transform.datum_tries")
            if tries:
                out["datumTries"] = tries
        for key, value in (
            ("datumTimeout", self.datum_timeout),
            ("jobTimeout", self.job_timeout),
        ):
            if value is not None:
                out[key] = format_go_duration(value, f"transform.{key}", positive=True)
        secrets = _secret_list(self.secrets, "transform.secrets")
        if secrets:
            out["secrets"] = [secret.to_json() for secret in secrets]
        if self.resource_requests is not None:
            if not isinstance(self.resource_requests, ResourceRequests):
                raise ValidationError("transform.resource_requests must be a ResourceRequests")
            requests = self.resource_requests.to_json()
            if requests:
                out["resourceRequests"] = requests
        if self.resource_limits is not None:
            if not isinstance(self.resource_limits, ResourceLimits):
                raise ValidationError("transform.resource_limits must be a ResourceLimits")
            limits = self.resource_limits.to_json()
            if limits:
                out["resourceLimits"] = limits
        return out


def _secret_list(value: Any, label: str) -> list[SecretMount]:
    if value is None:
        return []
    if isinstance(value, (str, bytes)) or not isinstance(value, (list, tuple)):
        raise ValidationError(f"{label} must be a list of SecretMount values")
    out: list[SecretMount] = []
    for item in value:
        if not isinstance(item, SecretMount):
            raise ValidationError(f"{label} must contain SecretMount values")
        out.append(item)
    return out


@dataclass
class Spout:
    overwrite: bool = False
    marker: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "Spout":
        doc = expect_mapping(document, "spout")
        return cls(
            overwrite=decode_bool(doc.get("overwrite"), False),
            marker=decode_optional_str(doc.get("marker")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if _bool(self.overwrite, "spout.overwrite"):
            out["overwrite"] = True
        if self.marker not in (None, ""):
            out["marker"] = _check_string(self.marker, "spout.marker")
        return out


@dataclass
class Service:
    internal_port: int
    external_port: int
    annotations: Mapping[str, str] = field(default_factory=dict)

    @classmethod
    def _from_json(cls, document: Any) -> "Service":
        doc = expect_mapping(document, "service")
        return cls(
            internal_port=decode_int(doc.get("internalPort"), 0),
            external_port=decode_int(doc.get("externalPort"), 0),
            annotations={
                str(key): str(value)
                for key, value in (doc.get("annotations") or {}).items()
            }
            if isinstance(doc.get("annotations"), Mapping)
            else {},
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "internalPort": _positive_int(self.internal_port, "service.internal_port"),
            "externalPort": _positive_int(self.external_port, "service.external_port"),
        }
        if self.annotations:
            annotations = _string_mapping(self.annotations, "service.annotations")
            if annotations:
                out["annotations"] = annotations
        return out


@dataclass
class Egress:
    url: str

    @classmethod
    def _from_json(cls, document: Any) -> "Egress":
        doc = expect_mapping(document, "egress")
        return cls(url=str(doc.get("url", "")))

    def to_json(self) -> dict[str, Any]:
        return {"url": _check_string(self.url, "egress.url", allow_empty=False)}


@dataclass
class ContextRequires:
    pack: str
    subject: str
    path: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "ContextRequires":
        doc = expect_mapping(document, "requires")
        return cls(
            pack=str(doc.get("pack", "")),
            path=decode_optional_str(doc.get("path")),
            subject=str(doc.get("subject", "")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "pack": _check_string(self.pack, "requires.pack", allow_empty=False),
            "subject": _check_string(self.subject, "requires.subject", allow_empty=False),
        }
        if self.path not in (None, ""):
            out["path"] = _check_string(self.path, "requires.path")
        return out


def _encode_true_flag(out: dict[str, Any], key: str, value: Any, label: str) -> None:
    if _bool(value, label):
        out[key] = True


@dataclass
class PipelineSpec:
    """Pipeline create/update request document."""

    name: str
    transform: Transform | None = None
    input: Input | None = None
    description: str | None = None
    parallelism: Parallelism | None = None
    chunk_spec: ChunkSpec | None = None
    max_queue_size: int | None = None
    autoscaling: bool = False
    standby: bool = False
    output_branch: str | None = None
    update: bool = False
    reprocess: bool = False
    enable_stats: bool = False
    placement: str | None = None
    framework: str | None = None
    spout: Spout | None = None
    service: Service | None = None
    egress: Egress | None = None
    requires: ContextRequires | None = None
    quality: Any = None
    secrets: list[SecretMount] | tuple[SecretMount, ...] = field(default_factory=list)

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "name": _check_string(self.name, "pipeline.name", allow_empty=False)
        }
        transform_doc: dict[str, Any] | None = None
        if self.transform is not None:
            if not isinstance(self.transform, Transform):
                raise ValidationError("pipeline.transform must be a Transform")
            transform_doc = self.transform.to_json()
        top_secrets = _secret_list(self.secrets, "pipeline.secrets")
        if top_secrets:
            if transform_doc is None:
                raise ValidationError(
                    "pipeline.secrets requires a transform; use transform.secrets"
                )
            if transform_doc.get("secrets"):
                raise ValidationError(
                    "set secrets on either transform or PipelineSpec, not both"
                )
            transform_doc["secrets"] = [secret.to_json() for secret in top_secrets]
        if transform_doc is not None:
            out["transform"] = transform_doc
        if self.input is not None:
            if not isinstance(self.input, Input):
                raise ValidationError("pipeline.input must be an Input")
            out["input"] = self.input.to_json()
        if self.description not in (None, ""):
            out["description"] = _check_string(self.description, "pipeline.description")
        if self.parallelism is not None:
            if not isinstance(self.parallelism, Parallelism):
                raise ValidationError("pipeline.parallelism must be a Parallelism")
            value = self.parallelism.to_json()
            if value:
                out["parallelism"] = value
        if self.chunk_spec is not None:
            if not isinstance(self.chunk_spec, ChunkSpec):
                raise ValidationError("pipeline.chunk_spec must be a ChunkSpec")
            value = self.chunk_spec.to_json()
            if value:
                out["chunkSpec"] = value
        if self.max_queue_size is not None:
            size = _non_negative_int(self.max_queue_size, "pipeline.max_queue_size")
            if size:
                out["maxQueueSize"] = size
        _encode_true_flag(out, "autoscaling", self.autoscaling, "pipeline.autoscaling")
        _encode_true_flag(out, "standby", self.standby, "pipeline.standby")
        if self.output_branch not in (None, ""):
            out["outputBranch"] = _check_string(self.output_branch, "pipeline.output_branch")
        _encode_true_flag(out, "update", self.update, "pipeline.update")
        _encode_true_flag(out, "reprocess", self.reprocess, "pipeline.reprocess")
        _encode_true_flag(out, "enableStats", self.enable_stats, "pipeline.enable_stats")
        if self.placement not in (None, ""):
            out["placement"] = _check_string(self.placement, "pipeline.placement")
        if self.framework not in (None, ""):
            out["framework"] = _check_string(self.framework, "pipeline.framework")
        if self.spout is not None:
            if not isinstance(self.spout, Spout):
                raise ValidationError("pipeline.spout must be a Spout")
            # Presence of spout is significant even with default options.
            out["spout"] = self.spout.to_json()
        if self.service is not None:
            if not isinstance(self.service, Service):
                raise ValidationError("pipeline.service must be a Service")
            out["service"] = self.service.to_json()
        if self.egress is not None:
            if not isinstance(self.egress, Egress):
                raise ValidationError("pipeline.egress must be an Egress")
            out["egress"] = self.egress.to_json()
        if self.requires is not None:
            if not isinstance(self.requires, ContextRequires):
                raise ValidationError("pipeline.requires must be a ContextRequires")
            out["requires"] = self.requires.to_json()
        if self.quality is not None:
            out["quality"] = self.quality
        return out


@dataclass(frozen=True)
class PipelineInfo:
    """Pipeline inspection projection returned by create/list/inspect."""

    name: str
    state: str = ""
    reason: str | None = None
    description: str | None = None
    stopped: bool = False
    version: int = 0
    transform: Transform | None = None
    input: Input | None = None
    parallelism: Parallelism | None = None
    chunk_spec: ChunkSpec | None = None
    max_queue_size: int = 0
    autoscaling: bool = False
    standby: bool = False
    output_branch: str | None = None
    reprocess: bool = False
    enable_stats: bool = False
    spout: Spout | None = None
    service: Service | None = None
    egress: Egress | None = None
    secrets: tuple[SecretMount, ...] = ()
    placement: str | None = None
    requires: ContextRequires | None = None
    quality: Any = None
    job_counts: Mapping[str, int] = field(default_factory=dict)

    @classmethod
    def _from_json(cls, document: Any) -> "PipelineInfo":
        doc = expect_mapping(document, "pipeline")
        counts_raw = doc.get("jobCounts")
        counts: dict[str, int] = {}
        if isinstance(counts_raw, Mapping):
            for key, value in counts_raw.items():
                counts[str(key)] = decode_int(value, 0)
        return cls(
            name=str(doc.get("name", "")),
            state=decode_optional_str(doc.get("state")) or "",
            reason=decode_optional_str(doc.get("reason")),
            description=decode_optional_str(doc.get("description")),
            stopped=decode_bool(doc.get("stopped"), False),
            version=decode_int(doc.get("version"), 0),
            transform=Transform._from_json(doc["transform"])
            if isinstance(doc.get("transform"), dict)
            else None,
            input=Input._from_json(doc["input"])
            if isinstance(doc.get("input"), dict)
            else None,
            parallelism=Parallelism._from_json(doc["parallelism"])
            if isinstance(doc.get("parallelism"), dict)
            else None,
            chunk_spec=ChunkSpec._from_json(doc["chunkSpec"])
            if isinstance(doc.get("chunkSpec"), dict)
            else None,
            max_queue_size=decode_int(doc.get("maxQueueSize"), 0),
            autoscaling=decode_bool(doc.get("autoscaling"), False),
            standby=decode_bool(doc.get("standby"), False),
            output_branch=decode_optional_str(doc.get("outputBranch")),
            reprocess=decode_bool(doc.get("reprocess"), False),
            enable_stats=decode_bool(doc.get("enableStats"), False),
            spout=Spout._from_json(doc["spout"]) if isinstance(doc.get("spout"), dict) else None,
            service=Service._from_json(doc["service"])
            if isinstance(doc.get("service"), dict)
            else None,
            egress=Egress._from_json(doc["egress"])
            if isinstance(doc.get("egress"), dict)
            else None,
            secrets=tuple(
                SecretMount._from_json(item) for item in (doc.get("secrets") or ())
            ),
            placement=decode_optional_str(doc.get("placement")),
            requires=ContextRequires._from_json(doc["requires"])
            if isinstance(doc.get("requires"), dict)
            else None,
            quality=doc.get("quality"),
            job_counts=counts,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "name": self.name,
            "state": self.state,
            "stopped": self.stopped,
        }
        if self.reason is not None:
            out["reason"] = self.reason
        if self.description is not None:
            out["description"] = self.description
        if self.version:
            out["version"] = self.version
        if self.transform is not None:
            out["transform"] = self.transform.to_json()
        if self.input is not None:
            out["input"] = self.input.to_json()
        if self.parallelism is not None:
            value = self.parallelism.to_json()
            if value:
                out["parallelism"] = value
        if self.chunk_spec is not None:
            value = self.chunk_spec.to_json()
            if value:
                out["chunkSpec"] = value
        if self.max_queue_size:
            out["maxQueueSize"] = self.max_queue_size
        if self.autoscaling:
            out["autoscaling"] = True
        if self.standby:
            out["standby"] = True
        if self.output_branch is not None:
            out["outputBranch"] = self.output_branch
        if self.reprocess:
            out["reprocess"] = True
        if self.enable_stats:
            out["enableStats"] = True
        if self.spout is not None:
            out["spout"] = self.spout.to_json()
        if self.service is not None:
            out["service"] = self.service.to_json()
        if self.egress is not None:
            out["egress"] = self.egress.to_json()
        if self.secrets:
            out["secrets"] = [secret.to_json() for secret in self.secrets]
        if self.placement is not None:
            out["placement"] = self.placement
        if self.requires is not None:
            out["requires"] = self.requires.to_json()
        if self.quality is not None:
            out["quality"] = self.quality
        if self.job_counts:
            out["jobCounts"] = {str(k): int(v) for k, v in self.job_counts.items()}
        return out


__all__ = [
    "ChunkSpec",
    "ContextRequires",
    "Egress",
    "GitInput",
    "Input",
    "Parallelism",
    "PipelineInfo",
    "PipelineSpec",
    "ResourceLimits",
    "ResourceRequests",
    "SecretMount",
    "Service",
    "Spout",
    "Transform",
    "Trigger",
    "format_go_duration",
]
