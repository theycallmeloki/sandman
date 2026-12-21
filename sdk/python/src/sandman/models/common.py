"""Shared model primitives, timestamp codecs, schema versions, and enums."""

from __future__ import annotations

from datetime import datetime, timezone
import re
from typing import Any, Iterable, Mapping

from ..errors import ProtocolError, UnsupportedSchemaVersionError

ERROR_ENVELOPE_SCHEMA_VERSION = 1
HEALTH_SCHEMA_VERSION = 1
ARTIFACT_SCHEMA_VERSION = 1
REPRODUCE_SCHEMA_VERSION = 1
MANIFEST_SCHEMA_VERSION = 1
REPLAY_SCHEMA_VERSION = 1
BACKFILL_RECORD_SCHEMA_VERSION = 2
BACKFILL_PLAN_SCHEMA_VERSION = 2
PROMOTION_SCHEMA_VERSION = 1
QUALITY_REPORT_SCHEMA_VERSION = 1
EVENT_SCHEMA_VERSION = 1

SUPPORTED_SCHEMA_VERSIONS: dict[str, tuple[int, ...]] = {
    "error_envelope": (1,),
    "health": (1,),
    "artifact_manifest": (1,),
    "manifest": (1,),
    "reproduce": (1,),
    "replay": (1,),
    "backfill_record": (1, 2),
    "backfill_plan": (2,),
    "quality_report": (1,),
    "promotion": (1,),
    "event_envelope": (1,),
    "event_page": (1,),
    "event_subscription": (1,),
    "event_delivery": (1,),
    "event_log": (1,),
    "event_types": (1,),
}

MAX_SUPPORTED_SCHEMA_VERSIONS: dict[str, int] = {
    name: max(versions) for name, versions in SUPPORTED_SCHEMA_VERSIONS.items()
}


class JobState:
    """Open-ended job state constants (unknown server states decode as str)."""

    QUEUED = "queued"
    RUNNING = "running"
    SUCCESS = "success"
    FAILURE = "failure"
    KILLED = "killed"
    SKIPPED = "skipped"
    CRASHED = "crashed"

    TERMINAL = frozenset({SUCCESS, FAILURE, KILLED, SKIPPED, CRASHED})
    ALL = frozenset(
        {QUEUED, RUNNING, SUCCESS, FAILURE, KILLED, SKIPPED, CRASHED}
    )


class PipelineState:
    """Open-ended pipeline state constants."""

    RUNNING = "running"
    STOPPED = "stopped"
    FAILURE = "failure"
    CRASHED = "crashed"
    STANDBY = "standby"
    PAUSED = "paused"


_TS_RE = re.compile(
    r"^(\d{4}-\d{2}-\d{2})[Tt ](\d{2}:\d{2}:\d{2})(?:\.(\d+))?([Zz]|[+-]\d{2}:?\d{2})?$"
)


def decode_timestamp(value: Any) -> datetime | None:
    """Decode an RFC 3339 / Go RFC3339Nano timestamp to an aware UTC datetime."""

    if value is None or value == "":
        return None
    if isinstance(value, datetime):
        if value.tzinfo is None:
            return value.replace(tzinfo=timezone.utc)
        return value.astimezone(timezone.utc)
    if not isinstance(value, str):
        raise ProtocolError(f"invalid timestamp value: {type(value).__name__}")
    text = value.strip()
    match = _TS_RE.match(text)
    if not match:
        raise ProtocolError(f"invalid RFC 3339 timestamp {text!r}")
    date_part, time_part, fraction, zone = match.groups()
    micro = 0
    if fraction:
        micro = int((fraction + "000000")[:6])
    if zone in (None, "Z", "z"):
        tz = timezone.utc
    else:
        sign = 1 if zone[0] == "+" else -1
        digits = zone[1:].replace(":", "")
        hours = int(digits[:2])
        minutes = int(digits[2:4])
        from datetime import timedelta

        tz = timezone(sign * timedelta(hours=hours, minutes=minutes))
    try:
        parsed = datetime.fromisoformat(f"{date_part}T{time_part}").replace(
            microsecond=micro, tzinfo=tz
        )
    except ValueError as exc:
        raise ProtocolError(f"invalid RFC 3339 timestamp {text!r}") from exc
    return parsed.astimezone(timezone.utc)


def encode_timestamp(value: datetime | None) -> str | None:
    """Encode an aware datetime as RFC 3339 UTC with trimmed fractional digits."""

    if value is None:
        return None
    if not isinstance(value, datetime):
        raise ProtocolError(f"expected datetime, got {type(value).__name__}")
    if value.tzinfo is None:
        value = value.replace(tzinfo=timezone.utc)
    value = value.astimezone(timezone.utc)
    base = value.strftime("%Y-%m-%dT%H:%M:%S")
    if value.microsecond:
        frac = f"{value.microsecond:06d}".rstrip("0")
        return f"{base}.{frac}Z"
    return f"{base}Z"


