#!/usr/bin/env python3
"""Deterministic quality-contract check for extract output trees.

Used as the reference ``extract-contract`` check: validates output shape,
page files/text hashes, element ordering, source hash agreement with the raw
input when provided, and OCR confidence/blank-page thresholds.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import sys

VALID_METHODS = {"pdf_text", "ocr"}
FAILURE_REASONS = {"", "corrupt_pdf", "encrypted_pdf"}


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_json(path: pathlib.Path, errors: list[str], label: str) -> object | None:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        errors.append(f"{label}: cannot read JSON ({exc.__class__.__name__})")
        return None


def check_document(
    doc_dir: pathlib.Path,
    input_root: pathlib.Path | None,
    min_mean_confidence: float,
    max_blank_ratio: float,
) -> list[str]:
    errors: list[str] = []
    doc_id = doc_dir.name
    extract_path = doc_dir / "extract.json"
    summary_path = doc_dir / "extract.summary.json"
    elements_path = doc_dir / "elements.jsonl"
    if not extract_path.is_file():
        return [f"{doc_id}: missing extract.json"]
    extract_doc = load_json(extract_path, errors, doc_id)
    if not isinstance(extract_doc, dict):
        return errors or [f"{doc_id}: extract.json is not an object"]
    summary = load_json(summary_path, errors, doc_id) if summary_path.is_file() else None
    if summary is None and not errors:
        errors.append(f"{doc_id}: missing extract.summary.json")
    if not elements_path.is_file():
        errors.append(f"{doc_id}: missing elements.jsonl")

    if extract_doc.get("schemaVersion") != 1:
        errors.append(f"{doc_id}: extract.json schemaVersion must be 1")
    if extract_doc.get("documentId") != doc_id:
        errors.append(f"{doc_id}: extract.json documentId mismatch")
    if extract_doc.get("kind") not in ("digital_pdf", "scanned_pdf", "image"):
        errors.append(f"{doc_id}: invalid kind")
    extractor = extract_doc.get("extractor")
    if not isinstance(extractor, dict) or not extractor.get("name") or not extractor.get("version"):
        errors.append(f"{doc_id}: extractor name/version missing")
    source_sha = extract_doc.get("sourceSha256")
    if not isinstance(source_sha, str) or len(source_sha) != 64:
        errors.append(f"{doc_id}: invalid sourceSha256")
    if input_root is not None:
        raw_dir = input_root / "docs" / doc_id
        sources = sorted(
            p for p in raw_dir.iterdir() if p.is_file() and p.name.startswith("source.") and not p.name.endswith(".json")
        ) if raw_dir.is_dir() else []
        if not sources:
            errors.append(f"{doc_id}: raw input source missing")
        elif sha256_bytes(sources[0].read_bytes()) != source_sha:
            errors.append(f"{doc_id}: sourceSha256 does not match raw input")

    pages = extract_doc.get("pages")
    if not isinstance(pages, list) or not pages:
        errors.append(f"{doc_id}: pages must be a non-empty array")
        return errors
    if extract_doc.get("pageCount") != len(pages):
        errors.append(f"{doc_id}: pageCount does not match pages length")

    elements = []
    if elements_path.is_file():
        try:
            for line in elements_path.read_text(encoding="utf-8").splitlines():
                if line.strip():
                    elements.append(json.loads(line))
        except (OSError, json.JSONDecodeError):
            errors.append(f"{doc_id}: elements.jsonl contains invalid JSON")

    pages_dir = doc_dir / "pages"
    expected_page_files = {f"{number:04d}.txt" for number in range(1, len(pages) + 1)}
    actual_page_files = {p.name for p in pages_dir.iterdir() if p.is_file()} if pages_dir.is_dir() else set()
    if actual_page_files != expected_page_files:
        errors.append(f"{doc_id}: pages/ file set does not match pageCount")

    recomputed_char_count = 0
    recomputed_blank = 0
    confidences: list[float] = []
    expected_element_index = 0
    for expected_number, page in enumerate(pages, start=1):
        if not isinstance(page, dict):
            errors.append(f"{doc_id}: page {expected_number} is not an object")
            continue
        if page.get("pageNumber") != expected_number:
            errors.append(f"{doc_id}: page order mismatch at {expected_number}")
        if page.get("method") not in VALID_METHODS:
            errors.append(f"{doc_id}: page {expected_number} has invalid method")
        text = page.get("text")
        if not isinstance(text, str):
            errors.append(f"{doc_id}: page {expected_number} text is not a string")
            text = ""
        if page.get("textSha256") != sha256_bytes(text.encode("utf-8")):
            errors.append(f"{doc_id}: page {expected_number} textSha256 mismatch")
        if page.get("charCount") != len(text):
            errors.append(f"{doc_id}: page {expected_number} charCount mismatch")
        page_file = pages_dir / f"{expected_number:04d}.txt"
        if page_file.is_file():
            try:
                file_text = page_file.read_text(encoding="utf-8")
            except OSError:
                file_text = None
            if file_text != text:
                errors.append(f"{doc_id}: page {expected_number} file text differs from extract.json")
        recomputed_char_count += len(text)
        if page.get("blank"):
            recomputed_blank += 1
        if page.get("method") == "ocr":
            confidence = page.get("meanConfidence")
            if not isinstance(confidence, (int, float)) or not (0.0 <= confidence <= 1.0):
                errors.append(f"{doc_id}: page {expected_number} meanConfidence out of range")
            else:
                confidences.append(float(confidence))
        elif "meanConfidence" in page:
            errors.append(f"{doc_id}: page {expected_number} digital page must not carry OCR confidence")

    # Elements: ordered page/index, non-empty text, bbox shape, confidence bounds.
    for element in elements:
        if not isinstance(element, dict):
            errors.append(f"{doc_id}: element is not an object")
            continue
        page_number = element.get("page")
        index_number = element.get("index")
        if (
            not isinstance(page_number, int)
            or not isinstance(index_number, int)
            or page_number < 1
            or page_number > len(pages)
            or index_number < 0
        ):
            errors.append(f"{doc_id}: element has invalid page/index")
        bbox = element.get("bbox")
        if not (isinstance(bbox, list) and len(bbox) == 4 and all(isinstance(v, (int, float)) for v in bbox)):
            errors.append(f"{doc_id}: element has invalid bbox")
        if not isinstance(element.get("text"), str) or not element.get("text"):
            errors.append(f"{doc_id}: element has empty text")
        confidence = element.get("confidence")
        if confidence is not None and not (isinstance(confidence, (int, float)) and 0.0 <= confidence <= 1.0):
            errors.append(f"{doc_id}: element confidence out of range")
        expected_element_index += 1

    if isinstance(summary, dict):
        if summary.get("schemaVersion") != 1:
            errors.append(f"{doc_id}: summary schemaVersion must be 1")
        if summary.get("documentId") != doc_id:
            errors.append(f"{doc_id}: summary documentId mismatch")
        if summary.get("pageCount") != len(pages):
            errors.append(f"{doc_id}: summary pageCount mismatch")
        if summary.get("charCount") != recomputed_char_count:
            errors.append(f"{doc_id}: summary charCount mismatch")
        if summary.get("blankPageCount") != recomputed_blank:
            errors.append(f"{doc_id}: summary blankPageCount mismatch")
        if summary.get("failureReason") not in FAILURE_REASONS:
            errors.append(f"{doc_id}: summary failureReason outside vocabulary")
        expected_mean = round(sum(confidences) / len(confidences), 4) if confidences else None
        actual_mean = summary.get("meanConfidence")
        if expected_mean is None:
            if actual_mean is not None:
                errors.append(f"{doc_id}: digital summary must not carry meanConfidence")
        else:
            if not isinstance(actual_mean, (int, float)) or round(float(actual_mean), 4) != expected_mean:
                errors.append(f"{doc_id}: summary meanConfidence mismatch")
            elif float(actual_mean) < min_mean_confidence:
                errors.append(
                    f"{doc_id}: mean_confidence_below_min ({float(actual_mean):.4f} < {min_mean_confidence:.4f})"
                )
        blank_ratio = recomputed_blank / len(pages)
        if blank_ratio > max_blank_ratio:
            errors.append(f"{doc_id}: blank_ratio_above_max ({blank_ratio:.4f} > {max_blank_ratio:.4f})")

    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="validate extract output contract")
    parser.add_argument("--root", required=True, help="extract output tree root containing docs/")
    parser.add_argument("--input", default=None, help="raw input tree root (optional source hash check)")
    parser.add_argument("--min-mean-confidence", type=float, default=0.85)
    parser.add_argument("--max-blank-ratio", type=float, default=0.5)
    args = parser.parse_args(argv)

    root = pathlib.Path(args.root)
    input_root = pathlib.Path(args.input) if args.input else None
    docs_root = root / "docs"
    if not docs_root.is_dir():
        print("check_extract: ERROR: output has no docs/ directory", file=sys.stderr)
        return 1
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("check_extract: ERROR: output has no document directories", file=sys.stderr)
        return 1

    all_errors: list[str] = []
    for doc_dir in doc_dirs:
        all_errors.extend(check_document(doc_dir, input_root, args.min_mean_confidence, args.max_blank_ratio))
    if all_errors:
        for error in all_errors:
            print(f"check_extract: {error}", file=sys.stderr)
        print(f"check_extract: FAILED with {len(all_errors)} error(s)", file=sys.stderr)
        return 1
    print(f"check_extract: OK ({len(doc_dirs)} document(s))")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
