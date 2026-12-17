"""System identity/read-only namespace."""

from __future__ import annotations

from typing import Any

from ..models.system import VersionInfo


class SystemAPI:
    """client.system namespace (version/connectivity helpers)."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def version(self, *, timeout: float | None = None) -> VersionInfo:
        doc = self._client._json(
            "GET",
            "/api/v1/version",
            timeout=timeout,
            endpoint="version.get",
        )
        return VersionInfo._from_json(doc)

    def metrics(self, *, timeout: float | None = None) -> str:
        raw = self._client._bytes(
            "GET",
            "/api/v1/metrics",
            timeout=timeout,
            max_bytes=None,
            endpoint="metrics.get",
        )
        return raw.decode("utf-8", errors="replace")

    def dag(self, *, timeout: float | None = None) -> Any:
        return self._client._json(
            "GET",
            "/api/v1/dag",
            timeout=timeout,
            endpoint="dag.get",
        )
