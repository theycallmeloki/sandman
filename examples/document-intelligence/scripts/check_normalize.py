#!/usr/bin/env python3
"""Deterministic quality-contract check for normalize-v1 output trees."""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import re
import sys
import unicodedata

LIGATURE_CODEPOINTS = {"\ufb00", "\ufb01", "\ufb02", "\ufb03", "\ufb04"}
CONTROL_RE = re.compile(r"[\x00-\x09\x0b-\x1f\x7f-\x9f]")
WHITESPACE_RUN_RE = re.compile(r"[^\S\n]{2,}", re.UNICODE)
LINE_EDGE_SPACE_RE = re.compile(r"(^|\n)[^\S\n]|[^\S\n](\n|$)", re.UNICODE)
BLANK_LINES_RE = re.compile(r"\n{4,}")


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_json(path: pathlib.Path, errors: list[str], label: str) -> object | None:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        errors.append(f"{label}: cannot read JSON ({exc.__class__.__name__})")
        return None


def check_document(doc_dir: pathlib.Path, input_root: pathlib.Path | None) -> list[str]:
    errors: list[str] = []
    doc_id = doc_dir.name
    normalized_path = doc_dir / "normalized.json"
    text_path = doc_dir / "text.txt"
    diff_path = doc_dir / "normalize.diff.json"
    if not normalized_path.is_file():
        return [f"{doc_id}: missing normalized.json"]
    doc = load_json(normalized_path, errors, doc_id)
    if not isinstance(doc, dict):
        return errors or [f"{doc_id}: normalized.json is not an object"]
    if not text_path.is_file():
        errors.append(f"{doc_id}: missing text.txt")
        return errors
    if not diff_path.is_file():
        errors.append(f"{doc_id}: missing normalize.diff.json")
    diff = load_json(diff_path, errors, doc_id) if diff_path.is_file() else None

    if doc.get("schemaVersion") != 1:
        errors.append(f"{doc_id}: schemaVersion must be 1")
    if doc.get("documentId") != doc_id:
        errors.append(f"{doc_id}: documentId mismatch")
    normalizer = doc.get("normalizer")
    if not isinstance(normalizer, dict) or normalizer.get("name") != "normalize-v1" or not normalizer.get("version"):
        errors.append(f"{doc_id}: normalizer must be normalize-v1 with version")
    source_sha = doc.get("sourceSha256")
    if not isinstance(source_sha, str) or len(source_sha) != 64:
        errors.append(f"{doc_id}: invalid sourceSha256")
    if input_root is not None:
        extract_path = input_root / "docs" / doc_id / "extract.json"
        if not extract_path.is_file():
            errors.append(f"{doc_id}: input extract.json missing")
        else:
            extract_doc = load_json(extract_path, errors, doc_id)
            if isinstance(extract_doc, dict) and extract_doc.get("sourceSha256") != source_sha:
                errors.append(f"{doc_id}: sourceSha256 does not match input extract.json")

    try:
        text = text_path.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        errors.append(f"{doc_id}: text.txt cannot be read ({exc.__class__.__name__})")
        return errors
    if "\r" in text:
        errors.append(f"{doc_id}: text.txt contains CR line endings")
    if unicodedata.normalize("NFC", text) != text:
        errors.append(f"{doc_id}: text.txt is not NFC")
    if any(ch in text for ch in LIGATURE_CODEPOINTS):
        errors.append(f"{doc_id}: text.txt contains raw ligature code point")
    if "\u00ad" in text:
        errors.append(f"{doc_id}: text.txt contains residual soft hyphen")
    if CONTROL_RE.search(text):
        errors.append(f"{doc_id}: text.txt contains control characters")
    if WHITESPACE_RUN_RE.search(text) or LINE_EDGE_SPACE_RE.search(text):
        errors.append(f"{doc_id}: text.txt contains horizontal whitespace runs or leading/trailing whitespace")
    if BLANK_LINES_RE.search(text):
        errors.append(f"{doc_id}: text.txt collapses more than two blank lines rule violated")
    if not text:
        errors.append(f"{doc_id}: normalized text is empty")
    if doc.get("textSha256") != sha256_bytes(text.encode("utf-8")):
        errors.append(f"{doc_id}: textSha256 mismatch")
    if doc.get("charCount") != len(text):
        errors.append(f"{doc_id}: charCount mismatch")

    page_count = doc.get("pageCount")
    offsets = doc.get("pageOffsets")
    if not isinstance(page_count, int) or page_count < 1:
        errors.append(f"{doc_id}: invalid pageCount")
    elif not isinstance(offsets, list) or len(offsets) != page_count:
        errors.append(f"{doc_id}: pageOffsets length does not match pageCount")
    elif not all(isinstance(value, int) for value in offsets) or offsets[0] != 0:
        errors.append(f"{doc_id}: pageOffsets must be integers starting at 0")
    else:
        if any(offsets[i] >= offsets[i + 1] for i in range(len(offsets) - 1)):
            errors.append(f"{doc_id}: pageOffsets must be strictly increasing")
        for index, offset in enumerate(offsets):
            if offset < 0 or offset > len(text):
                errors.append(f"{doc_id}: page offset out of range")
                continue
            if index + 1 < len(offsets):
                next_offset = offsets[index + 1]
                if next_offset < offset + 2 or text[next_offset - 2 : next_offset] != "\n\n":
                    errors.append(f"{doc_id}: pages must be separated by a single \\n\\n separator")
                else:
                    if not text[offset : next_offset - 2]:
                        errors.append(f"{doc_id}: page {index + 1} is empty")
            elif not text[offset:]:
                errors.append(f"{doc_id}: last page is empty")
    if input_root is not None:
        extract_path = input_root / "docs" / doc_id / "extract.json"
        if extract_path.is_file():
            extract_doc = load_json(extract_path, errors, doc_id)
            if isinstance(extract_doc, dict) and extract_doc.get("pageCount") != page_count:
                errors.append(f"{doc_id}: pageCount does not match input extraction")

    if isinstance(diff, dict):
        if diff.get("schemaVersion") != 1 or diff.get("documentId") != doc_id:
            errors.append(f"{doc_id}: normalize.diff.json schema/documentId invalid")
        operations = diff.get("operations")
        if not isinstance(operations, dict) or not operations:
            errors.append(f"{doc_id}: normalize.diff.json operations missing")
        elif not all(isinstance(k, str) and isinstance(v, int) and v >= 0 for k, v in operations.items()):
            errors.append(f"{doc_id}: normalize.diff.json operation counts invalid")
        if diff.get("outputCharCount") != len(text):
            errors.append(f"{doc_id}: normalize.diff.json outputCharCount mismatch")
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="validate normalize-v1 output contract")
    parser.add_argument("--root", required=True, help="normalize output tree root containing docs/")
    parser.add_argument("--input", default=None, help="extraction input tree root (optional source/page checks)")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    input_root = pathlib.Path(args.input) if args.input else None
    docs_root = root / "docs"
    if not docs_root.is_dir():
        print("check_normalize: ERROR: output has no docs/ directory", file=sys.stderr)
        return 1
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("check_normalize: ERROR: output has no document directories", file=sys.stderr)
        return 1
    all_errors: list[str] = []
    for doc_dir in doc_dirs:
        all_errors.extend(check_document(doc_dir, input_root))
    if all_errors:
        for error in all_errors:
            print(f"check_normalize: {error}", file=sys.stderr)
        print(f"check_normalize: FAILED with {len(all_errors)} error(s)", file=sys.stderr)
        return 1
    print(f"check_normalize: OK ({len(doc_dirs)} document(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
