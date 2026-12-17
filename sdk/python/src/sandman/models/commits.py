"""Commit file-operation, diff, and recovery models."""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Mapping

from .common import (
    decode_bool,
    decode_int,
    decode_optional_str,
    decode_str_tuple,
    expect_mapping,
)
from .repos import Commit


@dataclass(frozen=True)
class FileFetch:
    """Result of streaming a commit file to a local destination."""

    path: str
    destination: str
    size: int
    digest: str
    content_type: str | None = None
    content_disposition: str | None = None
    content_encoding: str | None = None
    verified: bool = True

    @classmethod
    def _from_json(cls, document: Any) -> "FileFetch":
        doc = expect_mapping(document, "file fetch")
        return cls(
            path=str(doc.get("path", "")),
            destination=str(doc.get("destination", "")),
            size=decode_int(doc.get("size"), 0),
            digest=str(doc.get("digest", "")),
            content_type=doc.get("contentType"),
            content_disposition=doc.get("contentDisposition"),
            content_encoding=doc.get("contentEncoding"),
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


@dataclass(frozen=True)
class CommitChange:
    """One path changed between two commit views."""

    path: str
    kind: str
    base_hash: str | None = None
    new_hash: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "CommitChange":
        doc = expect_mapping(document, "commit change")
        return cls(
            path=str(doc.get("path", "")),
            kind=str(doc.get("kind", "")),
            base_hash=decode_optional_str(doc.get("baseHash")),
            new_hash=decode_optional_str(doc.get("newHash")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"path": self.path, "kind": self.kind}
        if self.base_hash is not None:
            out["baseHash"] = self.base_hash
        if self.new_hash is not None:
            out["newHash"] = self.new_hash
        return out


@dataclass(frozen=True)
class CommitConflict:
    """One unresolved difference between an open commit and a rebase target."""

    path: str
    reason: str = ""
    other_path: str | None = None
    open_kind: str | None = None
    target_kind: str | None = None
    open_hash: str | None = None
    target_hash: str | None = None
    resolution: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "CommitConflict":
        doc = expect_mapping(document, "commit conflict")
        return cls(
            path=str(doc.get("path", "")),
            reason=str(doc.get("reason", "")),
            other_path=decode_optional_str(doc.get("otherPath")),
            open_kind=decode_optional_str(doc.get("openKind")),
            target_kind=decode_optional_str(doc.get("targetKind")),
            open_hash=decode_optional_str(doc.get("openHash")),
            target_hash=decode_optional_str(doc.get("targetHash")),
            resolution=decode_optional_str(doc.get("resolution")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"path": self.path, "reason": self.reason}
        for key, value in (
            ("otherPath", self.other_path),
            ("openKind", self.open_kind),
            ("targetKind", self.target_kind),
            ("openHash", self.open_hash),
            ("targetHash", self.target_hash),
            ("resolution", self.resolution),
        ):
            if value is not None:
                out[key] = value
        return out


@dataclass(frozen=True)
class CommitDiff:
    """Diff of an open commit against a target branch or head."""

    commit_id: str
    repo: str = ""
    branch: str | None = None
    parent_id: str | None = None
    target_ref: str | None = None
    target_branch: str | None = None
    target_head: str | None = None
    current_head: str | None = None
    head_moved: bool = False
    open: bool = False
    finished: bool = False
    dirty: bool = False
    clean: bool = False
    changes: tuple[CommitChange, ...] = ()
    target_changes: tuple[CommitChange, ...] = ()
    conflicts: tuple[CommitConflict, ...] = ()
    unresolved: tuple[str, ...] = ()
    resolution: str | None = None

    @classmethod
    def _from_json(cls, document: Any) -> "CommitDiff":
        doc = expect_mapping(document, "commit diff")
        return cls(
            commit_id=str(doc.get("commitId", "")),
            repo=str(doc.get("repo", "")),
            branch=decode_optional_str(doc.get("branch")),
            parent_id=decode_optional_str(doc.get("parentId")),
            target_ref=decode_optional_str(doc.get("targetRef")),
            target_branch=decode_optional_str(doc.get("targetBranch")),
            target_head=decode_optional_str(doc.get("targetHead")),
            current_head=decode_optional_str(doc.get("currentHead")),
            head_moved=decode_bool(doc.get("headMoved"), False),
            open=decode_bool(doc.get("open"), False),
            finished=decode_bool(doc.get("finished"), False),
            dirty=decode_bool(doc.get("dirty"), False),
            clean=decode_bool(doc.get("clean"), False),
            changes=tuple(
                CommitChange._from_json(item) for item in (doc.get("changes") or ())
            ),
            target_changes=tuple(
                CommitChange._from_json(item)
                for item in (doc.get("targetChanges") or ())
            ),
            conflicts=tuple(
                CommitConflict._from_json(item) for item in (doc.get("conflicts") or ())
            ),
            unresolved=decode_str_tuple(doc.get("unresolved")),
            resolution=decode_optional_str(doc.get("resolution")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "commitId": self.commit_id,
            "repo": self.repo,
            "headMoved": self.head_moved,
            "open": self.open,
            "finished": self.finished,
            "dirty": self.dirty,
            "clean": self.clean,
        }
        for key, value in (
            ("branch", self.branch),
            ("parentId", self.parent_id),
            ("targetRef", self.target_ref),
            ("targetBranch", self.target_branch),
            ("targetHead", self.target_head),
            ("currentHead", self.current_head),
            ("resolution", self.resolution),
        ):
            if value is not None:
                out[key] = value
        if self.changes:
            out["changes"] = [change.to_json() for change in self.changes]
        if self.target_changes:
            out["targetChanges"] = [change.to_json() for change in self.target_changes]
        if self.conflicts:
            out["conflicts"] = [conflict.to_json() for conflict in self.conflicts]
        if self.unresolved:
            out["unresolved"] = list(self.unresolved)
        return out


@dataclass
class RebaseRequest:
    """Request to reparent an open commit onto another branch/head."""

    onto: str | None = None
    branch: str | None = None
    expected_head: str | None = None

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.onto is not None:
            out["onto"] = self.onto
        if self.branch is not None:
            out["branch"] = self.branch
        if self.expected_head is not None:
            out["expectedHead"] = self.expected_head
        return out


@dataclass(frozen=True)
class RebaseResult:
    """Outcome of a clean rebase."""

    rebased: bool
    commit: Commit
    diff: CommitDiff

    @classmethod
    def _from_json(cls, document: Any) -> "RebaseResult":
        doc = expect_mapping(document, "rebase result")
        return cls(
            rebased=decode_bool(doc.get("rebased"), False),
            commit=Commit._from_json(doc.get("commit") or {}),
            diff=CommitDiff._from_json(doc.get("diff") or {}),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "rebased": self.rebased,
            "commit": self.commit.to_json(),
            "diff": self.diff.to_json(),
        }


@dataclass
class RecoverRequest:
    """Request to finish an open commit after a conflict-free rebase."""

    description: str | None = None
    empty: bool = False
    expected_head: str | None = None

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.description is not None:
            out["description"] = self.description
        if self.empty:
            out["empty"] = True
        if self.expected_head is not None:
            out["expectedHead"] = self.expected_head
        return out


@dataclass(frozen=True)
class RecoverResult:
    """Outcome of a successful finish/recovery."""

    commit: Commit
    diff: CommitDiff
    rebased: bool = False

    @classmethod
    def _from_json(cls, document: Any) -> "RecoverResult":
        doc = expect_mapping(document, "recover result")
        return cls(
            commit=Commit._from_json(doc.get("commit") or {}),
            diff=CommitDiff._from_json(doc.get("diff") or {}),
            rebased=decode_bool(doc.get("rebased"), False),
        )

    def to_json(self) -> dict[str, Any]:
        return {
            "commit": self.commit.to_json(),
            "diff": self.diff.to_json(),
            "rebased": self.rebased,
        }
