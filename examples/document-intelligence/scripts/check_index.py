#!/usr/bin/env python3
"""Deterministic quality-contract check for reference-index-v1 output trees."""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import pathlib
import sys

INDEX_FORMAT = "reference-index-v1"
REQUIRED_MANIFEST_FIELDS = (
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
)
REQUIRED_MODEL_FIELDS = (
    "name",
    "revision",
    "dim",
    "preprocessingVersion",
    "weightsSha256",
    "tokenizerSha256",
)


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_json(path: pathlib.Path, errors: list[str], label: str) -> object | None:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
        errors.append(f"{label}: cannot read JSON ({exc.__class__.__name__})")
        return None


def load_jsonl(path: pathlib.Path, errors: list[str], label: str) -> list[dict]:
    records: list[dict] = []
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeDecodeError) as exc:
        errors.append(f"{label}: cannot read JSONL ({exc.__class__.__name__})")
        return records
    for number, line in enumerate(lines, start=1):
        if not line.strip():
            continue
        try:
            record = json.loads(line)
        except json.JSONDecodeError:
            errors.append(f"{label}: line {number} is invalid JSON")
            continue
        if not isinstance(record, dict):
            errors.append(f"{label}: line {number} is not an object")
            continue
        records.append(record)
    return records


def index_payload_digest(documents_bytes: bytes, vectors_bytes: bytes) -> str:
    lines = []
    for name, data in (("documents.jsonl", documents_bytes), ("vectors.jsonl", vectors_bytes)):
        lines.append(f"{name}\t{len(data)}\t{sha256_bytes(data)}\n")
    return sha256_bytes("".join(lines).encode("utf-8"))


def check_manifest(manifest: object, documents_bytes: bytes, vectors_bytes: bytes,
                   documents: list[dict], vectors: list[dict], errors: list[str]) -> dict | None:
    if not isinstance(manifest, dict):
        errors.append("manifest.json is not an object")
        return None
    for field in REQUIRED_MANIFEST_FIELDS:
        if field not in manifest:
            errors.append(f"manifest: missing {field}")
    if manifest.get("schemaVersion") != 1:
        errors.append("manifest: schemaVersion must be 1")
    if manifest.get("indexFormat") != INDEX_FORMAT:
        errors.append(f"manifest: indexFormat must be {INDEX_FORMAT}")
    if manifest.get("builderVersion") != "search-index-v1":
        errors.append("manifest: builderVersion must be search-index-v1")
    for field in ("sourceEmbedCommit", "indexCommit"):
        value = manifest.get(field)
        if not isinstance(value, str) or not value:
            errors.append(f"manifest: {field} must be a non-empty string")
    model = manifest.get("model")
    if not isinstance(model, dict):
        errors.append("manifest: model must be an object")
        return None
    for field in REQUIRED_MODEL_FIELDS:
        if field not in model:
            errors.append(f"manifest.model: missing {field}")
    dim = model.get("dim")
    if not isinstance(dim, int) or isinstance(dim, bool) or dim < 1:
        errors.append("manifest.model: dim must be a positive integer")
        dim = None
    for name, digest in (("weightsSha256", model.get("weightsSha256")),
                         ("tokenizerSha256", model.get("tokenizerSha256"))):
        if not isinstance(digest, str) or len(digest) != 64:
            errors.append(f"manifest.model: invalid {name}")

    if manifest.get("documentCount") != len(documents):
        errors.append(f"manifest: documentCount {manifest.get('documentCount')!r} != {len(documents)}")
    if manifest.get("chunkCount") != len(vectors):
        errors.append(f"manifest: chunkCount {manifest.get('chunkCount')!r} != {len(vectors)}")
    if not isinstance(manifest.get("documentCount"), int) or manifest.get("documentCount", 0) < 1:
        errors.append("manifest: documentCount must be >= 1")
    if manifest.get("documentsSha256") != sha256_bytes(documents_bytes):
        errors.append("manifest: documentsSha256 mismatch")
    if manifest.get("vectorsSha256") != sha256_bytes(vectors_bytes):
        errors.append("manifest: vectorsSha256 mismatch")
    if manifest.get("indexDigest") != index_payload_digest(documents_bytes, vectors_bytes):
        errors.append("manifest: indexDigest mismatch")
    return {"model": model, "dim": dim}


