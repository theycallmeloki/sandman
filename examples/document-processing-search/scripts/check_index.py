#!/usr/bin/env python3
"""Deterministic quality-contract check for lexical-index-v1 output trees."""

from __future__ import annotations

import argparse
import json
import pathlib
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from indexlib import (  # noqa: E402
    IndexFormatError,
    MANIFEST_SCHEMA,
    read_index_files,
    validate_index,
    verify_derived,
)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="check lexical-index-v1 output tree contract")
    parser.add_argument("--root", required=True, help="output tree root containing index/")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    index_dir = root / "index"
    errors: list[str] = []
    schema_path = index_dir / "schema.json"
    if not schema_path.is_file():
        errors.append("index/schema.json missing")
    else:
        try:
            schema = json.loads(schema_path.read_text(encoding="utf-8"))
            if schema != MANIFEST_SCHEMA:
                errors.append("index/schema.json differs from the expected manifest schema")
        except (OSError, json.JSONDecodeError) as exc:
            errors.append(f"index/schema.json invalid ({exc.__class__.__name__})")
    try:
        manifest_bytes, documents_bytes, postings_bytes = read_index_files(index_dir)
        index = validate_index(manifest_bytes, documents_bytes, postings_bytes)
        errors.extend(verify_derived(index))
    except IndexFormatError as exc:
        errors.append(f"{exc.code}: {exc.message}")
        index = None
    if errors:
        for error in errors:
            print(f"index-contract: {error}", file=sys.stderr)
        return 1
    manifest = index["manifest"]
    print(
        "index-contract: OK "
        f"documents={manifest['documentCount']} chunks={manifest['chunkCount']} "
        f"terms={manifest['termCount']}"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
