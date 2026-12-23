#!/usr/bin/env python3
"""Live search API over a materialized lexical-index-v1 dataset.

Long-lived, stdlib-only HTTP service. Loads ``index/manifest.json``,
``index/documents.jsonl``, and ``index/postings.jsonl`` from ``$INDEX_DIR``
(default ``/sandman/in/index``), validates hashes/shape/statistics, and serves:

    GET /healthz
    GET /v1/status
    GET /v1/search?q=<text>&k=<1..50>&minScore=<0..1>
    GET /v1/documents/{documentId}
    GET /v1/index/manifest
    GET /metrics

A background reloader swaps a new valid index atomically. An invalid or partial
index is rejected while the last known good index keeps serving and health
reports degraded.
"""

from __future__ import annotations

import argparse
import datetime
import json
import math
import os
import pathlib
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from indexlib import (  # noqa: E402
    IndexFormatError,
    read_index_files,
    score_query,
    validate_index,
)
from textutil import sha256_bytes  # noqa: E402

DEFAULT_INDEX_DIR = "/sandman/in/index"
QUERY_MAX_CHARS = 1024
DEFAULT_K = 10
MAX_K = 50


class InvalidQuery(Exception):
    pass


def error_payload(code: str, message: str) -> dict:
    return {"schemaVersion": 1, "code": code, "error": message}


def parse_single(params: dict[str, list[str]], key: str) -> str | None:
    values = params.get(key)
    if values is None:
        return None
    if len(values) != 1:
        raise InvalidQuery(f"duplicate parameter {key}")
    return values[0]


def validate_search_params(params: dict[str, list[str]]) -> tuple[str, int, float]:
    query = parse_single(params, "q")
    if query is None or not query.strip() or len(query) > QUERY_MAX_CHARS:
        raise InvalidQuery("q must be 1..1024 non-blank characters")
    k_text = parse_single(params, "k")
    if k_text is None:
        k = DEFAULT_K
    else:
        if not k_text.isdigit():
            raise InvalidQuery("k must be an integer in 1..50")
        k = int(k_text)
        if k < 1 or k > MAX_K:
            raise InvalidQuery("k must be an integer in 1..50")
    min_text = parse_single(params, "minScore")
    if min_text is None:
        min_score = 0.0
    else:
        try:
            min_score = float(min_text)
        except ValueError as exc:
            raise InvalidQuery("minScore must be a number in 0..1") from exc
        if not math.isfinite(min_score) or min_score < 0.0 or min_score > 1.0:
            raise InvalidQuery("minScore must be a number in 0..1")
    return query.strip(), k, min_score


