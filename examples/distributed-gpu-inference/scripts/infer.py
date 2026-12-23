#!/usr/bin/env python3
"""Deterministic per-record inference transform for the distributed GPU example.

This is a fixture oracle, not a production model: it tokenizes one record's
text, scores four label keyword sets, breaks ties by label order, and writes a
canonical JSON prediction under ``$OUT``.  ``INFER_DEVICE`` (``cpu`` or
``gpu``) selects the declared execution profile but is intentionally not
recorded in the output, so the CPU and GPU profiles produce byte-identical
results.

Test-only fault injection (``INFER_FAULT_RECORD``, ``INFER_FAULT_ATTEMPTS``,
``INFER_FAULT_MARKER``, ``INFER_FAULT_STATE``) exercises bounded per-datum
retries deterministically without external services.  With
``INFER_FAULT_ATTEMPTS`` absent or ``0`` every fault variable is ignored.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import sys

DEFAULT_INPUT = "/sandman/in/records"
DEFAULT_OUT = "/sandman/out"
LABELS = ("billing", "shipping", "account", "technical")
KEYWORDS = {
    "billing": frozenset({"invoice", "refund", "charge", "payment"}),
    "shipping": frozenset({"ship", "package", "delivery", "tracking"}),
    "account": frozenset({"login", "password", "profile", "signup"}),
    "technical": frozenset({"error", "crash", "timeout", "bug"}),
}
MODEL = {"name": "keyword-classifier-v1", "revision": "v1"}
TOKEN_RE = re.compile(r"[a-z0-9]+")
SAFE_RE = re.compile(r"[^A-Za-z0-9._-]")
RECORD_RE = re.compile(r"^[A-Za-z0-9._-]+$")


class DatumError(Exception):
    def __init__(self, reason: str, detail: str = "") -> None:
        super().__init__(detail or reason)
        self.reason = reason
        self.detail = detail


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def emit_error(reason: str, record_id: str = "", detail: str = "") -> None:
    parts = [f"ERROR reason={reason}"]
    if record_id:
        parts.append(f"record={record_id}")
    print(" ".join(parts), file=sys.stderr)
    if detail:
        print(f"detail: {detail}", file=sys.stderr)


def discover_record(input_root: pathlib.Path) -> tuple[str, pathlib.Path]:
    matches = sorted(
        p for p in input_root.glob("records/*/input.json") if p.is_file() and not p.is_symlink()
    )
    if not matches:
        raise DatumError("missing_input", f"no records/*/input.json under {input_root}")
    if len(matches) > 1:
        raise DatumError(
            "ambiguous_input",
            f"expected one records/*/input.json, found {len(matches)}",
        )
    path = matches[0]
    record_id = path.parent.name
    if not RECORD_RE.match(record_id):
        raise DatumError("invalid_input", f"unsafe record directory name {record_id!r}")
    return record_id, path


def load_record(record_id: str, path: pathlib.Path) -> tuple[str, str]:
    raw = path.read_bytes()
    try:
        document = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise DatumError("invalid_input", f"cannot parse input.json: {exc}") from exc
    if not isinstance(document, dict):
        raise DatumError("invalid_input", "input.json must be a JSON object")
    if document.get("id") != record_id:
        raise DatumError("invalid_input", "input id does not match record directory")
    if document.get("schemaVersion") != 1:
        raise DatumError("invalid_input", "unsupported input schemaVersion")
    text = document.get("text")
    if not isinstance(text, str):
        raise DatumError("invalid_input", "input text must be a string")
    return text, sha256_hex(raw)


def classify(text: str) -> tuple[str, dict[str, int], float]:
    tokens = TOKEN_RE.findall(text.lower())
    scores = {
        label: sum(1 for token in tokens if token in KEYWORDS[label]) for label in LABELS
    }
    winner = LABELS[0]
    top = scores[winner]
    for label in LABELS[1:]:
        if scores[label] > top:
            winner, top = label, scores[label]
    ordered = sorted((scores[label] for label in LABELS), reverse=True)
    top_score = ordered[0]
    second_score = ordered[1]
    if top_score + second_score > 0:
        confidence = round(top_score / (top_score + second_score), 6)
    else:
        confidence = 0.0
    return winner, scores, confidence


def validate_device(env: dict[str, str]) -> str:
    device = env.get("INFER_DEVICE", "cpu")
    if device not in ("cpu", "gpu"):
        raise DatumError("unsupported_device", f"unsupported INFER_DEVICE {device!r}")
    return device


def parse_fault_attempts(env: dict[str, str]) -> int:
    raw = env.get("INFER_FAULT_ATTEMPTS")
    if raw is None:
        return 0
    raw = raw.strip()
    if raw == "":
        return 0
    try:
        attempts = int(raw)
    except ValueError as exc:
        raise DatumError("fault_configuration", "INFER_FAULT_ATTEMPTS must be an integer") from exc
    if attempts < 0:
        raise DatumError("fault_configuration", "INFER_FAULT_ATTEMPTS must be non-negative")
    return attempts


def apply_fault(record_id: str, env: dict[str, str], attempts: int) -> None:
    if attempts == 0:
        return
    fault_record = (env.get("INFER_FAULT_RECORD") or "").strip()
    if not fault_record:
        raise DatumError("fault_configuration", "INFER_FAULT_RECORD must be set")
    if record_id != fault_record:
        return
    marker = (env.get("INFER_FAULT_MARKER") or "").strip()
    if not marker:
        raise DatumError("fault_configuration", "INFER_FAULT_MARKER must be set")
    marker_path = pathlib.Path(marker)
    if not marker_path.is_file():
        raise DatumError("fault_configuration", "fault marker is not a regular file")
    state_dir = (env.get("INFER_FAULT_STATE") or "").strip()
    if not state_dir:
        raise DatumError("fault_configuration", "INFER_FAULT_STATE must be set")
    state_path = pathlib.Path(state_dir)
    if not state_path.is_dir():
        raise DatumError("fault_configuration", "fault state path is not a directory")
    if not os.access(state_path, os.W_OK):
        raise DatumError("fault_configuration", "fault state directory is not writable")
    job_id = SAFE_RE.sub("_", (env.get("JOB_ID") or "local").strip() or "local")
    counter_path = state_path / f"{job_id}-{record_id}.count"
    count = 0
    if counter_path.exists():
        try:
            count = int(counter_path.read_text(encoding="utf-8").strip())
        except (OSError, ValueError) as exc:
            raise DatumError("fault_configuration", "invalid fault attempt counter") from exc
        if count < 0:
            raise DatumError("fault_configuration", "invalid fault attempt counter")
    count += 1
    try:
        counter_path.write_text(f"{count}\n", encoding="utf-8")
    except OSError as exc:
        raise DatumError("fault_configuration", "cannot write fault attempt counter") from exc
    if count <= attempts:
        raise DatumError("injected_transient_failure", f"attempt {count} of {attempts}")


def write_prediction(
    out_root: pathlib.Path,
    record_id: str,
    input_sha256: str,
    label: str,
    scores: dict[str, int],
    confidence: float,
) -> None:
    document = {
        "schemaVersion": 1,
        "recordId": record_id,
        "inputSha256": input_sha256,
        "model": dict(MODEL),
        "label": label,
        "scores": {name: int(scores[name]) for name in LABELS},
        "confidence": float(confidence),
    }
    target = out_root / "predictions" / f"{record_id}.json"
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(canonical_json(document), encoding="utf-8", newline="\n")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic keyword-classifier fixture transform")
    parser.add_argument("--input", default=None, help="input root containing records/<id>/input.json")
    parser.add_argument("--out", default=None, help="output root for predictions/<id>.json")
    args = parser.parse_args(argv)
    env = dict(os.environ)
    input_root = pathlib.Path(args.input or env.get("records") or DEFAULT_INPUT)
    out_root = pathlib.Path(args.out or env.get("OUT") or DEFAULT_OUT)
    record_id = ""
    try:
        validate_device(env)
        attempts = parse_fault_attempts(env)
        record_id, input_path = discover_record(input_root)
        text, input_sha256 = load_record(record_id, input_path)
        apply_fault(record_id, env, attempts)
        label, scores, confidence = classify(text)
        write_prediction(out_root, record_id, input_sha256, label, scores, confidence)
    except DatumError as exc:
        emit_error(exc.reason, record_id, exc.detail)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
