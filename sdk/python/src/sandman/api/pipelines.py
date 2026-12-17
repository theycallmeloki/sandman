"""Pipeline CRUD, lifecycle, and manual-run namespace."""

from __future__ import annotations

from typing import Any

from ..errors import InvalidArgumentError, ProtocolError
from ..models.common import encode_path_segment
from ..models.jobs import Job
from ..models.pipelines import PipelineInfo, PipelineSpec


def _pipeline_segment(name: str) -> str:
    return encode_path_segment(name, label="pipeline name")


def _validate_bool(value: Any, label: str) -> bool:
    if not isinstance(value, bool):
        raise InvalidArgumentError(f"{label} must be a boolean")
    return value


def _validate_optional_string(value: Any, label: str) -> str | None:
    if value is None:
        return None
    if not isinstance(value, str):
        raise InvalidArgumentError(f"{label} must be a string or None")
    return value


class PipelinesAPI:
    """client.pipelines namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def create(
        self,
        spec: PipelineSpec,
        *,
        transaction: str | None = None,
        timeout: float | None = None,
    ) -> None:
        if not isinstance(spec, PipelineSpec):
            raise InvalidArgumentError("spec must be a PipelineSpec")
        tx = _validate_optional_string(transaction, "transaction")
        if tx == "":
            raise InvalidArgumentError("transaction must be a non-empty string or None")
        query = [("transaction", tx)] if tx is not None else None
        self._client._json(
            "POST",
            "/api/v1/pipelines",
            json_body=spec.to_json(),
            query=query,
            timeout=timeout,
            endpoint="pipelines.create",
        )

    def list(
        self,
        *,
        history: int | None = None,
        name: str | None = None,
        allow_incomplete: bool = False,
        timeout: float | None = None,
    ) -> list[PipelineInfo]:
        if history is not None:
            if isinstance(history, bool) or not isinstance(history, int):
                raise InvalidArgumentError("history must be an integer or None")
            if history < -1:
                raise InvalidArgumentError("history must be -1 or a non-negative integer")
        name_value = _validate_optional_string(name, "name")
        allow = _validate_bool(allow_incomplete, "allow_incomplete")
        query: list[tuple[str, Any]] = []
        if history is not None:
            query.append(("history", str(history)))
        if name_value:
            query.append(("name", name_value))
        if allow:
            query.append(("allowIncomplete", "1"))
        doc = self._client._json(
            "GET",
            "/api/v1/pipelines",
            query=query or None,
            timeout=timeout,
            endpoint="pipelines.list",
        )
        if doc is None:
            return []
        if not isinstance(doc, list):
            raise ProtocolError("pipelines.list response must be a JSON array")
        return [PipelineInfo._from_json(item) for item in doc]

    def inspect(
        self,
        name: str,
        *,
        ancestry: int = 0,
        timeout: float | None = None,
    ) -> PipelineInfo:
        if isinstance(ancestry, bool) or not isinstance(ancestry, int) or ancestry < 0:
            raise InvalidArgumentError("ancestry must be a non-negative integer")
        query = [("ancestry", str(ancestry))] if ancestry else None
        doc = self._client._json(
            "GET",
            f"/api/v1/pipelines/{_pipeline_segment(name)}",
            query=query,
            timeout=timeout,
            endpoint="pipelines.inspect",
        )
        return PipelineInfo._from_json(doc)

    def delete(
        self,
        name: str,
        *,
        force: bool = False,
        keep_repo: bool = False,
        timeout: float | None = None,
    ) -> None:
        force_value = _validate_bool(force, "force")
        keep_value = _validate_bool(keep_repo, "keep_repo")
        query: list[tuple[str, str]] = []
        if force_value:
            query.append(("force", "1"))
        if keep_value:
            query.append(("keepRepo", "1"))
        self._client._json(
            "DELETE",
            f"/api/v1/pipelines/{_pipeline_segment(name)}",
            query=query or None,
            timeout=timeout,
            endpoint="pipelines.delete",
        )

    def start(self, name: str, *, timeout: float | None = None) -> None:
        self._client._json(
            "POST",
            f"/api/v1/pipelines/{_pipeline_segment(name)}/start",
            timeout=timeout,
            endpoint="pipelines.start",
        )

    def stop(self, name: str, *, timeout: float | None = None) -> None:
        self._client._json(
            "POST",
            f"/api/v1/pipelines/{_pipeline_segment(name)}/stop",
            timeout=timeout,
            endpoint="pipelines.stop",
        )

    def trigger(self, name: str, *, timeout: float | None = None) -> None:
        self._client._json(
            "POST",
            f"/api/v1/pipelines/{_pipeline_segment(name)}/trigger",
            timeout=timeout,
            endpoint="pipelines.trigger",
        )

    def run(
        self,
        name: str,
        *,
        provenance: str | list[str] | tuple[str, ...] | None = None,
        job_id: str | None = None,
        timeout: float | None = None,
    ) -> Job:
        provenance_ids: list[str] = []
        if provenance is not None:
            if isinstance(provenance, str):
                provenance_ids = [provenance]
            elif isinstance(provenance, (list, tuple)):
                provenance_ids = list(provenance)
            else:
                raise InvalidArgumentError(
                    "provenance must be a commit id string or a list of commit ids"
                )
            for commit_id in provenance_ids:
                if not isinstance(commit_id, str) or commit_id == "":
                    raise InvalidArgumentError("provenance commit ids must be non-empty strings")
        target_job = _validate_optional_string(job_id, "job_id")
        if target_job == "":
            raise InvalidArgumentError("job_id must be a non-empty string or None")
        body: dict[str, Any] = {}
        if provenance_ids:
            body["provenance"] = provenance_ids
        if target_job is not None:
            body["job"] = target_job
        doc = self._client._json(
            "POST",
            f"/api/v1/pipelines/{_pipeline_segment(name)}/run",
            json_body=body,
            timeout=timeout,
            endpoint="pipelines.run",
        )
        return Job._from_json(doc)


__all__ = ["PipelinesAPI"]
