"""Typed exception hierarchy and HTTP error-envelope mapping for the SDK.

Every exception derives from :class:`SandmanError`, carries the stable error
envelope vocabulary documented in ``docs/reference/json-contracts.md``, and supports
``to_error_envelope()`` so SDK and CLI failures share one machine-readable
shape.
"""

from __future__ import annotations

from datetime import timezone
from email.utils import parsedate_to_datetime
from http import HTTPStatus
import re
from typing import Any, Iterable, Mapping

ERROR_ENVELOPE_SCHEMA_VERSION = 1

_SECRET_ASSIGNMENT_RE = re.compile(
    r"(?i)\b(password|passwd|pwd|token|secret|api[_-]?key)(\s*[=:]\s*)([^\s,;'\"]+)"
)
_BASIC_AUTH_RE = re.compile(r"(?i)\b(Basic)\s+([A-Za-z0-9+/=]{4,})")
_REDACTED = "[REDACTED]"


def _redact_structure(value: Any, secrets: Iterable[str]) -> Any:
    if isinstance(value, str):
        return redact_text(value, secrets)
    if isinstance(value, dict):
        return {key: _redact_structure(item, secrets) for key, item in value.items()}
    if isinstance(value, list):
        return [_redact_structure(item, secrets) for item in value]
    if isinstance(value, tuple):
        return tuple(_redact_structure(item, secrets) for item in value)
    return value


def redact_text(text: str, secrets: Iterable[str] = ()) -> str:
    """Redact configured secrets and common credential assignment shapes."""

    if text is None:
        return ""
    if not isinstance(text, str):
        text = str(text)
    values = sorted({s for s in secrets if s}, key=len, reverse=True)
    for secret in values:
        text = text.replace(secret, _REDACTED)
    text = _SECRET_ASSIGNMENT_RE.sub(lambda m: f"{m.group(1)}{m.group(2)}{_REDACTED}", text)
    text = _BASIC_AUTH_RE.sub(lambda m: f"{m.group(1)} {_REDACTED}", text)
    return text