def check_documents(documents: list[dict], errors: list[str]) -> tuple[dict[str, dict], set[str]]:
    by_chunk: dict[str, dict] = {}
    document_ids: set[str] = set()
    previous_key: tuple[str, int] | None = None
    per_document_ordinals: dict[str, list[int]] = {}
    for position, record in enumerate(documents):
        doc_id = record.get("documentId")
        chunk_id = record.get("chunkId")
        ordinal = record.get("ordinal")
        if not isinstance(doc_id, str) or not doc_id:
            errors.append(f"documents: record {position} invalid documentId")
            continue
        document_ids.add(doc_id)
        if not isinstance(chunk_id, str) or not chunk_id:
            errors.append(f"documents: record {position} invalid chunkId")
            continue
        if isinstance(ordinal, bool) or not isinstance(ordinal, int) or ordinal < 0:
            errors.append(f"documents: record {position} invalid ordinal")
            continue
        key = (doc_id, ordinal)
        if previous_key is not None and key <= previous_key:
            errors.append(f"documents: record {position} is not sorted by (documentId, ordinal)")
        previous_key = key
        per_document_ordinals.setdefault(doc_id, []).append(ordinal)
        if chunk_id in by_chunk:
            errors.append(f"documents: duplicate chunkId {chunk_id}")
        text = record.get("text")
        if not isinstance(text, str):
            errors.append(f"documents: chunk {chunk_id} missing text")
            text = ""
        content_sha = record.get("contentSha256")
        if content_sha != sha256_bytes(text.encode("utf-8")):
            errors.append(f"documents: chunk {chunk_id} contentSha256 mismatch")
        start = record.get("startOffset")
        end = record.get("endOffset")
        if isinstance(start, bool) or not isinstance(start, int) or start < 0:
            errors.append(f"documents: chunk {chunk_id} invalid startOffset")
        if isinstance(end, bool) or not isinstance(end, int) or end < 0:
            errors.append(f"documents: chunk {chunk_id} invalid endOffset")
        if isinstance(start, int) and isinstance(end, int) and end < start:
            errors.append(f"documents: chunk {chunk_id} endOffset before startOffset")
        source_path = record.get("sourcePath")
        if not isinstance(source_path, str) or not source_path:
            errors.append(f"documents: chunk {chunk_id} missing sourcePath")
        by_chunk[chunk_id] = record
    for doc_id, ordinals in sorted(per_document_ordinals.items()):
        if ordinals != list(range(len(ordinals))):
            errors.append(f"documents: document {doc_id} ordinals are not contiguous from 0")
    return by_chunk, document_ids


