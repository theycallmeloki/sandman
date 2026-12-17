"""Job artifact declaration, manifest, page, and fetch models."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Any

from ..errors import InvalidArgumentError, ProtocolError
from .common import (
    ARTIFACT_SCHEMA_VERSION,
    check_schema_version,
    decode_bool,
    decode_int,
    decode_optional_str,
    decode_timestamp,
    encode_timestamp,
    expect_mapping,
    validate_file_path,
)


class ArtifactAvailability:
    """Availability constants reported by the artifact listing endpoint."""

    AVAILABLE = "available"
    UNAVAILABLE = "unavailable"


def _validate_paths(paths: Any) -> list[str]:
    if paths is None:
        return []
    if isinstance(paths, (str, bytes)) or not isinstance(paths, (list, tuple)):
        raise InvalidArgumentError("artifact paths must be a list of relative paths")
    out: list[str] = []
    for item in paths:
        out.append(validate_file_path(item))
    return out


@dataclass
class ArtifactDeclaration:
    """Explicit artifact paths/directory declared for a job."""

    paths: list[str] | tuple[str, ...] = field(default_factory=list)
    directory: str | None = None
    source: str | None = None

    def validate(self) -> "ArtifactDeclaration":
        if self.source not in (None, "", "out", "artifacts"):
            raise InvalidArgumentError(
                f'artifact source must be "out" or "artifacts", got {self.source!r}'
            )
        _validate_paths(self.paths)
        if self.directory not in (None, ""):
            validate_file_path(self.directory)
        return self

    @classmethod
    def _from_json(cls, document: Any) -> "ArtifactDeclaration":
        doc = expect_mapping(document, "artifact declaration")
        paths_raw = doc.get("paths") or ()
        return cls(
            paths=tuple(str(item) for item in paths_raw),
            directory=decode_optional_str(doc.get("directory")),
            source=decode_optional_str(doc.get("source")),
        )

    def to_json(self) -> dict[str, Any]:
        self.validate()
        out: dict[str, Any] = {}
        clean_paths = _validate_paths(self.paths)
        if clean_paths:
            out["paths"] = clean_paths
        if self.directory not in (None, ""):
            out["directory"] = validate_file_path(self.directory)
        if self.source not in (None, ""):
            out["source"] = self.source
        return out


@dataclass(frozen=True)
class JobArtifact:
    """One captured artifact's manifest metadata and live availability."""

    path: str
    size: int = 0
    digest: str = ""
    content_type: str | None = None
    producer: str | None = None
    availability: str | None = None
    availability_reason: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "JobArtifact":
        doc = expect_mapping(document, "job artifact")
        return cls(
            path=str(doc.get("path", "")),
            size=decode_int(doc.get("size"), 0),
            digest=str(doc.get("digest", "")),
            content_type=decode_optional_str(doc.get("contentType")),
            producer=decode_optional_str(doc.get("producer")),
            availability=decode_optional_str(doc.get("availability")),
            availability_reason=decode_optional_str(doc.get("availabilityReason")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "path": self.path,
            "size": self.size,
            "digest": self.digest,
        }
        if self.content_type is not None:
            out["contentType"] = self.content_type
        if self.producer is not None:
            out["producer"] = self.producer
        if self.availability is not None:
            out["availability"] = self.availability
        if self.availability_reason is not None:
            out["availabilityReason"] = self.availability_reason
        return out


def _decode_artifacts(value: Any) -> tuple[JobArtifact, ...]:
    if value is None:
        return ()
    if not isinstance(value, (list, tuple)):
        raise ProtocolError("artifacts field must be a JSON array")
    return tuple(JobArtifact._from_json(item) for item in value)


def _decode_declarations(value: Any) -> tuple[ArtifactDeclaration, ...]:
    if value is None:
        return ()
    if not isinstance(value, (list, tuple)):
        raise ProtocolError("declarations field must be a JSON array")
    return tuple(ArtifactDeclaration._from_json(item) for item in value)


@dataclass(frozen=True)
class JobArtifacts:
    """Durable per-job artifact manifest (schemaVersion 1)."""

    schema_version: int = ARTIFACT_SCHEMA_VERSION
    job_id: str = ""
    pipeline: str = ""
    output_commit: str = ""
    declarations: tuple[ArtifactDeclaration, ...] = ()
    artifacts: tuple[JobArtifact, ...] = ()
    captured_at: datetime | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "JobArtifacts":
        doc = expect_mapping(document, "job artifacts")
        version = check_schema_version(
            doc,
            "artifact_manifest",
            default=ARTIFACT_SCHEMA_VERSION,
        )
        return cls(
            schema_version=version,
            job_id=str(doc.get("jobId", "")),
            pipeline=str(doc.get("pipeline", "") or ""),
            output_commit=str(doc.get("outputCommit", "") or ""),
            declarations=_decode_declarations(doc.get("declarations")),
            artifacts=_decode_artifacts(doc.get("artifacts")),
            captured_at=decode_timestamp(doc.get("capturedAt")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "jobId": self.job_id,
            "artifacts": [artifact.to_json() for artifact in self.artifacts],
        }
        if self.pipeline:
            out["pipeline"] = self.pipeline
        if self.output_commit:
            out["outputCommit"] = self.output_commit
        if self.declarations:
            out["declarations"] = [decl.to_json() for decl in self.declarations]
        captured = encode_timestamp(self.captured_at)
        if captured is not None:
            out["capturedAt"] = captured
        return out


@dataclass(frozen=True)
class JobArtifactsPage:
    """One bounded page of a job's artifact manifest."""

    schema_version: int = ARTIFACT_SCHEMA_VERSION
    job_id: str = ""
    pipeline: str = ""
    output_commit: str = ""
    declarations: tuple[ArtifactDeclaration, ...] = ()
    artifacts: tuple[JobArtifact, ...] = ()
    captured_at: datetime | None = None
    total: int = 0
    offset: int = 0
    limit: int = 0
    has_more: bool = False
    next_offset: int | None = None

    @classmethod
    def _from_manifest(
        cls,
        manifest: JobArtifacts,
        *,
        total: int,
        offset: int,
        limit: int,
        has_more: bool,
        next_offset: int | None,
    ) -> "JobArtifactsPage":
        return cls(
            schema_version=manifest.schema_version,
            job_id=manifest.job_id,
            pipeline=manifest.pipeline,
            output_commit=manifest.output_commit,
            declarations=manifest.declarations,
            artifacts=manifest.artifacts,
            captured_at=manifest.captured_at,
            total=total,
            offset=offset,
            limit=limit,
            has_more=has_more,
            next_offset=next_offset,
        )

    @classmethod
    def _from_json(cls, document: Any) -> "JobArtifactsPage":
        doc = expect_mapping(document, "job artifacts page")
        version = check_schema_version(
            doc,
            "artifact_manifest",
            default=ARTIFACT_SCHEMA_VERSION,
        )
        next_raw = doc.get("nextOffset")
        next_offset = None
        if next_raw is not None:
            next_offset = decode_int(next_raw, 0)
        return cls(
            schema_version=version,
            job_id=str(doc.get("jobId", "")),
            pipeline=str(doc.get("pipeline", "") or ""),
            output_commit=str(doc.get("outputCommit", "") or ""),
            declarations=_decode_declarations(doc.get("declarations")),
            artifacts=_decode_artifacts(doc.get("artifacts")),
            captured_at=decode_timestamp(doc.get("capturedAt")),
            total=decode_int(doc.get("total"), 0),
            offset=decode_int(doc.get("offset"), 0),
            limit=decode_int(doc.get("limit"), 0),
            has_more=decode_bool(doc.get("hasMore"), False),
            next_offset=next_offset,
        )

    @property
    def manifest(self) -> JobArtifacts:
        return JobArtifacts(
            schema_version=self.schema_version,
            job_id=self.job_id,
            pipeline=self.pipeline,
            output_commit=self.output_commit,
            declarations=self.declarations,
            artifacts=self.artifacts,
            captured_at=self.captured_at,
        )

    def to_json(self) -> dict[str, Any]:
        out = self.manifest.to_json()
        out["total"] = self.total
        out["offset"] = self.offset
        out["limit"] = self.limit
        out["hasMore"] = self.has_more
        if self.next_offset is not None:
            out["nextOffset"] = self.next_offset
        return out


@dataclass(frozen=True)
class ArtifactFetch:
    """Result of streaming one artifact to a local destination."""

    path: str
    destination: str
    size: int
    digest: str
    content_type: str | None = None
    content_disposition: str | None = None
    content_encoding: str | None = None
    verified: bool = True

    @classmethod
    def _from_json(cls, document: Any) -> "ArtifactFetch":
        doc = expect_mapping(document, "artifact fetch")
        return cls(
            path=str(doc.get("path", "")),
            destination=str(doc.get("destination", "")),
            size=decode_int(doc.get("size"), 0),
            digest=str(doc.get("digest", "")),
            content_type=decode_optional_str(doc.get("contentType")),
            content_disposition=decode_optional_str(doc.get("contentDisposition")),
            content_encoding=decode_optional_str(doc.get("contentEncoding")),
            verified=decode_bool(doc.get("verified"), True),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "path": self.path,
            "destination": self.destination,
            "size": self.size,
            "digest": self.digest,
            "verified": self.verified,
        }
        if self.content_type is not None:
            out["contentType"] = self.content_type
        if self.content_disposition is not None:
            out["contentDisposition"] = self.content_disposition
        if self.content_encoding is not None:
            out["contentEncoding"] = self.content_encoding
        return out


__all__ = [
    "ArtifactAvailability",
    "ArtifactDeclaration",
    "ArtifactFetch",
    "JobArtifact",
    "JobArtifacts",
    "JobArtifactsPage",
]
