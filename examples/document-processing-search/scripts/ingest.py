#!/usr/bin/env python3
"""Deterministic local corpus ingestion for the document-processing-search example.

Reads a flat corpus of Markdown and plain-text documents, verifies pinned
checksums when ``corpus/SHA256SUMS`` is present, and writes a full-snapshot
documents source tree::

    <out>/docs/<documentId>/source.<ext>
    <out>/docs/<documentId>/source.json
    <out>/.sandman/ingest-manifest.json

No network, timestamps, or host state are used.
"""

from __future__ import annotations

import argparse
import json
import pathlib
import re
import shutil
import sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from textutil import canonical_json, sha256_bytes, tree_digest  # noqa: E402

SAFE_ID = re.compile(r"^[a-z0-9][a-z0-9-]*$")
MEDIA_TYPES = {
    ".md": "text/markdown",
    ".txt": "text/plain",
}


class IngestError(Exception):
    pass


def load_checksums(corpus: pathlib.Path) -> dict[str, str]:
    path = corpus / "SHA256SUMS"
    if not path.is_file():
        return {}
    checksums: dict[str, str] = {}
    for number, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
        line = raw.strip()
        if not line:
            continue
        parts = line.split(None, 1)
        if len(parts) != 2 or len(parts[0]) != 64:
            raise IngestError(f"{path.name}: line {number}: malformed checksum line")
        checksums[parts[1].lstrip("*")] = parts[0]
    return checksums


def ingest(corpus: pathlib.Path, out: pathlib.Path) -> dict:
    if not corpus.is_dir():
        raise IngestError(f"corpus directory missing: {corpus}")
    checksums = load_checksums(corpus)
    sources = sorted(
        p for p in corpus.iterdir() if p.is_file() and p.name != "SHA256SUMS"
    )
    if not sources:
        raise IngestError("corpus has no documents")
    if checksums:
        unpinned = [p.name for p in sources if p.name not in checksums]
        if unpinned:
            raise IngestError(f"corpus files not pinned in SHA256SUMS: {unpinned}")

    prepared: list[dict] = []
    seen: set[str] = set()
    for source in sources:
        ext = source.suffix.lower()
        media_type = MEDIA_TYPES.get(ext)
        if media_type is None:
            raise IngestError(f"unsupported corpus file extension: {source.name}")
        document_id = re.sub(r"[^a-z0-9-]+", "-", source.stem.lower()).strip("-")
        if not SAFE_ID.match(document_id or ""):
            raise IngestError(f"cannot derive safe documentId from {source.name!r}")
        if document_id in seen:
            raise IngestError(f"duplicate documentId: {document_id}")
        seen.add(document_id)
        data = source.read_bytes()
        digest = sha256_bytes(data)
        expected = checksums.get(source.name)
        if expected is not None and expected != digest:
            raise IngestError(
                f"checksum mismatch for {source.name}: want {expected}, got {digest}"
            )
        prepared.append(
            {
                "documentId": document_id,
                "sourcePath": f"docs/{document_id}/source{ext}",
                "sourceSha256": digest,
                "bytes": len(data),
                "mediaType": media_type,
                "_data": data,
            }
        )

    if out.exists():
        shutil.rmtree(out)
    out.mkdir(parents=True, exist_ok=True)
    public_docs: list[dict] = []
    for item in sorted(prepared, key=lambda value: value["documentId"]):
        doc_dir = out / "docs" / item["documentId"]
        doc_dir.mkdir(parents=True, exist_ok=True)
        (out / item["sourcePath"]).write_bytes(item["_data"])
        public = {k: v for k, v in item.items() if not k.startswith("_")}
        (doc_dir / "source.json").write_text(
            canonical_json({"schemaVersion": 1, **public}),
            encoding="utf-8",
            newline="\n",
        )
        public_docs.append(public)

    manifest = {
        "schemaVersion": 1,
        "snapshot": "corpus-v1",
        "documents": public_docs,
    }
    sandman_dir = out / ".sandman"
    sandman_dir.mkdir(parents=True, exist_ok=True)
    (sandman_dir / "ingest-manifest.json").write_text(
        canonical_json(manifest), encoding="utf-8", newline="\n"
    )
    return {
        "schemaVersion": 1,
        "snapshot": manifest["snapshot"],
        "documents": public_docs,
        "treeSha256": tree_digest(out),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="ingest a local text corpus snapshot")
    parser.add_argument("--corpus", required=True, help="directory containing .md/.txt sources")
    parser.add_argument("--out", required=True, help="output snapshot directory")
    parser.add_argument("--json", action="store_true", help="emit one JSON report")
    args = parser.parse_args(argv)
    try:
        report = ingest(pathlib.Path(args.corpus), pathlib.Path(args.out))
    except (IngestError, OSError, ValueError) as exc:
        print(f"ERROR {exc}", file=sys.stderr)
        return 2
    if args.json:
        print(json.dumps(report, indent=2, sort_keys=True))
    else:
        print(f"ingested {len(report['documents'])} document(s) tree={report['treeSha256']}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
