#!/usr/bin/env python3
"""Deterministic quality-contract check for extract-v1 output trees."""

from __future__ import annotations

import argparse
import json
import pathlib
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from textutil import sha256_hex, word_tokens  # noqa: E402


def load_json(path: pathlib.Path, errors: list[str], label: str) -> object | None:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        errors.append(f"{label}: cannot read JSON ({exc.__class__.__name__})")
        return None


def check_document(doc_dir: pathlib.Path) -> list[str]:
    errors: list[str] = []
    doc_id = doc_dir.name
    record_path = doc_dir / "extract.json"
    summary_path = doc_dir / "extract.summary.json"
    if not record_path.is_file():
        return [f"{doc_id}: missing extract.json"]
    if not summary_path.is_file():
        errors.append(f"{doc_id}: missing extract.summary.json")
    record = load_json(record_path, errors, doc_id)
    summary = load_json(summary_path, errors, doc_id) if summary_path.is_file() else None
    if not isinstance(record, dict):
        errors.append(f"{doc_id}: extract.json is not an object")
        return errors
    if record.get("schemaVersion") != 1:
        errors.append(f"{doc_id}: schemaVersion must be 1")
    if record.get("documentId") != doc_id:
        errors.append(f"{doc_id}: documentId mismatch")
    for field in ("sourcePath", "sourceSha256", "mediaType", "text", "textSha256"):
        if not isinstance(record.get(field), str) or not record.get(field):
            errors.append(f"{doc_id}: missing or empty {field}")
    title = record.get("title")
    if title is not None and (not isinstance(title, str) or not title.strip()):
        errors.append(f"{doc_id}: title must be null or non-empty string")
    text = record.get("text")
    if isinstance(text, str):
        if record.get("textSha256") != sha256_hex(text):
            errors.append(f"{doc_id}: textSha256 mismatch")
        if record.get("charCount") != len(text):
            errors.append(f"{doc_id}: charCount mismatch")
        if record.get("wordCount") != len(word_tokens(text)):
            errors.append(f"{doc_id}: wordCount mismatch")
        if not text.strip():
            errors.append(f"{doc_id}: empty extracted text")
    extractor = record.get("extractor")
    if not isinstance(extractor, dict) or extractor.get("name") != "markdown-text-extractor":
        errors.append(f"{doc_id}: unexpected extractor metadata")
    if isinstance(summary, dict):
        for field in ("documentId", "sourcePath", "sourceSha256", "title", "textSha256", "charCount", "wordCount"):
            if summary.get(field) != record.get(field):
                errors.append(f"{doc_id}: summary {field} differs from extract.json")
    elif summary is not None:
        errors.append(f"{doc_id}: extract.summary.json is not an object")
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="check extract-v1 output tree contract")
    parser.add_argument("--root", required=True, help="output tree root")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    docs_root = root / "docs"
    errors: list[str] = []
    if not docs_root.is_dir():
        errors.append("docs/: directory missing")
    else:
        doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
        if not doc_dirs:
            errors.append("docs/: no document directories")
        for doc_dir in doc_dirs:
            errors.extend(check_document(doc_dir))
    if errors:
        for error in errors:
            print(f"extract-contract: {error}", file=sys.stderr)
        return 1
    print(f"extract-contract: OK ({len(doc_dirs)} document(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
