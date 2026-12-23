#!/usr/bin/env python3
"""Shared index format, builder, validator, and lexical query helpers."""

from __future__ import annotations

import json
import math
import pathlib
from collections import Counter

from textutil import (
    analyzer_descriptor,
    canonical_json,
    compact_json,
    sha256_bytes,
    sha256_hex,
    tokens,
)

INDEX_FORMAT = "lexical-index-v1"
BUILDER_VERSION = "lexical-index-v1"
REQUIRED_MANIFEST_FIELDS = (
    "schemaVersion",
    "indexFormat",
    "builderVersion",
    "analyzer",
    "documentCount",
    "chunkCount",
    "termCount",
    "documentsSha256",
    "postingsSha256",
    "indexDigest",
    "indexCommit",
)
REQUIRED_DOCUMENT_FIELDS = (
    "schemaVersion",
    "documentId",
    "ordinal",
    "chunkId",
    "sourcePath",
    "title",
    "text",
    "contentSha256",
    "tokenCount",
    "termCount",
    "norm",
)
REQUIRED_POSTING_FIELDS = ("schemaVersion", "term", "df", "idf", "postings")
REQUIRED_ENTRY_FIELDS = ("chunkId", "documentId", "ordinal", "tf", "weight")

MANIFEST_SCHEMA = {
    "$schema": "https://json-schema.org/draft/2020-12/schema",
    "title": "Local lexical search index manifest",
    "type": "object",
    "additionalProperties": False,
    "required": list(REQUIRED_MANIFEST_FIELDS),
    "properties": {
        "schemaVersion": {"const": 1},
        "indexFormat": {"const": INDEX_FORMAT},
        "builderVersion": {"const": BUILDER_VERSION},
        "analyzer": {
            "type": "object",
            "additionalProperties": False,
            "required": ["name", "normalization", "lowercase", "stopwordsSha256", "stopwordCount"],
            "properties": {
                "name": {"type": "string", "minLength": 1},
                "normalization": {"const": "NFKC"},
                "lowercase": {"const": True},
                "stopwordsSha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
                "stopwordCount": {"type": "integer", "minimum": 0},
            },
        },
        "documentCount": {"type": "integer", "minimum": 1},
        "chunkCount": {"type": "integer", "minimum": 1},
        "termCount": {"type": "integer", "minimum": 1},
        "documentsSha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
        "postingsSha256": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
        "indexDigest": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
        "indexCommit": {"type": "string", "pattern": "^[0-9a-f]{64}$"},
    },
}


