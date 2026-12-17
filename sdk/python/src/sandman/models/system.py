"""System identity response models."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any

from .common import expect_mapping


@dataclass(frozen=True)
class VersionInfo:
    """GET /api/v1/version response."""

    version: str

    @classmethod
    def _from_json(cls, document: Any) -> "VersionInfo":
        doc = expect_mapping(document, "version")
        return cls(version=str(doc.get("version", "")))

    def to_json(self) -> dict[str, Any]:
        return {"version": self.version}
