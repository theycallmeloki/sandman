"""Async facade over the typed Sandman HTTP client.

The stdlib transport is synchronous; async callers get a non-blocking facade
that dispatches each SDK operation through ``asyncio.to_thread`` while reusing
the same resolved configuration, models, typed errors, and streaming
interfaces as :class:`sandman.Sandman`. Namespace handles are wrapped
recursively so repository and commit handles expose awaitable methods too.
"""

from __future__ import annotations

import asyncio
import os
from typing import Any, Mapping

from ._version import __version__
from .auth import BasicAuth
from .client import Sandman
from .config import Config, RetryPolicy, TLSConfig, Timeouts
from .errors import ConfigurationError


class _AsyncProxy:
    """Expose a sync SDK handle with awaitable method calls."""

    def __init__(self, sync_obj: Any) -> None:
        self._sync_obj = sync_obj

    def __repr__(self) -> str:
        return f"_AsyncProxy({self._sync_obj!r})"

    def __getattr__(self, name: str) -> Any:
        attr = getattr(self._sync_obj, name)
        if not callable(attr):
            return _wrap_async(attr)

        async def call(*args: Any, **kwargs: Any) -> Any:
            result = await asyncio.to_thread(attr, *args, **kwargs)
            if result is self._sync_obj:
                return self
            return _wrap_async(result)

        call.__name__ = getattr(attr, "__name__", name)
        return call

    async def __aenter__(self) -> "_AsyncProxy":
        enter = getattr(self._sync_obj, "__enter__", None)
        if enter is not None:
            await asyncio.to_thread(enter)
        return self

    async def __aexit__(self, exc_type: Any, exc: Any, tb: Any) -> Any:
        exit_fn = getattr(self._sync_obj, "__exit__", None)
        if exit_fn is None:
            return None
        return await asyncio.to_thread(exit_fn, exc_type, exc, tb)


def _wrap_async(value: Any) -> Any:
    from .api.commits import CommitTransaction
    from .api.repos import RepoHandle

    if isinstance(value, (RepoHandle, CommitTransaction)):
        return _AsyncProxy(value)
    return value


class AsyncSandman:
    """Async client facade with the same constructor/config resolution as Sandman."""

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
        if http_transport is not None:
            raise ConfigurationError(
                "custom http_transport is not supported by the stdlib async transport yet"
            )
        self._sync = Sandman(
            addr,
            profile=profile,
            config_file=config_file,
            auth=auth,
            tls=tls,
            timeouts=timeouts,
            retries=retries,
            headers=headers,
        )
        self._config = self._sync.config
        self._closed = False
        self.repos = _AsyncProxy(self._sync.repos)
        self.commits = _AsyncProxy(self._sync.commits)
        self.events = _AsyncProxy(self._sync.events)
        self.jobs = _AsyncProxy(self._sync.jobs)
        self.pipelines = _AsyncProxy(self._sync.pipelines)
        self.backfills = _AsyncProxy(self._sync.backfills)
        self.promotions = _AsyncProxy(self._sync.promotions)
        self.quality = _AsyncProxy(self._sync.quality)
        self.system = _AsyncProxy(self._sync.system)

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

    async def server_version(self, *, timeout: float | None = None) -> str:
        version = await self.system.version(timeout=timeout)
        return version.version

    def __repr__(self) -> str:
        return f"AsyncSandman(addr={self.addr!r}, profile={self.profile!r})"

    __str__ = __repr__

    async def __aenter__(self) -> "AsyncSandman":
        return self

    async def __aexit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        await self.aclose()

    def close(self) -> None:
        self._sync.close()
        self._closed = True

    async def aclose(self) -> None:
        await asyncio.to_thread(self._sync.close)
        self._closed = True
