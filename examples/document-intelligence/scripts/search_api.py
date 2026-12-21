#!/usr/bin/env python3
"""Live search serving API for the document-intelligence reference (search-api).

Long-lived, stdlib-only HTTP service over the materialized ``search-index``
commit view. It loads ``index/manifest.json``, ``index/documents.jsonl``, and
``index/vectors.jsonl`` from ``$INDEX_DIR`` (default ``/sandman/in/index``),
validates the manifest/schema/model/checksums, builds an in-memory exact
cosine index, and serves the v1 JSON API:

    GET /healthz
    GET /v1/status
    GET /v1/search?q=<text>&k=<1..50>&minScore=<0..1>
    GET /v1/documents/{documentId}
    GET /v1/index/manifest
    GET /metrics

A background reloader watches the materialized directory. A new valid index
is swapped atomically; an invalid/partial index is rejected and the last valid
index keeps serving while health/status report the error, so promotion and
rollback of ``search-index@production`` are picked up without a restart.
"""

from __future__ import annotations

import argparse
import datetime
import hashlib
import json
import math
import os
import pathlib
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = pathlib.Path(__file__).resolve().parents[1]
DEFAULT_INDEX_DIR = "/sandman/in/index"
DEFAULT_REGISTRY = ROOT / "models" / "embedding-models.json"
INDEX_FORMAT = "reference-index-v1"
QUERY_MAX_CHARS = 1024
DEFAULT_K = 10
MAX_K = 50
PREVIEW_MAX_CHARS = 256
REQUIRED_MODEL_FIELDS = (
    "name",
    "revision",
    "dim",
    "preprocessingVersion",
    "weightsSha256",
    "tokenizerSha256",
)
BUCKETS = (
    ("le_1", 1.0),
    ("le_5", 5.0),
    ("le_25", 25.0),
    ("le_100", 100.0),
)


