"""Repository namespace and bound repository handles."""

from __future__ import annotations

from typing import Any

from ..errors import (
    BadRequestError,
    ConflictError,
    InvalidArgumentError,
    NotFoundError,
    ProtocolError,
)
from ..models.common import encode_path_segment
from ..models.repos import Branch, Commit, Repo


def _repo_segment(name: str, *, label: str = "repo") -> str:
    return encode_path_segment(name, label=label)


class RepoHandle:
    """A repository name bound to a client."""

    def __init__(self, client: Any, name: str) -> None:
        if not isinstance(name, str) or name == "":
            raise InvalidArgumentError("repo name must be a non-empty string")
        self._client = client
        self.name = name

    def __repr__(self) -> str:
        return f"RepoHandle(name={self.name!r})"

    def inspect(self, *, timeout: float | None = None) -> Repo:
        return self._client.repos.inspect(self.name, timeout=timeout)

    def delete(self, force: bool = False, *, timeout: float | None = None) -> None:
        self._client.repos.delete(self.name, force=force, timeout=timeout)

    def branches(self, *, timeout: float | None = None) -> list[Branch]:
        document = self._client._json(
            "GET",
            f"/api/v1/repos/{_repo_segment(self.name)}/branches",
            timeout=timeout,
            endpoint="branches.list",
        )
        if document is None:
            return []
        if not isinstance(document, list):
            raise ProtocolError("branches.list response must be a JSON array")
        return [Branch._from_json(item) for item in document]

    def branch(self, branch: str, *, timeout: float | None = None) -> Branch:
        branch_seg = encode_path_segment(branch, label="branch")
        document = self._client._json(
            "GET",
            f"/api/v1/repos/{_repo_segment(self.name)}/branches/{branch_seg}",
            timeout=timeout,
            endpoint="branches.inspect",
        )
        return Branch._from_json(document)

    def create_branch(
        self, branch: str, head: str, *, timeout: float | None = None
    ) -> None:
        branch_seg = encode_path_segment(branch, label="branch")
        head_value = encode_path_segment(head, label="head")
        _ = head_value  # validated; the wire body carries the raw id
        self._client._json(
            "POST",
            f"/api/v1/repos/{_repo_segment(self.name)}/branches/{branch_seg}",
            json_body={"head": head},
            timeout=timeout,
            endpoint="branches.create",
        )

    def delete_branch(self, branch: str, *, timeout: float | None = None) -> None:
        branch_seg = encode_path_segment(branch, label="branch")
        self._client._json(
            "DELETE",
            f"/api/v1/repos/{_repo_segment(self.name)}/branches/{branch_seg}",
            timeout=timeout,
            endpoint="branches.delete",
        )

    def head(self, branch: str = "master", *, timeout: float | None = None) -> Commit:
        branch_seg = encode_path_segment(branch, label="branch")
        document = self._client._json(
            "GET",
            f"/api/v1/repos/{_repo_segment(self.name)}/branches/{branch_seg}/head",
            timeout=timeout,
            endpoint="commits.head",
        )
        return Commit._from_json(document)

    def head_commit_id(self, branch: str = "master", *, timeout: float | None = None) -> str:
        return self.head(branch, timeout=timeout).id

    def history(self, branch: str = "master", *, timeout: float | None = None) -> list[Commit]:
        head = self.head(branch, timeout=timeout)
        chain: list[Commit] = []
        seen: set[str] = set()
        current: Commit | None = head
        while current is not None and current.id:
            if current.id in seen:
                raise ProtocolError(
                    f"commit history of {self.name}@{branch}: corrupt parent cycle at {current.id}"
                )
            seen.add(current.id)
            chain.append(current)
            if not current.parent_id:
                break
            document = self._client._json(
                "GET",
                f"/api/v1/commits/{encode_path_segment(current.parent_id, label='commit id')}",
                query={"brief": "1"},
                timeout=timeout,
                endpoint="commits.inspect",
            )
            current = Commit._from_json(document)
        chain.reverse()
        return chain

    def commit(
        self,
        description: str = "",
        branch: str = "master",
        *,
        empty: bool = False,
        timeout: float | None = None,
    ) -> Any:
        """Open a commit and return its CommitTransaction context manager."""

        transaction = self._client.commits.open(
            self.name,
            branch=branch,
            description=description,
            timeout=timeout,
        )
        transaction._default_empty = bool(empty)
        return transaction


class ReposAPI:
    """client.repos namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def create(self, name: str, *, timeout: float | None = None) -> RepoHandle:
        _repo_segment(name)
        self._client._json(
            "POST",
            "/api/v1/repos",
            json_body={"name": name},
            timeout=timeout,
            endpoint="repos.create",
        )
        return RepoHandle(self._client, name)

    def open(self, name: str, *, timeout: float | None = None) -> RepoHandle:
        self.inspect(name, timeout=timeout)
        return RepoHandle(self._client, name)

    def open_or_create(self, name: str, *, timeout: float | None = None) -> RepoHandle:
        _repo_segment(name)
        try:
            return self.open(name, timeout=timeout)
        except NotFoundError:
            pass
        try:
            return self.create(name, timeout=timeout)
        except (BadRequestError, ConflictError) as exc:
            if "already exists" in exc.message.lower():
                return self.open(name, timeout=timeout)
            raise

    def list(self, *, timeout: float | None = None) -> list[Repo]:
        document = self._client._json(
            "GET",
            "/api/v1/repos",
            timeout=timeout,
            endpoint="repos.list",
        )
        if document is None:
            return []
        if not isinstance(document, list):
            raise ProtocolError("repos.list response must be a JSON array")
        return [Repo._from_json(item) for item in document]

    def inspect(self, name: str, *, timeout: float | None = None) -> Repo:
        document = self._client._json(
            "GET",
            f"/api/v1/repos/{_repo_segment(name)}",
            timeout=timeout,
            endpoint="repos.inspect",
        )
        return Repo._from_json(document)

    def delete(
        self, name: str, *, force: bool = False, timeout: float | None = None
    ) -> None:
        if not isinstance(force, bool):
            raise InvalidArgumentError("force must be a boolean")
        query = {"force": "1"} if force else None
        self._client._json(
            "DELETE",
            f"/api/v1/repos/{_repo_segment(name)}",
            query=query,
            timeout=timeout,
            endpoint="repos.delete",
        )
