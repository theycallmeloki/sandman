#!/usr/bin/env python3
"""Generate deterministic pinned mini-embed model artifacts and registry.

Uses only the Python standard library, no timestamps, randomness, or host
state.  The tiny models are deterministic reference oracles for pipeline
integration tests, not production embedding quality claims.
"""

from __future__ import annotations

import hashlib
import json
import pathlib
import struct

ROOT = pathlib.Path(__file__).resolve().parents[1]
MODELS = ROOT / "models"
BUCKETS = 32


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def weights_bytes(seed: str, dim: int) -> bytes:
    total = dim * BUCKETS
    out = bytearray()
    counter = 0
    while len(out) < total * 4:
        digest = hashlib.sha256(f"{seed}:{counter}".encode("utf-8")).digest()
        counter += 1
        for offset in range(0, 32, 2):
            raw = int.from_bytes(digest[offset : offset + 2], "big")
            value = (raw / 65535.0) - 0.5
            out.extend(struct.pack("<f", value))
    return bytes(out[: total * 4])


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def main() -> int:
    specs = [
        {
            "name": "mini-embed-v1",
            "revision": "v1",
            "dim": 64,
            "maxTokens": 128,
            "seed": "mini-embed-v1-weights",
        },
        {
            "name": "mini-embed-v2",
            "revision": "v2",
            "dim": 96,
            "maxTokens": 128,
            "seed": "mini-embed-v2-weights",
        },
    ]
    models = []
    for spec in specs:
        name = spec["name"]
        directory = MODELS / name
        directory.mkdir(parents=True, exist_ok=True)
        weights = weights_bytes(spec["seed"], spec["dim"])
        weights_rel = f"{name}/weights.bin"
        (MODELS / weights_rel).write_bytes(weights)
        tokenizer = {
            "schemaVersion": 1,
            "name": "regex-tokenizer-v1",
            "model": name,
            "revision": spec["revision"],
            "pattern": r"\w+|[^\w\s]",
            "lowercase": True,
            "unicodeNormalization": "NFC",
            "maxTokens": spec["maxTokens"],
        }
        tokenizer_bytes = json.dumps(
            tokenizer,
            indent=2,
            sort_keys=True,
            ensure_ascii=False,
        ).encode("utf-8") + b"\n"
        tokenizer_rel = f"{name}/tokenizer.json"
        (MODELS / tokenizer_rel).write_bytes(tokenizer_bytes)
        models.append(
            {
                "name": name,
                "revision": spec["revision"],
                "dim": spec["dim"],
                "dtype": "float32",
                "normalized": True,
                "maxTokens": spec["maxTokens"],
                "preprocessingVersion": "preprocess-v1",
                "weightsFile": weights_rel,
                "tokenizerFile": tokenizer_rel,
                "weightsSha256": sha256_bytes(weights),
                "tokenizerSha256": sha256_bytes(tokenizer_bytes),
                "license": "Apache-2.0",
            }
        )
    (MODELS / "embedding-models.json").write_text(
        canonical_json({"schemaVersion": 1, "models": models}),
        encoding="utf-8",
        newline="\n",
    )
    lines = []
    for path in sorted(MODELS.rglob("*")):
        if not path.is_file() or path.name == "SHA256SUMS":
            continue
        rel = path.relative_to(MODELS).as_posix()
        lines.append(f"{sha256_bytes(path.read_bytes())}  {rel}\n")
    (MODELS / "SHA256SUMS").write_text("".join(lines), encoding="utf-8", newline="\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
