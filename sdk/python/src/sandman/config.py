"""Configuration, TLS, timeouts, retry policy, profiles, and env precedence."""

from __future__ import annotations

from dataclasses import dataclass, field
import ipaddress
from pathlib import Path
import re
from types import MappingProxyType
from typing import Any, Mapping, MutableMapping
from urllib.parse import urlsplit
import warnings

from ._version import __version__
from .auth import BasicAuth, auth_secret_values, basic_authorization
from .errors import ConfigurationError, InsecureTransportError

try:  # Python 3.11+
    import tomllib  # type: ignore[import-not-found]
except ImportError:  # pragma: no cover - Python 3.10 fallback
    try:
        import tomli as tomllib  # type: ignore[no-redef,import-not-found]
    except ImportError:  # pragma: no cover
        tomllib = None  # type: ignore[assignment]

DEFAULT_ADDR = "http://127.0.0.1:4242"
DEFAULT_PROFILE = "default"
DEFAULT_CONFIG_RELATIVE = Path("sandman") / "config.toml"

_AUTH_ENV_KEYS = (
    "SANDMAN_AUTH_USER",
    "SANDMAN_AUTH_PASSWORD",
    "SANDMAN_AUTH_PASSWORD_FILE",
)
_PROFILE_KEYS = frozenset(
    {
        "addr",
        "auth_user",
        "auth_password",
        "auth_password_file",
        "ca_file",
        "client_cert",
        "client_key",
        "verify_tls",
        "connect_timeout",
        "read_timeout",
        "write_timeout",
        "pool_timeout",
        "max_attempts",
        "default_headers",
        "allow_insecure_http",
    }
)
_TOP_LEVEL_KEYS = frozenset({"default_profile", "profiles"})
_TOKEN_RE = re.compile(r"^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$")


class SecurityWarning(UserWarning):
    """Emitted when an explicitly insecure TLS configuration is constructed."""


def _validate_positive_timeout(value: Any, name: str, *, allow_none: bool = True) -> None:
    if value is None:
        if allow_none:
            return
        raise ConfigurationError(f"{name} must be a positive number")
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise ConfigurationError(f"{name} must be a positive number or None")
    number = float(value)
    if number != number or number in (float("inf"), float("-inf")) or number <= 0:
        raise ConfigurationError(f"{name} must be a positive finite number")


@dataclass(frozen=True)
class TLSConfig:
    """TLS verification and client-certificate settings."""

    verify: bool = True
    ca_file: str | None = None
    client_cert: str | None = None
    client_key: str | None = None
    allow_insecure_http: bool = False

    def __post_init__(self) -> None:
        if not isinstance(self.verify, bool):
            raise ConfigurationError("TLS verify must be a boolean")
        if not isinstance(self.allow_insecure_http, bool):
            raise ConfigurationError("allow_insecure_http must be a boolean")
        for attr in ("ca_file", "client_cert", "client_key"):
            value = getattr(self, attr)
            if value is not None and not isinstance(value, (str, Path)):
                raise ConfigurationError(f"TLS {attr} must be a path or None")
        if self.ca_file is not None:
            resolved = _resolve_constructor_path(self.ca_file, "ca_file")
            object.__setattr__(self, "ca_file", resolved)
        if self.client_cert is not None:
            resolved = _resolve_constructor_path(self.client_cert, "client_cert")
            object.__setattr__(self, "client_cert", resolved)
        if self.client_key is not None:
            resolved = _resolve_constructor_path(self.client_key, "client_key")
            object.__setattr__(self, "client_key", resolved)
        if (self.client_cert is None) != (self.client_key is None):
            raise ConfigurationError(
                "TLS client_cert and client_key must be configured together"
            )
        if not self.verify:
            warnings.warn(
                "TLS certificate verification is disabled",
                SecurityWarning,
                stacklevel=2,
            )

    def __repr__(self) -> str:
        return (
            "TLSConfig("
            f"verify={self.verify!r}, ca_file={self.ca_file!r}, "
            f"client_cert={self.client_cert!r}, client_key={self.client_key!r}, "
            f"allow_insecure_http={self.allow_insecure_http!r})"
        )


def _resolve_constructor_path(value: str | Path, label: str) -> str:
    path = Path(value).expanduser()
    if not path.is_absolute():
        path = Path.cwd() / path
    try:
        path = path.resolve()
    except OSError:  # pragma: no cover
        path = path.absolute()
    if not path.is_file():
        raise ConfigurationError(f"TLS {label} file not found: {str(path)!r}")
    return str(path)


