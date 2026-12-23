#!/usr/bin/env python3
"""Deterministic whole-commit aggregation transform for the distributed GPU example."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import sys

DEFAULT_INPUT = "/sandman/in/predictions"
DEFAULT_OUT = "/sandman/out"
LABELS = ("billing", "shipping", "account", "technical")
HEX64_RE = re.compile(r"^[0-9a-f]{64}$")


class AggregateError(Exception):
    def __init__(self, reason: str, detail: str = "") -> None:
        super().__init__(detail or reason)
        self.reason = reason
        self.detail = detail


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_predictions(input_root: pathlib.Path) -> tuple[dict, list[dict]]:
    predictions_dir = input_root / "predictions"
    files = sorted(
        p
        for p in predictions_dir.glob("*.json")
        if p.is_file() and not p.is_symlink()
    )
    if not files:
        raise AggregateError("missing_predictions", f"no predictions/*.json under {input_root}")
    model: dict | None = None
    entries: list[dict] = []
    seen: set[str] = set()
    for path in files:
        try:
            document = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise AggregateError("invalid_prediction", f"{path.name}: cannot parse JSON") from exc
        if not isinstance(document, dict):
            raise AggregateError("invalid_prediction", f"{path.name}: not an object")
        record_id = document.get("recordId")
        if record_id != path.stem:
            raise AggregateError("invalid_prediction", f"{path.name}: recordId mismatch")
        if record_id in seen:
            raise AggregateError("invalid_prediction", f"duplicate recordId {record_id}")
        seen.add(record_id)
        candidate_model = document.get("model")
        if not isinstance(candidate_model, dict):
            raise AggregateError("invalid_prediction", f"{path.name}: missing model metadata")
        if model is None:
            model = candidate_model
        elif candidate_model != model:
            raise AggregateError("inconsistent_model", f"{path.name}: model metadata differs")
        label = document.get("label")
        if label not in LABELS:
            raise AggregateError("invalid_prediction", f"{path.name}: unknown label {label!r}")
        confidence = document.get("confidence")
        if isinstance(confidence, bool) or not isinstance(confidence, (int, float)):
            raise AggregateError("invalid_prediction", f"{path.name}: invalid confidence")
        input_sha = document.get("inputSha256")
        if not isinstance(input_sha, str) or not HEX64_RE.match(input_sha):
            raise AggregateError("invalid_prediction", f"{path.name}: invalid inputSha256")
        entries.append(
            {
                "recordId": record_id,
                "label": label,
                "confidence": float(confidence),
                "inputSha256": input_sha,
            }
        )
    assert model is not None
    entries.sort(key=lambda item: item["recordId"])
    return model, entries


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic prediction aggregation")
    parser.add_argument("--input", default=None, help="input root containing predictions/*.json")
    parser.add_argument("--out", default=None, help="output root for results files")
    args = parser.parse_args(argv)
    env = dict(os.environ)
    input_root = pathlib.Path(args.input or env.get("predictions") or DEFAULT_INPUT)
    out_root = pathlib.Path(args.out or env.get("OUT") or DEFAULT_OUT)
    try:
        model, entries = load_predictions(input_root)
        counts = {label: 0 for label in LABELS}
        for entry in entries:
            counts[entry["label"]] += 1
        record_count = len(entries)
        results = {
            "schemaVersion": 1,
            "model": model,
            "recordCount": record_count,
            "counts": counts,
            "predictions": entries,
        }
        results_text = canonical_json(results)
        results_bytes = results_text.encode("utf-8")
        summary = {
            "schemaVersion": 1,
            "model": model,
            "recordCount": record_count,
            "counts": counts,
            "resultsSha256": sha256_hex(results_bytes),
        }
        out_root.mkdir(parents=True, exist_ok=True)
        (out_root / "results.json").write_text(results_text, encoding="utf-8", newline="\n")
        (out_root / "results.summary.json").write_text(
            canonical_json(summary), encoding="utf-8", newline="\n"
        )
    except AggregateError as exc:
        print(f"ERROR reason={exc.reason}", file=sys.stderr)
        if exc.detail:
            print(f"detail: {exc.detail}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