def check_vectors(vectors: list[dict], documents_by_chunk: dict[str, dict], dim: int | None,
                  errors: list[str]) -> None:
    if len(vectors) != len(documents_by_chunk):
        errors.append(f"vectors: count {len(vectors)} != documents {len(documents_by_chunk)}")
    seen: set[str] = set()
    previous_key: tuple[str, int] | None = None
    for position, record in enumerate(vectors):
        chunk_id = record.get("chunkId")
        doc_id = record.get("documentId")
        ordinal = record.get("ordinal")
        if not isinstance(chunk_id, str) or not chunk_id:
            errors.append(f"vectors: record {position} invalid chunkId")
            continue
        if chunk_id in seen:
            errors.append(f"vectors: duplicate chunkId {chunk_id}")
        seen.add(chunk_id)
        if not isinstance(doc_id, str) or not doc_id:
            errors.append(f"vectors: chunk {chunk_id} invalid documentId")
            continue
        if isinstance(ordinal, bool) or not isinstance(ordinal, int) or ordinal < 0:
            errors.append(f"vectors: chunk {chunk_id} invalid ordinal")
            continue
        key = (doc_id, ordinal)
        if previous_key is not None and key <= previous_key:
            errors.append(f"vectors: record {position} is not sorted by (documentId, ordinal)")
        previous_key = key
        doc_record = documents_by_chunk.get(chunk_id)
        if doc_record is None:
            errors.append(f"vectors: chunk {chunk_id} has no document record")
        elif doc_record.get("documentId") != doc_id or doc_record.get("ordinal") != ordinal:
            errors.append(f"vectors: chunk {chunk_id} document/ordinal mismatch")
        vector = record.get("vector")
        if not isinstance(vector, list) or (dim is not None and len(vector) != dim):
            errors.append(f"vectors: chunk {chunk_id} vector dimension invalid")
            continue
        if not all(isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(float(v))
                   for v in vector):
            errors.append(f"vectors: chunk {chunk_id} vector has non-finite value")
            continue
        for value in vector:
            if round(float(value), 6) != float(value):
                errors.append(f"vectors: chunk {chunk_id} vector value has >6 decimals")
                break
        norm = math.sqrt(sum(float(v) * float(v) for v in vector))
        record_norm = record.get("norm")
        if not isinstance(record_norm, (int, float)) or isinstance(record_norm, bool):
            errors.append(f"vectors: chunk {chunk_id} missing norm")
        elif round(norm, 6) != round(float(record_norm), 6):
            errors.append(f"vectors: chunk {chunk_id} norm mismatch")
        if any(abs(float(v)) > 0 for v in vector) and abs(norm - 1.0) > 1e-3:
            errors.append(f"vectors: chunk {chunk_id} vector is not L2-normalized")
    for chunk_id in sorted(set(documents_by_chunk) - seen):
        errors.append(f"vectors: missing vector for chunk {chunk_id}")


def check_against_input(input_root: pathlib.Path, chunks_root: pathlib.Path,
                        manifest: dict, documents: list[dict], errors: list[str]) -> None:
    docs_root = input_root / "docs"
    if not docs_root.is_dir():
        errors.append("input: no docs/ directory")
        return
    chunks_docs_root = chunks_root / "docs"
    if not chunks_docs_root.is_dir():
        errors.append("input: chunks tree has no docs/ directory")
        return
    input_docs = sorted(p.name for p in docs_root.iterdir() if p.is_dir())
    chunk_docs = sorted(p.name for p in chunks_docs_root.iterdir() if p.is_dir())
    if input_docs != chunk_docs:
        errors.append(f"input: embedding documents {input_docs} != chunk documents {chunk_docs}")
    indexed_docs = sorted({r.get("documentId") for r in documents if isinstance(r.get("documentId"), str)})
    if indexed_docs != input_docs:
        errors.append(f"input: indexed documents {indexed_docs} != input documents {input_docs}")
    model = manifest.get("model") if isinstance(manifest, dict) else None
    for doc_id in input_docs:
        doc_dir = docs_root / doc_id
        chunk_dir = chunks_docs_root / doc_id
        chunks_path = chunk_dir / "chunks.jsonl"
        manifest_path = doc_dir / "embeddings.manifest.json"
        if not chunks_path.is_file() or not manifest_path.is_file():
            errors.append(f"input: {doc_id} missing chunks or embeddings manifest")
            continue
        embed_manifest = load_json(manifest_path, errors, f"input {doc_id}")
        if isinstance(embed_manifest, dict) and model is not None:
            if embed_manifest.get("model") != model:
                errors.append(f"input: {doc_id} model differs from index manifest model")
        chunks = load_jsonl(chunks_path, errors, f"input {doc_id}")
        indexed_records = [r for r in documents if r.get("documentId") == doc_id]
        if len(chunks) != len(indexed_records):
            errors.append(f"input: {doc_id} chunk count {len(chunks)} != indexed {len(indexed_records)}")
            continue
        by_id = {r.get("chunkId"): r for r in indexed_records}
        for chunk in chunks:
            chunk_id = chunk.get("chunkId")
            record = by_id.get(chunk_id)
            if record is None:
                errors.append(f"input: {doc_id} chunk {chunk_id} missing from index")
                continue
            if record.get("text") != chunk.get("text"):
                errors.append(f"input: {doc_id} chunk {chunk_id} text differs from chunks.jsonl")
            if record.get("contentSha256") != chunk.get("contentSha256"):
                errors.append(f"input: {doc_id} chunk {chunk_id} contentSha256 differs from chunks.jsonl")


