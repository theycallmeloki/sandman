"""The synchronous Sandman facade."""

from __future__ import annotations

import os
from typing import Any, Callable, Mapping

from ._version import __version__
from .api.backfills import BackfillsAPI
from .api.commits import CommitsAPI
from .api.events import EventsAPI
from .api.jobs import JobsAPI
from .api.pipelines import PipelinesAPI
from .api.promotions import PromotionsAPI
from .api.quality import QualityAPI
from .api.repos import ReposAPI
from .api.system import SystemAPI
from .auth import BasicAuth
from .config import (
    Config,
    RetryPolicy,
    TLSConfig,
    Timeouts,
    resolve_config,
)
from .transport import HttpTransport


class Sandman:
    """Synchronous client for the Sandman HTTP JSON API."""

    def __init__(
        self,
        addr: str | None = None,
        *,
        profile: str | None = None,
        config_file: str | os.PathLike[str] | None = None,
        auth: BasicAuth | None = None,
        tls: TLSConfig | None = None,
        timeouts: Timeouts | None = None,
        retries: RetryPolicy | None = None,
        headers: Mapping[str, str] | None = None,
        http_transport: Any = None,
    ) -> None:
        self._config = resolve_config(
            addr,
            profile=profile,
            config_file=config_file,
            auth=auth,
            tls=tls,
            timeouts=timeouts,
            retries=retries,
            headers=headers,
        )
        self._transport = HttpTransport(self._config, http_transport=http_transport)
        self.repos = ReposAPI(self)
        self.commits = CommitsAPI(self)
        self.events = EventsAPI(self)
        self.jobs = JobsAPI(self)
        self.pipelines = PipelinesAPI(self)
        self.backfills = BackfillsAPI(self)
        self.promotions = PromotionsAPI(self)
        self.quality = QualityAPI(self)
        self.system = SystemAPI(self)

    @property
    def addr(self) -> str:
        return self._config.addr

    @property
    def profile(self) -> str:
        return self._config.profile

    @property
    def config(self) -> Config:
        return self._config

    @property
    def sdk_version(self) -> str:
        return __version__

    def server_version(self, *, timeout: float | None = None) -> str:
        return self.system.version(timeout=timeout).version

    def __repr__(self) -> str:
        return f"Sandman(addr={self.addr!r}, profile={self.profile!r})"

    __str__ = __repr__

    def __enter__(self) -> "Sandman":
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        self.close()

    def close(self) -> None:
        self._transport.close()

    # ---- internal transport delegation used by resource namespaces ----

    def _json(
        self,
        method: str,
        path: str,
        *,
        json_body: Any = None,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        headers: Mapping[str, str] | None = None,
        timeout: float | None = None,
        retry_safe: bool | None = None,
        endpoint: str | None = None,
        max_bytes: int | None = None,
    ) -> Any:
        return self._transport.request_json(
            method,
            path,
            json_body=json_body,
            query=query,
            headers=headers,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
            max_bytes=max_bytes if max_bytes is not None else 64 * 1024 * 1024,
        )

    def _bytes(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        timeout: float | None = None,
        retry_safe: bool | None = None,
        endpoint: str | None = None,
        max_bytes: int | None = 64 * 1024 * 1024,
    ) -> bytes:
        return self._transport.request_bytes(
            method,
            path,
            query=query,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
            max_bytes=max_bytes,
        )

    def _stream(
        self,
        method: str,
        path: str,
        *,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        headers: Mapping[str, str] | None = None,
        timeout: float | None = None,
        retry_safe: bool | None = None,
        endpoint: str | None = None,
    ) -> Any:
        return self._transport.open_stream(
            method,
            path,
            query=query,
            headers=headers,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
        )

    def _upload_stream(
        self,
        method: str,
        path: str,
        *,
        source_factory: Callable[[], Any],
        close_source: bool = False,
        content_length: int | None = None,
        progress_total: int | None = None,
        progress: Callable[[Any], Any] | None = None,
        max_bytes_per_second: float | None = None,
        headers: Mapping[str, str] | None = None,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        content_type: str | None = None,
        timeout: float | None = None,
        retry_safe: bool = False,
        endpoint: str | None = None,
    ) -> Any:
        return self._transport.upload_stream(
            method,
            path,
            source_factory=source_factory,
            close_source=close_source,
            content_length=content_length,
            progress_total=progress_total,
            progress=progress,
            max_bytes_per_second=max_bytes_per_second,
            headers=headers,
            query=query,
            content_type=content_type,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
        )

    def _upload_bytes(
        self,
        method: str,
        path: str,
        *,
        data: bytes,
        headers: Mapping[str, str] | None = None,
        query: Mapping[str, Any] | list[tuple[str, Any]] | None = None,
        content_type: str | None = None,
        timeout: float | None = None,
        retry_safe: bool = False,
        endpoint: str | None = None,
    ) -> Any:
        return self._transport.upload_bytes(
            method,
            path,
            data=data,
            headers=headers,
            query=query,
            content_type=content_type,
            timeout=timeout,
            retry_safe=retry_safe,
            endpoint=endpoint,
        )
