"""HTTP Basic Auth configuration, password-file loading, and redaction keys."""

from __future__ import annotations

import base64
import os
from pathlib import Path
from typing import Any

from .errors import ConfigurationError


class BasicAuth:
    """HTTP Basic Auth credentials.

    Supply either a literal ``password`` or a ``password_file``; supplying
    both, or neither, is a :class:`ConfigurationError`. Password files are
    read by the client when it is constructed (not in this constructor),
    with trailing CR/LF trimmed and all other whitespace preserved.
    """

    __slots__ = ("user", "password", "password_file")

    def __init__(
        self,
        user: str,
        password: str | None = None,
        password_file: str | os.PathLike[str] | None = None,
    ) -> None:
        if not isinstance(user, str) or user == "":
            raise ConfigurationError("HTTP Basic Auth requires a non-empty user")
        if password is not None and not isinstance(password, str):
            raise ConfigurationError("HTTP Basic Auth password must be a string")
        if password_file is not None:
            try:
                password_file = os.fspath(password_file)
            except TypeError as exc:
                raise ConfigurationError(
                    "HTTP Basic Auth password_file must be a path"
                ) from exc
            if not isinstance(password_file, str) or password_file == "":
                raise ConfigurationError(
                    "HTTP Basic Auth password_file must be a non-empty path"
                )
        if password is not None and password_file is not None:
            raise ConfigurationError(
                "set only one of password and password_file for HTTP Basic Auth"
            )
        if password is None and password_file is None:
            raise ConfigurationError(
                "HTTP Basic Auth requires a password or password_file"
            )
        if password is not None and password == "":
            raise ConfigurationError("HTTP Basic Auth password must not be empty")
        self.user = user
        self.password = password
        self.password_file = password_file

    def resolve_password(self) -> str:
        """Read and return the password. A password file is read here."""

        if self.password is not None:
            return self.password
        assert self.password_file is not None
        path = Path(self.password_file).expanduser()
        try:
            raw = path.read_bytes()
        except OSError as exc:
            reason = exc.strerror or str(exc)
            raise ConfigurationError(
                f"cannot read password file {str(path)!r}: {reason}"
            ) from exc
        try:
            text = raw.decode("utf-8")
        except UnicodeDecodeError as exc:
            raise ConfigurationError(
                f"password file {str(path)!r} is not valid UTF-8"
            ) from exc
        # Match the daemon: trailing CR/LF trimmed, all other whitespace kept.
        return text.rstrip("\r\n")

    def __repr__(self) -> str:
        if self.password_file is not None:
            return f"BasicAuth(user={self.user!r}, password_file={self.password_file!r})"
        return f"BasicAuth(user={self.user!r}, password='***')"

    __str__ = __repr__


def basic_authorization(user: str, password: str) -> str:
    token = base64.b64encode(f"{user}:{password}".encode("utf-8")).decode("ascii")
    return f"Basic {token}"


def auth_secret_values(user: str, password: str, header: str | None = None) -> tuple[str, ...]:
    """Secret values that must never appear in user-visible error text."""

    values: list[str] = []
    if password:
        values.append(password)
    paired = f"{user}:{password}"
    if paired and paired != password:
        values.append(paired)
    token = (
        header[len("Basic ") :]
        if header and header.startswith("Basic ")
        else base64.b64encode(f"{user}:{password}".encode("utf-8")).decode("ascii")
    )
    if token:
        values.append(token)
    if header:
        values.append(header)
    # Deduplicate while preserving deterministic order.
    seen: set[str] = set()
    out: list[str] = []
    for value in values:
        if value and value not in seen:
            seen.add(value)
            out.append(value)
    return tuple(out)
