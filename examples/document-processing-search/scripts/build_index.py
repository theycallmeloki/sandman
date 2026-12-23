#!/usr/bin/env python3
"""Deterministic lexical search-index builder (lexical-index-v1).

Reads chunked document output (``docs/<documentId>/chunks.jsonl`` and
``chunks.manifest.json``) from ``$chunks`` (or ``--input``) and writes a single
content-addressed index under ``$OUT/index``::

    index/manifest.json
    index/documents.jsonl
    index/postings.jsonl
    index/schema.json

The transform fails closed (exit 2, stable ``ERROR reason=...`` lines) on
missing/corrupt inputs, duplicate chunk IDs, or inconsistent counts, and writes
no partial index.
"""

from __future__ import annotations

import argparse
import os
import pathlib
import shutil
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from indexlib import (  # noqa: E402
    IndexFormatError,
    build_index_data,
    read_index_files,
    validate_index,
)

DEFAULT_INPUT = "/sandman/in/chunks"


def write_index(out_root: pathlib.Path, files: dict[str, bytes]) -> None:
    index_dir = out_root / "index"
    if index_dir.exists():
        shutil.rmtree(index_dir)
    tmp_dir = out_root / ".index-tmp"
    if tmp_dir.exists():
        shutil.rmtree(tmp_dir)
    tmp_dir.mkdir(parents=True, exist_ok=True)
    for name, data in files.items():
        (tmp_dir / name).write_bytes(data)
    # Validate the materialized bytes before making them visible.
    manifest_bytes, documents_bytes, postings_bytes = read_index_files(tmp_dir)
    validate_index(manifest_bytes, documents_bytes, postings_bytes)
    tmp_dir.rename(index_dir)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="build a deterministic lexical search index")
    parser.add_argument("--input", default=None, help="chunks input root (default $chunks)")
    parser.add_argument("--out", default=None, help="output root (default $OUT)")
    args = parser.parse_args(argv)
    input_root = pathlib.Path(args.input or os.environ.get("chunks") or DEFAULT_INPUT)
    out_root = pathlib.Path(args.out or os.environ.get("OUT") or "/sandman/out")
    try:
        _manifest, files = build_index_data(input_root)
        write_index(out_root, files)
    except IndexFormatError as exc:
        print(f"ERROR reason={exc.code} document=-", file=sys.stderr)
        if exc.message:
            print(f"detail: {exc.message}", file=sys.stderr)
        return 2
    except Exception as exc:
        print("ERROR reason=internal_error document=-", file=sys.stderr)
        print(f"detail: {exc}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
