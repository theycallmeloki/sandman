#!/usr/bin/env python3
"""Deterministic chunking reference transform (chunker-v1).

Reads normalized datum output (``normalized.json`` + ``text.txt``) from
``$normalized`` and writes ordered overlapping chunks under ``$OUT``.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import sys

DEFAULT_INPUT = "/sandman/in/normalized"
CHUNKER_NAME = "chunker-v1"
DEFAULT_TOKEN_LIMIT = 500
DEFAULT_OVERLAP = 50
DEFAULT_MIN_TOKENS = 20
TOKEN_RE = re.compile(r"\w+|[^\w\s]", re.UNICODE)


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


def token_spans(text: str) -> list[tuple[int, int]]:
    return [(match.start(), match.end()) for match in TOKEN_RE.finditer(text)]


def build_chunks(
    doc_id: str,
    text: str,
    token_limit: int,
    overlap: int,
    min_tokens: int,
    chunker_version: str,
) -> list[dict]:
    if token_limit <= 0:
        raise DatumError("invalid_parameters", "token limit must be positive")
    if overlap < 0 or overlap >= token_limit:
        raise DatumError("invalid_parameters", "overlap must be in [0, token_limit)")
    spans = token_spans(text)
    if not spans:
        raise DatumError("empty_document", "normalized document has no tokens")

    ranges: list[tuple[int, int]] = []
    start = 0
    n = len(spans)
    while start < n:
        end = min(start + token_limit, n)
        ranges.append((start, end))
        if end >= n:
            break
        next_start = end - overlap
        if next_start <= start:
            next_start = end
        start = next_start

    # Trailing fragment below min_tokens merges into the previous chunk unless
    # the whole document is a single chunk.  With the default overlap this is a
    # safety rule; merge preserves full text coverage.
    if len(ranges) > 1:
        tail_start, tail_end = ranges[-1]
        if tail_end - tail_start < min_tokens:
            ranges.pop()
            prev_start, _ = ranges[-1]
            ranges[-1] = (prev_start, tail_end)

    chunks: list[dict] = []
    for ordinal, (start_token, end_token) in enumerate(ranges):
        char_start = spans[start_token][0]
        char_end = spans[end_token - 1][1]
        chunk_text = text[char_start:char_end]
        chunk_id = sha256_hex(f"{doc_id}\x00{ordinal}\x00{chunk_text}".encode("utf-8"))
        chunks.append(
            {
                "schemaVersion": 1,
                "chunkId": chunk_id,
                "documentId": doc_id,
                "ordinal": ordinal,
                "startOffset": char_start,
                "endOffset": char_end,
                "tokenCount": end_token - start_token,
                "text": chunk_text,
                "contentSha256": sha256_hex(chunk_text.encode("utf-8")),
                "chunker": {
                    "name": chunker_version,
                    "tokenLimit": token_limit,
                    "overlap": overlap,
                },
            }
        )
    return chunks


def chunk_document(doc_dir: pathlib.Path, doc_id: str, out_root: pathlib.Path, config: dict) -> None:
    normalized_path = doc_dir / "normalized.json"
    text_path = doc_dir / "text.txt"
    if not normalized_path.is_file() or not text_path.is_file():
        raise DatumError("missing_normalized", "document directory lacks normalized.json/text.txt")
    try:
        normalized = json.loads(normalized_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise DatumError("invalid_normalized", str(exc)) from exc
    if not isinstance(normalized, dict) or normalized.get("documentId") != doc_id:
        raise DatumError("invalid_normalized", "documentId mismatch")
    text = text_path.read_text(encoding="utf-8")
    if normalized.get("textSha256") != sha256_hex(text.encode("utf-8")):
        raise DatumError("invalid_normalized", "text.txt does not match normalized.json textSha256")
    source_sha = normalized.get("sourceSha256")
    if not isinstance(source_sha, str) or len(source_sha) != 64:
        raise DatumError("invalid_normalized", "invalid sourceSha256")
    chunks = build_chunks(
        doc_id,
        text,
        config["token_limit"],
        config["overlap"],
        config["min_tokens"],
        config["chunker_version"],
    )
    chunks_bytes = "".join(compact_json(chunk) for chunk in chunks).encode("utf-8")
    manifest = {
        "documentId": doc_id,
        "sourceSha256": source_sha,
        "chunkCount": len(chunks),
        "totalTokens": sum(chunk["tokenCount"] for chunk in chunks),
        "firstChunkId": chunks[0]["chunkId"],
        "lastChunkId": chunks[-1]["chunkId"],
        "chunksSha256": sha256_hex(chunks_bytes),
    }
    doc_out = out_root / "docs" / doc_id
    if doc_out.exists():
        shutil.rmtree(doc_out)
    doc_out.mkdir(parents=True, exist_ok=True)
    (doc_out / "chunks.jsonl").write_bytes(chunks_bytes)
    (doc_out / "chunks.manifest.json").write_text(canonical_json(manifest), encoding="utf-8", newline="\n")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic chunker-v1 reference transform")
    parser.add_argument("--input", default=None, help="datum input directory (default $normalized)")
    parser.add_argument("--out", default=None, help="output directory (default $OUT or /sandman/out)")
    parser.add_argument("--chunker-version", default=None)
    parser.add_argument("--token-limit", type=int, default=None)
    parser.add_argument("--overlap", type=int, default=None)
    parser.add_argument("--min-tokens", type=int, default=None)
    args = parser.parse_args(argv)

    input_root = pathlib.Path(args.input or os.environ.get("normalized") or DEFAULT_INPUT)
    out_root = pathlib.Path(args.out or os.environ.get("OUT") or "/sandman/out")
    config = {
        "chunker_version": args.chunker_version or os.environ.get("CHUNKER_VERSION") or CHUNKER_NAME,
        "token_limit": args.token_limit
        if args.token_limit is not None
        else int(os.environ.get("CHUNK_TOKENS") or DEFAULT_TOKEN_LIMIT),
        "overlap": args.overlap if args.overlap is not None else int(os.environ.get("CHUNK_OVERLAP") or DEFAULT_OVERLAP),
        "min_tokens": args.min_tokens
        if args.min_tokens is not None
        else int(os.environ.get("CHUNK_MIN_TOKENS") or DEFAULT_MIN_TOKENS),
    }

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
            chunk_document(doc_dir, doc_id, out_root, config)
        except DatumError as exc:
            failures += 1
            print(f"ERROR reason={exc.reason} document={doc_id}", file=sys.stderr)
        except Exception as exc:
            failures += 1
            print(f"ERROR reason=internal_error document={doc_id}", file=sys.stderr)
            print(f"detail: {exc}", file=sys.stderr)
    return 2 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