@dataclass(frozen=True)
class Timeouts:
    """Per-phase HTTP timeouts in seconds; None disables a phase."""

    connect: float | None = 5.0
    read: float | None = 60.0
    write: float | None = 60.0
    pool: float | None = 5.0

    def __post_init__(self) -> None:
        for name in ("connect", "read", "write", "pool"):
            _validate_positive_timeout(getattr(self, name), f"timeout {name}")


@dataclass(frozen=True)
class RetryPolicy:
    """Bound retry policy for replay-safe requests."""

    max_attempts: int = 3
    base_delay: float = 0.2
    max_delay: float = 5.0
    jitter: bool = True
    retry_statuses: tuple[int, ...] = (429, 502, 503, 504)
    respect_retry_after: bool = True

    def __post_init__(self) -> None:
        if isinstance(self.max_attempts, bool) or not isinstance(self.max_attempts, int):
            raise ConfigurationError("max_attempts must be an integer")
        if self.max_attempts < 1:
            raise ConfigurationError("max_attempts must be at least 1")
        for name in ("base_delay", "max_delay"):
            value = getattr(self, name)
            if isinstance(value, bool) or not isinstance(value, (int, float)):
                raise ConfigurationError(f"{name} must be a number")
            number = float(value)
            if number != number or number in (float("inf"), float("-inf")) or number < 0:
                raise ConfigurationError(f"{name} must be a finite non-negative number")
        if not isinstance(self.jitter, bool):
            raise ConfigurationError("jitter must be a boolean")
        if not isinstance(self.respect_retry_after, bool):
            raise ConfigurationError("respect_retry_after must be a boolean")
        statuses = tuple(self.retry_statuses)
        for status in statuses:
            if isinstance(status, bool) or not isinstance(status, int) or not (100 <= status <= 599):
                raise ConfigurationError("retry_statuses must contain HTTP status integers")
        object.__setattr__(self, "retry_statuses", statuses)


@dataclass(frozen=True)
class Profile:
    """One profile from the optional TOML configuration file."""

    addr: str | None = None
    auth_user: str | None = None
    auth_password: str | None = field(default=None, repr=False)
    auth_password_file: str | None = None
    ca_file: str | None = None
    client_cert: str | None = None
    client_key: str | None = None
    verify_tls: bool | None = None
    connect_timeout: float | None = None
    read_timeout: float | None = None
    write_timeout: float | None = None
    pool_timeout: float | None = None
    max_attempts: int | None = None
    default_headers: Mapping[str, str] = field(default_factory=dict, repr=False)
    allow_insecure_http: bool | None = None

    @classmethod
    def _from_dict(cls, data: Mapping[str, Any], *, file: str, name: str) -> "Profile":
        for key in data:
            if key not in _PROFILE_KEYS:
                raise ConfigurationError(
                    f"unknown key {key!r} in profile {name!r} of config file {file}"
                )
        values: dict[str, Any] = {}
        for key in (
            "addr",
            "auth_user",
            "auth_password",
            "auth_password_file",
            "ca_file",
            "client_cert",
            "client_key",
        ):
            if key in data:
                value = data[key]
                if not isinstance(value, str):
                    raise ConfigurationError(
                        f"invalid key {key!r} in profile {name!r} of config file {file}: expected string"
                    )
                values[key] = value
        for key in ("verify_tls", "allow_insecure_http"):
            if key in data:
                value = data[key]
                if not isinstance(value, bool):
                    raise ConfigurationError(
                        f"invalid key {key!r} in profile {name!r} of config file {file}: expected boolean"
                    )
                values[key] = value
        for key in (
            "connect_timeout",
            "read_timeout",
            "write_timeout",
            "pool_timeout",
        ):
            if key in data:
                value = data[key]
                if isinstance(value, bool) or not isinstance(value, (int, float)):
                    raise ConfigurationError(
                        f"invalid key {key!r} in profile {name!r} of config file {file}: expected positive number"
                    )
                number = float(value)
                if number != number or number in (float("inf"), float("-inf")) or number <= 0:
                    raise ConfigurationError(
                        f"invalid key {key!r} in profile {name!r} of config file {file}: expected positive number"
                    )
                values[key] = number
        if "max_attempts" in data:
            value = data["max_attempts"]
            if isinstance(value, bool) or not isinstance(value, int) or value < 1:
                raise ConfigurationError(
                    f"invalid key 'max_attempts' in profile {name!r} of config file {file}: expected integer >= 1"
                )
            values["max_attempts"] = value
        if "default_headers" in data:
            headers = data["default_headers"]
            if not isinstance(headers, Mapping):
                raise ConfigurationError(
                    f"invalid key 'default_headers' in profile {name!r} of config file {file}: expected table"
                )
            clean: dict[str, str] = {}
            for header_name, header_value in headers.items():
                if not isinstance(header_name, str) or not isinstance(header_value, str):
                    raise ConfigurationError(
                        f"invalid key 'default_headers' in profile {name!r} of config file {file}: expected string values"
                    )
                _validate_header(header_name, header_value, source=f"config file {file}")
                clean[header_name] = header_value
            values["default_headers"] = MappingProxyType(clean)
        return cls(**values)


