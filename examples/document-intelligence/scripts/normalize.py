#!/usr/bin/env python3
"""Deterministic text normalization reference transform (normalize-v1).

Reads an extraction datum tree (``docs/<documentId>/extract.json`` plus
``pages/<NNNN>.txt``) from the input binding path (``$extractions`` by default)
and writes deterministic UTF-8/LF normalization outputs under ``$OUT``
defaulting to ``/sandman/out`` and preserving ``docs/<documentId>/...``.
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
import unicodedata

NORMALIZER_NAME = "normalize-v1"
NORMALIZER_VERSION = "1"
DEFAULT_INPUT = "/sandman/in/extractions"

LIGATURES = {
    "\ufb00": "ff",
    "\ufb01": "fi",
    "\ufb02": "fl",
    "\ufb03": "ffi",
    "\ufb04": "ffl",
}
QUOTES = {
    "\u2018": "'",
    "\u2019": "'",
    "\u201a": "'",
    "\u201b": "'",
    "\u201c": '"',
    "\u201d": '"',
    "\u201e": '"',
    "\u201f": '"',
}
DASHES = {
    "\u2010": "-",
    "\u2011": "-",
    "\u2012": "-",
    "\u2013": "-",
    "\u2014": "-",
    "\u2015": "-",
    "\u2212": "-",
}
OPERATIONS = [
    "blank_line_collapses",
    "control_chars",
    "dashes",
    "hyphenation_joins",
    "ligatures",
    "line_endings",
    "page_joins",
    "quotations",
    "soft_hyphens",
    "unicode_nfc",
    "whitespace_runs",
]

HYPHENATION_RE = re.compile(r"(?<=[^\W\d_])-\n(?=[^\W\d_])", re.UNICODE)
WHITESPACE_RE = re.compile(r"[^\S\n]+", re.UNICODE)
BLANK_LINES_RE = re.compile(r"\n{4,}")
CONTROL_RE = re.compile(r"[\x00-\x09\x0b-\x1f\x7f-\x9f]")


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


def count_mapped(text: str, mapping: dict[str, str]) -> tuple[str, int]:
    count = sum(text.count(ch) for ch in mapping)
    for old, new in mapping.items():
        text = text.replace(old, new)
    return text, count


def normalize_page(text: str, ops: dict[str, int]) -> str:
    # Normalize line endings first so subsequent newline rules see LF only.
    crlf = text.count("\r\n")
    if crlf:
        text = text.replace("\r\n", "\n")
    cr = text.count("\r")
    if cr:
        text = text.replace("\r", "\n")
    ops["line_endings"] += crlf + cr

    nfc = unicodedata.normalize("NFC", text)
    if nfc != text:
        # Count changed code points conservatively as one operation per change.
        ops["unicode_nfc"] += sum(1 for a, b in zip(text, nfc) if a != b) + abs(len(text) - len(nfc))
    text = nfc

    text, count = count_mapped(text, LIGATURES)
    ops["ligatures"] += count

    soft = text.count("\u00ad")
    if soft:
        text = text.replace("\u00ad", "")
        ops["soft_hyphens"] += soft

    text, joins = HYPHENATION_RE.subn("", text)
    ops["hyphenation_joins"] += joins

    text, count = count_mapped(text, QUOTES)
    ops["quotations"] += count
    text, count = count_mapped(text, DASHES)
    ops["dashes"] += count

    text, controls = CONTROL_RE.subn("", text)
    ops["control_chars"] += controls

    lines: list[str] = []
    changed_whitespace = 0
    for line in text.split("\n"):
        stripped = line.strip(" \t\v\f")
        collapsed = WHITESPACE_RE.sub(" ", stripped)
        if collapsed != line:
            changed_whitespace += 1
        lines.append(collapsed)
    text = "\n".join(lines)
    ops["whitespace_runs"] += changed_whitespace

    text, collapses = BLANK_LINES_RE.subn("\n\n\n", text)
    ops["blank_line_collapses"] += collapses

    return text.strip("\n")


def normalize_document(
    doc_dir: pathlib.Path,
    doc_id: str,
    out_root: pathlib.Path,
) -> None:
    extract_path = doc_dir / "extract.json"
    if not extract_path.is_file():
        raise DatumError("missing_extract", "document directory has no extract.json")
    try:
        extract_doc = json.loads(extract_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise DatumError("invalid_extract", str(exc)) from exc
    if not isinstance(extract_doc, dict):
        raise DatumError("invalid_extract", "extract.json is not an object")
    if extract_doc.get("documentId") != doc_id:
        raise DatumError("invalid_extract", "documentId mismatch")
    source_sha = extract_doc.get("sourceSha256")
    if not isinstance(source_sha, str) or len(source_sha) != 64:
        raise DatumError("invalid_extract", "invalid sourceSha256")
    pages = extract_doc.get("pages")
    if not isinstance(pages, list) or not pages:
        raise DatumError("invalid_extract", "pages must be a non-empty array")

    ops = {name: 0 for name in OPERATIONS}
    input_char_count = 0
    page_texts: list[str] = []
    pages_dir = doc_dir / "pages"
    for index, page in enumerate(pages, start=1):
        if not isinstance(page, dict) or page.get("pageNumber") != index:
            raise DatumError("invalid_extract", "page order mismatch")
        page_file = pages_dir / f"{index:04d}.txt"
        if page_file.is_file():
            raw_text = page_file.read_text(encoding="utf-8")
        else:
            raw_text = page.get("text")
            if not isinstance(raw_text, str):
                raise DatumError("missing_page_text", f"page {index} text missing")
        input_char_count += len(raw_text)
        page_texts.append(normalize_page(raw_text, ops))

    offsets: list[int] = []
    parts: list[str] = []
    cursor = 0
    for page_index, page_text in enumerate(page_texts):
        if page_index:
            parts.append("\n\n")
            cursor += 2
            ops["page_joins"] += 1
        offsets.append(cursor)
        parts.append(page_text)
        cursor += len(page_text)
    full_text = "".join(parts)

    normalized_doc = {
        "schemaVersion": 1,
        "documentId": doc_id,
        "sourceSha256": source_sha,
        "normalizer": {"name": NORMALIZER_NAME, "version": NORMALIZER_VERSION},
        "pageCount": len(page_texts),
        "pageOffsets": offsets,
        "charCount": len(full_text),
        "textSha256": sha256_hex(full_text.encode("utf-8")),
        "warnings": [],
    }
    diff = {
        "schemaVersion": 1,
        "documentId": doc_id,
        "normalizer": {"name": NORMALIZER_NAME, "version": NORMALIZER_VERSION},
        "inputCharCount": input_char_count,
        "outputCharCount": len(full_text),
        "operations": {name: ops[name] for name in OPERATIONS},
    }

    doc_out = out_root / "docs" / doc_id
    if doc_out.exists():
        shutil.rmtree(doc_out)
    doc_out.mkdir(parents=True, exist_ok=True)
    (doc_out / "normalized.json").write_text(canonical_json(normalized_doc), encoding="utf-8", newline="\n")
    (doc_out / "text.txt").write_text(full_text, encoding="utf-8", newline="")
    (doc_out / "normalize.diff.json").write_text(canonical_json(diff), encoding="utf-8", newline="\n")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic normalize-v1 reference transform")
    parser.add_argument("--input", default=None, help="datum input directory (default $extractions)")
    parser.add_argument("--out", default=None, help="output directory (default $OUT or /sandman/out)")
    args = parser.parse_args(argv)

    input_root = pathlib.Path(args.input or os.environ.get("extractions") or DEFAULT_INPUT)
    out_root = pathlib.Path(args.out or os.environ.get("OUT") or "/sandman/out")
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
            normalize_document(doc_dir, doc_id, out_root)
        except DatumError as exc:
            failures += 1
            print(f"ERROR reason={exc.reason} document={doc_id}", file=sys.stderr)
        except Exception as exc:  # internal failure: non-zero exit, no output
            failures += 1
            print(f"ERROR reason=internal_error document={doc_id}", file=sys.stderr)
            print(f"detail: {exc}", file=sys.stderr)
    return 2 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
