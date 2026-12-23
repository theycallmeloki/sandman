#!/usr/bin/env python3
"""Quality-contract check for the distributed GPU example aggregate output."""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import re
import sys

LABELS = ("billing", "shipping", "account", "technical")
MODEL = {"name": "keyword-classifier-v1", "revision": "v1"}
RESULTS_KEYS = {"schemaVersion", "model", "recordCount", "counts", "predictions"}
SUMMARY_KEYS = {"schemaVersion", "model", "recordCount", "counts", "resultsSha256"}
HEX64_RE = re.compile(r"^[0-9a-f]{64}$")


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_object(path: pathlib.Path, errors: list[str]) -> tuple[dict | None, bytes]:
    try:
        raw = path.read_bytes()
    except OSError as exc:
        errors.append(f"{path.name}: cannot read ({exc.__class__.__name__})")
        return None, b""
    try:
        document = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        errors.append(f"{path.name}: invalid JSON")
        return None, raw
    if not isinstance(document, dict):
        errors.append(f"{path.name}: must be a JSON object")
        return None, raw
    return document, raw


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="validate the aggregate output contract")
    parser.add_argument("--root", required=True, help="staged aggregate tree root")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    errors: list[str] = []
    results, results_raw = load_object(root / "results.json", errors)
    summary, _summary_raw = load_object(root / "results.summary.json", errors)

    expected_counts: dict[str, int] | None = None
    record_count: int | None = None
    if isinstance(results, dict):
        if set(results.keys()) != RESULTS_KEYS:
            errors.append("results.json: field set mismatch")
        if results.get("schemaVersion") != 1:
            errors.append("results.json: schemaVersion must be 1")
        if results.get("model") != MODEL:
            errors.append("results.json: model metadata mismatch")
        predictions = results.get("predictions")
        if not isinstance(predictions, list):
            errors.append("results.json: predictions must be a list")
            predictions = []
        seen: set[str] = set()
        sorted_ids: list[str] = []
        computed = {label: 0 for label in LABELS}
        for index, entry in enumerate(predictions):
            if not isinstance(entry, dict):
                errors.append(f"results.json: prediction {index} is not an object")
                continue
            if set(entry.keys()) != {"recordId", "label", "confidence", "inputSha256"}:
                errors.append(f"results.json: prediction {index} field set mismatch")
            record_id = entry.get("recordId")
            if not isinstance(record_id, str) or not record_id:
                errors.append(f"results.json: prediction {index} invalid recordId")
            else:
                if record_id in seen:
                    errors.append(f"results.json: duplicate recordId {record_id}")
                seen.add(record_id)
                sorted_ids.append(record_id)
            label = entry.get("label")
            if label not in LABELS:
                errors.append(f"results.json: prediction {record_id!r} invalid label")
            else:
                computed[label] += 1
            confidence = entry.get("confidence")
            if isinstance(confidence, bool) or not isinstance(confidence, (int, float)):
                errors.append(f"results.json: prediction {record_id!r} invalid confidence")
            input_sha = entry.get("inputSha256")
            if not isinstance(input_sha, str) or not HEX64_RE.match(input_sha):
                errors.append(f"results.json: prediction {record_id!r} invalid inputSha256")
        if sorted_ids != sorted(sorted_ids):
            errors.append("results.json: predictions are not sorted by recordId")
        if results.get("recordCount") != len(predictions):
            errors.append("results.json: recordCount does not match predictions length")
        if results.get("counts") != computed:
            errors.append("results.json: counts do not match predictions")
        expected_counts = computed
        record_count = len(predictions)

    if isinstance(summary, dict):
        if set(summary.keys()) != SUMMARY_KEYS:
            errors.append("results.summary.json: field set mismatch")
        if summary.get("schemaVersion") != 1:
            errors.append("results.summary.json: schemaVersion must be 1")
        if summary.get("model") != MODEL:
            errors.append("results.summary.json: model metadata mismatch")
        if record_count is not None and summary.get("recordCount") != record_count:
            errors.append("results.summary.json: recordCount mismatch")
        if expected_counts is not None and summary.get("counts") != expected_counts:
            errors.append("results.summary.json: counts mismatch")
        if results_raw and summary.get("resultsSha256") != sha256_hex(results_raw):
            errors.append("results.summary.json: resultsSha256 does not match results.json")

    if errors:
        for error in errors:
            print(f"check_aggregate: {error}", file=sys.stderr)
        print(f"check_aggregate: FAILED with {len(errors)} error(s)", file=sys.stderr)
        return 1
    assert record_count is not None
    print(f"check_aggregate: OK ({record_count} record(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