@dataclass(frozen=True)
class Config:
    """Fully resolved client configuration. Credentials are never in repr."""

    addr: str
    profile: str
    config_file: str | None
    auth: BasicAuth | None
    auth_header: str | None = field(default=None, repr=False, compare=False)
    tls: TLSConfig = field(default_factory=TLSConfig)
    timeouts: Timeouts = field(default_factory=Timeouts)
    retries: RetryPolicy = field(default_factory=RetryPolicy)
    headers: Mapping[str, str] = field(default_factory=dict, repr=False)
    secrets: tuple[str, ...] = field(default=(), repr=False, compare=False)

    def __repr__(self) -> str:
        return (
            f"Config(addr={self.addr!r}, profile={self.profile!r}, "
            f"config_file={self.config_file!r}, tls={self.tls!r}, "
            f"timeouts={self.timeouts!r}, retries={self.retries!r})"
        )
    __str__ = __repr__


@dataclass(frozen=True)
class _LoadedConfig:
    path: str
    default_profile: str | None
    profiles: Mapping[str, Profile]


def _validate_header(name: str, value: str, *, source: str) -> None:
    if not isinstance(name, str) or not _TOKEN_RE.match(name):
        raise ConfigurationError(f"invalid header name {name!r} in {source}")
    if not isinstance(value, str) or "\r" in value or "\n" in value:
        raise ConfigurationError(f"invalid header value for {name!r} in {source}")


def _toml_position(exc: Exception) -> str | None:
    match = re.search(r"line (\d+), column (\d+)", str(exc))
    if match:
        return f"line {match.group(1)}, column {match.group(2)}"
    return None


def _load_config_file(path: Path, *, explicit: bool) -> _LoadedConfig | None:
    path_str = str(path)
    try:
        if not path.exists():
            if explicit:
                raise ConfigurationError(f"config file not found: {path_str!r}")
            return None
    except OSError as exc:
        if explicit:
            raise ConfigurationError(
                f"cannot access config file {path_str!r}: {exc.strerror or exc}"
            ) from exc
        return None
    if tomllib is None:  # pragma: no cover
        raise ConfigurationError(
            "TOML config requires tomllib (Python 3.11+) or the tomli package"
        )
    try:
        raw = path.read_bytes()
    except OSError as exc:
        raise ConfigurationError(
            f"cannot read config file {path_str!r}: {exc.strerror or exc}"
        ) from exc
    try:
        data = tomllib.loads(raw.decode("utf-8"))
    except UnicodeDecodeError as exc:
        raise ConfigurationError(f"config file {path_str!r} is not valid UTF-8") from exc
    except Exception as exc:  # tomllib.TOMLDecodeError / tomli equivalent
        pos = _toml_position(exc)
        where = f" at {pos}" if pos else ""
        raise ConfigurationError(
            f"invalid TOML in config file {path_str!r}{where}"
        ) from exc
    if not isinstance(data, Mapping):
        raise ConfigurationError(f"config file {path_str!r} must contain a TOML table")
    for key in data:
        if key not in _TOP_LEVEL_KEYS:
            raise ConfigurationError(
                f"unknown top-level key {key!r} in config file {path_str!r}"
            )
    default_profile = data.get("default_profile")
    if default_profile is not None:
        if not isinstance(default_profile, str) or default_profile == "":
            raise ConfigurationError(
                f"invalid key 'default_profile' in config file {path_str!r}: expected non-empty string"
            )
    profiles_raw = data.get("profiles", {})
    if not isinstance(profiles_raw, Mapping):
        raise ConfigurationError(
            f"invalid key 'profiles' in config file {path_str!r}: expected table"
        )
    profiles: dict[str, Profile] = {}
    for name, profile_data in profiles_raw.items():
        if not isinstance(name, str) or not name:
            raise ConfigurationError(f"invalid profile name in config file {path_str!r}")
        if not isinstance(profile_data, Mapping):
            raise ConfigurationError(
                f"profile {name!r} in config file {path_str!r} must be a table"
            )
        profiles[name] = Profile._from_dict(
            profile_data, file=path_str, name=name
        )
    return _LoadedConfig(
        path=path_str,
        default_profile=default_profile,
        profiles=MappingProxyType(profiles),
    )


