#!/usr/bin/env python3
"""Deterministic quality-contract check for chunker-v1 output trees."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import sys

TOKEN_RE = re.compile(r"\w+|[^\w\s]", re.UNICODE)


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_json(path: pathlib.Path, errors: list[str], label: str) -> object | None:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        errors.append(f"{label}: cannot read JSON ({exc.__class__.__name__})")
        return None


def load_jsonl(path: pathlib.Path, errors: list[str], label: str) -> list[dict]:
    records: list[dict] = []
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except OSError as exc:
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


def check_document(
    doc_dir: pathlib.Path,
    input_root: pathlib.Path | None,
    token_limit: int,
    overlap: int,
    min_tokens: int,
    seen_chunk_ids: set[str],
) -> list[str]:
    errors: list[str] = []
    doc_id = doc_dir.name
    chunks_path = doc_dir / "chunks.jsonl"
    manifest_path = doc_dir / "chunks.manifest.json"
    if not chunks_path.is_file():
        return [f"{doc_id}: missing chunks.jsonl"]
    if not manifest_path.is_file():
        errors.append(f"{doc_id}: missing chunks.manifest.json")
    manifest = load_json(manifest_path, errors, doc_id) if manifest_path.is_file() else None
    chunks = load_jsonl(chunks_path, errors, doc_id)

    normalized_text = None
    normalized_doc = None
    if input_root is not None:
        normalized_path = input_root / "docs" / doc_id / "normalized.json"
        text_path = input_root / "docs" / doc_id / "text.txt"
        if normalized_path.is_file() and text_path.is_file():
            normalized_doc = load_json(normalized_path, errors, doc_id)
            normalized_text = text_path.read_text(encoding="utf-8")
        else:
            errors.append(f"{doc_id}: input normalized.json/text.txt missing")

    if not chunks:
        errors.append(f"{doc_id}: no chunks")
        return errors
    if manifest is None and not errors:
        errors.append(f"{doc_id}: missing chunks.manifest.json")

    previous_end: int | None = None
    previous_text = ""
    first_start = None
    last_end = None
    total_tokens = 0
    for expected_ordinal, chunk in enumerate(chunks):
        if chunk.get("schemaVersion") != 1:
            errors.append(f"{doc_id}: chunk {expected_ordinal} schemaVersion must be 1")
        if chunk.get("documentId") != doc_id:
            errors.append(f"{doc_id}: chunk {expected_ordinal} documentId mismatch")
        if chunk.get("ordinal") != expected_ordinal:
            errors.append(f"{doc_id}: chunk ordinal mismatch at {expected_ordinal}")
        text = chunk.get("text")
        if not isinstance(text, str) or not text:
            errors.append(f"{doc_id}: chunk {expected_ordinal} text invalid")
            text = ""
        chunk_id = chunk.get("chunkId")
        wanted_id = hashlib.sha256(
            f"{doc_id}\x00{expected_ordinal}\x00{text}".encode("utf-8")
        ).hexdigest()
        if chunk_id != wanted_id:
            errors.append(f"{doc_id}: chunk {expected_ordinal} chunkId mismatch")
        if not isinstance(chunk_id, str):
            chunk_id = ""
        if chunk_id in seen_chunk_ids:
            errors.append(f"{doc_id}: duplicate chunkId {chunk_id}")
        seen_chunk_ids.add(chunk_id)
        if chunk.get("contentSha256") != sha256_bytes(text.encode("utf-8")):
            errors.append(f"{doc_id}: chunk {expected_ordinal} contentSha256 mismatch")

        token_count = chunk.get("tokenCount")
        actual_tokens = len(TOKEN_RE.findall(text))
        if token_count != actual_tokens:
            errors.append(f"{doc_id}: chunk {expected_ordinal} tokenCount mismatch")
        if not isinstance(token_count, int) or token_count > token_limit:
            errors.append(f"{doc_id}: chunk {expected_ordinal} tokenCount exceeds {token_limit}")
        total_tokens += int(token_count or 0)

        chunker = chunk.get("chunker")
        if not isinstance(chunker, dict) or chunker.get("name") != "chunker-v1":
            errors.append(f"{doc_id}: chunk {expected_ordinal} chunker metadata invalid")
        elif chunker.get("tokenLimit") != token_limit or chunker.get("overlap") != overlap:
            errors.append(f"{doc_id}: chunk {expected_ordinal} chunker parameters mismatch")

        start = chunk.get("startOffset")
        end = chunk.get("endOffset")
        if not isinstance(start, int) or not isinstance(end, int) or start < 0 or end <= start:
            errors.append(f"{doc_id}: chunk {expected_ordinal} offsets invalid")
            continue
        if normalized_text is not None:
            if end > len(normalized_text):
                errors.append(f"{doc_id}: chunk {expected_ordinal} offsets outside text.txt")
            elif normalized_text[start:end] != text:
                errors.append(f"{doc_id}: chunk {expected_ordinal} text differs from text.txt slice")
        if first_start is None:
            first_start = start
        if previous_end is not None:
            if start < previous_end:
                overlap_text = text[: previous_end - start]
                overlap_tokens = len(TOKEN_RE.findall(overlap_text))
                if overlap_tokens > overlap:
                    errors.append(f"{doc_id}: chunk {expected_ordinal} overlap {overlap_tokens} > {overlap}")
                elif len(chunks) > 1 and overlap_tokens != overlap:
                    errors.append(f"{doc_id}: chunk {expected_ordinal} overlap {overlap_tokens} != {overlap}")
                if not normalized_text and not previous_text.endswith(overlap_text):
                    errors.append(f"{doc_id}: chunk {expected_ordinal} overlap text mismatch")
            elif start > previous_end:
                errors.append(f"{doc_id}: chunk {expected_ordinal} leaves a gap after previous chunk")
        previous_end = end
        previous_text = text
        last_end = end

    if len(chunks) > 1 and chunks[-1].get("tokenCount", 0) < min_tokens:
        errors.append(f"{doc_id}: trailing chunk below min_tokens was not merged")
    if normalized_text is not None:
        if first_start != 0 or last_end != len(normalized_text):
            errors.append(f"{doc_id}: chunks do not cover full text.txt range")
        else:
            covered = [False] * len(normalized_text)
            for chunk in chunks:
                start = chunk.get("startOffset")
                end = chunk.get("endOffset")
                if isinstance(start, int) and isinstance(end, int) and 0 <= start < end <= len(covered):
                    for index in range(start, end):
                        covered[index] = True
            if not all(covered):
                errors.append(f"{doc_id}: chunks do not cover every character of text.txt")

    if isinstance(manifest, dict):
        if manifest.get("documentId") != doc_id:
            errors.append(f"{doc_id}: chunks manifest documentId mismatch")
        if normalized_doc is not None and manifest.get("sourceSha256") != normalized_doc.get("sourceSha256"):
            errors.append(f"{doc_id}: chunks manifest sourceSha256 mismatch")
        source_sha = manifest.get("sourceSha256")
        if not isinstance(source_sha, str) or len(source_sha) != 64:
            errors.append(f"{doc_id}: chunks manifest invalid sourceSha256")
        if manifest.get("chunkCount") != len(chunks):
            errors.append(f"{doc_id}: chunks manifest chunkCount mismatch")
        if manifest.get("totalTokens") != total_tokens:
            errors.append(f"{doc_id}: chunks manifest totalTokens mismatch")
        if manifest.get("firstChunkId") != chunks[0].get("chunkId"):
            errors.append(f"{doc_id}: chunks manifest firstChunkId mismatch")
        if manifest.get("lastChunkId") != chunks[-1].get("chunkId"):
            errors.append(f"{doc_id}: chunks manifest lastChunkId mismatch")
        if manifest.get("chunksSha256") != sha256_bytes(chunks_path.read_bytes()):
            errors.append(f"{doc_id}: chunks manifest chunksSha256 mismatch")
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="validate chunker-v1 output contract")
    parser.add_argument("--root", required=True, help="chunk output tree root containing docs/")
    parser.add_argument("--input", default=None, help="normalized input tree root (optional checks)")
    parser.add_argument("--token-limit", type=int, default=int(os.environ.get("CHUNK_TOKENS") or 500))
    parser.add_argument("--overlap", type=int, default=int(os.environ.get("CHUNK_OVERLAP") or 50))
    parser.add_argument("--min-tokens", type=int, default=int(os.environ.get("CHUNK_MIN_TOKENS") or 20))
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    input_root = pathlib.Path(args.input) if args.input else None
    docs_root = root / "docs"
    if not docs_root.is_dir():
        print("check_chunk: ERROR: output has no docs/ directory", file=sys.stderr)
        return 1
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("check_chunk: ERROR: output has no document directories", file=sys.stderr)
        return 1
    all_errors: list[str] = []
    seen_chunk_ids: set[str] = set()
    for doc_dir in doc_dirs:
        all_errors.extend(
            check_document(
                doc_dir,
                input_root,
                args.token_limit,
                args.overlap,
                args.min_tokens,
                seen_chunk_ids,
            )
        )
    if all_errors:
        for error in all_errors:
            print(f"check_chunk: {error}", file=sys.stderr)
        print(f"check_chunk: FAILED with {len(all_errors)} error(s)", file=sys.stderr)
        return 1
    print(f"check_chunk: OK ({len(doc_dirs)} document(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
