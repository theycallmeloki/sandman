#!/usr/bin/env python3
"""Deterministic minimal unversioned S3-compatible HTTP server.

Implements only the loopback fixture slice the Sandman S3-compatible source
connector uses for the data-engineering example: ``ListObjectsV2`` and object
``GET`` with ETag/Content-Length, plus an empty versioning response. Objects
are read from a local directory; keys are paths relative to that directory.
No real cloud account, credentials, or network service is involved.
"""

from __future__ import annotations

import argparse
import hashlib
import os
import signal
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any
from urllib.parse import parse_qs, unquote, urlparse
from xml.sax.saxutils import escape


LAST_MODIFIED = "2026-01-05T00:00:00Z"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def etag_for(data: bytes) -> str:
    return '"' + sha256_hex(data)[:16] + '"'


class Handler(BaseHTTPRequestHandler):
    root: Path = Path(".")
    bucket: str = "orders-raw"
    protocol_version = "HTTP/1.1"

    def log_message(self, _format: str, *args: Any) -> None:
        return

    def _send_xml(self, status: int, body: str) -> None:
        raw = body.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/xml")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _object_keys(self) -> list[str]:
        keys: list[str] = []
        if not self.root.is_dir():
            return keys
        for path in self.root.rglob("*"):
            if path.is_file() and not path.is_symlink():
                keys.append(path.relative_to(self.root).as_posix())
        keys.sort()
        return keys

    def do_GET(self) -> None:  # noqa: N802 - BaseHTTPRequestHandler API
        parsed = urlparse(self.path)
        query = parse_qs(parsed.query, keep_blank_values=True)
        path = unquote(parsed.path)

        if "versioning" in query:
            self._send_xml(
                200,
                '<?xml version="1.0" encoding="UTF-8"?>'
                '<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>',
            )
            return

        if query.get("list-type") == ["2"]:
            prefix = (query.get("prefix") or [""])[0]
            keys = [key for key in self._object_keys() if key.startswith(prefix)]
            max_keys_raw = (query.get("max-keys") or [""])[0]
            contents: list[str] = []
            try:
                max_keys = int(max_keys_raw) if max_keys_raw else len(keys)
            except ValueError:
                max_keys = len(keys)
            if max_keys > 0:
                keys = keys[:max_keys]
            for key in keys:
                try:
                    data = (self.root / key).read_bytes()
                except OSError:
                    continue
                contents.append(
                    "<Contents>"
                    f"<Key>{escape(key)}</Key>"
                    f"<LastModified>{LAST_MODIFIED}</LastModified>"
                    f"<ETag>{escape(etag_for(data))}</ETag>"
                    f"<Size>{len(data)}</Size>"
                    "</Contents>"
                )
            body = (
                '<?xml version="1.0" encoding="UTF-8"?>'
                '<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">'
                f"<Name>{escape(self.bucket)}</Name>"
                f"<Prefix>{escape(prefix)}</Prefix>"
                f"<KeyCount>{len(contents)}</KeyCount>"
                "<IsTruncated>false</IsTruncated>"
                + "".join(contents)
                + "</ListBucketResult>"
            )
            self._send_xml(200, body)
            return

        bucket_prefix = "/" + self.bucket + "/"
        if not path.startswith(bucket_prefix):
            self._send_xml(
                404,
                '<?xml version="1.0" encoding="UTF-8"?>'
                "<Error><Code>NoSuchBucket</Code><Message>missing bucket</Message></Error>",
            )
            return
        key = path[len(bucket_prefix) :]
        if not key or ".." in key.split("/"):
            self._send_xml(
                404,
                '<?xml version="1.0" encoding="UTF-8"?>'
                "<Error><Code>NoSuchKey</Code><Message>missing key</Message></Error>",
            )
            return
        target = self.root / key
        if not target.is_file():
            self._send_xml(
                404,
                '<?xml version="1.0" encoding="UTF-8"?>'
                "<Error><Code>NoSuchKey</Code><Message>missing key</Message></Error>",
            )
            return
        data = target.read_bytes()
        self.send_response(200)
        self.send_header("Content-Type", "application/octet-stream")
        self.send_header("Content-Length", str(len(data)))
        self.send_header("ETag", etag_for(data))
        self.end_headers()
        self.wfile.write(data)


class Server(HTTPServer):
    allow_reuse_address = True


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic fake S3-compatible HTTP server")
    parser.add_argument("--root", required=True, help="directory holding objects by key path")
    parser.add_argument("--bucket", default="orders-raw", help="bucket name")
    parser.add_argument("--port-file", default="", help="write the bound loopback port to this file")
    args = parser.parse_args(argv)

    root = Path(args.root).resolve()
    root.mkdir(parents=True, exist_ok=True)
    handler = type("BoundHandler", (Handler,), {"root": root, "bucket": args.bucket})
    server = Server(("127.0.0.1", 0), handler)
    port = int(server.server_address[1])
    if args.port_file:
        tmp = Path(args.port_file + ".tmp")
        tmp.write_text(f"{port}\n", encoding="utf-8")
        os.replace(tmp, args.port_file)
    print(f"127.0.0.1:{port}", flush=True)

    stop = {"flag": False}

    def handle_signal(_signum: int, _frame: Any) -> None:
        stop["flag"] = True

    signal.signal(signal.SIGTERM, handle_signal)
    signal.signal(signal.SIGINT, handle_signal)
    server.timeout = 0.2
    try:
        while not stop["flag"]:
            server.handle_request()
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
