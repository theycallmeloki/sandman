"""Async facade foundation.

This bead implements the shared configuration/auth/profile resolution and
lifecycle surface for :class:`AsyncSandman`; the async resource namespaces and
streaming operations are delivered by the follow-up async SDK bead while
reusing the same resolved configuration, models, and error hierarchy.
"""

from __future__ import annotations

import os
from typing import Any, Mapping

from ._version import __version__
from .auth import BasicAuth
from .config import Config, RetryPolicy, TLSConfig, Timeouts, resolve_config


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
            from .errors import ConfigurationError

            raise ConfigurationError(
                "custom http_transport is not supported by the stdlib async transport yet"
            )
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
        self._closed = False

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

    def __repr__(self) -> str:
        return f"AsyncSandman(addr={self.addr!r}, profile={self.profile!r})"

    __str__ = __repr__

    async def __aenter__(self) -> "AsyncSandman":
        return self

    async def __aexit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        await self.aclose()

    async def aclose(self) -> None:
        self._closed = True