def check_schema_version(
    document: Mapping[str, Any],
    document_name: str,
    *,
    default: int | None = None,
    supported: Iterable[int] | None = None,
) -> int:
    """Validate a response document's ``schemaVersion``.

    Unknown additive fields are ignored elsewhere; a newer version is a
    breaking signal and raises :class:`UnsupportedSchemaVersionError`.
    """

    versions = tuple(
        supported
        if supported is not None
        else SUPPORTED_SCHEMA_VERSIONS.get(document_name, ())
    )
    raw = document.get("schemaVersion")
    if raw is None:
        if default is None:
            raise ProtocolError(f"{document_name} document is missing schemaVersion")
        version = default
    elif isinstance(raw, bool) or not isinstance(raw, int):
        raise ProtocolError(f"{document_name} schemaVersion must be an integer")
    else:
        version = raw
    if versions and version not in versions and version > max(versions):
        raise UnsupportedSchemaVersionError(
            document=document_name, version=version, supported=versions
        )
    if versions and version not in versions and version < min(versions):
        raise ProtocolError(
            f"unsupported {document_name} schemaVersion {version} (supported: {list(versions)})"
        )
    return version


def expect_mapping(document: Any, name: str) -> Mapping[str, Any]:
    if not isinstance(document, Mapping):
        raise ProtocolError(f"{name} response must be a JSON object")
    return document


def decode_object_list(value: Any, name: str) -> tuple[Mapping[str, Any], ...]:
    """Decode a JSON array of objects, normalizing absent/null to empty."""

    if value is None:
        return ()
    if not isinstance(value, (list, tuple)):
        raise ProtocolError(f"{name} must be a JSON array")
    out: list[Mapping[str, Any]] = []
    for item in value:
        if not isinstance(item, Mapping):
            raise ProtocolError(f"{name} entries must be JSON objects")
        out.append(item)
    return tuple(out)


def decode_str_tuple(value: Any) -> tuple[str, ...]:
    if value is None:
        return ()
    if isinstance(value, (list, tuple)):
        return tuple(str(item) for item in value)
    raise ProtocolError(f"expected a list of strings, got {type(value).__name__}")


def decode_optional_str(value: Any) -> str | None:
    if value is None:
        return None
    if isinstance(value, str):
        return value
    return str(value)


def decode_optional_int(value: Any) -> int | None:
    if value is None:
        return None
    return decode_int(value, 0)


def decode_bool(value: Any, default: bool = False) -> bool:
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    raise ProtocolError(f"expected boolean, got {type(value).__name__}")


def decode_int(value: Any, default: int = 0) -> int:
    if value is None:
        return default
    if isinstance(value, bool):
        raise ProtocolError("expected integer, got boolean")
    if isinstance(value, int):
        return value
    if isinstance(value, float) and value.is_integer():
        return int(value)
    raise ProtocolError(f"expected integer, got {type(value).__name__}")


def decode_float(value: Any, default: float = 0.0) -> float:
    if value is None:
        return default
    if isinstance(value, bool):
        raise ProtocolError("expected number, got boolean")
    if isinstance(value, (int, float)):
        return float(value)
    raise ProtocolError(f"expected number, got {type(value).__name__}")


def validate_file_path(path: str) -> str:
    """Validate a strict relative commit file path client-side."""

    from ..errors import InvalidArgumentError

    if not isinstance(path, str):
        raise InvalidArgumentError("file path must be a string")
    if path == "":
        raise InvalidArgumentError("file path must not be empty")
    if "\x00" in path:
        raise InvalidArgumentError("file path must not contain NUL")
    if "\\" in path:
        raise InvalidArgumentError("file path must use '/' separators, not backslashes")
    if path.startswith("/") or path.endswith("/"):
        raise InvalidArgumentError("file path must be relative without a leading or trailing slash")
    segments = path.split("/")
    for segment in segments:
        if segment == "":
            raise InvalidArgumentError("file path must not contain empty segments")
        if segment in (".", ".."):
            raise InvalidArgumentError("file path must not contain '.' or '..' segments")
    return path


def encode_file_path(path: str) -> str:
    from urllib.parse import quote

    validate_file_path(path)
    return "/".join(quote(segment, safe="") for segment in path.split("/"))


def encode_path_segment(value: str, *, label: str = "id") -> str:
    from urllib.parse import quote

    from ..errors import InvalidArgumentError

    if not isinstance(value, str) or value == "":
        raise InvalidArgumentError(f"{label} must be a non-empty string")
    return quote(value, safe="")