def is_loopback_host(host: str) -> bool:
    lowered = host.strip("[]").lower()
    if lowered == "localhost":
        return True
    try:
        return ipaddress.ip_address(lowered).is_loopback
    except ValueError:
        return False


def normalize_addr(addr: str) -> str:
    """Normalize host:port or an HTTP(S) origin; strip any trailing slash."""

    if not isinstance(addr, str) or not addr.strip():
        raise ConfigurationError("address must be a non-empty string")
    text = addr.strip()
    if any(ch in text for ch in ("\r", "\n", " ", "\t")):
        raise ConfigurationError(f"invalid address {addr!r}")
    candidate = text if "://" in text else f"http://{text}"
    try:
        parts = urlsplit(candidate)
        port = parts.port
    except ValueError as exc:
        raise ConfigurationError(f"invalid address {addr!r}") from exc
    scheme = parts.scheme.lower()
    if scheme not in ("http", "https"):
        raise ConfigurationError(
            f"unsupported address scheme {parts.scheme!r}; use http or https"
        )
    if parts.username is not None or parts.password is not None:
        raise ConfigurationError("address must not contain username or password")
    if parts.query or parts.fragment:
        raise ConfigurationError("address must be an origin without query or fragment")
    if parts.path not in ("", "/"):
        raise ConfigurationError("address must be an origin without a path")
    hostname = parts.hostname
    if not hostname:
        raise ConfigurationError(f"invalid address {addr!r}: missing host")
    host = hostname.lower()
    if ":" in host and not host.startswith("["):
        host = f"[{host}]"
    port_part = f":{port}" if port is not None else ""
    return f"{scheme}://{host}{port_part}"


def _profile_path(value: str | None, config_path: str | None) -> str | None:
    if value is None:
        return None
    path = Path(value).expanduser()
    if not path.is_absolute() and config_path is not None:
        path = Path(config_path).parent / path
    return str(path)


def _read_password_file(path: str, *, cwd: Path | None = None) -> str:
    p = Path(path).expanduser()
    if not p.is_absolute() and cwd is not None:
        p = cwd / p
    auth = BasicAuth(user="_", password_file=str(p))
    return auth.resolve_password()


def _resolve_auth_layer(
    user: Any,
    password: Any,
    password_file: Any,
    *,
    layer: str,
    profile_path: str | None = None,
) -> tuple[str, str]:
    if not isinstance(user, str) or user == "":
        raise ConfigurationError(f"HTTP Basic Auth in {layer} requires a non-empty user")
    if password is not None and not isinstance(password, str):
        raise ConfigurationError(f"HTTP Basic Auth password in {layer} must be a string")
    if password_file is not None and not isinstance(password_file, str):
        raise ConfigurationError(f"HTTP Basic Auth password_file in {layer} must be a string")
    has_password = password not in (None, "")
    has_file = password_file not in (None, "")
    if has_password and has_file:
        raise ConfigurationError(
            f"set only one of password and password_file for HTTP Basic Auth in {layer}"
        )
    if not has_password and not has_file:
        raise ConfigurationError(
            f"HTTP Basic Auth in {layer} requires both a user and a password"
        )
    if has_file:
        resolved_file = _profile_path(password_file, profile_path)
        assert resolved_file is not None
        secret = _read_password_file(resolved_file)
        if secret == "":
            raise ConfigurationError(
                f"password file {resolved_file!r} is empty"
            )
        return user, secret
    assert password is not None
    return user, password