class SandmanError(Exception):
    """Base class for every SDK error."""

    default_code = "operation_failed"
    default_exit_code = 1

    def __init__(
        self,
        message: str = "",
        *,
        code: str | None = None,
        exit_code: int | None = None,
        status: int | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        self.message: str = "" if message is None else str(message)
        self.code: str = code if code is not None else self.default_code
        self.exit_code: int = exit_code if exit_code is not None else self.default_exit_code
        self.status: int | None = status
        self.details: dict[str, Any] | None = dict(details) if details is not None else None
        super().__init__(self.message)

    def __str__(self) -> str:
        return self.message

    def __repr__(self) -> str:
        status = f", status={self.status!r}" if self.status is not None else ""
        return f"{type(self).__name__}({self.message!r}{status})"

    def to_error_envelope(self) -> dict[str, Any]:
        """Return the schema-version-1 JSON error envelope for this error."""

        error: dict[str, Any] = {
            "code": self.code,
            "message": self.message,
            "exitCode": int(self.exit_code),
        }
        if self.status is not None:
            error["status"] = int(self.status)
        return {"schemaVersion": ERROR_ENVELOPE_SCHEMA_VERSION, "error": error}


class UsageError(SandmanError):
    default_code = "usage_error"
    default_exit_code = 2


class InvalidArgumentError(UsageError):
    """A method argument has an invalid value."""


class CommitStateError(UsageError):
    """A local commit-handle lifecycle transition is invalid."""


class ConfigurationError(UsageError):
    """Invalid configuration, profile, auth, or transport setup."""


class InsecureTransportError(ConfigurationError):
    """Credentials would be sent over plaintext HTTP to a remote host."""


class MissingOptionalDependencyError(ConfigurationError):
    """An optional pandas/pyarrow helper was used without its extra."""


class ValidationError(SandmanError):
    default_code = "validation_failed"
    default_exit_code = 1


class AuthenticationError(SandmanError):
    default_code = "unauthorized"
    default_exit_code = 1

    def __init__(
        self,
        message: str = "",
        *,
        status: int | None = None,
        www_authenticate: str | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        merged = dict(details) if details else {}
        if www_authenticate is not None:
            merged.setdefault("wwwAuthenticate", www_authenticate)
        super().__init__(
            message,
            status=status,
            details=merged or None,
        )
        self.www_authenticate = www_authenticate


class NotFoundError(SandmanError):
    default_code = "not_found"
    default_exit_code = 1


class UnsupportedFeatureError(SandmanError):
    """An endpoint, schema feature, or reserved option is not supported.

    Absent routes retain the uniform ``not_found`` code with status 404;
    server-side rejections map to ``api_error``; locally refused unsupported
    options map to ``usage_error`` with exit code 2.
    """

    def __init__(
        self,
        message: str | None = None,
        *,
        feature: str | None = None,
        endpoint: str | None = None,
        server_version: str | None = None,
        reason: str | None = None,
        status: int | None = None,
        code: str | None = None,
        exit_code: int | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        if code is None:
            if status == 404:
                code = "not_found"
            elif status is not None:
                code = "api_error"
            else:
                code = "usage_error"
        if exit_code is None:
            exit_code = 2 if code == "usage_error" else 1
        if message is None:
            what = f"feature {feature!r}" if feature else "requested feature"
            where = f" at {endpoint}" if endpoint else ""
            message = f"{what} is not supported by this daemon{where}"
        merged = dict(details) if details else {}
        if feature is not None:
            merged.setdefault("feature", feature)
        if endpoint is not None:
            merged.setdefault("endpoint", endpoint)
        if server_version is not None:
            merged.setdefault("serverVersion", server_version)
        if reason is not None:
            merged.setdefault("reason", reason)
        super().__init__(
            message,
            code=code,
            exit_code=exit_code,
            status=status,
            details=merged or None,
        )
        self.feature = feature
        self.endpoint = endpoint
        self.server_version = server_version
        self.reason = reason


class APIError(SandmanError):
    default_code = "api_error"
    default_exit_code = 1


class BadRequestError(APIError):
    """HTTP 400 or 422 request rejection."""


class ConflictError(APIError):
    """HTTP 409 conflict, including stale branch heads and idempotency clashes."""

    def __init__(
        self,
        message: str = "",
        *,
        status: int | None = 409,
        repo: str | None = None,
        branch: str | None = None,
        expected_head: str | None = None,
        actual_head: str | None = None,
        idempotency_key: str | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        merged = dict(details) if details else {}
        for key, value in (
            ("repo", repo),
            ("branch", branch),
            ("expectedHead", expected_head),
            ("actualHead", actual_head),
            ("idempotencyKey", idempotency_key),
        ):
            if value is not None:
                merged.setdefault(key, value)
        super().__init__(message, status=status, details=merged or None)
        self.repo = repo
        self.branch = branch
        self.expected_head = expected_head
        self.actual_head = actual_head
        self.idempotency_key = idempotency_key


class CommitConflictError(ConflictError):
    """A structured 409 rebase/recover conflict with unresolved paths."""

    def __init__(
        self,
        message: str = "",
        *,
        status: int | None = 409,
        repo: str | None = None,
        branch: str | None = None,
        commit_id: str | None = None,
        parent_id: str | None = None,
        target_head: str | None = None,
        conflicts: Any = None,
        unresolved: Any = None,
        resolution: str | None = None,
        diff: Any = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        merged = dict(details) if details else {}
        for key, value in (
            ("commitId", commit_id),
            ("parentId", parent_id),
            ("targetHead", target_head),
            ("conflicts", conflicts),
            ("unresolved", unresolved),
            ("resolution", resolution),
            ("diff", diff),
        ):
            if value is not None:
                merged.setdefault(key, value)
        super().__init__(
            message,
            status=status,
            repo=repo,
            branch=branch,
            details=merged or None,
        )
        self.commit_id = commit_id
        self.parent_id = parent_id
        self.target_head = target_head
        self.conflicts = conflicts
        self.unresolved = unresolved
        self.resolution = resolution
        self.diff = diff


class RateLimitError(APIError):
    """HTTP 429 after retries are exhausted."""

    def __init__(
        self,
        message: str = "",
        *,
        status: int | None = 429,
        retry_after: float | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        merged = dict(details) if details else {}
        if retry_after is not None:
            merged.setdefault("retryAfter", retry_after)
        super().__init__(message, status=status, details=merged or None)
        self.retry_after = retry_after


class ServerError(APIError):
    """HTTP 5xx after retries are exhausted."""


class DaemonUnreachableError(SandmanError):
    default_code = "daemon_unreachable"
    default_exit_code = 1


class TransportTimeoutError(DaemonUnreachableError):
    """An HTTP connect/read/write timeout expired."""


class OperationFailedError(SandmanError):
    default_code = "operation_failed"
    default_exit_code = 1

    def __init__(
        self,
        message: str = "",
        *,
        status: int | None = None,
        details: Mapping[str, Any] | None = None,
        result: Any = None,
    ) -> None:
        super().__init__(message, status=status, details=details)
        self.result = result


class IntegrityError(OperationFailedError):
    """A digest or size verification failed."""

    def __init__(
        self,
        message: str = "",
        *,
        expected_digest: str | None = None,
        actual_digest: str | None = None,
        expected_size: int | None = None,
        actual_size: int | None = None,
        status: int | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        merged = dict(details) if details else {}
        for key, value in (
            ("expectedDigest", expected_digest),
            ("actualDigest", actual_digest),
            ("expectedSize", expected_size),
            ("actualSize", actual_size),
        ):
            if value is not None:
                merged.setdefault(key, value)
        super().__init__(message, status=status, details=merged or None)
        self.expected_digest = expected_digest
        self.actual_digest = actual_digest
        self.expected_size = expected_size
        self.actual_size = actual_size


class QualityGateError(OperationFailedError):
    """A quality gate refused an operation."""

    def __init__(
        self,
        message: str = "",
        *,
        report: Any = None,
        status: int | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        super().__init__(message, status=status, details=details)
        self.report = report


class OperationTimeoutError(OperationFailedError):
    """A server-reported wait/flush/operation deadline elapsed."""

    def __init__(
        self,
        message: str = "",
        *,
        status: int | None = None,
        details: Mapping[str, Any] | None = None,
        jobs: Any = None,
        result: Any = None,
    ) -> None:
        super().__init__(message, status=status, details=details, result=result)
        self.jobs = jobs


class ProtocolError(OperationFailedError):
    """Malformed response, unexpected redirect, or invalid wire shape."""


class UnsupportedSchemaVersionError(ProtocolError):
    """A versioned document's schemaVersion is newer than the SDK supports."""

    def __init__(
        self,
        message: str = "",
        *,
        document: str | None = None,
        version: int | None = None,
        supported: Iterable[int] = (),
        status: int | None = None,
        details: Mapping[str, Any] | None = None,
    ) -> None:
        merged = dict(details) if details else {}
        if document is not None:
            merged.setdefault("document", document)
        if version is not None:
            merged.setdefault("schemaVersion", version)
        sup = tuple(supported)
        if sup:
            merged.setdefault("supportedVersions", list(sup))
        if not message:
            label = document or "document"
            message = f"unsupported {label} schemaVersion {version!r} (supported: {list(sup)})"
        super().__init__(message, status=status, details=merged or None)
        self.document = document
        self.version = version
        self.supported = sup


class CriticalError(SandmanError):
    default_code = "critical"
    default_exit_code = 2


def _header_get(headers: Mapping[str, str] | Any | None, name: str) -> str | None:
    if headers is None:
        return None
    if hasattr(headers, "get"):
        value = headers.get(name)
        if value is not None:
            return str(value)
        # A plain dict might use different casing.
        if hasattr(headers, "items"):
            target = name.lower()
            for key, val in headers.items():
                if str(key).lower() == target:
                    return str(val)
    return None


def parse_retry_after(value: str | None) -> float | None:
    if value is None:
        return None
    text = value.strip()
    if not text:
        return None
    try:
        seconds = float(text)
    except ValueError:
        try:
            when = parsedate_to_datetime(text)
        except (TypeError, ValueError, IndexError):
            return None
        if when is None:
            return None
        if when.tzinfo is None:
            when = when.replace(tzinfo=timezone.utc)
        from datetime import datetime

        delta = (when - datetime.now(timezone.utc)).total_seconds()
        return max(0.0, delta)
    return max(0.0, seconds)


def _decode_error_body(body: bytes | str | None) -> tuple[str | None, dict[str, Any]]:
    if body is None:
        return None, {}
    if isinstance(body, bytes):
        try:
            text = body.decode("utf-8")
        except UnicodeDecodeError:
            return None, {}
    else:
        text = body
    stripped = text.strip()
    if not stripped:
        return None, {}
    try:
        import json

        parsed = json.loads(stripped)
    except (ValueError, TypeError):
        return stripped, {}
    if isinstance(parsed, dict):
        message = parsed.get("error")
        if message is None:
            message = parsed.get("message")
        if isinstance(message, str) and message.strip():
            return message, parsed
        return stripped, parsed
    if isinstance(parsed, str) and parsed.strip():
        return parsed, {}
    return stripped, {}


def error_from_http(
    status: int,
    body: bytes | str | None,
    *,
    headers: Mapping[str, str] | Any | None = None,
    endpoint: str | None = None,
    secrets: Iterable[str] = (),
) -> SandmanError:
    """Map a non-2xx HTTP response to the typed SDK exception hierarchy."""

    server_message, payload = _decode_error_body(body)
    if secrets:
        payload = _redact_structure(payload, secrets)
    if server_message is None or not server_message.strip():
        try:
            server_message = HTTPStatus(status).phrase
        except ValueError:
            server_message = f"HTTP {status}"
    message = redact_text(server_message.strip(), secrets)
    if status in (301, 302, 303, 307, 308) or 300 <= status < 400:
        return ProtocolError(
            f"unexpected redirect (HTTP {status}) at {endpoint or 'request'}",
            status=status,
        )
    if status in (401, 403):
        return AuthenticationError(
            message,
            status=status,
            www_authenticate=_header_get(headers, "WWW-Authenticate"),
        )
    if status == 404:
        normalized = message.strip().lower()
        if normalized == "no such endpoint":
            return UnsupportedFeatureError(
                message,
                feature=None,
                endpoint=endpoint,
                status=404,
                code="not_found",
                exit_code=1,
            )
        return NotFoundError(message, status=404)
    if status in (400, 422):
        return BadRequestError(message, status=status, details=payload or None)
    if status == 409:
        code = payload.get("code") if isinstance(payload, dict) else None
        if code == "rebase_conflict":
            return CommitConflictError(
                message,
                status=409,
                repo=payload.get("repo"),
                branch=payload.get("branch"),
                commit_id=payload.get("commitId"),
                parent_id=payload.get("parentId"),
                target_head=payload.get("targetHead"),
                conflicts=payload.get("conflicts"),
                unresolved=payload.get("unresolved"),
                resolution=payload.get("resolution"),
                diff=payload.get("diff"),
                details=payload or None,
            )
        return ConflictError(
            message,
            status=409,
            repo=payload.get("repo") if isinstance(payload, dict) else None,
            branch=payload.get("branch") if isinstance(payload, dict) else None,
            expected_head=(
                payload.get("expected")
                if isinstance(payload, dict)
                else None
            )
            or (payload.get("expectedHead") if isinstance(payload, dict) else None),
            actual_head=(
                payload.get("actual")
                if isinstance(payload, dict)
                else None
            )
            or (payload.get("actualHead") if isinstance(payload, dict) else None),
            idempotency_key=(
                payload.get("idempotencyKey") if isinstance(payload, dict) else None
            ),
            details=payload or None,
        )
    if status == 410:
        code = "cursor_expired"
        if isinstance(payload, dict) and isinstance(payload.get("code"), str):
            code = payload["code"]
        return APIError(
            message,
            code=code,
            status=410,
            details=payload or None,
        )
    if status == 429:
        return RateLimitError(
            message,
            status=429,
            retry_after=parse_retry_after(_header_get(headers, "Retry-After")),
            details=payload or None,
        )
    if 500 <= status < 600:
        return ServerError(message, status=status, details=payload or None)
    return APIError(message, status=status, details=payload or None)
