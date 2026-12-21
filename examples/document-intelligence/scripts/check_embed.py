#!/usr/bin/env python3
"""Deterministic quality-contract check for embed-v1 output trees."""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parents[1]
DEFAULT_REGISTRY = ROOT / "models" / "embedding-models.json"


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_json(path: pathlib.Path, errors: list[str], label: str) -> object | None:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        errors.append(f"{label}: cannot read JSON ({exc.__class__.__name__})")
        return None


def load_jsonl(path: pathlib.Path, errors: list[str], label: str) -> list[dict]:
    records: list[dict] = []
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except OSError as exc:
        errors.append(f"{label}: cannot read JSONL ({exc.__class__.__name__})")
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


def vector_sha256(meta: dict, chunk_id: str, vector: list[float]) -> str:
    payload = json.dumps(
        {
            "chunkId": chunk_id,
            "model": meta,
            "vector": [f"{float(v):.6f}" for v in vector],
        },
        sort_keys=True,
        separators=(",", ":"),
        ensure_ascii=False,
    )
    return sha256_bytes(payload.encode("utf-8"))


def load_model_entry(registry_path: pathlib.Path, model_name: str, errors: list[str]) -> dict | None:
    registry = load_json(registry_path, errors, "registry")
    if not isinstance(registry, dict) or registry.get("schemaVersion") != 1:
        errors.append("registry: invalid schemaVersion")
        return None
    for entry in registry.get("models", []):
        if isinstance(entry, dict) and entry.get("name") == model_name:
            return entry
    errors.append(f"registry: model {model_name!r} not found")
    return None


