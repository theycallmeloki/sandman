#!/usr/bin/env python3
"""Deterministic search-index reference transform (reference-index-v1).

Reads the upstream stage output trees (embeddings + manifests from
``$embeddings``, chunks from ``$chunks``, normalized documents from
``$normalized``; the latter two default to the embedding tree for a merged
local view) and writes a single sorted, model-specific index under
``$OUT/index``:

* ``index/manifest.json`` - model identity, counts, content hashes, source and
  index commit identities, builder version.
* ``index/documents.jsonl`` - one sorted chunk/document metadata record per
  chunk (no vectors).
* ``index/vectors.jsonl`` - one sorted vector record per chunk.
* ``index/schema.json`` - JSON Schema for the manifest record.

The transform fails closed (exit 2, stable reason lines) on missing/corrupt
inputs, mixed model versions across documents, duplicate chunk IDs, or
inconsistent counts, and writes no partial index.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import pathlib
import shutil
import sys

DEFAULT_INPUT = "/sandman/in/embeddings"
INDEX_FORMAT = "reference-index-v1"
BUILDER_VERSION = "search-index-v1"
PLACEHOLDER_COMMIT = "0000000000000000"
REQUIRED_MODEL_FIELDS = (
    "name",
    "revision",
    "dim",
    "preprocessingVersion",
    "weightsSha256",
    "tokenizerSha256",
)

MANIFEST_SCHEMA = {
    "$schema": "https://json-schema.org/draft/2020-12/schema",
    "title": "Reference document-intelligence search index manifest",
    "type": "object",
    "additionalProperties": False,
    "required": [
        "schemaVersion",
        "indexFormat",
        "model",
        "documentCount",
        "chunkCount",
        "documentsSha256",
        "vectorsSha256",
        "indexDigest",
        "sourceEmbedCommit",
        "indexCommit",
        "builderVersion",
    ],
    "properties": {
        "schemaVersion": {"const": 1},
        "indexFormat": {"const": INDEX_FORMAT},
        "model": {
            "type": "object",
            "additionalProperties": False,
            "required": list(REQUIRED_MODEL_FIELDS),
            "properties": {
                "name": {"type": "string", "minLength": 1},
                "revision": {"type": "string", "minLength": 1},
                "dim": {"type": "integer", "minimum": 1},
                "preprocessingVersion": {"type": "string", "minLength": 1},
                "weightsSha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
                "tokenizerSha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
            },
        },
        "documentCount": {"type": "integer", "minimum": 1},
        "chunkCount": {"type": "integer", "minimum": 1},
        "documentsSha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
        "vectorsSha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
        "indexDigest": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
        "sourceEmbedCommit": {"type": "string", "minLength": 1},
        "indexCommit": {"type": "string", "minLength": 1},
        "builderVersion": {"type": "string", "minLength": 1},
    },
}


class DatumError(Exception):
    def __init__(self, reason: str, document: str = "-", detail: str = "") -> None:
        super().__init__(detail or reason)
        self.reason = reason
        self.document = document
        self.detail = detail


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def compact_json(document: object) -> str:
    return json.dumps(document, sort_keys=True, separators=(",", ":"), ensure_ascii=False) + "\n"


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def index_payload_digest(files: dict[str, bytes]) -> str:
    """Canonical tree digest over sorted (name, size, sha256) payload lines."""
    lines = []
    for name in sorted(files):
        data = files[name]
        lines.append(f"{name}\t{len(data)}\t{sha256_bytes(data)}\n")
    return sha256_bytes("".join(lines).encode("utf-8"))


def read_json(path: pathlib.Path, reason: str, document: str) -> object:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError as exc:
        raise DatumError(reason, document, f"missing {path.name}") from exc
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise DatumError(reason, document, f"invalid {path.name}: {exc}") from exc


def read_jsonl(path: pathlib.Path, reason: str, document: str) -> list[dict]:
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except FileNotFoundError as exc:
        raise DatumError(reason, document, f"missing {path.name}") from exc
    except (OSError, UnicodeDecodeError) as exc:
        raise DatumError(reason, document, f"invalid {path.name}: {exc}") from exc
    records: list[dict] = []
    for number, line in enumerate(lines, start=1):
        if not line.strip():
            continue
        try:
            record = json.loads(line)
        except json.JSONDecodeError as exc:
            raise DatumError(reason, document, f"{path.name} line {number}: {exc}") from exc
        if not isinstance(record, dict):
            raise DatumError(reason, document, f"{path.name} line {number} is not an object")
        records.append(record)
    return records


def validate_model(model: object, document: str) -> dict:
    if not isinstance(model, dict):
        raise DatumError("invalid_model_metadata", document, "model must be an object")
    for field in REQUIRED_MODEL_FIELDS:
        if field not in model:
            raise DatumError("invalid_model_metadata", document, f"model missing {field}")
    dim = model.get("dim")
    if not isinstance(dim, int) or isinstance(dim, bool) or dim < 1:
        raise DatumError("invalid_model_metadata", document, "model dim must be a positive integer")
    for field in ("name", "revision", "preprocessingVersion", "weightsSha256", "tokenizerSha256"):
        value = model.get(field)
        if not isinstance(value, str) or not value:
            raise DatumError("invalid_model_metadata", document, f"model {field} must be a non-empty string")
    return {field: model[field] for field in REQUIRED_MODEL_FIELDS}


def load_document(doc_dir: pathlib.Path, chunks_dir: pathlib.Path,
                  normalized_dir: pathlib.Path, document: str) -> dict:
    embeddings_path = doc_dir / "embeddings.jsonl"
    embeddings_manifest_path = doc_dir / "embeddings.manifest.json"
    chunks_path = chunks_dir / "chunks.jsonl"
    chunks_manifest_path = chunks_dir / "chunks.manifest.json"
    normalized_path = normalized_dir / "normalized.json"

    embeddings_manifest = read_json(
        embeddings_manifest_path, "missing_embeddings_manifest", document
    )
    if not isinstance(embeddings_manifest, dict):
        raise DatumError("invalid_embeddings_manifest", document, "manifest is not an object")
    if embeddings_manifest.get("documentId") != document:
        raise DatumError("invalid_embeddings_manifest", document, "documentId mismatch")
    model = validate_model(embeddings_manifest.get("model"), document)
    dim = model["dim"]
    embeddings_raw = embeddings_path.read_bytes() if embeddings_path.is_file() else None
    if embeddings_raw is None:
        raise DatumError("missing_embeddings", document, "missing embeddings.jsonl")
    if embeddings_manifest.get("embeddingsSha256") != sha256_bytes(embeddings_raw):
        raise DatumError("invalid_embeddings_manifest", document, "embeddingsSha256 mismatch")
    embeddings = read_jsonl(embeddings_path, "invalid_embeddings", document)
    if not embeddings:
        raise DatumError("invalid_embeddings", document, "no embeddings")
    if embeddings_manifest.get("chunkCount") != len(embeddings) or embeddings_manifest.get("embeddingCount") != len(embeddings):
        raise DatumError("invalid_embeddings_manifest", document, "chunk/embedding count mismatch")
    if embeddings_manifest.get("dim") != dim:
        raise DatumError("invalid_embeddings_manifest", document, "dim mismatch")

    chunks_manifest = read_json(chunks_manifest_path, "missing_chunks_manifest", document)
    if not isinstance(chunks_manifest, dict):
        raise DatumError("invalid_chunks_manifest", document, "manifest is not an object")
    if chunks_manifest.get("documentId") != document:
        raise DatumError("invalid_chunks_manifest", document, "documentId mismatch")
    chunks_raw = chunks_path.read_bytes() if chunks_path.is_file() else None
    if chunks_raw is None:
        raise DatumError("missing_chunks", document, "missing chunks.jsonl")
    if chunks_manifest.get("chunksSha256") != sha256_bytes(chunks_raw):
        raise DatumError("invalid_chunks_manifest", document, "chunksSha256 mismatch")
    chunks = read_jsonl(chunks_path, "invalid_chunks", document)
    if not chunks:
        raise DatumError("invalid_chunks", document, "no chunks")
    if chunks_manifest.get("chunkCount") != len(chunks):
        raise DatumError("invalid_chunks_manifest", document, "chunkCount mismatch")

    normalized = read_json(normalized_path, "missing_normalized", document)
    if not isinstance(normalized, dict):
        raise DatumError("invalid_normalized", document, "normalized.json is not an object")
    if normalized.get("documentId") != document:
        raise DatumError("invalid_normalized", document, "documentId mismatch")
    source_sha = normalized.get("sourceSha256")
    if not isinstance(source_sha, str) or len(source_sha) != 64:
        raise DatumError("invalid_normalized", document, "invalid sourceSha256")
    if chunks_manifest.get("sourceSha256") != source_sha:
        raise DatumError("invalid_normalized", document, "chunks sourceSha256 mismatch")
    if embeddings_manifest.get("sourceSha256") != source_sha:
        raise DatumError("invalid_normalized", document, "embeddings sourceSha256 mismatch")

    chunks_by_id: dict[str, dict] = {}
    chunks_sorted = sorted(chunks, key=lambda item: int(item.get("ordinal", -1)))
    for expected_ordinal, chunk in enumerate(chunks_sorted):
        if chunk.get("documentId") != document or chunk.get("ordinal") != expected_ordinal:
            raise DatumError("invalid_chunks", document, "chunk ordinal/document mismatch")
        chunk_id = chunk.get("chunkId")
        text = chunk.get("text")
        if not isinstance(chunk_id, str) or not chunk_id:
            raise DatumError("invalid_chunks", document, "chunk missing chunkId")
        if not isinstance(text, str):
            raise DatumError("invalid_chunks", document, "chunk missing text")
        for offset_field in ("startOffset", "endOffset"):
            offset = chunk.get(offset_field)
            if not isinstance(offset, int) or isinstance(offset, bool) or offset < 0:
                raise DatumError("invalid_chunks", document, f"chunk {chunk_id} invalid {offset_field}")
        if chunk["endOffset"] < chunk["startOffset"]:
            raise DatumError("invalid_chunks", document, f"chunk {chunk_id} endOffset before startOffset")
        content_sha = chunk.get("contentSha256")
        if not isinstance(content_sha, str) or len(content_sha) != 64:
            raise DatumError("invalid_chunks", document, f"chunk {chunk_id} invalid contentSha256")
        if chunk_id in chunks_by_id:
            raise DatumError("duplicate_chunk_id", document, chunk_id)
        chunks_by_id[chunk_id] = chunk

    embeddings_sorted = sorted(embeddings, key=lambda item: int(item.get("ordinal", -1)))
    if len(embeddings_sorted) != len(chunks_sorted):
        raise DatumError("invalid_embeddings", document, "embedding/chunk count mismatch")
    for expected_ordinal, (chunk, record) in enumerate(zip(chunks_sorted, embeddings_sorted)):
        if record.get("documentId") != document or record.get("ordinal") != expected_ordinal:
            raise DatumError("invalid_embeddings", document, "embedding ordinal/document mismatch")
        chunk_id = record.get("chunkId")
        if chunk_id != chunk.get("chunkId"):
            raise DatumError("invalid_embeddings", document, "embedding/chunk ID order mismatch")
        if record.get("model") != model:
            raise DatumError("mixed_model_versions", document, "record model differs from manifest")
        vector = record.get("vector")
        if not isinstance(vector, list) or len(vector) != dim:
            raise DatumError("invalid_embeddings", document, f"chunk {chunk_id} vector dimension mismatch")
        if not all(isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(float(v)) for v in vector):
            raise DatumError("invalid_embeddings", document, f"chunk {chunk_id} non-finite vector value")
        norm = record.get("norm")
        if not isinstance(norm, (int, float)) or isinstance(norm, bool) or not math.isfinite(float(norm)):
            raise DatumError("invalid_embeddings", document, f"chunk {chunk_id} invalid norm")

    return {
        "document": document,
        "model": model,
        "chunks": chunks_sorted,
        "embeddings": embeddings_sorted,
        "source_sha256": source_sha,
    }


def build_index(input_root: pathlib.Path, chunks_root: pathlib.Path,
                normalized_root: pathlib.Path, index_commit: str,
                source_embed_commit: str) -> tuple[dict, dict[str, bytes]]:
    docs_root = input_root / "docs"
    if not docs_root.is_dir():
        raise DatumError("missing_docs_dir", "-", "input has no docs/ directory")
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        raise DatumError("no_documents", "-", "input has no document directories")
    chunks_docs_root = chunks_root / "docs"
    normalized_docs_root = normalized_root / "docs"
    if not chunks_docs_root.is_dir():
        raise DatumError("missing_chunks_dir", "-", "chunks input has no docs/ directory")
    if not normalized_docs_root.is_dir():
        raise DatumError("missing_normalized_dir", "-", "normalized input has no docs/ directory")
    document_ids = [p.name for p in doc_dirs]
    if sorted(p.name for p in chunks_docs_root.iterdir() if p.is_dir()) != document_ids:
        raise DatumError("document_set_mismatch", "-", "embedding and chunk document sets differ")
    if sorted(p.name for p in normalized_docs_root.iterdir() if p.is_dir()) != document_ids:
        raise DatumError("document_set_mismatch", "-", "embedding and normalized document sets differ")

    documents: list[dict] = []
    vectors: list[dict] = []
    seen_chunk_ids: set[str] = set()
    model: dict | None = None

    for doc_dir in doc_dirs:
        doc = load_document(
            doc_dir,
            chunks_docs_root / doc_dir.name,
            normalized_docs_root / doc_dir.name,
            doc_dir.name,
        )
        doc_model = doc["model"]
        if model is None:
            model = doc_model
        elif doc_model != model:
            raise DatumError("mixed_model_versions", doc_dir.name, "model metadata differs across documents")
        source_path = f"docs/{doc_dir.name}"
        for chunk, record in zip(doc["chunks"], doc["embeddings"]):
            chunk_id = chunk["chunkId"]
            if chunk_id in seen_chunk_ids:
                raise DatumError("duplicate_chunk_id", doc_dir.name, chunk_id)
            seen_chunk_ids.add(chunk_id)
            documents.append(
                {
                    "documentId": doc_dir.name,
                    "ordinal": chunk["ordinal"],
                    "chunkId": chunk_id,
                    "text": chunk["text"],
                    "startOffset": chunk["startOffset"],
                    "endOffset": chunk["endOffset"],
                    "sourcePath": source_path,
                    "contentSha256": chunk["contentSha256"],
                }
            )
            vectors.append(
                {
                    "chunkId": chunk_id,
                    "documentId": doc_dir.name,
                    "ordinal": chunk["ordinal"],
                    "vector": [float(v) for v in record["vector"]],
                    "norm": float(record["norm"]),
                }
            )

    documents.sort(key=lambda item: (item["documentId"], item["ordinal"]))
    vectors.sort(key=lambda item: (item["documentId"], item["ordinal"]))
    assert model is not None

    documents_bytes = "".join(compact_json(record) for record in documents).encode("utf-8")
    vectors_bytes = "".join(compact_json(record) for record in vectors).encode("utf-8")
    schema_bytes = canonical_json(MANIFEST_SCHEMA).encode("utf-8")
    index_digest = index_payload_digest(
        {
            "documents.jsonl": documents_bytes,
            "vectors.jsonl": vectors_bytes,
        }
    )
    manifest = {
        "schemaVersion": 1,
        "indexFormat": INDEX_FORMAT,
        "model": model,
        "documentCount": len(doc_dirs),
        "chunkCount": len(documents),
        "documentsSha256": sha256_bytes(documents_bytes),
        "vectorsSha256": sha256_bytes(vectors_bytes),
        "indexDigest": index_digest,
        "sourceEmbedCommit": source_embed_commit,
        "indexCommit": index_commit,
        "builderVersion": BUILDER_VERSION,
    }
    files = {
        "manifest.json": canonical_json(manifest).encode("utf-8"),
        "documents.jsonl": documents_bytes,
        "vectors.jsonl": vectors_bytes,
        "schema.json": schema_bytes,
    }
    return manifest, files


def write_index(out_root: pathlib.Path, files: dict[str, bytes]) -> None:
    index_root = out_root / "index"
    if index_root.exists():
        shutil.rmtree(index_root)
    index_root.mkdir(parents=True, exist_ok=True)
    for name in sorted(files):
        (index_root / name).write_bytes(files[name])


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic reference-index-v1 transform")
    parser.add_argument("--input", default=None, help="embedding output tree (default $embeddings)")
    parser.add_argument("--chunks-dir", default=None, help="chunk output tree (default $chunks or --input)")
    parser.add_argument("--normalized-dir", default=None, help="normalized output tree (default $normalized or --input)")
    parser.add_argument("--out", default=None, help="output directory (default $OUT or /sandman/out)")
    parser.add_argument("--source-embed-commit", default=None, help="source embed commit identity")
    parser.add_argument("--index-commit", default=None, help="published index commit identity")
    args = parser.parse_args(argv)

    input_root = pathlib.Path(args.input or os.environ.get("embeddings") or DEFAULT_INPUT)
    chunks_text = args.chunks_dir or os.environ.get("chunks")
    chunks_root = pathlib.Path(chunks_text) if chunks_text else input_root
    normalized_text = args.normalized_dir or os.environ.get("normalized")
    normalized_root = pathlib.Path(normalized_text) if normalized_text else input_root
    out_root = pathlib.Path(args.out or os.environ.get("OUT") or "/sandman/out")
    source_embed_commit = (
        args.source_embed_commit
        or os.environ.get("embeddings_COMMIT")
        or PLACEHOLDER_COMMIT
    )
    index_commit = args.index_commit or os.environ.get("OUTPUT_COMMIT") or PLACEHOLDER_COMMIT

    try:
        _manifest, files = build_index(
            input_root, chunks_root, normalized_root, index_commit, source_embed_commit
        )
        write_index(out_root, files)
    except DatumError as exc:
        print(f"ERROR reason={exc.reason} document={exc.document}", file=sys.stderr)
        if exc.detail:
            print(f"detail: {exc.detail}", file=sys.stderr)
        return 2
    except Exception as exc:  # unexpected internal failure
        print("ERROR reason=internal_error document=-", file=sys.stderr)
        print(f"detail: {exc}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