class IndexFormatError(Exception):
    def __init__(self, code: str, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.message = message


def payload_digest(documents_bytes: bytes, postings_bytes: bytes) -> str:
    lines = []
    for name, data in (("documents.jsonl", documents_bytes), ("postings.jsonl", postings_bytes)):
        lines.append(f"{name}\t{len(data)}\t{sha256_bytes(data)}\n")
    return sha256_bytes("".join(lines).encode("utf-8"))


def parse_jsonl(data: bytes, label: str) -> list[dict]:
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise IndexFormatError("index_invalid", f"{label}: invalid UTF-8 ({exc})") from exc
    records: list[dict] = []
    for number, line in enumerate(text.splitlines(), start=1):
        if not line.strip():
            continue
        try:
            record = json.loads(line)
        except json.JSONDecodeError as exc:
            raise IndexFormatError("index_invalid", f"{label} line {number}: invalid JSON ({exc})") from exc
        if not isinstance(record, dict):
            raise IndexFormatError("index_invalid", f"{label} line {number}: record is not an object")
        records.append(record)
    return records


def read_index_files(index_root: pathlib.Path) -> tuple[bytes, bytes, bytes]:
    manifest_path = index_root / "manifest.json"
    documents_path = index_root / "documents.jsonl"
    postings_path = index_root / "postings.jsonl"
    for path in (manifest_path, documents_path, postings_path):
        if not path.is_file():
            raise IndexFormatError("index_unavailable", f"missing {path.name}")
    try:
        return (
            manifest_path.read_bytes(),
            documents_path.read_bytes(),
            postings_path.read_bytes(),
        )
    except OSError as exc:
        raise IndexFormatError("index_unavailable", f"cannot read index files: {exc}") from exc


def _is_number(value: object) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(float(value))


def validate_index(
    manifest_bytes: bytes,
    documents_bytes: bytes,
    postings_bytes: bytes,
) -> dict:
    try:
        manifest = json.loads(manifest_bytes.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise IndexFormatError("index_invalid", f"manifest is not valid JSON: {exc}") from exc
    if not isinstance(manifest, dict):
        raise IndexFormatError("index_invalid", "manifest is not a JSON object")
    for field in REQUIRED_MANIFEST_FIELDS:
        if field not in manifest:
            raise IndexFormatError("index_invalid", f"manifest missing {field}")
    if manifest.get("schemaVersion") != 1:
        raise IndexFormatError("index_invalid", "manifest.schemaVersion must be 1")
    if manifest.get("indexFormat") != INDEX_FORMAT:
        raise IndexFormatError("index_invalid", f"manifest.indexFormat must be {INDEX_FORMAT}")
    if manifest.get("builderVersion") != BUILDER_VERSION:
        raise IndexFormatError("index_invalid", f"manifest.builderVersion must be {BUILDER_VERSION}")
    if manifest.get("analyzer") != analyzer_descriptor():
        raise IndexFormatError("index_invalid", "manifest.analyzer does not match this analyzer")
    if manifest.get("documentsSha256") != sha256_bytes(documents_bytes):
        raise IndexFormatError("index_invalid", "manifest.documentsSha256 mismatch")
    if manifest.get("postingsSha256") != sha256_bytes(postings_bytes):
        raise IndexFormatError("index_invalid", "manifest.postingsSha256 mismatch")
    digest = payload_digest(documents_bytes, postings_bytes)
    if manifest.get("indexDigest") != digest:
        raise IndexFormatError("index_invalid", "manifest.indexDigest mismatch")
    if manifest.get("indexCommit") != digest:
        raise IndexFormatError("index_invalid", "manifest.indexCommit mismatch")

    documents = parse_jsonl(documents_bytes, "documents.jsonl")
    postings = parse_jsonl(postings_bytes, "postings.jsonl")
    if not documents:
        raise IndexFormatError("index_invalid", "documents.jsonl has no records")
    if not postings:
        raise IndexFormatError("index_invalid", "postings.jsonl has no records")

    chunk_ids: set[str] = set()
    docs_by_chunk: dict[str, dict] = {}
    by_document: dict[str, dict] = {}
    previous_key: tuple[str, int] | None = None
    for position, record in enumerate(documents):
        for field in REQUIRED_DOCUMENT_FIELDS:
            if field not in record:
                raise IndexFormatError("index_invalid", f"documents record {position} missing {field}")
        if record.get("schemaVersion") != 1:
            raise IndexFormatError("index_invalid", f"documents record {position} invalid schemaVersion")
        doc_id = record.get("documentId")
        chunk_id = record.get("chunkId")
        ordinal = record.get("ordinal")
        if not isinstance(doc_id, str) or not doc_id or not isinstance(chunk_id, str) or not chunk_id:
            raise IndexFormatError("index_invalid", f"documents record {position} missing identity")
        if isinstance(ordinal, bool) or not isinstance(ordinal, int) or ordinal < 0:
            raise IndexFormatError("index_invalid", f"documents chunk {chunk_id} invalid ordinal")
        key = (doc_id, ordinal)
        if previous_key is not None and key <= previous_key:
            raise IndexFormatError("index_invalid", "documents are not sorted by (documentId, ordinal)")
        previous_key = key
        if chunk_id in chunk_ids:
            raise IndexFormatError("index_invalid", f"duplicate chunkId {chunk_id}")
        chunk_ids.add(chunk_id)
        text = record.get("text")
        if not isinstance(text, str) or not text:
            raise IndexFormatError("index_invalid", f"documents chunk {chunk_id} missing text")
        if record.get("contentSha256") != sha256_hex(text):
            raise IndexFormatError("index_invalid", f"documents chunk {chunk_id} contentSha256 mismatch")
        source_path = record.get("sourcePath")
        if not isinstance(source_path, str) or not source_path:
            raise IndexFormatError("index_invalid", f"documents chunk {chunk_id} missing sourcePath")
        title = record.get("title")
        if title is not None and not isinstance(title, str):
            raise IndexFormatError("index_invalid", f"documents chunk {chunk_id} invalid title")
        for field in ("tokenCount", "termCount"):
            value = record.get(field)
            if isinstance(value, bool) or not isinstance(value, int) or value < 0:
                raise IndexFormatError("index_invalid", f"documents chunk {chunk_id} invalid {field}")
        norm = record.get("norm")
        if not _is_number(norm) or float(norm) < 0:
            raise IndexFormatError("index_invalid", f"documents chunk {chunk_id} invalid norm")
        docs_by_chunk[chunk_id] = record
        entry = by_document.get(doc_id)
        if entry is None:
            entry = {
                "documentId": doc_id,
                "sourcePath": source_path,
                "title": title,
                "chunks": [],
            }
            by_document[doc_id] = entry
        entry["chunks"].append(
            {
                "chunkId": chunk_id,
                "ordinal": ordinal,
                "tokenCount": record["tokenCount"],
                "textPreview": text[:256],
            }
        )
    if len(by_document) != manifest.get("documentCount"):
        raise IndexFormatError("index_invalid", "manifest.documentCount mismatch")
    if len(documents) != manifest.get("chunkCount"):
        raise IndexFormatError("index_invalid", "manifest.chunkCount mismatch")

    postings_by_term: dict[str, dict] = {}
    previous_term: str | None = None
    for position, record in enumerate(postings):
        for field in REQUIRED_POSTING_FIELDS:
            if field not in record:
                raise IndexFormatError("index_invalid", f"postings record {position} missing {field}")
        if record.get("schemaVersion") != 1:
            raise IndexFormatError("index_invalid", f"postings record {position} invalid schemaVersion")
        term = record.get("term")
        if not isinstance(term, str) or not term or term != term.casefold():
            raise IndexFormatError("index_invalid", f"postings record {position} invalid term")
        if previous_term is not None and term <= previous_term:
            raise IndexFormatError("index_invalid", "postings are not sorted by term")
        previous_term = term
        df = record.get("df")
        if isinstance(df, bool) or not isinstance(df, int) or df < 1:
            raise IndexFormatError("index_invalid", f"postings term {term!r} invalid df")
        idf = record.get("idf")
        if not _is_number(idf) or float(idf) <= 0:
            raise IndexFormatError("index_invalid", f"postings term {term!r} invalid idf")
        entries = record.get("postings")
        if not isinstance(entries, list) or len(entries) != df:
            raise IndexFormatError("index_invalid", f"postings term {term!r} df mismatch")
        previous_entry: tuple[str, int] | None = None
        seen_chunks: set[str] = set()
        for entry in entries:
            if not isinstance(entry, dict):
                raise IndexFormatError("index_invalid", f"postings term {term!r} entry not an object")
            for field in REQUIRED_ENTRY_FIELDS:
                if field not in entry:
                    raise IndexFormatError("index_invalid", f"postings term {term!r} entry missing {field}")
            chunk_id = entry.get("chunkId")
            if chunk_id not in docs_by_chunk:
                raise IndexFormatError("index_invalid", f"postings term {term!r} references unknown chunk")
            if chunk_id in seen_chunks:
                raise IndexFormatError("index_invalid", f"postings term {term!r} duplicate chunk")
            seen_chunks.add(chunk_id)
            doc = docs_by_chunk[chunk_id]
            if entry.get("documentId") != doc["documentId"] or entry.get("ordinal") != doc["ordinal"]:
                raise IndexFormatError("index_invalid", f"postings term {term!r} identity mismatch")
            key = (entry["documentId"], entry["ordinal"])
            if previous_entry is not None and key <= previous_entry:
                raise IndexFormatError("index_invalid", f"postings term {term!r} entries not sorted")
            previous_entry = key
            tf = entry.get("tf")
            weight = entry.get("weight")
            if isinstance(tf, bool) or not isinstance(tf, int) or tf < 1:
                raise IndexFormatError("index_invalid", f"postings term {term!r} invalid tf")
            if not _is_number(weight) or float(weight) <= 0:
                raise IndexFormatError("index_invalid", f"postings term {term!r} invalid weight")
        postings_by_term[term] = record
    if len(postings) != manifest.get("termCount"):
        raise IndexFormatError("index_invalid", "manifest.termCount mismatch")

    return {
        "manifest": manifest,
        "documents": documents,
        "postings": postings,
        "docs_by_chunk": docs_by_chunk,
        "postings_by_term": postings_by_term,
        "by_document": by_document,
    }


def verify_derived(index: dict) -> list[str]:
    """Recompute per-chunk terms and posting statistics from document text."""
    errors: list[str] = []
    documents = index["documents"]
    expected_terms: list[Counter] = []
    df: Counter = Counter()
    for record in documents:
        counter = Counter(tokens(record["text"]))
        expected_terms.append(counter)
        if record["termCount"] != len(counter):
            errors.append(f"documents chunk {record['chunkId']} termCount mismatch")
        for term in counter:
            df[term] += 1
    postings_by_term = index["postings_by_term"]
    if set(postings_by_term) != set(df):
        missing = sorted(set(df) - set(postings_by_term))
        extra = sorted(set(postings_by_term) - set(df))
        if missing:
            errors.append(f"postings missing terms: {missing[:5]}")
        if extra:
            errors.append(f"postings contains unknown terms: {extra[:5]}")
    expected_idf: dict[str, float] = {}
    for term, term_df in df.items():
        expected_idf[term] = math.log(1.0 + (len(documents) - term_df + 0.5) / (term_df + 0.5))
        record = postings_by_term.get(term)
        if record is None:
            continue
        if record["df"] != term_df:
            errors.append(f"postings term {term!r} df mismatch")
        if abs(record["idf"] - expected_idf[term]) > 1e-9:
            errors.append(f"postings term {term!r} idf mismatch")
        expected_tf = {doc_index: expected_terms[doc_index][term] for doc_index in range(len(documents)) if term in expected_terms[doc_index]}
        if {entry["chunkId"] for entry in record["postings"]} != {documents[i]["chunkId"] for i in expected_tf}:
            errors.append(f"postings term {term!r} entry set mismatch")
    for doc_index, record in enumerate(documents):
        counter = expected_terms[doc_index]
        weights = {}
        for term, tf in counter.items():
            idf = expected_idf.get(term, 0.0)
            weights[term] = (1.0 + math.log(tf)) * idf
        norm = math.sqrt(sum(value * value for value in weights.values()))
        if abs(record["norm"] - norm) > 1e-9:
            errors.append(f"documents chunk {record['chunkId']} norm mismatch")
        for term, tf in counter.items():
            posting = postings_by_term.get(term)
            if posting is None:
                continue
            entry = next(
                (item for item in posting["postings"] if item["chunkId"] == record["chunkId"]),
                None,
            )
            if entry is None:
                errors.append(f"postings term {term!r} missing chunk {record['chunkId']}")
                continue
            if entry["tf"] != tf:
                errors.append(f"postings term {term!r} chunk {record['chunkId']} tf mismatch")
            if abs(entry["weight"] - weights[term]) > 1e-9:
                errors.append(f"postings term {term!r} chunk {record['chunkId']} weight mismatch")
    return errors


def build_index_data(chunks_root: pathlib.Path) -> tuple[dict, dict[str, bytes]]:
    docs_root = chunks_root / "docs"
    if not docs_root.is_dir():
        raise IndexFormatError("missing_chunks_dir", "input has no docs/ directory")
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        raise IndexFormatError("no_documents", "input has no document directories")

    chunk_records: list[dict] = []
    seen_chunk_ids: set[str] = set()
    document_ids: list[str] = []
    for doc_dir in doc_dirs:
        document_id = doc_dir.name
        manifest_path = doc_dir / "chunks.manifest.json"
        chunks_path = doc_dir / "chunks.jsonl"
        if not manifest_path.is_file() or not chunks_path.is_file():
            raise IndexFormatError("invalid_chunks", f"{document_id}: missing chunks files")
        try:
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            raise IndexFormatError("invalid_chunks", f"{document_id}: invalid chunks manifest ({exc})") from exc
        if not isinstance(manifest, dict) or manifest.get("documentId") != document_id:
            raise IndexFormatError("invalid_chunks", f"{document_id}: manifest documentId mismatch")
        chunks_bytes = chunks_path.read_bytes()
        if manifest.get("chunksSha256") != sha256_bytes(chunks_bytes):
            raise IndexFormatError("invalid_chunks", f"{document_id}: chunksSha256 mismatch")
        chunks = parse_jsonl(chunks_bytes, f"chunks/{document_id}/chunks.jsonl")
        if not chunks:
            raise IndexFormatError("invalid_chunks", f"{document_id}: no chunks")
        if manifest.get("chunkCount") != len(chunks):
            raise IndexFormatError("invalid_chunks", f"{document_id}: chunkCount mismatch")
        title = manifest.get("title")
        source_path = manifest.get("sourcePath")
        if not isinstance(source_path, str) or not source_path:
            raise IndexFormatError("invalid_chunks", f"{document_id}: missing sourcePath")
        if title is not None and not isinstance(title, str):
            raise IndexFormatError("invalid_chunks", f"{document_id}: invalid title")
        for ordinal, chunk in enumerate(chunks):
            if chunk.get("documentId") != document_id or chunk.get("ordinal") != ordinal:
                raise IndexFormatError("invalid_chunks", f"{document_id}: chunk ordinal/document mismatch")
            chunk_id = chunk.get("chunkId")
            text = chunk.get("text")
            if not isinstance(chunk_id, str) or not chunk_id:
                raise IndexFormatError("invalid_chunks", f"{document_id}: chunk missing chunkId")
            if not isinstance(text, str) or not text:
                raise IndexFormatError("invalid_chunks", f"{document_id}: chunk {chunk_id} missing text")
            if chunk.get("contentSha256") != sha256_hex(text):
                raise IndexFormatError("invalid_chunks", f"{document_id}: chunk {chunk_id} contentSha256 mismatch")
            if chunk_id in seen_chunk_ids:
                raise IndexFormatError("duplicate_chunk_id", f"{document_id}: duplicate chunkId {chunk_id}")
            seen_chunk_ids.add(chunk_id)
            token_count = chunk.get("tokenCount")
            if isinstance(token_count, bool) or not isinstance(token_count, int) or token_count < 1:
                raise IndexFormatError("invalid_chunks", f"{document_id}: chunk {chunk_id} invalid tokenCount")
            chunk_records.append(
                {
                    "documentId": document_id,
                    "ordinal": ordinal,
                    "chunkId": chunk_id,
                    "sourcePath": source_path,
                    "title": title,
                    "text": text,
                    "contentSha256": chunk["contentSha256"],
                    "tokenCount": token_count,
                }
            )
        document_ids.append(document_id)

    chunk_records.sort(key=lambda item: (item["documentId"], item["ordinal"]))
    total_chunks = len(chunk_records)
    term_counters = [Counter(tokens(record["text"])) for record in chunk_records]
    df: Counter = Counter()
    for counter in term_counters:
        for term in counter:
            df[term] += 1
    if not df:
        raise IndexFormatError("no_indexable_terms", "documents contain no indexable terms")
    idf = {
        term: math.log(1.0 + (total_chunks - term_df + 0.5) / (term_df + 0.5))
        for term, term_df in df.items()
    }

    documents: list[dict] = []
    for record, counter in zip(chunk_records, term_counters):
        weights = {
            term: (1.0 + math.log(tf)) * idf[term]
            for term, tf in counter.items()
        }
        norm = math.sqrt(sum(value * value for value in weights.values()))
        documents.append(
            {
                "schemaVersion": 1,
                "documentId": record["documentId"],
                "ordinal": record["ordinal"],
                "chunkId": record["chunkId"],
                "sourcePath": record["sourcePath"],
                "title": record["title"],
                "text": record["text"],
                "contentSha256": record["contentSha256"],
                "tokenCount": record["tokenCount"],
                "termCount": len(counter),
                "norm": round(norm, 12),
            }
        )

    postings: list[dict] = []
    for term in sorted(df):
        term_idf = round(idf[term], 12)
        entries = []
        for record, counter in zip(chunk_records, term_counters):
            tf = counter.get(term, 0)
            if not tf:
                continue
            weight = (1.0 + math.log(tf)) * idf[term]
            entries.append(
                {
                    "chunkId": record["chunkId"],
                    "documentId": record["documentId"],
                    "ordinal": record["ordinal"],
                    "tf": tf,
                    "weight": round(weight, 12),
                }
            )
        postings.append(
            {
                "schemaVersion": 1,
                "term": term,
                "df": len(entries),
                "idf": term_idf,
                "postings": entries,
            }
        )

    documents_bytes = "".join(compact_json(record) for record in documents).encode("utf-8")
    postings_bytes = "".join(compact_json(record) for record in postings).encode("utf-8")
    digest = payload_digest(documents_bytes, postings_bytes)
    manifest = {
        "schemaVersion": 1,
        "indexFormat": INDEX_FORMAT,
        "builderVersion": BUILDER_VERSION,
        "analyzer": analyzer_descriptor(),
        "documentCount": len(document_ids),
        "chunkCount": total_chunks,
        "termCount": len(postings),
        "documentsSha256": sha256_bytes(documents_bytes),
        "postingsSha256": sha256_bytes(postings_bytes),
        "indexDigest": digest,
        "indexCommit": digest,
    }
    files = {
        "manifest.json": canonical_json(manifest).encode("utf-8"),
        "documents.jsonl": documents_bytes,
        "postings.jsonl": postings_bytes,
        "schema.json": canonical_json(MANIFEST_SCHEMA).encode("utf-8"),
    }
    return manifest, files


def score_query(index: dict, query: str, k: int, min_score: float) -> tuple[list[dict], int]:
    query_tokens = tokens(query)
    if not query_tokens:
        return [], 0
    counts = Counter(query_tokens)
    postings_by_term = index["postings_by_term"]
    query_weights: dict[str, float] = {}
    for term, tf in counts.items():
        posting = postings_by_term.get(term)
        if posting is None:
            continue
        query_weights[term] = (1.0 + math.log(tf)) * float(posting["idf"])
    if not query_weights:
        return [], 0
    query_norm = math.sqrt(sum(value * value for value in query_weights.values()))
    if query_norm <= 0:
        return [], 0
    dots: dict[str, float] = {}
    for term, q_weight in query_weights.items():
        for entry in postings_by_term[term]["postings"]:
            chunk_id = entry["chunkId"]
            dots[chunk_id] = dots.get(chunk_id, 0.0) + float(entry["weight"]) * q_weight
    scored: list[tuple[float, str]] = []
    docs_by_chunk = index["docs_by_chunk"]
    for chunk_id, dot in dots.items():
        norm = float(docs_by_chunk[chunk_id]["norm"])
        if norm <= 0:
            continue
        score = dot / (query_norm * norm)
        score = max(0.0, min(1.0, score))
        if score + 1e-12 < min_score:
            continue
        scored.append((score, chunk_id))
    scored.sort(key=lambda item: (-item[0], item[1]))
    results = []
    for score, chunk_id in scored[:k]:
        record = docs_by_chunk[chunk_id]
        results.append(
            {
                "chunkId": chunk_id,
                "documentId": record["documentId"],
                "ordinal": record["ordinal"],
                "score": round(score, 6),
                "textPreview": record["text"][:256],
                "sourcePath": record["sourcePath"],
                "title": record["title"],
            }
        )
    return results, len(scored)
