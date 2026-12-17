"""Repository, branch, commit, and file response models."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Any, Mapping

from .common import (
    decode_bool,
    decode_int,
    decode_optional_str,
    decode_str_tuple,
    decode_timestamp,
    encode_timestamp,
    expect_mapping,
)


@dataclass(frozen=True)
class Repo:
    """GET /api/v1/repos/{name} / POST /api/v1/repos wire model."""

    name: str
    size_bytes: int = 0
    branches: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "Repo":
        doc = expect_mapping(document, "repo")
        return cls(
            name=str(doc.get("name", "")),
            size_bytes=decode_int(doc.get("sizeBytes"), 0),
            branches=decode_str_tuple(doc.get("branches")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"name": self.name, "sizeBytes": self.size_bytes}
        if self.branches:
            out["branches"] = list(self.branches)
        return out


@dataclass(frozen=True)
class Branch:
    """A named branch ref with its head commit id."""

    repo: str
    branch: str
    head: str

    @classmethod
    def _from_json(cls, document: Any) -> "Branch":
        doc = expect_mapping(document, "branch")
        return cls(
            repo=str(doc.get("repo", "")),
            branch=str(doc.get("branch", "")),
            head=str(doc.get("head", "")),
        )

    def to_json(self) -> dict[str, Any]:
        return {"repo": self.repo, "branch": self.branch, "head": self.head}


@dataclass(frozen=True)
class Commit:
    """A commit record (open or finished)."""

    id: str
    repo: str
    branch: str | None = None
    description: str = ""
    started: bool = False
    created_at: datetime | None = None
    finished: bool = False
    empty: bool = False
    parent_id: str | None = None
    provenance: tuple[str, ...] = ()
    subvenants: tuple[str, ...] = ()

    @classmethod
    def _from_json(cls, document: Any) -> "Commit":
        doc = expect_mapping(document, "commit")
        return cls(
            id=str(doc.get("id", "")),
            repo=str(doc.get("repo", "")),
            branch=decode_optional_str(doc.get("branch")),
            description=decode_optional_str(doc.get("description")) or "",
            started=decode_bool(doc.get("started"), False),
            created_at=decode_timestamp(doc.get("createdAt")),
            finished=decode_bool(doc.get("finished"), False),
            empty=decode_bool(doc.get("empty"), False),
            parent_id=decode_optional_str(doc.get("parentId")),
            provenance=decode_str_tuple(doc.get("provenance")),
            subvenants=decode_str_tuple(doc.get("subvenants")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "id": self.id,
            "repo": self.repo,
            "started": self.started,
            "finished": self.finished,
        }
        if self.branch is not None:
            out["branch"] = self.branch
        if self.description:
            out["description"] = self.description
        if self.created_at is not None:
            out["createdAt"] = encode_timestamp(self.created_at)
        if self.empty:
            out["empty"] = True
        if self.parent_id is not None:
            out["parentId"] = self.parent_id
        if self.provenance:
            out["provenance"] = list(self.provenance)
        if self.subvenants:
            out["subvenants"] = list(self.subvenants)
        return out


@dataclass(frozen=True)
class FileInfo:
    """GET /api/v1/commits/{id}/files entry."""

    path: str
    size: int
    hash: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "FileInfo":
        doc = expect_mapping(document, "file info")
        return cls(
            path=str(doc.get("path", "")),
            size=decode_int(doc.get("size"), 0),
            hash=decode_optional_str(doc.get("hash")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"path": self.path, "size": self.size}
        if self.hash is not None:
            out["hash"] = self.hash
        return out