def check_normalized(normalized_root: str, manifest: dict, documents: list[dict],
                     errors: list[str]) -> None:
    docs_root = pathlib.Path(normalized_root) / "docs"
    if not docs_root.is_dir():
        errors.append("normalized input: no docs/ directory")
        return
    for doc_id in sorted({r.get("documentId") for r in documents if isinstance(r.get("documentId"), str)}):
        normalized_path = docs_root / doc_id / "normalized.json"
        if not normalized_path.is_file():
            errors.append(f"normalized input: {doc_id} missing normalized.json")
            continue
        doc = load_json(normalized_path, errors, f"normalized {doc_id}")
        if isinstance(doc, dict):
            if doc.get("documentId") != doc_id:
                errors.append(f"normalized input: {doc_id} documentId mismatch")
            source_sha = doc.get("sourceSha256")
            if not isinstance(source_sha, str) or len(source_sha) != 64:
                errors.append(f"normalized input: {doc_id} invalid sourceSha256")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="validate reference-index-v1 output contract")
    parser.add_argument("--root", required=True, help="index output tree root containing index/")
    parser.add_argument("--input", default=None, help="optional embedding input tree root containing docs/")
    parser.add_argument("--chunks", default=None, help="optional chunk input tree root containing docs/ (default: --input)")
    parser.add_argument("--normalized", default=None, help="optional normalized input tree root containing docs/")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    index_root = root / "index"
    errors: list[str] = []
    if not index_root.is_dir():
        print("check_index: ERROR: output has no index/ directory", file=sys.stderr)
        return 1
    required = ["manifest.json", "documents.jsonl", "vectors.jsonl", "schema.json"]
    for name in required:
        if not (index_root / name).is_file():
            errors.append(f"index: missing {name}")
    if errors:
        for error in errors:
            print(f"check_index: {error}", file=sys.stderr)
        print(f"check_index: FAILED with {len(errors)} error(s)", file=sys.stderr)
        return 1

    manifest_bytes = (index_root / "manifest.json").read_bytes()
    documents_bytes = (index_root / "documents.jsonl").read_bytes()
    vectors_bytes = (index_root / "vectors.jsonl").read_bytes()
    schema = load_json(index_root / "schema.json", errors, "index/schema.json")
    if not isinstance(schema, dict) or schema.get("type") != "object":
        errors.append("index/schema.json: must be a JSON object schema")
    manifest = load_json(index_root / "manifest.json", errors, "index/manifest.json")
    documents = load_jsonl(index_root / "documents.jsonl", errors, "index/documents.jsonl")
    vectors = load_jsonl(index_root / "vectors.jsonl", errors, "index/vectors.jsonl")

    manifest_info = check_manifest(manifest, documents_bytes, vectors_bytes, documents, vectors, errors)
    by_chunk, _document_ids = check_documents(documents, errors)
    dim = manifest_info.get("dim") if manifest_info else None
    check_vectors(vectors, by_chunk, dim, errors)
    if args.input:
        input_root = pathlib.Path(args.input)
        chunks_root = pathlib.Path(args.chunks) if args.chunks else input_root
        check_against_input(input_root, chunks_root, manifest if isinstance(manifest, dict) else {},
                            documents, errors)
    if args.normalized:
        check_normalized(args.normalized, manifest if isinstance(manifest, dict) else {}, documents, errors)
    if manifest_bytes and not manifest_bytes.endswith(b"\n"):
        errors.append("index/manifest.json: missing trailing newline")
    if documents_bytes and not documents_bytes.endswith(b"\n"):
        errors.append("index/documents.jsonl: missing trailing newline")
    if vectors_bytes and not vectors_bytes.endswith(b"\n"):
        errors.append("index/vectors.jsonl: missing trailing newline")

    if errors:
        for error in errors:
            print(f"check_index: {error}", file=sys.stderr)
        print(f"check_index: FAILED with {len(errors)} error(s)", file=sys.stderr)
        return 1
    print(f"check_index: OK ({len(documents)} chunk(s), {len(vectors)} vector(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