class IndexHolder:
    def __init__(self, index_root: pathlib.Path, reload_interval_ms: int) -> None:
        self.index_root = index_root / "index"
        self.reload_interval = max(reload_interval_ms, 10) / 1000.0
        self.lock = threading.Lock()
        self.current: dict | None = None
        self.generation = 0
        self.loaded_at = ""
        self.loaded_signature: str | None = None
        self.error: dict | None = None
        self.load_errors = 0
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    def status_snapshot(self) -> dict:
        with self.lock:
            return {
                "current": self.current,
                "generation": self.generation,
                "loaded_at": self.loaded_at,
                "error": dict(self.error) if self.error else None,
                "load_errors": self.load_errors,
            }

    def _load_once(self) -> tuple[dict, str]:
        manifest_bytes, documents_bytes, postings_bytes = read_index_files(self.index_root)
        signature = sha256_bytes(
            len(manifest_bytes).to_bytes(8, "big")
            + manifest_bytes
            + len(documents_bytes).to_bytes(8, "big")
            + documents_bytes
            + len(postings_bytes).to_bytes(8, "big")
            + postings_bytes
        )
        index = validate_index(manifest_bytes, documents_bytes, postings_bytes)
        return index, signature

    def reload_once(self) -> None:
        try:
            index, signature = self._load_once()
        except IndexFormatError as exc:
            with self.lock:
                changed = self.error is None or self.error.get("code") != exc.code or self.error.get("error") != exc.message
                self.error = {"code": exc.code, "error": exc.message}
                if changed:
                    self.load_errors += 1
            return
        except Exception as exc:
            with self.lock:
                message = f"unexpected load failure: {exc}"
                changed = self.error is None or self.error.get("error") != message
                self.error = {"code": "index_invalid", "error": message}
                if changed:
                    self.load_errors += 1
            return
        with self.lock:
            self.error = None
            if self.current is None or signature != self.loaded_signature:
                self.current = index
                self.loaded_signature = signature
                self.generation += 1
                self.loaded_at = datetime.datetime.now(datetime.timezone.utc).strftime(
                    "%Y-%m-%dT%H:%M:%S.%fZ"
                )

    def start(self) -> None:
        self.reload_once()

        def loop() -> None:
            while not self._stop.wait(self.reload_interval):
                self.reload_once()

        self._thread = threading.Thread(target=loop, name="index-reloader", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()
        if self._thread is not None:
            self._thread.join(timeout=2.0)
            self._thread = None


class Metrics:
    def __init__(self) -> None:
        self.lock = threading.Lock()
        self.requests: dict[str, int] = {}
        self.errors: dict[str, int] = {}
        self.searches = 0

    def record_request(self, route: str) -> None:
        with self.lock:
            self.requests[route] = self.requests.get(route, 0) + 1

    def record_error(self, code: str) -> None:
        with self.lock:
            self.errors[code] = self.errors.get(code, 0) + 1

    def record_search(self) -> None:
        with self.lock:
            self.searches += 1

    def snapshot(self, state: dict) -> dict:
        with self.lock:
            return {
                "schemaVersion": 1,
                "requests": {"total": sum(self.requests.values()), "byRoute": dict(sorted(self.requests.items()))},
                "errors": {"total": sum(self.errors.values()), "byCode": dict(sorted(self.errors.items()))},
                "searches": {"total": self.searches},
                "index": {
                    "loaded": state["current"] is not None,
                    "generation": state["generation"],
                    "loadErrors": state["load_errors"],
                },
            }


class SearchHandler(BaseHTTPRequestHandler):
    server_version = "sandman-doc-search/1"
    protocol_version = "HTTP/1.1"

    def log_message(self, format: str, *args: object) -> None:
        return

    def _send_json(self, status: int, payload: object) -> None:
        body = (json.dumps(payload, sort_keys=True, ensure_ascii=False) + "\n").encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _send_error(self, status: int, code: str, message: str, metrics: Metrics) -> None:
        metrics.record_error(code)
        self._send_json(status, error_payload(code, message))

    def do_GET(self) -> None:  # noqa: N802 - BaseHTTPRequestHandler API
        parsed = urllib.parse.urlsplit(self.path)
        path = parsed.path
        params = urllib.parse.parse_qs(parsed.query, keep_blank_values=True)
        holder: IndexHolder = self.server.holder  # type: ignore[attr-defined]
        metrics: Metrics = self.server.metrics  # type: ignore[attr-defined]
        route = "other"
        try:
            if path == "/healthz":
                route = "healthz"
                self._handle_health(holder, metrics)
            elif path == "/v1/status":
                route = "status"
                self._handle_status(holder, metrics)
            elif path == "/v1/search":
                route = "search"
                self._handle_search(holder, metrics, params)
            elif path.startswith("/v1/documents/") and len(path) > len("/v1/documents/"):
                route = "documents"
                self._handle_document(holder, metrics, path[len("/v1/documents/"):])
            elif path == "/v1/index/manifest":
                route = "manifest"
                self._handle_manifest(holder, metrics)
            elif path == "/metrics":
                route = "metrics"
                self._send_json(200, metrics.snapshot(holder.status_snapshot()))
            else:
                self._send_error(404, "not_found", "no such route", metrics)
        except Exception as exc:
            self._send_error(500, "internal_error", f"internal error: {type(exc).__name__}", metrics)
        finally:
            metrics.record_request(route)

    def do_POST(self) -> None:  # noqa: N802
        self._method_not_allowed()

    def do_PUT(self) -> None:  # noqa: N802
        self._method_not_allowed()

    def do_DELETE(self) -> None:  # noqa: N802
        self._method_not_allowed()

    def _method_not_allowed(self) -> None:
        holder: IndexHolder = self.server.holder  # type: ignore[attr-defined]
        metrics: Metrics = self.server.metrics  # type: ignore[attr-defined]
        metrics.record_request("other")
        self._send_error(405, "method_not_allowed", "method not allowed", metrics)

    def _current_or_error(self, holder: IndexHolder, metrics: Metrics) -> dict | None:
        state = holder.status_snapshot()
        current = state["current"]
        if current is None:
            code = (state["error"] or {}).get("code", "index_unavailable")
            message = (state["error"] or {}).get("error", "no valid index loaded")
            self._send_error(503, code, message, metrics)
            return None
        return current

    def _handle_health(self, holder: IndexHolder, metrics: Metrics) -> None:
        state = holder.status_snapshot()
        if state["current"] is None:
            code = (state["error"] or {}).get("code", "index_unavailable")
            message = (state["error"] or {}).get("error", "no valid index loaded")
            metrics.record_error(code)
            self._send_json(503, {"schemaVersion": 1, "status": "degraded", "code": code, "error": message})
            return
        if state["error"]:
            metrics.record_error(state["error"]["code"])
            self._send_json(
                503,
                {
                    "schemaVersion": 1,
                    "status": "degraded",
                    "code": state["error"]["code"],
                    "error": state["error"]["error"],
                },
            )
            return
        self._send_json(200, {"schemaVersion": 1, "status": "ok"})

    def _handle_status(self, holder: IndexHolder, metrics: Metrics) -> None:
        state = holder.status_snapshot()
        current = state["current"]
        if current is None:
            code = (state["error"] or {}).get("code", "index_unavailable")
            message = (state["error"] or {}).get("error", "no valid index loaded")
            self._send_error(503, code, message, metrics)
            return
        manifest = current["manifest"]
        body = {
            "schemaVersion": 1,
            "state": "degraded" if state["error"] else "ready",
            "indexCommit": manifest["indexCommit"],
            "indexDigest": manifest["indexDigest"],
            "documentCount": manifest["documentCount"],
            "chunkCount": manifest["chunkCount"],
            "termCount": manifest["termCount"],
            "analyzer": manifest["analyzer"],
            "generation": state["generation"],
            "loadedAt": state["loaded_at"],
        }
        if state["error"]:
            body["code"] = state["error"]["code"]
            body["error"] = state["error"]["error"]
        self._send_json(200, body)

    def _handle_search(self, holder: IndexHolder, metrics: Metrics, params: dict[str, list[str]]) -> None:
        state = holder.status_snapshot()
        current = state["current"]
        if current is None:
            code = (state["error"] or {}).get("code", "index_unavailable")
            message = (state["error"] or {}).get("error", "no valid index loaded")
            self._send_error(503, code, message, metrics)
            return
        try:
            query, k, min_score = validate_search_params(params)
        except InvalidQuery:
            self._send_error(400, "invalid_query", "invalid query, k, or minScore parameter", metrics)
            return
        metrics.record_search()
        results, total_matches = score_query(current, query, k, min_score)
        self._send_json(
            200,
            {
                "schemaVersion": 1,
                "query": query,
                "k": k,
                "minScore": min_score,
                "indexCommit": current["manifest"]["indexCommit"],
                "totalMatches": total_matches,
                "results": results,
            },
        )

    def _handle_document(self, holder: IndexHolder, metrics: Metrics, raw_id: str) -> None:
        document_id = urllib.parse.unquote(raw_id)
        current = self._current_or_error(holder, metrics)
        if current is None:
            return
        entry = current["by_document"].get(document_id)
        if entry is None:
            self._send_error(404, "document_not_found", f"document {document_id!r} not found", metrics)
            return
        self._send_json(
            200,
            {
                "schemaVersion": 1,
                "documentId": entry["documentId"],
                "sourcePath": entry["sourcePath"],
                "title": entry["title"],
                "chunkCount": len(entry["chunks"]),
                "chunks": entry["chunks"],
            },
        )

    def _handle_manifest(self, holder: IndexHolder, metrics: Metrics) -> None:
        current = self._current_or_error(holder, metrics)
        if current is None:
            return
        self._send_json(200, current["manifest"])


class SearchServer(ThreadingHTTPServer):
    allow_reuse_address = True
    daemon_threads = True

    def __init__(self, address: tuple[str, int], holder: IndexHolder, metrics: Metrics) -> None:
        super().__init__(address, SearchHandler)
        self.holder = holder
        self.metrics = metrics


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="local lexical search API")
    parser.add_argument("--index-dir", default=None, help="materialized index view root (default $INDEX_DIR)")
    parser.add_argument("--host", default=None, help="bind host (default $BIND_HOST or 127.0.0.1)")
    parser.add_argument("--port", type=int, default=None)
    parser.add_argument("--reload-interval-ms", type=int, default=None)
    args = parser.parse_args(argv)
    index_dir = pathlib.Path(args.index_dir or os.environ.get("INDEX_DIR") or DEFAULT_INDEX_DIR)
    host = args.host or os.environ.get("BIND_HOST") or "127.0.0.1"
    port_text = os.environ.get("SERVICE_INTERNAL_PORT") or str(args.port or 8080)
    try:
        port = int(port_text)
    except ValueError:
        print(f"search_api: invalid port {port_text!r}", file=sys.stderr)
        return 2
    try:
        reload_ms = int(args.reload_interval_ms or os.environ.get("INDEX_RELOAD_INTERVAL_MS") or "100")
    except ValueError:
        reload_ms = 100
    holder = IndexHolder(index_dir, reload_ms)
    holder.start()
    metrics = Metrics()
    try:
        server = SearchServer((host, port), holder, metrics)
    except OSError as exc:
        print(f"search_api: cannot bind {host}:{port}: {exc}", file=sys.stderr)
        holder.stop()
        return 1
    try:
        server.serve_forever(poll_interval=0.2)
    except KeyboardInterrupt:
        pass
    finally:
        holder.stop()
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
