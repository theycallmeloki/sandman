#!/usr/bin/env python3
"""Deterministic filesystem fixture importer for the document reference.

Reads a snapshot manifest under ``fixtures/ingest-sequence/``, verifies source
bytes against ``fixtures/SHA256SUMS``, and writes a full-snapshot documents-raw
tree::

    <out>/docs/<documentId>/source.<ext>
    <out>/docs/<documentId>/source.json
    <out>/.sandman/ingest-manifest.json

No network, timestamps, or host state are used.  The output tree digest is
SHA-256 over sorted ``(relative_path, size, content_sha256)`` lines.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import re
import shutil
import sys

ROOT = pathlib.Path(__file__).resolve().parents[1]
FIXTURES = ROOT / "fixtures"
SAFE_ID = re.compile(r"^[a-z0-9][a-z0-9-]*$")
MEDIA_TYPES = {
    ".pdf": "application/pdf",
    ".png": "image/png",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
}


class IngestError(Exception):
    pass


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_checksums(fixtures: pathlib.Path) -> dict[str, str]:
    path = fixtures / "SHA256SUMS"
    if not path.is_file():
        raise IngestError(f"missing fixture checksum file: {path}")
    checksums: dict[str, str] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        if not line.strip():
            continue
        if len(line) < 67 or line[64:66] != "  ":
            raise IngestError("malformed SHA256SUMS line")
        digest, rel = line[:64], line[66:]
        checksums[rel] = digest
    return checksums


def safe_rel(path_text: str) -> str:
    path = pathlib.PurePosixPath(path_text)
    if path.is_absolute() or any(part in ("", ".", "..") for part in path.parts):
        raise IngestError(f"unsafe fixture path: {path_text!r}")
    return path.as_posix()


def tree_digest(root: pathlib.Path) -> str:
    lines = []
    for path in sorted(p for p in root.rglob("*") if p.is_file()):
        rel = path.relative_to(root).as_posix()
        data = path.read_bytes()
        lines.append(f"{rel}\t{len(data)}\t{sha256_bytes(data)}\n")
    return sha256_bytes("".join(lines).encode("utf-8"))


def ingest(fixtures: pathlib.Path, snapshot: str, out: pathlib.Path) -> dict:
    checksums = load_checksums(fixtures)
    manifest_path = fixtures / "ingest-sequence" / f"{snapshot}.json"
    if not manifest_path.is_file():
        raise IngestError(f"unknown snapshot {snapshot!r}")
    snapshot_doc = json.loads(manifest_path.read_text(encoding="utf-8"))
    if snapshot_doc.get("schemaVersion") != 1 or snapshot_doc.get("snapshot") != snapshot:
        raise IngestError(f"invalid snapshot manifest {manifest_path.name}")

    entries = snapshot_doc.get("documents")
    if not isinstance(entries, list) or not entries:
        raise IngestError(f"snapshot {snapshot!r} has no documents")

    seen: set[str] = set()
    prepared: list[dict] = []
    for item in sorted(entries, key=lambda entry: entry.get("documentId", "")):
        doc_id = item.get("documentId")
        rel_fixture = item.get("fixture")
        if not isinstance(doc_id, str) or not SAFE_ID.match(doc_id):
            raise IngestError(f"unsafe documentId: {doc_id!r}")
        if doc_id in seen:
            raise IngestError(f"duplicate documentId in snapshot: {doc_id}")
        seen.add(doc_id)
        if not isinstance(rel_fixture, str):
            raise IngestError(f"document {doc_id} missing fixture path")
        rel_fixture = safe_rel(rel_fixture)
        fixture_path = fixtures / rel_fixture
        if not fixture_path.is_file():
            raise IngestError(f"fixture missing: {rel_fixture}")
        data = fixture_path.read_bytes()
        digest = sha256_bytes(data)
        expected = checksums.get(rel_fixture)
        if expected is None:
            raise IngestError(f"fixture not pinned in SHA256SUMS: {rel_fixture}")
        if expected != digest:
            raise IngestError(f"checksum mismatch for {rel_fixture}: want {expected}, got {digest}")
        ext = fixture_path.suffix.lower()
        media_type = MEDIA_TYPES.get(ext)
        if media_type is None:
            raise IngestError(f"unsupported fixture extension: {rel_fixture}")
        source_path = f"docs/{doc_id}/source{ext}"
        prepared.append(
            {
                "documentId": doc_id,
                "sourcePath": source_path,
                "sourceSha256": digest,
                "bytes": len(data),
                "mediaType": media_type,
                "_data": data,
            }
        )

    if out.exists():
        shutil.rmtree(out)
    out.mkdir(parents=True, exist_ok=True)
    public_docs = []
    for item in prepared:
        doc_dir = out / "docs" / item["documentId"]
        doc_dir.mkdir(parents=True, exist_ok=True)
        (out / item["sourcePath"]).write_bytes(item["_data"])
        public = {k: v for k, v in item.items() if not k.startswith("_")}
        (doc_dir / "source.json").write_text(
            canonical_json({"schemaVersion": 1, **public}), encoding="utf-8", newline="\n"
        )
        public_docs.append(public)

    ingest_manifest = {
        "schemaVersion": 1,
        "snapshot": snapshot,
        "documents": public_docs,
    }
    sandman_dir = out / ".sandman"
    sandman_dir.mkdir(parents=True, exist_ok=True)
    (sandman_dir / "ingest-manifest.json").write_text(
        canonical_json(ingest_manifest), encoding="utf-8", newline="\n"
    )
    return {
        "schemaVersion": 1,
        "snapshot": snapshot,
        "documents": public_docs,
        "treeSha256": tree_digest(out),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic fixture importer")
    parser.add_argument("--fixtures", default=str(FIXTURES), help="fixtures directory")
    parser.add_argument("--snapshot", required=True, help="snapshot name under ingest-sequence/")
    parser.add_argument("--out", required=True, help="output documents-raw tree directory")
    parser.add_argument("--json", action="store_true", help="emit the stable JSON report")
    args = parser.parse_args(argv)

    try:
        report = ingest(pathlib.Path(args.fixtures), args.snapshot, pathlib.Path(args.out))
    except (IngestError, OSError, json.JSONDecodeError) as exc:
        print(f"ingest: ERROR: {exc}", file=sys.stderr)
        return 1
    if args.json:
        sys.stdout.write(canonical_json(report))
    else:
        print(
            f"ingest: {report['snapshot']}: {len(report['documents'])} document(s), "
            f"tree {report['treeSha256']}"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
