"""Commit namespace, commit file operations, and CommitTransaction handles."""

from __future__ import annotations

import errno
import os
from pathlib import Path
from typing import Any, Callable, Iterable, Mapping

from ..errors import (
    CommitStateError,
    InvalidArgumentError,
    NotFoundError,
    ProtocolError,
)
from ..models.commits import (
    CommitDiff,
    FileFetch,
    RebaseRequest,
    RebaseResult,
    RecoverRequest,
    RecoverResult,
)
from ..models.common import encode_file_path, encode_path_segment, validate_file_path
from ..models.repos import Commit, FileInfo
from ..streaming import (
    DEFAULT_CHUNK_SIZE,
    MAX_BUFFERED_BYTES,
    FileReader,
    download_stream,
    make_upload_factory,
)


def _commit_segment(commit_id: str) -> str:
    return encode_path_segment(commit_id, label="commit id")


def _validate_description(description: Any, label: str = "description") -> str:
    if description is None:
        return ""
    if not isinstance(description, str):
        raise InvalidArgumentError(f"{label} must be a string")
    return description


class CommitTransaction:
    """Handle to one commit, with context-manager finish/abandon semantics."""

    def __init__(self, client: Any, commit: Commit, *, default_empty: bool = False) -> None:
        self._client = client
        self._commit = commit
        self.id = commit.id
        self.repo = commit.repo
        self.branch = commit.branch or "master"
        self.description = commit.description
        self.parent_id = commit.parent_id
        self._state = "open" if (commit.started and not commit.finished) else "closed"
        if commit.finished:
            self._state = "finished"
        self._default_empty = default_empty

    def __repr__(self) -> str:
        return (
            f"CommitTransaction(id={self.id!r}, repo={self.repo!r}, "
            f"branch={self.branch!r}, state={self._state!r})"
        )

    @property
    def is_open(self) -> bool:
        return self._state == "open"

    @property
    def is_finished(self) -> bool:
        return self._state == "finished"

    def _require_open(self, action: str) -> None:
        if self._state != "open":
            raise CommitStateError(
                f"commit {self.id} is {self._state}; cannot {action}"
            )

    # ---- writes ----

    def put_bytes(self, path: str, data: bytes | bytearray | memoryview, *, timeout: float | None = None) -> None:
        self._require_open("put file")
        encoded = encode_file_path(path)
        if not isinstance(data, (bytes, bytearray, memoryview)):
            raise InvalidArgumentError("data must be bytes, bytearray, or memoryview")
        raw = bytes(data)
        self._client._upload_bytes(
            "PUT",
            f"/api/v1/commits/{_commit_segment(self.id)}/files/{encoded}",
            data=raw,
            timeout=timeout,
            retry_safe=True,
            endpoint="files.put",
        )

    def put_text(
        self,
        path: str,
        text: str,
        *,
        encoding: str = "utf-8",
        timeout: float | None = None,
    ) -> None:
        if not isinstance(text, str):
            raise InvalidArgumentError("text must be a string")
        if not isinstance(encoding, str) or not encoding:
            raise InvalidArgumentError("encoding must be a non-empty string")
        try:
            payload = text.encode(encoding)
        except (LookupError, UnicodeEncodeError) as exc:
            raise InvalidArgumentError(f"cannot encode text as {encoding}: {exc}") from exc
        self.put_bytes(path, payload, timeout=timeout)

    def put_file(
        self,
        local_path: str | os.PathLike[str],
        remote_path: str | None = None,
        *,
        progress: Callable[[Any], Any] | None = None,
        max_bytes_per_second: float | None = None,
        timeout: float | None = None,
    ) -> None:
        self._require_open("put file")
        local = Path(os.fspath(local_path)).expanduser()
        target_path = local.name if remote_path is None else remote_path
        if not isinstance(target_path, str) or target_path == "":
            raise InvalidArgumentError("remote_path must be a non-empty string")
        encoded = encode_file_path(target_path)
        # Local filesystem errors are standard Python exceptions.
        stat_result = local.stat()
        size = stat_result.st_size
        if not local.is_file():
            raise IsADirectoryError(errno.EISDIR, "Not a file", str(local))

        def factory() -> Any:
            return open(local, "rb")

        self._client._upload_stream(
            "PUT",
            f"/api/v1/commits/{_commit_segment(self.id)}/files/{encoded}",
            source_factory=factory,
            close_source=True,
            content_length=None,
            progress_total=size,
            progress=progress,
            max_bytes_per_second=max_bytes_per_second,
            timeout=timeout,
            retry_safe=True,
            endpoint="files.put",
        )

    def put_stream(
        self,
        path: str,
        source: Any,
        *,
        size: int | None = None,
        append: bool = False,
        progress: Callable[[Any], Any] | None = None,
        max_bytes_per_second: float | None = None,
        content_type: str | None = None,
        timeout: float | None = None,
    ) -> None:
        self._require_open("put stream")
        encoded = encode_file_path(path)
        if not isinstance(append, bool):
            raise InvalidArgumentError("append must be a boolean")
        if size is not None:
            if isinstance(size, bool) or not isinstance(size, int) or size < 0:
                raise InvalidArgumentError("size must be a non-negative integer or None")
        if content_type is not None and not isinstance(content_type, str):
            raise InvalidArgumentError("content_type must be a string or None")
        if isinstance(source, str):
            raise InvalidArgumentError(
                "source must be bytes, a binary file-like, or an iterable of bytes"
            )
        retry_safe = False
        content_length: int | None = size
        progress_total: int | None = size
        close_source = False
        if isinstance(source, (bytes, bytearray, memoryview)):
            payload = bytes(source)
            if size is not None and size != len(payload):
                raise InvalidArgumentError(
                    f"size {size} does not match bytes source length {len(payload)}"
                )
            content_length = len(payload)
            progress_total = len(payload)
            factory = lambda: payload  # noqa: E731 - replayable bytes
            retry_safe = not append
            close_source = False
        elif hasattr(source, "read"):
            factory = lambda: source  # noqa: E731 - caller-owned stream
            close_source = False
            retry_safe = False
        else:
            try:
                iter(source)
            except TypeError as exc:
                raise InvalidArgumentError(
                    "source must be bytes, a binary file-like, or an iterable of bytes"
                ) from exc
            factory = lambda: source  # noqa: E731 - one-shot iterable
            close_source = False
            retry_safe = False
        # Validate throttle/options before issuing any HTTP request.
        make_upload_factory(
            factory,
            close_source=close_source,
            content_length=content_length,
            progress_total=progress_total,
            progress=progress,
            max_bytes_per_second=max_bytes_per_second,
        )
        query = {"append": "1"} if append else None
        self._client._upload_stream(
            "PUT",
            f"/api/v1/commits/{_commit_segment(self.id)}/files/{encoded}",
            source_factory=factory,
            close_source=close_source,
            content_length=content_length,
            progress_total=progress_total,
            progress=progress,
            max_bytes_per_second=max_bytes_per_second,
            content_type=content_type,
            query=query,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint="files.put",
        )

    def append_stream(
        self,
        path: str,
        source: Any,
        *,
        size: int | None = None,
        progress: Callable[[Any], Any] | None = None,
        max_bytes_per_second: float | None = None,
        content_type: str | None = None,
        timeout: float | None = None,
    ) -> None:
        self.put_stream(
            path,
            source,
            size=size,
            append=True,
            progress=progress,
            max_bytes_per_second=max_bytes_per_second,
            content_type=content_type,
            timeout=timeout,
        )

    def copy_from(
        self,
        remote_path: str,
        src_commit: str,
        src_path: str,
        *,
        overwrite: bool = False,
        timeout: float | None = None,
    ) -> None:
        self._require_open("copy file")
        self._client.commits.copy(
            self.id,
            remote_path,
            src_commit,
            src_path,
            overwrite=overwrite,
            timeout=timeout,
        )

    def delete_file(self, path: str, *, timeout: float | None = None) -> None:
        self._require_open("delete file")
        self._client.commits.delete_file(self.id, path, timeout=timeout)

    # ---- reads on the open commit view ----

    def list_files(
        self, glob: str | None = None, *, timeout: float | None = None
    ) -> list[FileInfo]:
        return self._client.commits.list_files(self.id, glob=glob, timeout=timeout)

    def get_bytes(self, path: str, *, timeout: float | None = None) -> bytes:
        return self._client.commits.get_bytes(self.id, path, timeout=timeout)

    def open_file(
        self,
        path: str,
        *,
        chunk_size: int = DEFAULT_CHUNK_SIZE,
        timeout: float | None = None,
    ) -> FileReader:
        return self._client.commits.open_file(
            self.id, path, chunk_size=chunk_size, timeout=timeout
        )

    # ---- lifecycle ----

    def finish(
        self,
        *,
        description: str | None = None,
        empty: bool = False,
        timeout: float | None = None,
    ) -> Commit:
        self._require_open("finish")
        finished = self._client.commits.finish(
            self.id,
            description=description,
            empty=empty,
            timeout=timeout,
        )
        self._commit = finished
        self.description = finished.description
        self.parent_id = finished.parent_id
        self._state = "finished"
        return finished

    def abandon(self, *, timeout: float | None = None) -> None:
        if self._state != "open":
            raise CommitStateError(
                f"commit {self.id} is {self._state}; cannot abandon"
            )
        try:
            self._client.commits.delete(self.id, timeout=timeout)
        except NotFoundError:
            # Already gone; abandon is best-effort cleanup.
            pass
        self._state = "abandoned"

    def __enter__(self) -> "CommitTransaction":
        if self._state != "open":
            raise CommitStateError(
                f"commit {self.id} is {self._state}; cannot enter transaction"
            )
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> bool:
        if exc_type is None:
            if self._state == "open":
                self.finish(empty=self._default_empty)
            return False
        if self._state == "open":
            try:
                self.abandon()
            except Exception:
                # Never mask the original body exception with cleanup failure.
                pass
        return False


