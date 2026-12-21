#!/usr/bin/env python3
"""Deterministic JSONL and manifest reference transform (embed-v1).

This is the pinned CPU-reference oracle for the tiny deterministic
``mini-embed`` model artifacts.  It verifies model/tokenizer artifact SHA-256
digests fail-closed, performs deterministic tokenization + fixed float32
inference, L2-normalizes, quantizes to 6 decimal places (round-half-even),
and writes ``embeddings.jsonl`` plus ``embeddings.manifest.json``.

An optional on-disk embedding cache (``EMBED_CACHE_DIR``/``--cache-dir``) is
keyed by the documented cache namespace tuple including model revision,
weights/tokenizer hashes, preprocessing version, chunker version, and chunkId,
so model v2 never reuses v1 vectors.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import pathlib
import re
import shutil
import struct
import sys
import unicodedata

ROOT = pathlib.Path(__file__).resolve().parents[1]
DEFAULT_INPUT = "/sandman/in/chunks"
DEFAULT_MODEL = "mini-embed-v1"
DEFAULT_REGISTRY = ROOT / "models" / "embedding-models.json"
CACHE_KEY_VERSION = "embed-v1"
BUCKETS = 32


class DatumError(Exception):
    def __init__(self, reason: str, detail: str = "") -> None:
        super().__init__(detail or reason)
        self.reason = reason
        self.detail = detail


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def compact_json(document: object) -> str:
    return json.dumps(document, sort_keys=True, separators=(",", ":"), ensure_ascii=False) + "\n"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_registry(path: pathlib.Path) -> dict:
    try:
        registry = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise DatumError("model_registry_invalid", str(exc)) from exc
    if not isinstance(registry, dict) or registry.get("schemaVersion") != 1:
        raise DatumError("model_registry_invalid", "unsupported model registry")
    models = registry.get("models")
    if not isinstance(models, list):
        raise DatumError("model_registry_invalid", "registry models must be a list")
    return registry


def select_model(registry: dict, name: str, registry_path: pathlib.Path) -> dict:
    for entry in registry["models"]:
        if isinstance(entry, dict) and entry.get("name") == name:
            required = [
                "name",
                "revision",
                "dim",
                "dtype",
                "normalized",
                "maxTokens",
                "preprocessingVersion",
                "weightsFile",
                "tokenizerFile",
                "weightsSha256",
                "tokenizerSha256",
            ]
            for key in required:
                if key not in entry:
                    raise DatumError("model_registry_invalid", f"model entry missing {key}")
            if entry.get("dtype") != "float32":
                raise DatumError("model_unsupported_dtype", str(entry.get("dtype")))
            return entry
    raise DatumError("model_not_found", name)


def load_artifacts(entry: dict, registry_path: pathlib.Path) -> tuple[bytes, dict]:
    base = registry_path.parent
    weights_path = (base / entry["weightsFile"]).resolve()
    tokenizer_path = (base / entry["tokenizerFile"]).resolve()
    if not weights_path.is_file():
        raise DatumError("model_artifact_missing", str(entry["weightsFile"]))
    if not tokenizer_path.is_file():
        raise DatumError("model_artifact_missing", str(entry["tokenizerFile"]))
    weights = weights_path.read_bytes()
    tokenizer_bytes = tokenizer_path.read_bytes()
    if sha256_hex(weights) != entry["weightsSha256"]:
        raise DatumError("model_artifact_mismatch", "weights SHA-256 mismatch")
    if sha256_hex(tokenizer_bytes) != entry["tokenizerSha256"]:
        raise DatumError("model_artifact_mismatch", "tokenizer SHA-256 mismatch")
    try:
        tokenizer = json.loads(tokenizer_bytes.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise DatumError("model_artifact_invalid", str(exc)) from exc
    dim = int(entry["dim"])
    expected = dim * BUCKETS * 4
    if len(weights) != expected:
        raise DatumError("model_artifact_invalid", f"weights length {len(weights)} != {expected}")
    return weights, tokenizer


def model_metadata(entry: dict) -> dict:
    return {
        "name": entry["name"],
        "revision": entry["revision"],
        "dim": int(entry["dim"]),
        "preprocessingVersion": entry["preprocessingVersion"],
        "weightsSha256": entry["weightsSha256"],
        "tokenizerSha256": entry["tokenizerSha256"],
    }


def tokenize(text: str, tokenizer: dict, max_tokens: int) -> list[str]:
    if tokenizer.get("unicodeNormalization") == "NFC":
        text = unicodedata.normalize("NFC", text)
    if tokenizer.get("lowercase"):
        text = text.lower()
    pattern = tokenizer.get("pattern")
    if not isinstance(pattern, str) or not pattern:
        raise DatumError("model_artifact_invalid", "tokenizer pattern missing")
    tokens = re.findall(pattern, text, re.UNICODE)
    return tokens[:max_tokens]


def infer_vector(tokens: list[str], weights: bytes, dim: int) -> list[float]:
    acc = [0.0] * dim
    for token in tokens:
        digest = hashlib.sha256(token.encode("utf-8")).digest()
        bucket = int.from_bytes(digest[0:4], "big") % BUCKETS
        sign = 1.0 if (digest[4] & 1) else -1.0
        for i in range(dim):
            offset = (i * BUCKETS + bucket) * 4
            value = struct.unpack_from("<f", weights, offset)[0]
            acc[i] += sign * float(value)
    norm = math.sqrt(sum(v * v for v in acc))
    if norm == 0.0:
        return [0.0] * dim
    quantized: list[float] = []
    for value in acc:
        rounded = round(value / norm, 6)
        if rounded == 0:
            rounded = 0.0
        quantized.append(rounded)
    return quantized


def vector_norm(vector: list[float]) -> float:
    norm = math.sqrt(sum(v * v for v in vector))
    return 0.0 if norm == 0 else round(norm, 6)


def vector_sha256(meta: dict, chunk_id: str, vector: list[float]) -> str:
    payload = json.dumps(
        {
            "chunkId": chunk_id,
            "model": meta,
            "vector": [f"{v:.6f}" for v in vector],
        },
        sort_keys=True,
        separators=(",", ":"),
        ensure_ascii=False,
    )
    return sha256_hex(payload.encode("utf-8"))


def cache_key(meta: dict, chunker_version: str, chunk_id: str) -> str:
    payload = json.dumps(
        [
            meta["name"],
            meta["revision"],
            meta["weightsSha256"],
            meta["tokenizerSha256"],
            meta["preprocessingVersion"],
            chunker_version,
            chunk_id,
        ],
        separators=(",", ":"),
        ensure_ascii=False,
    )
    return sha256_hex(payload.encode("utf-8"))


def cached_vector(cache_dir: pathlib.Path | None, key: str, dim: int) -> list[float] | None:
    if cache_dir is None:
        return None
    path = cache_dir / f"{key}.json"
    if not path.is_file():
        return None
    try:
        doc = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None
    if not isinstance(doc, dict) or doc.get("dim") != dim or not isinstance(doc.get("vector"), list):
        return None
    vector = doc["vector"]
    if len(vector) != dim or not all(isinstance(v, (int, float)) and math.isfinite(float(v)) for v in vector):
        return None
    return [float(v) for v in vector]


def store_vector(cache_dir: pathlib.Path | None, key: str, dim: int, vector: list[float]) -> None:
    if cache_dir is None:
        return
    cache_dir.mkdir(parents=True, exist_ok=True)
    path = cache_dir / f"{key}.json"
    path.write_text(
        compact_json({"dim": dim, "vector": vector}),
        encoding="utf-8",
        newline="\n",
    )


def embed_document(
    doc_dir: pathlib.Path,
    doc_id: str,
    out_root: pathlib.Path,
    entry: dict,
    weights: bytes,
    tokenizer: dict,
    cache_dir: pathlib.Path | None,
    stats: dict[str, int],
) -> None:
    chunks_path = doc_dir / "chunks.jsonl"
    manifest_path = doc_dir / "chunks.manifest.json"
    if not chunks_path.is_file() or not manifest_path.is_file():
        raise DatumError("missing_chunks", "document directory lacks chunks.jsonl/chunks.manifest.json")
    try:
        chunk_manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise DatumError("invalid_chunks", str(exc)) from exc
    if not isinstance(chunk_manifest, dict) or chunk_manifest.get("documentId") != doc_id:
        raise DatumError("invalid_chunks", "chunks manifest documentId mismatch")
    source_sha = chunk_manifest.get("sourceSha256")
    if not isinstance(source_sha, str) or len(source_sha) != 64:
        raise DatumError("invalid_chunks", "invalid chunks manifest sourceSha256")
    chunks: list[dict] = []
    for line in chunks_path.read_text(encoding="utf-8").splitlines():
        if not line.strip():
            continue
        try:
            chunk = json.loads(line)
        except json.JSONDecodeError as exc:
            raise DatumError("invalid_chunks", str(exc)) from exc
        if not isinstance(chunk, dict):
            raise DatumError("invalid_chunks", "chunk record is not an object")
        chunks.append(chunk)
    chunks.sort(key=lambda item: int(item.get("ordinal", -1)))
    if not chunks:
        raise DatumError("invalid_chunks", "no chunks to embed")
    for expected_ordinal, chunk in enumerate(chunks):
        if chunk.get("documentId") != doc_id or chunk.get("ordinal") != expected_ordinal:
            raise DatumError("invalid_chunks", "chunk ordinal/document mismatch")
        chunk_id = chunk.get("chunkId")
        text = chunk.get("text")
        if not isinstance(chunk_id, str) or not isinstance(text, str):
            raise DatumError("invalid_chunks", "chunk missing chunkId/text")
        if sha256_hex(text.encode("utf-8")) != chunk.get("contentSha256"):
            raise DatumError("invalid_chunks", "chunk contentSha256 mismatch")
        chunker = chunk.get("chunker")
        if not isinstance(chunker, dict) or not chunker.get("name"):
            raise DatumError("invalid_chunks", "chunk chunker metadata missing")

    meta = model_metadata(entry)
    dim = int(entry["dim"])
    max_tokens = int(entry["maxTokens"])
    records: list[dict] = []
    for chunk in chunks:
        chunk_id = chunk["chunkId"]
        chunker_version = chunk["chunker"]["name"]
        key = cache_key(meta, chunker_version, chunk_id)
        vector = cached_vector(cache_dir, key, dim)
        if vector is not None:
            stats["hits"] += 1
        else:
            stats["misses"] += 1
            tokens = tokenize(chunk["text"], tokenizer, max_tokens)
            vector = infer_vector(tokens, weights, dim)
            store_vector(cache_dir, key, dim, vector)
        if not all(math.isfinite(v) for v in vector):
            raise DatumError("non_finite_vector", "vector contains non-finite value")
        record = {
            "schemaVersion": 1,
            "chunkId": chunk_id,
            "documentId": doc_id,
            "ordinal": chunk["ordinal"],
            "model": meta,
            "vector": vector,
            "vectorSha256": vector_sha256(meta, chunk_id, vector),
            "norm": vector_norm(vector),
        }
        records.append(record)

    embeddings_bytes = "".join(compact_json(record) for record in records).encode("utf-8")
    manifest = {
        "documentId": doc_id,
        "sourceSha256": source_sha,
        "model": meta,
        "chunkCount": len(chunks),
        "embeddingCount": len(records),
        "dim": dim,
        "embeddingsSha256": sha256_hex(embeddings_bytes),
        "cacheKeyVersion": CACHE_KEY_VERSION,
    }
    doc_out = out_root / "docs" / doc_id
    if doc_out.exists():
        shutil.rmtree(doc_out)
    doc_out.mkdir(parents=True, exist_ok=True)
    (doc_out / "embeddings.jsonl").write_bytes(embeddings_bytes)
    (doc_out / "embeddings.manifest.json").write_text(canonical_json(manifest), encoding="utf-8", newline="\n")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic embed-v1 reference transform")
    parser.add_argument("--input", default=None, help="datum input directory (default $chunks)")
    parser.add_argument("--out", default=None, help="output directory (default $OUT or /sandman/out)")
    parser.add_argument("--model", default=None, help="model name (default $EMBED_MODEL or mini-embed-v1)")
    parser.add_argument("--registry", default=None, help="model registry JSON path")
    parser.add_argument("--device", default=None, help="logical device selection (cpu/gpu)")
    parser.add_argument("--cache-dir", default=None, help="optional embedding cache directory")
    parser.add_argument("--cache-stats", default=None, help="optional JSON path for cache hit/miss counts")
    args = parser.parse_args(argv)

    input_root = pathlib.Path(args.input or os.environ.get("chunks") or DEFAULT_INPUT)
    out_root = pathlib.Path(args.out or os.environ.get("OUT") or "/sandman/out")
    registry_path = pathlib.Path(args.registry or os.environ.get("EMBED_MODEL_REGISTRY") or DEFAULT_REGISTRY)
    model_name = args.model or os.environ.get("EMBED_MODEL") or DEFAULT_MODEL
    device = (args.device or os.environ.get("EMBED_DEVICE") or "cpu").lower()
    if device not in ("cpu", "gpu"):
        print(f"ERROR reason=invalid_device document=- detail={device}", file=sys.stderr)
        return 2
    cache_text = args.cache_dir or os.environ.get("EMBED_CACHE_DIR")
    cache_dir = pathlib.Path(cache_text) if cache_text else None
    stats = {"hits": 0, "misses": 0}

    try:
        registry = load_registry(registry_path)
        entry = select_model(registry, model_name, registry_path)
        weights, tokenizer = load_artifacts(entry, registry_path)
    except DatumError as exc:
        print(f"ERROR reason={exc.reason} document=-", file=sys.stderr)
        if exc.detail:
            print(f"detail: {exc.detail}", file=sys.stderr)
        return 2

    docs_root = input_root / "docs"
    if not docs_root.is_dir():
        print("ERROR reason=missing_docs_dir document=-", file=sys.stderr)
        return 2
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("ERROR reason=no_documents document=-", file=sys.stderr)
        return 2

    failures = 0
    for doc_dir in doc_dirs:
        doc_id = doc_dir.name
        try:
            embed_document(doc_dir, doc_id, out_root, entry, weights, tokenizer, cache_dir, stats)
        except DatumError as exc:
            failures += 1
            print(f"ERROR reason={exc.reason} document={doc_id}", file=sys.stderr)
        except Exception as exc:
            failures += 1
            print(f"ERROR reason=internal_error document={doc_id}", file=sys.stderr)
            print(f"detail: {exc}", file=sys.stderr)

    stats_path = args.cache_stats or os.environ.get("EMBED_CACHE_STATS")
    if stats_path:
        path = pathlib.Path(stats_path)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(canonical_json({"schemaVersion": 1, "model": model_name, "device": device, **stats}), encoding="utf-8", newline="\n")
    return 2 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
