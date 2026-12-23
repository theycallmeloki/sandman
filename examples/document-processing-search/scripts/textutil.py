#!/usr/bin/env python3
"""Shared deterministic text analysis helpers for the local example."""

from __future__ import annotations

import hashlib
import json
import re
import unicodedata

ANALYZER_NAME = "unicode-word-v1"
WORD_RE = re.compile(r"[^\W_]+", re.UNICODE)
STOPWORDS = tuple(
    sorted(
        {
            "a", "about", "an", "and", "are", "as", "at", "be", "been", "but",
            "by", "can", "do", "does", "for", "from", "had", "has", "have",
            "he", "her", "his", "how", "if", "in", "into", "is", "it", "its",
            "may", "no", "not", "of", "on", "or", "our", "she", "should", "so",
            "some", "than", "that", "the", "their", "them", "then", "there",
            "these", "they", "this", "those", "to", "too", "was", "we", "were",
            "what", "when", "where", "which", "who", "will", "with", "would",
            "you", "your",
        }
    )
)
STOPWORD_SET = frozenset(STOPWORDS)
STOPWORDS_SHA256 = hashlib.sha256(("\n".join(STOPWORDS) + "\n").encode("utf-8")).hexdigest()


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def sha256_hex(text: str) -> str:
    return sha256_bytes(text.encode("utf-8"))


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def compact_json(document: object) -> str:
    return json.dumps(document, sort_keys=True, separators=(",", ":"), ensure_ascii=False) + "\n"


def tree_digest(root) -> str:
    lines = []
    for path in sorted(p for p in root.rglob("*") if p.is_file() and not p.is_symlink()):
        rel = path.relative_to(root).as_posix()
        data = path.read_bytes()
        lines.append(f"{rel}\t{len(data)}\t{sha256_bytes(data)}\n")
    return sha256_bytes("".join(lines).encode("utf-8"))


def analyzer_descriptor() -> dict:
    return {
        "name": ANALYZER_NAME,
        "normalization": "NFKC",
        "lowercase": True,
        "stopwordsSha256": STOPWORDS_SHA256,
        "stopwordCount": len(STOPWORDS),
    }


def normalized_text(text: str) -> str:
    return unicodedata.normalize("NFKC", text)


def word_spans(text: str) -> list[tuple[int, int]]:
    return [(match.start(), match.end()) for match in WORD_RE.finditer(normalized_text(text))]


def word_tokens(text: str) -> list[str]:
    return [match.group(0) for match in WORD_RE.finditer(normalized_text(text))]


def tokens(text: str) -> list[str]:
    result: list[str] = []
    for token in word_tokens(text):
        lowered = token.casefold()
        if lowered in STOPWORD_SET:
            continue
        result.append(lowered)
    return result


def make_chunk_id(document_id: str, ordinal: int, text: str) -> str:
    return sha256_hex(f"{document_id}\x00{ordinal}\x00{text}")