class CommitsAPI:
    """client.commits namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def open(
        self,
        repo: str,
        branch: str = "master",
        description: str = "",
        *,
        timeout: float | None = None,
    ) -> CommitTransaction:
        repo_seg = encode_path_segment(repo, label="repo")
        branch_value = "master" if branch in (None, "") else branch
        if not isinstance(branch_value, str):
            raise InvalidArgumentError("branch must be a string")
        desc = _validate_description(description)
        document = self._client._json(
            "POST",
            f"/api/v1/repos/{repo_seg}/commits",
            json_body={"branch": branch_value, "description": desc},
            timeout=timeout,
            endpoint="commits.start",
        )
        commit = Commit._from_json(document)
        if not commit.id:
            raise ProtocolError("commits.start response omitted commit id")
        if not commit.repo:
            commit = Commit(
                id=commit.id,
                repo=repo,
                branch=commit.branch or branch_value,
                description=commit.description,
                started=commit.started,
                created_at=commit.created_at,
                finished=commit.finished,
                empty=commit.empty,
                parent_id=commit.parent_id,
                provenance=commit.provenance,
                subvenants=commit.subvenants,
            )
        return CommitTransaction(self._client, commit)

    def inspect(
        self,
        commit_id: str,
        *,
        brief: bool = False,
        timeout: float | None = None,
    ) -> Commit:
        doc = self._client._json(
            "GET",
            f"/api/v1/commits/{_commit_segment(commit_id)}",
            query={"brief": "1"} if brief else None,
            timeout=timeout,
            endpoint="commits.inspect",
        )
        return Commit._from_json(doc)

    def finish(
        self,
        commit_id: str,
        *,
        description: str | None = None,
        empty: bool = False,
        timeout: float | None = None,
    ) -> Commit:
        desc = _validate_description(description)
        if not isinstance(empty, bool):
            raise InvalidArgumentError("empty must be a boolean")
        doc = self._client._json(
            "POST",
            f"/api/v1/commits/{_commit_segment(commit_id)}/finish",
            json_body={"description": desc, "empty": empty},
            timeout=timeout,
            endpoint="commits.finish",
        )
        return Commit._from_json(doc)

    def delete(self, commit_id: str, *, timeout: float | None = None) -> None:
        self._client._json(
            "DELETE",
            f"/api/v1/commits/{_commit_segment(commit_id)}",
            timeout=timeout,
            endpoint="commits.delete",
        )

    def list_files(
        self,
        commit_id: str,
        *,
        glob: str | None = None,
        timeout: float | None = None,
    ) -> list[FileInfo]:
        if glob is not None and not isinstance(glob, str):
            raise InvalidArgumentError("glob must be a string or None")
        doc = self._client._json(
            "GET",
            f"/api/v1/commits/{_commit_segment(commit_id)}/files",
            query={"glob": glob} if glob is not None else None,
            timeout=timeout,
            endpoint="files.list",
        )
        if doc is None:
            return []
        if not isinstance(doc, list):
            raise ProtocolError("files.list response must be a JSON array")
        return [FileInfo._from_json(item) for item in doc]

    def get_bytes(
        self, commit_id: str, path: str, *, timeout: float | None = None
    ) -> bytes:
        encoded = encode_file_path(path)
        return self._client._bytes(
            "GET",
            f"/api/v1/commits/{_commit_segment(commit_id)}/files/{encoded}",
            timeout=timeout,
            max_bytes=MAX_BUFFERED_BYTES,
            endpoint="files.get",
        )

    def open_file(
        self,
        commit_id: str,
        path: str,
        *,
        chunk_size: int = DEFAULT_CHUNK_SIZE,
        timeout: float | None = None,
    ) -> FileReader:
        encoded = encode_file_path(path)
        if isinstance(chunk_size, bool) or not isinstance(chunk_size, int) or chunk_size <= 0:
            raise InvalidArgumentError("chunk_size must be a positive integer")
        stream = self._client._stream(
            "GET",
            f"/api/v1/commits/{_commit_segment(commit_id)}/files/{encoded}",
            timeout=timeout,
            endpoint="files.get",
        )
        return FileReader(
            stream,
            path=path,
            size=stream.content_length,
            digest=None,
            default_chunk_size=chunk_size,
        )

    def download(
        self,
        commit_id: str,
        path: str,
        destination: str | os.PathLike[str],
        *,
        overwrite: bool = False,
        progress: Callable[[Any], Any] | None = None,
        timeout: float | None = None,
    ) -> FileFetch:
        encoded = encode_file_path(path)
        dest = Path(os.fspath(destination)).expanduser()
        if dest.exists() and not overwrite:
            raise FileExistsError(errno.EEXIST, "File exists", str(dest))
        stream = self._client._stream(
            "GET",
            f"/api/v1/commits/{_commit_segment(commit_id)}/files/{encoded}",
            query={"download": "true"},
            timeout=timeout,
            endpoint="files.get",
        )
        try:
            return download_stream(
                stream,
                path=path,
                destination=dest,
                overwrite=overwrite,
                progress=progress,
            )
        except BaseException:
            stream.close()
            raise

    def copy(
        self,
        dst_commit: str,
        dst_path: str,
        src_commit: str,
        src_path: str,
        *,
        overwrite: bool = False,
        timeout: float | None = None,
    ) -> None:
        dst_encoded = encode_file_path(dst_path)
        src_path_value = validate_file_path(src_path)
        if not isinstance(src_commit, str) or src_commit == "":
            raise InvalidArgumentError("src_commit must be a non-empty string")
        if not isinstance(overwrite, bool):
            raise InvalidArgumentError("overwrite must be a boolean")
        query = {"overwrite": "1"} if overwrite else None
        self._client._json(
            "POST",
            f"/api/v1/commits/{_commit_segment(dst_commit)}/files/{dst_encoded}",
            query=query,
            json_body={
                "srcCommit": src_commit,
                "srcPath": src_path_value,
            },
            timeout=timeout,
            endpoint="files.copy",
        )

    def delete_file(
        self, commit_id: str, path: str, *, timeout: float | None = None
    ) -> None:
        encoded = encode_file_path(path)
        self._client._json(
            "DELETE",
            f"/api/v1/commits/{_commit_segment(commit_id)}/files/{encoded}",
            timeout=timeout,
            endpoint="files.delete",
        )

    def file_history(
        self,
        commit_id: str,
        path: str,
        *,
        limit: int = -1,
        timeout: float | None = None,
    ) -> list[FileInfo]:
        encoded = encode_file_path(path)
        if isinstance(limit, bool) or not isinstance(limit, int):
            raise InvalidArgumentError("limit must be an integer")
        doc = self._client._json(
            "GET",
            f"/api/v1/commits/{_commit_segment(commit_id)}/files/{encoded}",
            query={"history": "1", "limit": str(limit)},
            timeout=timeout,
            endpoint="files.history",
        )
        if doc is None:
            return []
        if not isinstance(doc, list):
            raise ProtocolError("files.history response must be a JSON array")
        return [FileInfo._from_json(item) for item in doc]

    def diff(
        self,
        commit_id: str,
        against: str = "",
        *,
        timeout: float | None = None,
    ) -> CommitDiff:
        if not isinstance(against, str):
            raise InvalidArgumentError("against must be a string")
        doc = self._client._json(
            "GET",
            f"/api/v1/commits/{_commit_segment(commit_id)}/diff",
            query={"against": against} if against else None,
            timeout=timeout,
            endpoint="commits.diff",
        )
        return CommitDiff._from_json(doc)

    def rebase(
        self,
        commit_id: str,
        request: RebaseRequest,
        *,
        timeout: float | None = None,
    ) -> RebaseResult:
        if not isinstance(request, RebaseRequest):
            raise InvalidArgumentError("request must be a RebaseRequest")
        doc = self._client._json(
            "POST",
            f"/api/v1/commits/{_commit_segment(commit_id)}/rebase",
            json_body=request.to_json(),
            timeout=timeout,
            endpoint="commits.rebase",
        )
        return RebaseResult._from_json(doc)

    def recover(
        self,
        commit_id: str,
        request: RecoverRequest,
        *,
        timeout: float | None = None,
    ) -> RecoverResult:
        if not isinstance(request, RecoverRequest):
            raise InvalidArgumentError("request must be a RecoverRequest")
        doc = self._client._json(
            "POST",
            f"/api/v1/commits/{_commit_segment(commit_id)}/recover",
            json_body=request.to_json(),
            timeout=timeout,
            endpoint="commits.recover",
        )
        return RecoverResult._from_json(doc)
