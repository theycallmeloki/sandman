#!/usr/bin/env python3
"""Deterministic real text extraction for Markdown and plain-text documents.

This is a genuine local text extraction pass, not an OCR fixture stub: it
decodes UTF-8 strictly, rejects binary/empty/unsupported inputs with stable
failure reasons, converts Markdown structure (headings, lists, links, inline
code, fences) into ordered plain text, and records a title when one is present.

Reads matched datum input from ``$documents`` (default ``/sandman/in/documents``)
and writes ``docs/<documentId>/extract.json`` and ``extract.summary.json`` under
``$OUT`` (default ``/sandman/out``).
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import re
import shutil
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from textutil import (  # noqa: E402
    canonical_json,
    normalized_text,
    sha256_bytes,
    sha256_hex,
    tokens,
    word_tokens,
)

DEFAULT_INPUT = "/sandman/in/documents"
EXTRACTOR_NAME = "markdown-text-extractor"
EXTRACTOR_VERSION = "extract-v1"
SUPPORTED = {".md": "text/markdown", ".txt": "text/plain"}
HEADING_RE = re.compile(r"^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$")
LIST_RE = re.compile(r"^\s{0,3}(?:[-*+]|\d+[.)])\s+")
QUOTE_RE = re.compile(r"^\s{0,3}>\s?")


class DatumError(Exception):
    def __init__(self, reason: str, detail: str = "") -> None:
        super().__init__(detail or reason)
        self.reason = reason
        self.detail = detail


def clean_inline(line: str) -> str:
    line = re.sub(r"!\[([^\]]*)\]\([^)]*\)", r"\1", line)
    line = re.sub(r"\[([^\]]+)\]\([^)]*\)", r"\1", line)
    line = re.sub(r"`([^`]+)`", r"\1", line)
    line = re.sub(r"\*\*([^*]+)\*\*", r"\1", line)
    line = re.sub(r"__([^_]+)__", r"\1", line)
    line = re.sub(r"(?<!\w)\*([^*\n]+)\*(?!\w)", r"\1", line)
    line = re.sub(r"(?<!\w)_([^_\n]+)_(?!\w)", r"\1", line)
    return line


def collapse_blank_lines(text: str) -> str:
    text = re.sub(r"\n{3,}", "\n\n", text)
    return text.strip("\n") + "\n"


def extract_markdown(text: str) -> tuple[str, str | None]:
    title: str | None = None
    lines: list[str] = []
    in_fence = False
    for raw in text.split("\n"):
        stripped = raw.strip()
        if stripped.startswith("```") or stripped.startswith("~~~"):
            in_fence = not in_fence
            continue
        if in_fence:
            lines.append(raw.rstrip())
            continue
        heading = HEADING_RE.match(raw)
        if heading:
            content = clean_inline(heading.group(2)).strip()
            if title is None and content:
                title = content
            lines.append(content)
            continue
        line = LIST_RE.sub("", raw)
        line = QUOTE_RE.sub("", line)
        lines.append(clean_inline(line).rstrip())
    if in_fence:
        raise DatumError("unterminated_code_fence", "markdown code fence was not closed")
    return collapse_blank_lines("\n".join(lines)), title


def extract_text(text: str) -> tuple[str, str | None]:
    lines = [line.rstrip() for line in text.split("\n")]
    for line in lines:
        if line.strip():
            title_text = line.strip()
            title = title_text if len(title_text) <= 120 else title_text[:117] + "..."
            return collapse_blank_lines("\n".join(lines)), title
    return collapse_blank_lines("\n".join(lines)), None


def extract_document(
    doc_dir: pathlib.Path, document_id: str, input_root: pathlib.Path, out_root: pathlib.Path
) -> dict:
    source_meta_path = doc_dir / "source.json"
    if not source_meta_path.is_file():
        raise DatumError("missing_source_metadata", "document directory lacks source.json")
    try:
        source_meta = json.loads(source_meta_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise DatumError("invalid_source_metadata", str(exc)) from exc
    if not isinstance(source_meta, dict) or source_meta.get("documentId") != document_id:
        raise DatumError("invalid_source_metadata", "documentId mismatch")
    source_rel = source_meta.get("sourcePath")
    if not isinstance(source_rel, str):
        raise DatumError("invalid_source_metadata", "missing sourcePath")
    source_path = input_root / source_rel
    if not source_path.is_file():
        source_path = doc_dir / pathlib.PurePosixPath(source_rel).name
    if not source_path.is_file():
        raise DatumError("missing_source", f"source file not found: {source_rel}")
    ext = pathlib.PurePosixPath(source_rel).suffix.lower()
    media_type = SUPPORTED.get(ext)
    if media_type is None:
        raise DatumError("unsupported_media_type", f"unsupported extension {ext!r}")
    raw = source_path.read_bytes()
    if sha256_bytes(raw) != source_meta.get("sourceSha256"):
        raise DatumError("source_checksum_mismatch", "source bytes differ from source.json")
    if len(raw) != source_meta.get("bytes"):
        raise DatumError("source_checksum_mismatch", "source length differs from source.json")
    if b"\x00" in raw:
        raise DatumError("binary_document", "source contains NUL bytes")
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise DatumError("invalid_utf8", f"document is not valid UTF-8: {exc}") from exc
    if text.startswith("\ufeff"):
        text = text[1:]
    text = text.replace("\r\n", "\n").replace("\r", "\n")
    if not text.strip():
        raise DatumError("empty_document", "document has no text")
    if ext == ".md":
        plain, title = extract_markdown(text)
    else:
        plain, title = extract_text(text)
    if not plain.strip() or not word_tokens(plain):
        raise DatumError("empty_document", "document has no word tokens after extraction")
    index_token_count = len(tokens(plain))
    text_sha = sha256_hex(plain)
    record = {
        "schemaVersion": 1,
        "documentId": document_id,
        "sourcePath": source_rel,
        "sourceSha256": source_meta["sourceSha256"],
        "mediaType": media_type,
        "title": title,
        "text": plain,
        "textSha256": text_sha,
        "charCount": len(plain),
        "wordCount": len(word_tokens(plain)),
        "indexTokenCount": index_token_count,
        "extractor": {"name": EXTRACTOR_NAME, "version": EXTRACTOR_VERSION},
    }
    summary = {
        "schemaVersion": 1,
        "documentId": document_id,
        "sourcePath": source_rel,
        "sourceSha256": source_meta["sourceSha256"],
        "title": title,
        "textSha256": text_sha,
        "charCount": record["charCount"],
        "wordCount": record["wordCount"],
        "indexTokenCount": index_token_count,
    }
    doc_out = out_root / "docs" / document_id
    if doc_out.exists():
        shutil.rmtree(doc_out)
    doc_out.mkdir(parents=True, exist_ok=True)
    (doc_out / "extract.json").write_text(canonical_json(record), encoding="utf-8", newline="\n")
    (doc_out / "extract.summary.json").write_text(
        canonical_json(summary), encoding="utf-8", newline="\n"
    )
    return summary


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="local Markdown/text extraction transform")
    parser.add_argument("--input", default=None, help="datum input directory (default $documents)")
    parser.add_argument("--out", default=None, help="output directory (default $OUT)")
    args = parser.parse_args(argv)
    input_root = pathlib.Path(args.input or os.environ.get("documents") or DEFAULT_INPUT)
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
            extract_document(doc_dir, doc_id, input_root, out_root)
        except DatumError as exc:
            failures += 1
            print(f"ERROR reason={exc.reason} document={doc_id}", file=sys.stderr)
            if exc.detail:
                print(f"detail: {exc.detail}", file=sys.stderr)
        except Exception as exc:  # unexpected internal failure stays a coded failure
            failures += 1
            print(f"ERROR reason=internal_error document={doc_id}", file=sys.stderr)
            print(f"detail: {exc}", file=sys.stderr)
    return 2 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