def resolve_config(
    addr: str | None = None,
    *,
    profile: str | None = None,
    config_file: str | os.PathLike[str] | None = None,
    auth: BasicAuth | None = None,
    tls: TLSConfig | None = None,
    timeouts: Timeouts | None = None,
    retries: RetryPolicy | None = None,
    headers: Mapping[str, str] | None = None,
    environ: Mapping[str, str] | None = None,
    cwd: Path | None = None,
) -> Config:
    """Resolve configuration with explicit > environment > profile > defaults."""

    env: Mapping[str, str] = environ if environ is not None else __import__("os").environ
    base_cwd = cwd if cwd is not None else Path.cwd()

    if addr is not None and not isinstance(addr, str):
        raise ConfigurationError("addr must be a string")
    if profile is not None and not isinstance(profile, str):
        raise ConfigurationError("profile must be a string")
    if profile is not None and profile == "":
        raise ConfigurationError("profile name must not be empty")
    if auth is not None and not isinstance(auth, BasicAuth):
        raise ConfigurationError("auth must be a BasicAuth instance")
    if tls is not None and not isinstance(tls, TLSConfig):
        raise ConfigurationError("tls must be a TLSConfig instance")
    if timeouts is not None and not isinstance(timeouts, Timeouts):
        raise ConfigurationError("timeouts must be a Timeouts instance")
    if retries is not None and not isinstance(retries, RetryPolicy):
        raise ConfigurationError("retries must be a RetryPolicy instance")

    # ---- config file path resolution ----
    explicit_config = config_file is not None or "SANDMAN_CONFIG" in env
    if config_file is not None:
        try:
            cfg_path = Path(config_file).expanduser()
        except TypeError as exc:
            raise ConfigurationError("config_file must be a path") from exc
    elif "SANDMAN_CONFIG" in env:
        env_cfg = env.get("SANDMAN_CONFIG", "")
        if env_cfg == "":
            raise ConfigurationError("SANDMAN_CONFIG is set but empty")
        cfg_path = Path(env_cfg).expanduser()
    else:
        xdg = env.get("XDG_CONFIG_HOME")
        if xdg:
            base = Path(xdg).expanduser()
        else:
            home_env = env.get("HOME")
            home = Path(home_env).expanduser() if home_env else Path.home()
            base = home / ".config"
        cfg_path = base / DEFAULT_CONFIG_RELATIVE

    loaded = _load_config_file(cfg_path, explicit=explicit_config)

    # ---- profile selection ----
    explicit_profile = profile is not None or "SANDMAN_PROFILE" in env
    if profile is not None:
        selected = profile
    elif "SANDMAN_PROFILE" in env:
        selected = env.get("SANDMAN_PROFILE", "")
        if selected == "":
            raise ConfigurationError("SANDMAN_PROFILE is set but empty")
    elif loaded is not None and loaded.default_profile is not None:
        selected = loaded.default_profile
    else:
        selected = DEFAULT_PROFILE

    if loaded is None:
        if explicit_profile:
            raise ConfigurationError(
                f"profile {selected!r} was requested but no config file was found"
            )
        profile_obj = Profile()
        config_file_path: str | None = None
    else:
        if selected not in loaded.profiles:
            raise ConfigurationError(
                f"profile {selected!r} not found in config file {loaded.path!r}"
            )
        profile_obj = loaded.profiles[selected]
        config_file_path = loaded.path

    # ---- addr ----
    if addr is not None:
        raw_addr = addr
    elif env.get("SANDMAN_ADDR"):
        raw_addr = env["SANDMAN_ADDR"]
    elif profile_obj.addr is not None:
        raw_addr = profile_obj.addr
    else:
        raw_addr = DEFAULT_ADDR
    resolved_addr = normalize_addr(raw_addr)
    parts = urlsplit(resolved_addr)
    assert parts.hostname is not None

    # ---- authentication (atomic layer selection) ----
    resolved_auth: BasicAuth | None = None
    auth_user: str | None = None
    auth_password: str | None = None
    auth_header: str | None = None
    if auth is not None:
        auth_password = auth.resolve_password()
        if not auth_password:
            raise ConfigurationError("HTTP Basic Auth requires a non-empty password")
        auth_user = auth.user
        resolved_auth = auth
    elif any(key in env for key in _AUTH_ENV_KEYS):
        auth_user, auth_password = _resolve_auth_layer(
            env.get("SANDMAN_AUTH_USER"),
            env.get("SANDMAN_AUTH_PASSWORD"),
            env.get("SANDMAN_AUTH_PASSWORD_FILE"),
            layer="the environment",
        )
        resolved_auth = BasicAuth(user=auth_user, password=auth_password)
    elif (
        profile_obj.auth_user is not None
        or profile_obj.auth_password is not None
        or profile_obj.auth_password_file is not None
    ):
        auth_user, auth_password = _resolve_auth_layer(
            profile_obj.auth_user,
            profile_obj.auth_password,
            profile_obj.auth_password_file,
            layer=f"profile {selected!r}",
            profile_path=config_file_path,
        )
        resolved_auth = BasicAuth(user=auth_user, password=auth_password)

    secrets: tuple[str, ...] = ()
    if resolved_auth is not None:
        assert auth_user is not None and auth_password is not None
        auth_header = basic_authorization(auth_user, auth_password)
        secrets = auth_secret_values(auth_user, auth_password, auth_header)

    # ---- TLS ----
    if tls is not None:
        resolved_tls = tls
    else:
        profile_verify = (
            profile_obj.verify_tls if profile_obj.verify_tls is not None else True
        )
        profile_allow = (
            profile_obj.allow_insecure_http
            if profile_obj.allow_insecure_http is not None
            else False
        )
        resolved_tls = TLSConfig(
            verify=profile_verify,
            ca_file=_profile_path(profile_obj.ca_file, config_file_path),
            client_cert=_profile_path(profile_obj.client_cert, config_file_path),
            client_key=_profile_path(profile_obj.client_key, config_file_path),
            allow_insecure_http=profile_allow,
        )

    # ---- timeouts ----
    if timeouts is not None:
        resolved_timeouts = timeouts
    else:
        default_timeouts = Timeouts()
        resolved_timeouts = Timeouts(
            connect=(
                profile_obj.connect_timeout
                if profile_obj.connect_timeout is not None
                else default_timeouts.connect
            ),
            read=(
                profile_obj.read_timeout
                if profile_obj.read_timeout is not None
                else default_timeouts.read
            ),
            write=(
                profile_obj.write_timeout
                if profile_obj.write_timeout is not None
                else default_timeouts.write
            ),
            pool=(
                profile_obj.pool_timeout
                if profile_obj.pool_timeout is not None
                else default_timeouts.pool
            ),
        )

    # ---- retries ----
    if retries is not None:
        resolved_retries = retries
    else:
        resolved_retries = RetryPolicy(
            max_attempts=(
                profile_obj.max_attempts
                if profile_obj.max_attempts is not None
                else RetryPolicy().max_attempts
            )
        )

    # ---- headers ----
    merged_headers: dict[str, str] = {}
    lower_to_original: dict[str, str] = {}
    for source_headers, source in (
        (profile_obj.default_headers, f"config file {config_file_path!r}"),
        (headers, "headers argument"),
    ):
        if source_headers is None:
            continue
        if not isinstance(source_headers, Mapping):
            raise ConfigurationError(f"{source} must be a mapping of strings to strings")
        for name, value in source_headers.items():
            if not isinstance(name, str) or not isinstance(value, str):
                raise ConfigurationError(f"{source} must contain string header names and values")
            _validate_header(name, value, source=source)
            lowered = name.lower()
            if lowered in lower_to_original:
                del merged_headers[lower_to_original[lowered]]
            lower_to_original[lowered] = name
            merged_headers[name] = value
    if "user-agent" not in lower_to_original:
        merged_headers["User-Agent"] = f"sandman-python/{__version__}"

    # ---- insecure transport guard ----
    if (
        auth_header is not None
        and parts.scheme == "http"
        and not is_loopback_host(parts.hostname)
        and not resolved_tls.allow_insecure_http
    ):
        raise InsecureTransportError(
            f"refusing to send HTTP Basic Auth over plaintext http:// to non-loopback host {parts.hostname!r}; use https:// or TLSConfig(allow_insecure_http=True)"
        )

    # Ensure unused vars remain readable for static analyzers.
    _ = base_cwd

    return Config(
        addr=resolved_addr,
        profile=selected,
        config_file=config_file_path,
        auth=resolved_auth,
        auth_header=auth_header,
        tls=resolved_tls,
        timeouts=resolved_timeouts,
        retries=resolved_retries,
        headers=MappingProxyType(merged_headers),
        secrets=secrets,
    )