class LoadError(Exception):
    def __init__(self, code: str, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.message = message


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def index_payload_digest(documents_bytes: bytes, vectors_bytes: bytes) -> str:
    lines = []
    for name, data in (("documents.jsonl", documents_bytes), ("vectors.jsonl", vectors_bytes)):
        lines.append(f"{name}\t{len(data)}\t{sha256_bytes(data)}\n")
    return sha256_bytes("".join(lines).encode("utf-8"))


def parse_jsonl(data: bytes, label: str) -> list[dict]:
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise LoadError("index_invalid", f"{label}: invalid UTF-8 ({exc})") from exc
    records: list[dict] = []
    for number, line in enumerate(text.splitlines(), start=1):
        if not line.strip():
            continue
        try:
            record = json.loads(line)
        except json.JSONDecodeError as exc:
            raise LoadError("index_invalid", f"{label} line {number}: invalid JSON ({exc})") from exc
        if not isinstance(record, dict):
            raise LoadError("index_invalid", f"{label} line {number}: record is not an object")
        records.append(record)
    return records


def validate_model(model: object) -> dict:
    if not isinstance(model, dict):
        raise LoadError("index_invalid", "manifest.model must be an object")
    for field in REQUIRED_MODEL_FIELDS:
        if field not in model:
            raise LoadError("index_invalid", f"manifest.model missing {field}")
    dim = model.get("dim")
    if not isinstance(dim, int) or isinstance(dim, bool) or dim < 1:
        raise LoadError("index_invalid", "manifest.model.dim must be a positive integer")
    return {field: model[field] for field in REQUIRED_MODEL_FIELDS}


def read_index_files(index_root: pathlib.Path) -> tuple[bytes, bytes, bytes]:
    manifest_path = index_root / "manifest.json"
    documents_path = index_root / "documents.jsonl"
    vectors_path = index_root / "vectors.jsonl"
    for path in (manifest_path, documents_path, vectors_path):
        if not path.is_file():
            raise LoadError("index_unavailable", f"missing {path.name}")
    try:
        return manifest_path.read_bytes(), documents_path.read_bytes(), vectors_path.read_bytes()
    except OSError as exc:
        raise LoadError("index_unavailable", f"cannot read index files: {exc}") from exc


def load_model_artifacts(registry_path: pathlib.Path, manifest_model: dict) -> tuple[dict, bytes, dict]:
    try:
        sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
        import embed as embed_ref  # type: ignore
    except Exception as exc:  # pragma: no cover - deployment/packaging failure
        raise LoadError("model_unavailable", f"embedding module unavailable: {exc}") from exc
    try:
        registry = embed_ref.load_registry(registry_path)
        entry = embed_ref.select_model(registry, manifest_model["name"], registry_path)
    except Exception as exc:
        raise LoadError("model_unavailable", f"model {manifest_model['name']!r} unavailable: {exc}") from exc
    for field in ("revision", "dim", "preprocessingVersion", "weightsSha256", "tokenizerSha256"):
        if entry.get(field) != manifest_model.get(field):
            raise LoadError("model_mismatch", f"registry model {field} differs from index manifest")
    try:
        weights, tokenizer = embed_ref.load_artifacts(entry, registry_path)
    except Exception as exc:
        raise LoadError("model_unavailable", f"model artifacts invalid: {exc}") from exc
    return entry, weights, tokenizer


def validate_index(manifest: object, documents_bytes: bytes, vectors_bytes: bytes,
                   documents: list[dict], vectors: list[dict]) -> dict:
    if not isinstance(manifest, dict):
        raise LoadError("index_invalid", "manifest is not a JSON object")
    if manifest.get("schemaVersion") != 1:
        raise LoadError("index_invalid", "manifest.schemaVersion must be 1")
    if manifest.get("indexFormat") != INDEX_FORMAT:
        raise LoadError("index_invalid", f"manifest.indexFormat must be {INDEX_FORMAT}")
    model = validate_model(manifest.get("model"))
    dim = model["dim"]
    if manifest.get("documentsSha256") != sha256_bytes(documents_bytes):
        raise LoadError("index_invalid", "manifest.documentsSha256 mismatch")
    if manifest.get("vectorsSha256") != sha256_bytes(vectors_bytes):
        raise LoadError("index_invalid", "manifest.vectorsSha256 mismatch")
    if manifest.get("indexDigest") != index_payload_digest(documents_bytes, vectors_bytes):
        raise LoadError("index_invalid", "manifest.indexDigest mismatch")
    if manifest.get("documentCount") != len({r.get("documentId") for r in documents}):
        raise LoadError("index_invalid", "manifest.documentCount mismatch")
    if manifest.get("chunkCount") != len(documents) or manifest.get("chunkCount") != len(vectors):
        raise LoadError("index_invalid", "manifest.chunkCount mismatch")
    if not manifest.get("indexCommit"):
        raise LoadError("index_invalid", "manifest.indexCommit missing")

    documents_by_chunk: dict[str, dict] = {}
    by_document: dict[str, dict] = {}
    previous_key: tuple[str, int] | None = None
    for position, record in enumerate(documents):
        doc_id = record.get("documentId")
        chunk_id = record.get("chunkId")
        ordinal = record.get("ordinal")
        if not isinstance(doc_id, str) or not doc_id or not isinstance(chunk_id, str) or not chunk_id:
            raise LoadError("index_invalid", f"documents record {position} missing identity")
        if isinstance(ordinal, bool) or not isinstance(ordinal, int) or ordinal < 0:
            raise LoadError("index_invalid", f"documents chunk {chunk_id} invalid ordinal")
        key = (doc_id, ordinal)
        if previous_key is not None and key <= previous_key:
            raise LoadError("index_invalid", "documents are not sorted by (documentId, ordinal)")
        previous_key = key
        text = record.get("text")
        if not isinstance(text, str):
            raise LoadError("index_invalid", f"documents chunk {chunk_id} missing text")
        if record.get("contentSha256") != sha256_bytes(text.encode("utf-8")):
            raise LoadError("index_invalid", f"documents chunk {chunk_id} contentSha256 mismatch")
        source_path = record.get("sourcePath")
        if not isinstance(source_path, str) or not source_path:
            raise LoadError("index_invalid", f"documents chunk {chunk_id} missing sourcePath")
        if chunk_id in documents_by_chunk:
            raise LoadError("index_invalid", f"duplicate chunkId {chunk_id}")
        documents_by_chunk[chunk_id] = record
        doc_entry = by_document.get(doc_id)
        if doc_entry is None:
            doc_entry = {
                "documentId": doc_id,
                "sourcePath": source_path,
                "chunks": [],
            }
            by_document[doc_id] = doc_entry
        doc_entry["chunks"].append(
            {
                "chunkId": chunk_id,
                "ordinal": ordinal,
                "startOffset": record.get("startOffset"),
                "endOffset": record.get("endOffset"),
                "contentSha256": record.get("contentSha256"),
                "text": text,
            }
        )

    vectors_by_chunk: dict[str, list[float]] = {}
    vector_order: list[str] = []
    previous_vector_key: tuple[str, int] | None = None
    for position, record in enumerate(vectors):
        chunk_id = record.get("chunkId")
        doc_id = record.get("documentId")
        ordinal = record.get("ordinal")
        if not isinstance(chunk_id, str) or not chunk_id or not isinstance(doc_id, str) or not doc_id:
            raise LoadError("index_invalid", f"vectors record {position} missing identity")
        if isinstance(ordinal, bool) or not isinstance(ordinal, int) or ordinal < 0:
            raise LoadError("index_invalid", f"vectors chunk {chunk_id} invalid ordinal")
        key = (doc_id, ordinal)
        if previous_vector_key is not None and key <= previous_vector_key:
            raise LoadError("index_invalid", "vectors are not sorted by (documentId, ordinal)")
        previous_vector_key = key
        document_record = documents_by_chunk.get(chunk_id)
        if document_record is None or document_record.get("documentId") != doc_id or document_record.get("ordinal") != ordinal:
            raise LoadError("index_invalid", f"vectors chunk {chunk_id} has no matching document record")
        vector = record.get("vector")
        if not isinstance(vector, list) or len(vector) != dim:
            raise LoadError("index_invalid", f"vectors chunk {chunk_id} vector dimension invalid")
        if not all(isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(float(v))
                   for v in vector):
            raise LoadError("index_invalid", f"vectors chunk {chunk_id} non-finite value")
        values = [float(v) for v in vector]
        norm = math.sqrt(sum(v * v for v in values))
        record_norm = record.get("norm")
        if not isinstance(record_norm, (int, float)) or isinstance(record_norm, bool):
            raise LoadError("index_invalid", f"vectors chunk {chunk_id} missing norm")
        if round(norm, 6) != round(float(record_norm), 6):
            raise LoadError("index_invalid", f"vectors chunk {chunk_id} norm mismatch")
        if any(abs(v) > 0 for v in values) and abs(norm - 1.0) > 1e-3:
            raise LoadError("index_invalid", f"vectors chunk {chunk_id} not L2-normalized")
        if chunk_id in vectors_by_chunk:
            raise LoadError("index_invalid", f"duplicate vector chunkId {chunk_id}")
        vectors_by_chunk[chunk_id] = values
        vector_order.append(chunk_id)
    for chunk_id in sorted(set(documents_by_chunk) - set(vectors_by_chunk)):
        raise LoadError("index_invalid", f"missing vector for chunk {chunk_id}")

    for doc_entry in by_document.values():
        doc_entry["chunks"].sort(key=lambda item: item["ordinal"])

    manifest_out = {
        "schemaVersion": manifest.get("schemaVersion"),
        "indexFormat": manifest.get("indexFormat"),
        "model": model,
        "documentCount": manifest.get("documentCount"),
        "chunkCount": manifest.get("chunkCount"),
        "documentsSha256": manifest.get("documentsSha256"),
        "vectorsSha256": manifest.get("vectorsSha256"),
        "indexDigest": manifest.get("indexDigest"),
        "sourceEmbedCommit": manifest.get("sourceEmbedCommit", ""),
        "indexCommit": manifest.get("indexCommit", ""),
        "builderVersion": manifest.get("builderVersion", ""),
    }
    return {
        "manifest": manifest_out,
        "model": model,
        "documents": documents,
        "documents_by_chunk": documents_by_chunk,
        "by_document": by_document,
        "vectors_by_chunk": vectors_by_chunk,
        "vector_order": vector_order,
    }


class IndexHolder:
    def __init__(self, index_root: pathlib.Path, registry_path: pathlib.Path,
                 reload_interval_ms: int) -> None:
        self.index_root = index_root / "index"
        self.registry_path = registry_path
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
        try:
            manifest_bytes, documents_bytes, vectors_bytes = read_index_files(self.index_root)
        except LoadError:
            raise
        signature = sha256_bytes(
            len(manifest_bytes).to_bytes(8, "big") + manifest_bytes
            + len(documents_bytes).to_bytes(8, "big") + documents_bytes
            + len(vectors_bytes).to_bytes(8, "big") + vectors_bytes
        )
        try:
            manifest = json.loads(manifest_bytes.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise LoadError("index_invalid", f"manifest is not valid JSON: {exc}") from exc
        documents = parse_jsonl(documents_bytes, "documents.jsonl")
        vectors = parse_jsonl(vectors_bytes, "vectors.jsonl")
        index = validate_index(manifest, documents_bytes, vectors_bytes, documents, vectors)
        entry, weights, tokenizer = load_model_artifacts(self.registry_path, index["model"])
        index["registry_entry"] = entry
        index["weights"] = weights
        index["tokenizer"] = tokenizer
        return index, signature

    def reload_once(self) -> None:
        try:
            index, signature = self._load_once()
        except LoadError as exc:
            with self.lock:
                previous_error = self.error
                self.error = {"code": exc.code, "error": exc.message}
                changed = previous_error is None or previous_error.get("code") != exc.code or previous_error.get("error") != exc.message
                if changed:
                    self.load_errors += 1
            return
        except Exception as exc:  # unexpected internal failure must not kill the reloader
            with self.lock:
                previous_error = self.error
                self.error = {"code": "index_invalid", "error": f"unexpected load failure: {exc}"}
                if previous_error is None or previous_error.get("error") != self.error["error"]:
                    self.load_errors += 1
            return
        with self.lock:
            should_swap = self.current is None or signature != self.loaded_signature
            if should_swap:
                self.current = index
                self.loaded_signature = signature
                self.generation += 1
                self.loaded_at = utc_now()
            self.error = None

    def start(self) -> None:
        self.reload_once()
        self._thread = threading.Thread(target=self._run, name="index-reloader", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()

    def _run(self) -> None:
        while not self._stop.wait(self.reload_interval):
            self.reload_once()


def utc_now() -> str:
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


class Metrics:
    ROUTES = ("healthz", "status", "search", "documents", "manifest", "metrics", "other")
    ERROR_CODES = (
        "invalid_query",
        "document_not_found",
        "index_unavailable",
        "index_invalid",
        "not_found",
        "method_not_allowed",
        "internal_error",
    )

    def __init__(self) -> None:
        self.lock = threading.Lock()
        self.requests = {route: 0 for route in self.ROUTES}
        self.total_requests = 0
        self.errors = {code: 0 for code in self.ERROR_CODES}
        self.total_errors = 0
        self.search_count = 0
        self.search_sum_ms = 0.0
        self.search_buckets = {name: 0 for name, _limit in BUCKETS}
        self.search_over = 0

    def record_request(self, route: str) -> None:
        if route not in self.requests:
            route = "other"
        with self.lock:
            self.total_requests += 1
            self.requests[route] += 1

    def record_error(self, code: str) -> None:
        if code not in self.errors:
            code = "internal_error"
        with self.lock:
            self.total_errors += 1
            self.errors[code] += 1

    def record_search_latency(self, elapsed_ms: float) -> None:
        with self.lock:
            self.search_count += 1
            self.search_sum_ms += elapsed_ms
            for name, limit in BUCKETS:
                if elapsed_ms <= limit:
                    self.search_buckets[name] += 1
                    break
            else:
                self.search_over += 1

    def snapshot(self, holder: IndexHolder) -> dict:
        state = holder.status_snapshot()
        with self.lock:
            requests = dict(self.requests)
            errors = dict(self.errors)
            latency = {
                "count": self.search_count,
                "sum": round(self.search_sum_ms, 3),
                "buckets": dict(self.search_buckets),
                "gt_100": self.search_over,
            }
            total_requests = self.total_requests
            total_errors = self.total_errors
        current = state["current"]
        return {
            "schemaVersion": 1,
            "requests": {"total": total_requests, **requests},
            "errors": {"total": total_errors, **errors},
            "index": {
                "generation": state["generation"],
                "loaded": current is not None,
                "loadErrors": state["load_errors"],
                "loadedIndexCommit": current["manifest"]["indexCommit"] if current else "",
                "loadedAt": state["loaded_at"],
            },
            "searchLatencyMs": latency,
        }


def error_payload(code: str, message: str) -> dict:
    return {"error": message, "code": code, "schemaVersion": 1}


def parse_query_params(raw_path: str) -> tuple[str, dict[str, list[str]]]:
    parsed = urllib.parse.urlsplit(raw_path)
    return urllib.parse.unquote(parsed.path), urllib.parse.parse_qs(parsed.query, keep_blank_values=True)


def validate_search_params(params: dict[str, list[str]]) -> tuple[str, int, float] | tuple[None, None, None]:
    values = params.get("q")
    if not values or values[0] == "" or len(values[0]) > QUERY_MAX_CHARS:
        return None, None, None
    query = values[0]
    k = DEFAULT_K
    if "k" in params:
        raw_k = params["k"][0]
        if not raw_k.isdigit():
            return None, None, None
        k = int(raw_k)
        if k < 1 or k > MAX_K:
            return None, None, None
    min_score = 0.0
    if "minScore" in params:
        try:
            min_score = float(params["minScore"][0])
        except (TypeError, ValueError):
            return None, None, None
        if not math.isfinite(min_score) or min_score < 0.0 or min_score > 1.0:
            return None, None, None
    return query, k, min_score


def embed_query(query: str, index: dict) -> list[float]:
    import embed as embed_ref  # type: ignore

    entry = index["registry_entry"]
    tokens = embed_ref.tokenize(query, index["tokenizer"], int(entry["maxTokens"]))
    return embed_ref.infer_vector(tokens, index["weights"], int(index["model"]["dim"]))


def cosine_score(left: list[float], right: list[float]) -> float:
    total = 0.0
    for a, b in zip(left, right):
        total += float(a) * float(b)
    rounded = round(total, 6)
    return 0.0 if rounded == 0 else rounded


def search_index(index: dict, query: str, k: int, min_score: float) -> list[dict]:
    query_vector = embed_query(query, index)
    scored: list[tuple[float, str]] = []
    for chunk_id in index["vector_order"]:
        score = cosine_score(query_vector, index["vectors_by_chunk"][chunk_id])
        if score < min_score:
            continue
        scored.append((score, chunk_id))
    scored.sort(key=lambda item: (-item[0], item[1]))
    results = []
    for score, chunk_id in scored[:k]:
        record = index["documents_by_chunk"][chunk_id]
        results.append(
            {
                "chunkId": chunk_id,
                "documentId": record["documentId"],
                "ordinal": record["ordinal"],
                "score": score,
                "textPreview": record["text"][:PREVIEW_MAX_CHARS],
                "sourcePath": record["sourcePath"],
            }
        )
    return results


class SearchHandler(BaseHTTPRequestHandler):
    server_version = "sandman-search-api/1"
    protocol_version = "HTTP/1.1"

    def log_message(self, format: str, *args: object) -> None:
        return

    def _send_json(self, status: int, payload: object, *, raw: bytes | None = None) -> None:
        body = raw if raw is not None else (json.dumps(payload, sort_keys=True, ensure_ascii=False) + "\n").encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _send_error(self, status: int, code: str, message: str, metrics: Metrics) -> None:
        metrics.record_error(code)
        self._send_json(status, error_payload(code, message))

    def do_GET(self) -> None:  # noqa: N802 - BaseHTTPRequestHandler API
        start = time.perf_counter()
        path, params = parse_query_params(self.path)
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
                self._send_json(200, metrics.snapshot(holder))
            else:
                self._send_error(404, "not_found", "no such route", metrics)
        except Exception as exc:  # never leak a traceback body
            self._send_error(500, "internal_error", f"internal error: {type(exc).__name__}", metrics)
        finally:
            metrics.record_request(route)
            if route == "search":
                metrics.record_search_latency((time.perf_counter() - start) * 1000.0)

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
            metrics.record_error(code)
            self._send_json(503, error_payload(code, message))
            return
        manifest = current["manifest"]
        body = {
            "schemaVersion": 1,
            "indexCommit": manifest["indexCommit"],
            "sourceEmbedCommit": manifest["sourceEmbedCommit"],
            "model": {
                "name": current["model"]["name"],
                "revision": current["model"]["revision"],
                "dim": current["model"]["dim"],
            },
            "documentCount": manifest["documentCount"],
            "chunkCount": manifest["chunkCount"],
            "indexDigest": manifest["indexDigest"],
            "loadedAt": state["loaded_at"],
            "state": "degraded" if state["error"] else "ready",
        }
        if state["error"]:
            body["code"] = state["error"]["code"]
            body["error"] = state["error"]["error"]
        self._send_json(200, body)

    def _handle_search(self, holder: IndexHolder, metrics: Metrics,
                       params: dict[str, list[str]]) -> None:
        query, k, min_score = validate_search_params(params)
        if query is None:
            self._send_error(400, "invalid_query", "invalid query, k, or minScore parameter", metrics)
            return
        state = holder.status_snapshot()
        current = state["current"]
        if current is None:
            code = (state["error"] or {}).get("code", "index_unavailable")
            message = (state["error"] or {}).get("error", "no valid index loaded")
            self._send_error(503, code, message, metrics)
            return
        try:
            results = search_index(current, query, k, min_score)
        except Exception:
            self._send_error(500, "internal_error", "query embedding failed", metrics)
            return
        model = current["model"]
        self._send_json(
            200,
            {
                "schemaVersion": 1,
                "query": query,
                "k": k,
                "modelVersion": f"{model['name']}@{model['revision']}",
                "indexCommit": current["manifest"]["indexCommit"],
                "results": results,
            },
        )

    def _handle_document(self, holder: IndexHolder, metrics: Metrics, raw_id: str) -> None:
        document_id = urllib.parse.unquote(raw_id)
        state = holder.status_snapshot()
        current = state["current"]
        if current is None:
            code = (state["error"] or {}).get("code", "index_unavailable")
            message = (state["error"] or {}).get("error", "no valid index loaded")
            self._send_error(503, code, message, metrics)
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
                "chunkCount": len(entry["chunks"]),
                "chunks": entry["chunks"],
            },
        )

    def _handle_manifest(self, holder: IndexHolder, metrics: Metrics) -> None:
        state = holder.status_snapshot()
        current = state["current"]
        if current is None:
            code = (state["error"] or {}).get("code", "index_unavailable")
            message = (state["error"] or {}).get("error", "no valid index loaded")
            self._send_error(503, code, message, metrics)
            return
        self._send_json(200, current["manifest"])


class SearchServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, address: tuple[str, int], holder: IndexHolder, metrics: Metrics) -> None:
        super().__init__(address, SearchHandler)
        self.holder = holder
        self.metrics = metrics


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="document-intelligence live search API")
    parser.add_argument("--index-dir", default=None, help="materialized index view root (default $INDEX_DIR)")
    parser.add_argument("--registry", default=None, help="model registry JSON path")
    parser.add_argument("--host", default=None, help="bind host (default $BIND_HOST or 0.0.0.0)")
    parser.add_argument("--port", type=int, default=None, help="internal listen port")
    parser.add_argument("--reload-interval-ms", type=int, default=None, help="index reload poll interval")
    args = parser.parse_args(argv)

    index_dir = pathlib.Path(args.index_dir or os.environ.get("INDEX_DIR") or DEFAULT_INDEX_DIR)
    registry_path = pathlib.Path(
        args.registry
        or os.environ.get("EMBED_MODEL_REGISTRY")
        or os.environ.get("MODEL_REGISTRY")
        or str(DEFAULT_REGISTRY)
    )
    host = args.host or os.environ.get("BIND_HOST") or "0.0.0.0"
    port_text = os.environ.get("SERVICE_INTERNAL_PORT") or str(args.port or 8080)
    try:
        port = int(port_text)
    except ValueError:
        print(f"search_api: invalid port {port_text!r}", file=sys.stderr)
        return 2
    reload_ms_text = str(args.reload_interval_ms or os.environ.get("INDEX_RELOAD_INTERVAL_MS") or "100")
    try:
        reload_ms = int(reload_ms_text)
    except ValueError:
        reload_ms = 100

    holder = IndexHolder(index_dir, registry_path, reload_ms)
    holder.start()
    metrics = Metrics()
    try:
        server = SearchServer((host, port), holder, metrics)
    except OSError as exc:
        print(f"search_api: cannot bind {host}:{port}: {exc}", file=sys.stderr)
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