def check_document(
    doc_dir: pathlib.Path,
    registry_path: pathlib.Path,
    expected_model: str | None,
    seen_chunk_ids: set[str],
    seen_models: list[dict],
) -> list[str]:
    errors: list[str] = []
    doc_id = doc_dir.name
    embeddings_path = doc_dir / "embeddings.jsonl"
    manifest_path = doc_dir / "embeddings.manifest.json"
    if not embeddings_path.is_file():
        return [f"{doc_id}: missing embeddings.jsonl"]
    if not manifest_path.is_file():
        errors.append(f"{doc_id}: missing embeddings.manifest.json")
    manifest = load_json(manifest_path, errors, doc_id) if manifest_path.is_file() else None
    records = load_jsonl(embeddings_path, errors, doc_id)
    if not records:
        errors.append(f"{doc_id}: no embeddings")
        return errors
    if manifest is None and not errors:
        errors.append(f"{doc_id}: missing embeddings.manifest.json")

    model = None
    if isinstance(manifest, dict):
        model = manifest.get("model")
    if not isinstance(model, dict):
        model = records[0].get("model") if isinstance(records[0].get("model"), dict) else None
    if not isinstance(model, dict):
        errors.append(f"{doc_id}: model metadata missing")
        return errors
    seen_models.append(model)
    if expected_model is not None and model.get("name") != expected_model:
        errors.append(f"{doc_id}: model {model.get('name')!r} != expected {expected_model!r}")
    entry = load_model_entry(registry_path, str(model.get("name")), errors)
    dim = None
    if isinstance(entry, dict):
        dim = int(entry["dim"])
        if model.get("revision") != entry.get("revision"):
            errors.append(f"{doc_id}: model revision mismatch")
        if model.get("dim") != dim:
            errors.append(f"{doc_id}: model dim mismatch")
        if model.get("preprocessingVersion") != entry.get("preprocessingVersion"):
            errors.append(f"{doc_id}: preprocessingVersion mismatch")
        if model.get("weightsSha256") != entry.get("weightsSha256"):
            errors.append(f"{doc_id}: weightsSha256 mismatch")
        if model.get("tokenizerSha256") != entry.get("tokenizerSha256"):
            errors.append(f"{doc_id}: tokenizerSha256 mismatch")

    for expected_ordinal, record in enumerate(records):
        if record.get("schemaVersion") != 1:
            errors.append(f"{doc_id}: record {expected_ordinal} schemaVersion must be 1")
        if record.get("documentId") != doc_id:
            errors.append(f"{doc_id}: record {expected_ordinal} documentId mismatch")
        if record.get("ordinal") != expected_ordinal:
            errors.append(f"{doc_id}: record ordinal mismatch at {expected_ordinal}")
        if record.get("model") != model:
            errors.append(f"{doc_id}: record {expected_ordinal} model differs across job")
        chunk_id = record.get("chunkId")
        if not isinstance(chunk_id, str) or not chunk_id:
            errors.append(f"{doc_id}: record {expected_ordinal} invalid chunkId")
            chunk_id = ""
        if chunk_id in seen_chunk_ids:
            errors.append(f"{doc_id}: duplicate chunkId {chunk_id}")
        seen_chunk_ids.add(chunk_id)
        vector = record.get("vector")
        if not isinstance(vector, list) or (dim is not None and len(vector) != dim):
            errors.append(f"{doc_id}: record {expected_ordinal} vector dimension invalid")
            continue
        if not all(isinstance(v, (int, float)) and math.isfinite(float(v)) for v in vector):
            errors.append(f"{doc_id}: record {expected_ordinal} vector has non-finite value")
            continue
        for value in vector:
            if round(float(value), 6) != float(value):
                errors.append(f"{doc_id}: record {expected_ordinal} vector value has >6 decimals")
                break
        norm = math.sqrt(sum(float(v) * float(v) for v in vector))
        record_norm = record.get("norm")
        if not isinstance(record_norm, (int, float)) or round(norm, 6) != round(float(record_norm), 6):
            errors.append(f"{doc_id}: record {expected_ordinal} norm mismatch")
        if any(abs(float(v)) > 0 for v in vector) and abs(norm - 1.0) > 1e-3:
            errors.append(f"{doc_id}: record {expected_ordinal} vector is not L2-normalized")
        wanted_hash = vector_sha256(model, chunk_id, [float(v) for v in vector])
        if record.get("vectorSha256") != wanted_hash:
            errors.append(f"{doc_id}: record {expected_ordinal} vectorSha256 mismatch")

    if isinstance(manifest, dict):
        if manifest.get("documentId") != doc_id:
            errors.append(f"{doc_id}: manifest documentId mismatch")
        if manifest.get("model") != model:
            errors.append(f"{doc_id}: manifest model differs from records")
        if manifest.get("chunkCount") != len(records):
            errors.append(f"{doc_id}: manifest chunkCount mismatch")
        if manifest.get("embeddingCount") != len(records):
            errors.append(f"{doc_id}: manifest embeddingCount mismatch")
        if dim is not None and manifest.get("dim") != dim:
            errors.append(f"{doc_id}: manifest dim mismatch")
        if manifest.get("cacheKeyVersion") != "embed-v1":
            errors.append(f"{doc_id}: manifest cacheKeyVersion must be embed-v1")
        if manifest.get("embeddingsSha256") != sha256_bytes(embeddings_path.read_bytes()):
            errors.append(f"{doc_id}: manifest embeddingsSha256 mismatch")
        source_sha = manifest.get("sourceSha256")
        if not isinstance(source_sha, str) or len(source_sha) != 64:
            errors.append(f"{doc_id}: manifest invalid sourceSha256")
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="validate embed-v1 output contract")
    parser.add_argument("--root", required=True, help="embed output tree root containing docs/")
    parser.add_argument("--registry", default=os.environ.get("EMBED_MODEL_REGISTRY") or str(DEFAULT_REGISTRY))
    parser.add_argument("--model", default=os.environ.get("EMBED_MODEL") or None)
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    docs_root = root / "docs"
    if not docs_root.is_dir():
        print("check_embed: ERROR: output has no docs/ directory", file=sys.stderr)
        return 1
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("check_embed: ERROR: output has no document directories", file=sys.stderr)
        return 1
    all_errors: list[str] = []
    seen_chunk_ids: set[str] = set()
    seen_models: list[dict] = []
    for doc_dir in doc_dirs:
        all_errors.extend(
            check_document(
                doc_dir,
                pathlib.Path(args.registry),
                args.model,
                seen_chunk_ids,
                seen_models,
            )
        )
    if seen_models:
        first = seen_models[0]
        for other in seen_models[1:]:
            if other != first:
                all_errors.append("model metadata is not uniform across documents")
                break
    if all_errors:
        for error in all_errors:
            print(f"check_embed: {error}", file=sys.stderr)
        print(f"check_embed: FAILED with {len(all_errors)} error(s)", file=sys.stderr)
        return 1
    print(f"check_embed: OK ({len(doc_dirs)} document(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
