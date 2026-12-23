#!/usr/bin/env python3
"""Deterministic quality-contract check for chunker-v1 output trees."""

from __future__ import annotations

import argparse
import json
import pathlib
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from textutil import sha256_hex  # noqa: E402


def load_jsonl(path: pathlib.Path, errors: list[str], label: str) -> list[dict]:
    records: list[dict] = []
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except OSError as exc:
        errors.append(f"{label}: cannot read chunks.jsonl ({exc.__class__.__name__})")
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


def check_document(doc_dir: pathlib.Path, input_root: pathlib.Path | None, seen: set[str]) -> list[str]:
    errors: list[str] = []
    doc_id = doc_dir.name
    chunks_path = doc_dir / "chunks.jsonl"
    manifest_path = doc_dir / "chunks.manifest.json"
    if not chunks_path.is_file():
        return [f"{doc_id}: missing chunks.jsonl"]
    if not manifest_path.is_file():
        errors.append(f"{doc_id}: missing chunks.manifest.json")
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8")) if manifest_path.is_file() else None
    except (OSError, json.JSONDecodeError) as exc:
        errors.append(f"{doc_id}: cannot read chunks.manifest.json ({exc.__class__.__name__})")
        manifest = None
    chunks = load_jsonl(chunks_path, errors, doc_id)
    if not chunks:
        errors.append(f"{doc_id}: no chunks")
        return errors
    chunks_bytes = chunks_path.read_bytes()
    if isinstance(manifest, dict):
        if manifest.get("documentId") != doc_id:
            errors.append(f"{doc_id}: manifest documentId mismatch")
        if manifest.get("chunkCount") != len(chunks):
            errors.append(f"{doc_id}: manifest chunkCount mismatch")
        if manifest.get("chunksSha256") != sha256_hex(chunks_bytes.decode("utf-8")):
            errors.append(f"{doc_id}: manifest chunksSha256 mismatch")
        if manifest.get("firstChunkId") != chunks[0].get("chunkId"):
            errors.append(f"{doc_id}: manifest firstChunkId mismatch")
        if manifest.get("lastChunkId") != chunks[-1].get("chunkId"):
            errors.append(f"{doc_id}: manifest lastChunkId mismatch")
        if manifest.get("totalTokens") != sum(int(c.get("tokenCount") or 0) for c in chunks):
            errors.append(f"{doc_id}: manifest totalTokens mismatch")
    elif manifest is not None:
        errors.append(f"{doc_id}: chunks.manifest.json is not an object")

    extract_text = None
    if input_root is not None:
        extract_path = input_root / "docs" / doc_id / "extract.json"
        try:
            extract = json.loads(extract_path.read_text(encoding="utf-8"))
            if isinstance(extract, dict) and isinstance(extract.get("text"), str):
                extract_text = extract["text"]
                if isinstance(manifest, dict) and manifest.get("sourceSha256") != extract.get("sourceSha256"):
                    errors.append(f"{doc_id}: manifest sourceSha256 differs from extract.json")
        except (OSError, json.JSONDecodeError):
            errors.append(f"{doc_id}: input extract.json missing or invalid")

    for ordinal, chunk in enumerate(chunks):
        if chunk.get("schemaVersion") != 1:
            errors.append(f"{doc_id}: chunk {ordinal} schemaVersion must be 1")
        if chunk.get("documentId") != doc_id:
            errors.append(f"{doc_id}: chunk {ordinal} documentId mismatch")
        if chunk.get("ordinal") != ordinal:
            errors.append(f"{doc_id}: chunk ordinal {chunk.get('ordinal')!r} != {ordinal}")
        chunk_id = chunk.get("chunkId")
        if not isinstance(chunk_id, str) or not chunk_id:
            errors.append(f"{doc_id}: chunk {ordinal} missing chunkId")
        elif chunk_id in seen:
            errors.append(f"{doc_id}: duplicate chunkId {chunk_id}")
        else:
            seen.add(chunk_id)
        text = chunk.get("text")
        if not isinstance(text, str) or not text:
            errors.append(f"{doc_id}: chunk {ordinal} missing text")
            continue
        if chunk.get("contentSha256") != sha256_hex(text):
            errors.append(f"{doc_id}: chunk {ordinal} contentSha256 mismatch")
        start, end = chunk.get("startOffset"), chunk.get("endOffset")
        if not isinstance(start, int) or not isinstance(end, int) or start < 0 or end <= start:
            errors.append(f"{doc_id}: chunk {ordinal} invalid offsets")
        elif extract_text is not None and extract_text[start:end] != text:
            errors.append(f"{doc_id}: chunk {ordinal} text differs from extract offsets")
        token_count = chunk.get("tokenCount")
        if not isinstance(token_count, int) or token_count < 1:
            errors.append(f"{doc_id}: chunk {ordinal} invalid tokenCount")
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="check chunker-v1 output tree contract")
    parser.add_argument("--root", required=True, help="output tree root")
    parser.add_argument("--input", default=None, help="optional extract input tree root")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    input_root = pathlib.Path(args.input) if args.input else None
    docs_root = root / "docs"
    errors: list[str] = []
    if not docs_root.is_dir():
        errors.append("docs/: directory missing")
    else:
        doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
        if not doc_dirs:
            errors.append("docs/: no document directories")
        seen: set[str] = set()
        for doc_dir in doc_dirs:
            errors.extend(check_document(doc_dir, input_root, seen))
    if errors:
        for error in errors:
            print(f"chunk-contract: {error}", file=sys.stderr)
        return 1
    print(f"chunk-contract: OK ({len(doc_dirs)} document(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
