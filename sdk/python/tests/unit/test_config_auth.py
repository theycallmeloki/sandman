from __future__ import annotations

import asyncio
import base64
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock
import warnings

from sandman import (
    AsyncSandman,
    BasicAuth,
    ConfigurationError,
    InsecureTransportError,
    RetryPolicy,
    Sandman,
    SecurityWarning,
    TLSConfig,
    Timeouts,
)
from sandman.config import DEFAULT_ADDR, normalize_addr, resolve_config

from tests.helpers import FakeServer


def _basic(password: str, user: str = "ops") -> str:
    token = base64.b64encode(f"{user}:{password}".encode("utf-8")).decode("ascii")
    return f"Basic {token}"


class NormalizeAddrTests(unittest.TestCase):
    def test_host_port_and_origin_normalization(self) -> None:
        self.assertEqual(normalize_addr("127.0.0.1:4242"), "http://127.0.0.1:4242")
        self.assertEqual(normalize_addr("example.com:4242/"), "http://example.com:4242")
        self.assertEqual(normalize_addr("HTTPS://Example.COM:8443/"), "https://example.com:8443")
        self.assertEqual(normalize_addr("http://localhost/"), "http://localhost")
        self.assertEqual(normalize_addr("[::1]:4242"), "http://[::1]:4242")

    def test_invalid_addresses(self) -> None:
        for bad in ("", "   ", "ftp://example.com", "http://user:pw@example.com",
                    "http://example.com/path", "http://example.com?x=1", "http://"):
            with self.subTest(bad=bad):
                with self.assertRaises(ConfigurationError):
                    normalize_addr(bad)


class ConfigFileTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.config_dir = self.root / "cfg"
        self.config_dir.mkdir()
        self.config_path = self.config_dir / "config.toml"

    def _write(self, content: str) -> Path:
        self.config_path.write_text(content, encoding="utf-8")
        return self.config_path

    def test_defaults_without_config(self) -> None:
        cfg = resolve_config(environ={"HOME": str(self.root), "XDG_CONFIG_HOME": str(self.root)})
        self.assertEqual(cfg.addr, DEFAULT_ADDR)
        self.assertEqual(cfg.profile, "default")
        self.assertIsNone(cfg.config_file)
        self.assertIsNone(cfg.auth_header)
        self.assertTrue(cfg.tls.verify)
        self.assertEqual(cfg.timeouts, Timeouts())
        self.assertEqual(cfg.retries.max_attempts, 3)
        self.assertIn("User-Agent", cfg.headers)

    def test_profile_and_field_precedence(self) -> None:
        cafile = self.config_dir / "ca.pem"
        cafile.write_text("dummy", encoding="utf-8")
        pwfile = self.config_dir / "auth.pass"
        pwfile.write_text("secret-from-profile\n", encoding="utf-8")
        self._write(
            f"""
default_profile = "prod"

[profiles.default]
addr = "http://127.0.0.1:1111"

[profiles.prod]
addr = "https://example.com:8443"
auth_user = "ops"
auth_password_file = "{pwfile.name}"
ca_file = "ca.pem"
verify_tls = true
connect_timeout = 9.0
read_timeout = 42.0
write_timeout = 43.0
pool_timeout = 6.0
max_attempts = 7
allow_insecure_http = false

[profiles.prod.default_headers]
X-Profile = "one"
X-Shared = "profile"
"""
        )
        # Profile values from default_profile.
        cfg = resolve_config(config_file=self.config_path, environ={})
        self.assertEqual(cfg.profile, "prod")
        self.assertEqual(cfg.addr, "https://example.com:8443")
        self.assertEqual(cfg.auth.user, "ops")
        self.assertEqual(cfg.auth_header, _basic("secret-from-profile"))
        self.assertEqual(cfg.tls.ca_file, str(cafile.resolve()))
        self.assertEqual(cfg.timeouts.connect, 9.0)
        self.assertEqual(cfg.timeouts.read, 42.0)
        self.assertEqual(cfg.retries.max_attempts, 7)
        self.assertEqual(cfg.headers["X-Profile"], "one")

        # Environment overrides profile; explicit headers override profile.
        cfg2 = resolve_config(
            config_file=self.config_path,
            environ={
                "SANDMAN_ADDR": "127.0.0.1:5555",
                "SANDMAN_AUTH_USER": "envuser",
                "SANDMAN_AUTH_PASSWORD": "envpass",
            },
            headers={"X-Shared": "explicit", "X-New": "new"},
        )
        self.assertEqual(cfg2.addr, "http://127.0.0.1:5555")
        self.assertEqual(cfg2.auth.user, "envuser")
        self.assertEqual(cfg2.auth_header, _basic("envpass", "envuser"))
        self.assertEqual(cfg2.headers["X-Shared"], "explicit")
        self.assertEqual(cfg2.headers["X-New"], "new")
        self.assertEqual(cfg2.headers["X-Profile"], "one")

        # Explicit constructor addr wins over env.
        cfg3 = resolve_config(
            addr="localhost:7777",
            config_file=self.config_path,
            environ={"SANDMAN_ADDR": "127.0.0.1:5555"},
        )
        self.assertEqual(cfg3.addr, "http://localhost:7777")

    def test_profile_selection_precedence_and_errors(self) -> None:
        self._write(
            """
default_profile = "p1"
[profiles.p1]
addr = "http://127.0.0.1:1111"
[profiles.p2]
addr = "http://127.0.0.1:2222"
[profiles.p3]
addr = "http://127.0.0.1:3333"
"""
        )
        self.assertEqual(resolve_config(config_file=self.config_path, environ={}).profile, "p1")
        self.assertEqual(
            resolve_config(
                config_file=self.config_path, environ={"SANDMAN_PROFILE": "p2"}
            ).profile,
            "p2",
        )
        self.assertEqual(
            resolve_config(
                config_file=self.config_path,
                profile="p3",
                environ={"SANDMAN_PROFILE": "p2"},
            ).profile,
            "p3",
        )
        with self.assertRaises(ConfigurationError):
            resolve_config(config_file=self.config_path, profile="missing", environ={})
        with self.assertRaises(ConfigurationError):
            resolve_config(profile="p1", environ={"HOME": str(self.root), "XDG_CONFIG_HOME": str(self.root)})
        with self.assertRaises(ConfigurationError):
            resolve_config(
                environ={
                    "HOME": str(self.root),
                    "XDG_CONFIG_HOME": str(self.root),
                    "SANDMAN_PROFILE": "p1",
                }
            )

    def test_selected_default_profile_missing_is_error(self) -> None:
        self._write('[profiles.prod]\naddr = "http://127.0.0.1:2222"\n')
        with self.assertRaises(ConfigurationError):
            resolve_config(config_file=self.config_path, environ={})

    def test_missing_explicit_config_errors_but_missing_default_is_ok(self) -> None:
        missing = self.root / "nope.toml"
        with self.assertRaises(ConfigurationError) as ctx:
            resolve_config(config_file=missing, environ={})
        self.assertIn(str(missing), str(ctx.exception))
        with self.assertRaises(ConfigurationError):
            resolve_config(environ={"SANDMAN_CONFIG": str(missing)})
        cfg = resolve_config(
            environ={"HOME": str(self.root), "XDG_CONFIG_HOME": str(self.root)}
        )
        self.assertIsNone(cfg.config_file)

    def test_xdg_and_home_config_discovery(self) -> None:
        xdg = self.root / "xdg"
        (xdg / "sandman").mkdir(parents=True)
        (xdg / "sandman" / "config.toml").write_text(
            '[profiles.default]\naddr = "127.0.0.1:9001"\n', encoding="utf-8"
        )
        cfg = resolve_config(environ={"HOME": str(self.root), "XDG_CONFIG_HOME": str(xdg)})
        self.assertEqual(cfg.addr, "http://127.0.0.1:9001")
        home = self.root / "home"
        (home / ".config" / "sandman").mkdir(parents=True)
        (home / ".config" / "sandman" / "config.toml").write_text(
            '[profiles.default]\naddr = "127.0.0.1:9002"\n', encoding="utf-8"
        )
        cfg2 = resolve_config(environ={"HOME": str(home), "XDG_CONFIG_HOME": ""})
        self.assertEqual(cfg2.addr, "http://127.0.0.1:9002")

    def test_malformed_and_unknown_keys_never_echo_values(self) -> None:
        self.config_path.write_text(
            'unknown_top_key = "SECRET_VALUE_SHOULD_NOT_APPEAR"\n', encoding="utf-8"
        )
        with self.assertRaises(ConfigurationError) as ctx:
            resolve_config(config_file=self.config_path, environ={})
        self.assertIn(str(self.config_path), str(ctx.exception))
        self.assertIn("unknown_top_key", str(ctx.exception))
        self.assertNotIn("SECRET_VALUE_SHOULD_NOT_APPEAR", str(ctx.exception))

        self._write(
            """
[profiles.default]
addr = "http://127.0.0.1:1"
auth_password = "SENTINEL_PASSWORD"
unexpected_key = "SENTINEL_VALUE"
"""
        )
        with self.assertRaises(ConfigurationError) as ctx2:
            resolve_config(config_file=self.config_path, environ={})
        msg = str(ctx2.exception)
        self.assertIn("unexpected_key", msg)
        self.assertIn(str(self.config_path), msg)
        self.assertNotIn("SENTINEL_PASSWORD", msg)
        self.assertNotIn("SENTINEL_VALUE", msg)

        self.config_path.write_text("[profiles.default\nbroken =", encoding="utf-8")
        with self.assertRaises(ConfigurationError) as ctx3:
            resolve_config(config_file=self.config_path, environ={})
        self.assertIn(str(self.config_path), str(ctx3.exception))

    def test_invalid_config_types(self) -> None:
        cases = [
            'default_profile = 3\n',
            'profiles = "no"\n',
            '[profiles.default]\nmax_attempts = 0\n',
            '[profiles.default]\nconnect_timeout = -1\n',
            '[profiles.default]\nverify_tls = "yes"\n',
            '[profiles.default]\ndefault_headers = { X = 1 }\n',
        ]
        for content in cases:
            with self.subTest(content=content):
                self._write(content)
                with self.assertRaises(ConfigurationError):
                    resolve_config(config_file=self.config_path, environ={})

    def test_only_documented_env_vars_are_consulted(self) -> None:
        cfg = resolve_config(
            environ={
                "HOME": str(self.root),
                "XDG_CONFIG_HOME": str(self.root),
                "SANDMAN_WORKER_TOKEN": "worker-secret",
                "SANDMAN_UNRELATED": "value",
            }
        )
        self.assertEqual(cfg.addr, DEFAULT_ADDR)
        self.assertIsNone(cfg.auth_header)
        self.assertNotIn("worker-secret", repr(cfg))


class AuthTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def test_auth_layer_precedence_and_atomic_pairs(self) -> None:
        password_file = self.root / "pass"
        password_file.write_text("from-file\n", encoding="utf-8")
        config = self.root / "config.toml"
        config.write_text(
            f'[profiles.default]\naddr = "http://127.0.0.1:4242"\nauth_user = "puser"\nauth_password_file = "{password_file}"\n',
            encoding="utf-8",
        )
        # Explicit auth wins outright even with incomplete env.
        cfg = resolve_config(
            config_file=config,
            auth=BasicAuth("explicit", password="explicit-pass"),
            environ={"SANDMAN_AUTH_USER": "only-user"},
        )
        self.assertEqual(cfg.auth_header, _basic("explicit-pass", "explicit"))
        self.assertEqual(cfg.auth.user, "explicit")

        # Complete env pair wins over profile.
        cfg2 = resolve_config(
            config_file=config,
            environ={"SANDMAN_AUTH_USER": "euser", "SANDMAN_AUTH_PASSWORD": "epass"},
        )
        self.assertEqual(cfg2.auth_header, _basic("epass", "euser"))

        # Incomplete env pairs fail instead of mixing layers.
        for env in (
            {"SANDMAN_AUTH_USER": "only"},
            {"SANDMAN_AUTH_PASSWORD": "only"},
            {"SANDMAN_AUTH_USER": "u", "SANDMAN_AUTH_PASSWORD": "p", "SANDMAN_AUTH_PASSWORD_FILE": str(password_file)},
            {"SANDMAN_AUTH_USER": "", "SANDMAN_AUTH_PASSWORD": ""},
        ):
            with self.subTest(env=env):
                with self.assertRaises(ConfigurationError):
                    resolve_config(config_file=config, environ=env)

        # Profile fallback works and reads the file once.
        cfg3 = resolve_config(config_file=config, environ={})
        self.assertEqual(cfg3.auth_header, _basic("from-file", "puser"))

    def test_password_file_trims_only_trailing_crlf(self) -> None:
        pw = self.root / "pw"
        pw.write_bytes(b"  spaced secret  \r\n\n")
        auth_cfg = resolve_config(auth=BasicAuth("ops", password_file=pw), environ={})
        self.assertEqual(auth_cfg.auth_header, _basic("  spaced secret  "))

    def test_password_file_read_once_on_construction(self) -> None:
        pw = self.root / "pw"
        pw.write_text("first-pass\n", encoding="utf-8")

        def app(ctx):
            ctx.send_json(200, [])

        with FakeServer(app) as srv:
            client = Sandman(
                addr=srv.url,
                auth=BasicAuth("ops", password_file=pw),
            )
            pw.write_text("second-pass\n", encoding="utf-8")
            self.assertEqual(client.repos.list(), [])
            auth_header = srv.requests[0].headers.get("authorization")
            self.assertEqual(auth_header, _basic("first-pass"))
            self.assertNotIn("first-pass", repr(client))
            self.assertNotIn("second-pass", repr(client))

    def test_basic_auth_validation_and_repr(self) -> None:
        with self.assertRaises(ConfigurationError):
            BasicAuth("")
        with self.assertRaises(ConfigurationError):
            BasicAuth("ops")
        with self.assertRaises(ConfigurationError):
            BasicAuth("ops", password="x", password_file="y")
        with self.assertRaises(ConfigurationError):
            BasicAuth("ops", password="")
        auth = BasicAuth("ops", password="sentinel-password")
        self.assertNotIn("sentinel-password", repr(auth))
        self.assertNotIn("sentinel-password", str(auth))

    def test_missing_password_file_errors_naming_path(self) -> None:
        missing = self.root / "missing.pass"
        with self.assertRaises(ConfigurationError) as ctx:
            resolve_config(auth=BasicAuth("ops", password_file=missing), environ={})
        self.assertIn(str(missing), str(ctx.exception))

    def test_insecure_transport_guard(self) -> None:
        auth = BasicAuth("ops", password="pw")
        with self.assertRaises(InsecureTransportError):
            resolve_config(addr="http://192.0.2.10:4242", auth=auth, environ={})
        # Loopback plaintext is allowed.
        for addr in ("http://127.0.0.1:4242", "http://localhost:4242", "http://[::1]:4242"):
            with self.subTest(addr=addr):
                cfg = resolve_config(addr=addr, auth=auth, environ={})
                self.assertIsNotNone(cfg.auth_header)
        # Explicit opt-in allows non-loopback plaintext.
        cfg = resolve_config(
            addr="http://192.0.2.10:4242",
            auth=auth,
            tls=TLSConfig(allow_insecure_http=True),
            environ={},
        )
        self.assertIsNotNone(cfg.auth_header)
        # HTTPS does not need opt-in.
        cfg = resolve_config(addr="https://example.com:4242", auth=auth, environ={})
        self.assertIsNotNone(cfg.auth_header)

    def test_tls_validation_and_warning(self) -> None:
        with warnings.catch_warnings(record=True) as captured:
            warnings.simplefilter("always")
            TLSConfig(verify=False)
        self.assertTrue(any(issubclass(w.category, SecurityWarning) for w in captured))
        with self.assertRaises(ConfigurationError):
            TLSConfig(ca_file=str(self.root / "missing-ca.pem"))
        cert = self.root / "cert.pem"
        cert.write_text("x", encoding="utf-8")
        with self.assertRaises(ConfigurationError):
            TLSConfig(client_cert=str(cert))
        tls = TLSConfig(client_cert=str(cert), client_key=str(cert))
        self.assertEqual(tls.client_cert, str(cert.resolve()))

    def test_timeouts_and_retry_policy_validation(self) -> None:
        with self.assertRaises(ConfigurationError):
            Timeouts(connect=-1)
        with self.assertRaises(ConfigurationError):
            Timeouts(read=float("nan"))
        self.assertIsNone(Timeouts(connect=None, read=None, write=None, pool=None).read)
        with self.assertRaises(ConfigurationError):
            RetryPolicy(max_attempts=0)
        with self.assertRaises(ConfigurationError):
            RetryPolicy(base_delay=-0.1)
        with self.assertRaises(ConfigurationError):
            RetryPolicy(retry_statuses=(99,))
        policy = RetryPolicy(max_attempts=2, base_delay=0, jitter=False)
        self.assertEqual(policy.retry_statuses, (429, 502, 503, 504))
        cfg = resolve_config(retries=policy, environ={})
        self.assertEqual(cfg.retries, policy)

    def test_sandman_and_async_repr_redact_credentials(self) -> None:
        with warnings.catch_warnings():
            warnings.simplefilter("ignore")
            client = Sandman(
                addr="https://example.com:4242",
                auth=BasicAuth("ops", password="SENTINEL_PW"),
                headers={"X-Test": "visible", "Authorization": "Bearer SENTINEL_PW"},
            )
        self.assertEqual(repr(client), "Sandman(addr='https://example.com:4242', profile='default')")
        self.assertNotIn("SENTINEL_PW", repr(client))
        self.assertNotIn("X-Test", repr(client))
        self.assertNotIn("visible", repr(client))
        self.assertEqual(client.addr, "https://example.com:4242")
        self.assertEqual(client.profile, "default")

        async_client = AsyncSandman(
            addr="https://example.com:4242",
            auth=BasicAuth("ops", password="SENTINEL_PW"),
        )
        self.assertEqual(
            repr(async_client),
            "AsyncSandman(addr='https://example.com:4242', profile='default')",
        )
        self.assertNotIn("SENTINEL_PW", repr(async_client))

        async def lifecycle() -> None:
            async with AsyncSandman(addr="https://example.com:4242") as ac:
                self.assertEqual(ac.addr, "https://example.com:4242")

        asyncio.run(lifecycle())

    def test_sandman_constructor_reads_environment(self) -> None:
        tmp_home = str(self.root)
        env = {
            "HOME": tmp_home,
            "XDG_CONFIG_HOME": tmp_home,
            "SANDMAN_ADDR": "127.0.0.1:9999",
            "SANDMAN_AUTH_USER": "envops",
            "SANDMAN_AUTH_PASSWORD": "envsecret",
        }
        with mock.patch.dict(os.environ, env, clear=True):
            client = Sandman()
            self.assertEqual(client.addr, "http://127.0.0.1:9999")
            self.assertEqual(
                client.config.auth_header, _basic("envsecret", "envops")
            )
            self.assertNotIn("envsecret", repr(client))


if __name__ == "__main__":
    unittest.main()
