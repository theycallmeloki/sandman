#!/usr/bin/env python3
"""Quality-contract check for the distributed GPU example prediction tree."""

from __future__ import annotations

import argparse
import json
import math
import pathlib
import re
import sys

LABELS = ("billing", "shipping", "account", "technical")
MODEL = {"name": "keyword-classifier-v1", "revision": "v1"}
HEX64_RE = re.compile(r"^[0-9a-f]{64}$")
EXPECTED_KEYS = {
    "schemaVersion",
    "recordId",
    "inputSha256",
    "model",
    "label",
    "scores",
    "confidence",
}


def expected_confidence(scores: dict[str, int]) -> tuple[str, float]:
    winner = LABELS[0]
    top = scores[winner]
    for label in LABELS[1:]:
        if scores[label] > top:
            winner, top = label, scores[label]
    ordered = sorted((scores[label] for label in LABELS), reverse=True)
    top_score, second_score = ordered[0], ordered[1]
    if top_score + second_score > 0:
        return winner, round(top_score / (top_score + second_score), 6)
    return winner, 0.0


def check_prediction(path: pathlib.Path, errors: list[str]) -> None:
    label = path.stem
    try:
        document = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
        errors.append(f"{path.name}: cannot read JSON ({exc.__class__.__name__})")
        return
    if not isinstance(document, dict):
        errors.append(f"{path.name}: prediction must be a JSON object")
        return
    if set(document.keys()) != EXPECTED_KEYS:
        missing = sorted(EXPECTED_KEYS - set(document.keys()))
        extra = sorted(set(document.keys()) - EXPECTED_KEYS)
        errors.append(f"{path.name}: field set mismatch (missing={missing}, extra={extra})")
        return
    if document.get("schemaVersion") != 1:
        errors.append(f"{path.name}: schemaVersion must be 1")
    if document.get("recordId") != label:
        errors.append(f"{path.name}: recordId does not match filename")
    input_sha = document.get("inputSha256")
    if not isinstance(input_sha, str) or not HEX64_RE.match(input_sha):
        errors.append(f"{path.name}: inputSha256 must be 64 lowercase hex characters")
    if document.get("model") != MODEL:
        errors.append(f"{path.name}: model metadata mismatch")
    scores = document.get("scores")
    if not isinstance(scores, dict) or set(scores.keys()) != set(LABELS):
        errors.append(f"{path.name}: scores must contain exactly the four labels")
        return
    for name in LABELS:
        value = scores.get(name)
        if isinstance(value, bool) or not isinstance(value, int) or value < 0:
            errors.append(f"{path.name}: score {name} must be a non-negative integer")
            return
    outcome = document.get("label")
    if outcome not in LABELS:
        errors.append(f"{path.name}: label {outcome!r} is not one of {LABELS}")
        return
    winner, confidence = expected_confidence(scores)
    if outcome != winner:
        errors.append(f"{path.name}: label {outcome!r} is not the deterministic winner {winner!r}")
    observed = document.get("confidence")
    if isinstance(observed, bool) or not isinstance(observed, (int, float)):
        errors.append(f"{path.name}: confidence must be a number")
        return
    if not math.isfinite(float(observed)) or abs(float(observed) - confidence) > 1e-9:
        errors.append(
            f"{path.name}: confidence {observed!r} does not match expected {confidence!r}"
        )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="validate the prediction output contract")
    parser.add_argument("--root", required=True, help="staged prediction tree root containing predictions/")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    predictions_dir = root / "predictions"
    if not predictions_dir.is_dir():
        print("check_infer: ERROR: output has no predictions/ directory", file=sys.stderr)
        return 1
    files = sorted(
        p for p in predictions_dir.glob("*.json") if p.is_file() and not p.is_symlink()
    )
    if not files:
        print("check_infer: ERROR: output has no prediction files", file=sys.stderr)
        return 1
    errors: list[str] = []
    for path in files:
        check_prediction(path, errors)
    if errors:
        for error in errors:
            print(f"check_infer: {error}", file=sys.stderr)
        print(f"check_infer: FAILED with {len(errors)} error(s)", file=sys.stderr)
        return 1
    print(f"check_infer: OK ({len(files)} prediction(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
