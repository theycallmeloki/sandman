#!/usr/bin/env python3
"""Deterministic PDF/image extraction reference transform.

This script is a self-contained, stdlib-only fixture reference:

* It reads a minimal, deterministic PDF text layer from fixtures whose PDFs
  are produced by ``make_fixtures.py``.  It rejects truncated PDFs with
  ``corrupt_pdf`` and encrypted PDFs with ``encrypted_pdf``.
* For scanned/image fixtures it uses an explicit fixture OCR decoder catalog
  (``fixtures/ocr-catalog.json``), keyed by the source SHA-256.  This is a
  deterministic stub transform for reproducible integration tests; it is NOT a
  production OCR engine and makes no OCR accuracy claims.

It reads the matched datum input from ``$documents`` (default
``/sandman/in/documents``) and writes deterministic UTF-8/LF output under
``$OUT`` (default ``/sandman/out``), preserving ``docs/<documentId>/...``.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import sys
import zlib

EXTRACTOR_NAME = "fixture-doc-extractor"
EXTRACTOR_VERSION = "extract-v1"
DEFAULT_CATALOG = pathlib.Path(__file__).resolve().parents[1] / "fixtures" / "ocr-catalog.json"


class DatumError(Exception):
    def __init__(self, reason: str, detail: str = "") -> None:
        super().__init__(detail or reason)
        self.reason = reason
        self.detail = detail


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def compact_json(document: object) -> str:
    return json.dumps(document, sort_keys=True, separators=(",", ":"), ensure_ascii=False) + "\n"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def round3(value: float) -> float:
    rounded = round(float(value), 3)
    return 0 if rounded == 0 else rounded


def number_token(value: float) -> int | float:
    if float(value).is_integer():
        return int(value)
    return round(float(value), 3)


def decode_pdf_bytes(raw: bytes) -> str:
    try:
        return raw.decode("utf-8")
    except UnicodeDecodeError:
        return raw.decode("latin-1")


def parse_pdf_literal(data: bytes, start: int) -> tuple[bytes, int]:
    """Parse a PDF literal string starting at '(' at index start."""
    assert data[start] == ord("(")
    out = bytearray()
    depth = 1
    i = start + 1
    while i < len(data):
        byte = data[i]
        if byte == 0x5C:  # backslash
            i += 1
            if i >= len(data):
                break
            nxt = data[i]
            escapes = {
                ord("n"): 0x0A,
                ord("r"): 0x0D,
                ord("t"): 0x09,
                ord("b"): 0x08,
                ord("f"): 0x0C,
                ord("("): 0x28,
                ord(")"): 0x29,
                ord("\\"): 0x5C,
            }
            if nxt in escapes:
                out.append(escapes[nxt])
                i += 1
            elif nxt in (0x0A, 0x0D):
                # line continuation
                if nxt == 0x0D and i + 1 < len(data) and data[i + 1] == 0x0A:
                    i += 1
                i += 1
            elif 0x30 <= nxt <= 0x37:
                octal = bytearray([nxt])
                i += 1
                for _ in range(2):
                    if i < len(data) and 0x30 <= data[i] <= 0x37:
                        octal.append(data[i])
                        i += 1
                    else:
                        break
                out.append(int(octal.decode("ascii"), 8) & 0xFF)
            else:
                out.append(nxt)
                i += 1
            continue
        if byte == 0x28:
            depth += 1
            out.append(byte)
        elif byte == 0x29:
            depth -= 1
            if depth == 0:
                return bytes(out), i + 1
            out.append(byte)
        else:
            out.append(byte)
        i += 1
    raise DatumError("corrupt_pdf", "unterminated PDF string")


def parse_content_stream(data: bytes) -> list[tuple[str, float, float]]:
    """Return text lines (text, x, y) plus font size in document order.

    This is a deliberately small PDF content-stream reader that supports the
    subset emitted by make_fixtures.py: text objects, Td/TD/Tm/T*, Tj/TJ, and
    PDF literal/hex strings.
    """
    lines: list[tuple[str, float, float]] = []
    # token = ("op", name) | ("num", value) | ("str", bytes) | ("array", list) | ("name", str)
    tokens: list[tuple[str, object]] = []
    i = 0
    n = len(data)
    ws = b"\x00\t\n\x0c\r "

    def skip_ws(pos: int) -> int:
        while pos < n:
            if data[pos] in ws:
                pos += 1
            elif data[pos] == ord("%"):
                while pos < n and data[pos] not in (0x0A, 0x0D):
                    pos += 1
            else:
                break
        return pos

    while i < n:
        i = skip_ws(i)
        if i >= n:
            break
        byte = data[i]
        if byte == ord("("):
            raw, i = parse_pdf_literal(data, i)
            tokens.append(("str", raw))
            continue
        if byte == ord("<"):
            if i + 1 < n and data[i + 1] == ord("<"):
                i += 2  # dictionary delimiter, ignore content
                continue
            end = data.find(b">", i + 1)
            if end < 0:
                raise DatumError("corrupt_pdf", "unterminated hex string")
            hex_body = re.sub(rb"\s+", b"", data[i + 1 : end])
            if len(hex_body) % 2:
                hex_body += b"0"
            try:
                raw = bytes.fromhex(hex_body.decode("ascii"))
            except ValueError as exc:
                raise DatumError("corrupt_pdf", "invalid hex string") from exc
            tokens.append(("str", raw))
            i = end + 1
            continue
        if byte == ord(">"):
            i += 2 if i + 1 < n and data[i + 1] == ord(">") else 1
            continue
        if byte == ord("["):
            array: list[tuple[str, object]] = []
            i += 1
            while i < n:
                i = skip_ws(i)
                if i >= n:
                    break
                if data[i] == ord("]"):
                    i += 1
                    break
                if data[i] == ord("("):
                    raw, i = parse_pdf_literal(data, i)
                    array.append(("str", raw))
                elif data[i] == ord("<"):
                    end = data.find(b">", i + 1)
                    if end < 0:
                        raise DatumError("corrupt_pdf", "unterminated hex string")
                    hex_body = re.sub(rb"\s+", b"", data[i + 1 : end])
                    if len(hex_body) % 2:
                        hex_body += b"0"
                    array.append(("str", bytes.fromhex(hex_body.decode("ascii"))))
                    i = end + 1
                else:
                    match = re.match(rb"[+-]?(?:\d+\.\d*|\.\d+|\d+)", data[i:])
                    if match:
                        array.append(("num", float(match.group(0))))
                        i += len(match.group(0))
                    else:
                        i += 1
            tokens.append(("array", array))
            continue
        if byte == ord("/"):
            j = i + 1
            while j < n and data[j] not in ws + b"()<>[]{}/%":
                j += 1
            tokens.append(("name", data[i + 1 : j].decode("latin-1")))
            i = j
            continue
        match = re.match(rb"[+-]?(?:\d+\.\d*|\.\d+|\d+)", data[i:])
        if match:
            tokens.append(("num", float(match.group(0))))
            i += len(match.group(0))
            continue
        match = re.match(rb"[A-Za-z*'\"][A-Za-z0-9*'\"]*", data[i:])
        if match:
            tokens.append(("op", match.group(0).decode("latin-1")))
            i += len(match.group(0))
            continue
        i += 1

    operands: list[tuple[str, object]] = []
    tm_x = 0.0
    tm_y = 0.0
    font_size = 12.0
    leading = 12.0

    def emit(text: str) -> None:
        if text:
            lines.append((text, tm_x, tm_y))

    for kind, value in tokens:
        if kind != "op":
            operands.append((kind, value))
            continue
        op = str(value)
        if op == "BT":
            tm_x = 0.0
            tm_y = 0.0
        elif op in ("Td", "TD"):
            nums = [float(v) for k, v in operands if k == "num"]
            if len(nums) >= 2:
                tm_x += nums[-2]
                tm_y += nums[-1]
                if op == "TD":
                    leading = -nums[-1]
        elif op == "Tm":
            nums = [float(v) for k, v in operands if k == "num"]
            if len(nums) >= 6:
                tm_x = nums[-2]
                tm_y = nums[-1]
        elif op == "TL":
            nums = [float(v) for k, v in operands if k == "num"]
            if nums:
                leading = nums[-1]
        elif op == "T*":
            tm_y -= leading
        elif op == "Tf":
            nums = [float(v) for k, v in operands if k == "num"]
            if nums:
                font_size = nums[-1]
        elif op == "Tj":
            strings = [v for k, v in operands if k == "str"]
            if strings:
                emit(decode_pdf_bytes(strings[-1]))  # type: ignore[arg-type]
        elif op == "TJ":
            arrays = [v for k, v in operands if k == "array"]
            if arrays:
                parts = []
                for elem_kind, elem_value in arrays[-1]:  # type: ignore[union-attr]
                    if elem_kind == "str":
                        parts.append(decode_pdf_bytes(elem_value))  # type: ignore[arg-type]
                emit("".join(parts))
        elif op in ("'", '"'):
            strings = [v for k, v in operands if k == "str"]
            if op == '"':
                tm_y -= leading
            if strings:
                emit(decode_pdf_bytes(strings[-1]))  # type: ignore[arg-type]
        operands.clear()
    return [(text, x, y) for text, x, y in lines]


def pdf_objects(data: bytes) -> dict[int, bytes]:
    objects: dict[int, bytes] = {}
    for match in re.finditer(rb"(?m)^(\d+)\s+\d+\s+obj\b", data):
        number = int(match.group(1))
        body_start = match.end()
        end = data.find(b"endobj", body_start)
        if end < 0:
            raise DatumError("corrupt_pdf", f"object {number} has no endobj")
        body = data[body_start:end].strip(b"\r\n")
        objects[number] = body
    return objects


def pdf_stream(body: bytes) -> bytes:
    marker = re.search(rb"\bstream\r?\n", body)
    if not marker:
        return b""
    dictionary = body[: marker.start()]
    start = marker.end()
    length_match = re.search(rb"/Length\s+(\d+)", dictionary)
    if length_match:
        length = int(length_match.group(1))
        raw = body[start : start + length]
    else:
        end = body.find(b"endstream", start)
        if end < 0:
            raise DatumError("corrupt_pdf", "stream missing endstream")
        raw = body[start:end].rstrip(b"\r\n")
    if b"/FlateDecode" in dictionary:
        try:
            raw = zlib.decompress(raw)
        except zlib.error as exc:
            raise DatumError("corrupt_pdf", "invalid compressed stream") from exc
    return raw


def parse_mediabox(page_body: bytes) -> tuple[float, float]:
    match = re.search(
        rb"/MediaBox\s*\[\s*([+-]?\d+(?:\.\d+)?)\s+([+-]?\d+(?:\.\d+)?)\s+([+-]?\d+(?:\.\d+)?)\s+([+-]?\d+(?:\.\d+)?)\s*\]",
        page_body,
    )
    if not match:
        return 612.0, 792.0
    x0, y0, x1, y1 = (float(v) for v in match.groups())
    return abs(x1 - x0), abs(y1 - y0)


def parse_pdf_pages(data: bytes) -> list[dict]:
    if not data.startswith(b"%PDF-"):
        raise DatumError("corrupt_pdf", "missing PDF header")
    tail = data[-2048:]
    if b"%%EOF" not in tail or b"startxref" not in tail:
        raise DatumError("corrupt_pdf", "truncated PDF trailer")
    if re.search(rb"/Encrypt\s+\d+\s+\d+\s+R", data):
        raise DatumError("encrypted_pdf", "encrypted PDFs are rejected without password guessing")

    objects = pdf_objects(data)
    if not objects:
        raise DatumError("corrupt_pdf", "no PDF objects")

    catalog_num = None
    for number, body in objects.items():
        if re.search(rb"/Type\s*/Catalog\b", body):
            catalog_num = number
            break
    pages_num = None
    if catalog_num is not None:
        match = re.search(rb"/Pages\s+(\d+)\s+\d+\s+R", objects[catalog_num])
        if match:
            pages_num = int(match.group(1))
    if pages_num is None:
        for number, body in objects.items():
            if re.search(rb"/Type\s*/Pages\b", body):
                pages_num = number
                break
    if pages_num is None or pages_num not in objects:
        raise DatumError("corrupt_pdf", "missing PDF page tree")

    page_numbers: list[int] = []

    def walk(number: int, seen: set[int]) -> None:
        if number in seen:
            raise DatumError("corrupt_pdf", "cyclic page tree")
        seen.add(number)
        body = objects.get(number)
        if body is None:
            raise DatumError("corrupt_pdf", "missing page object")
        if re.search(rb"/Type\s*/Pages\b", body):
            kids = re.search(rb"/Kids\s*\[([^\]]*)\]", body)
            if not kids:
                return
            for ref in re.findall(rb"(\d+)\s+\d+\s+R", kids.group(1)):
                walk(int(ref), seen)
            return
        if re.search(rb"/Type\s*/Page\b", body):
            page_numbers.append(number)

    walk(pages_num, set())
    if not page_numbers:
        raise DatumError("corrupt_pdf", "PDF has no pages")

    pages: list[dict] = []
    for number in page_numbers:
        body = objects[number]
        width, height = parse_mediabox(body)
        content_numbers: list[int] = []
        single = re.search(rb"/Contents\s+(\d+)\s+\d+\s+R", body)
        if single:
            content_numbers.append(int(single.group(1)))
        else:
            array = re.search(rb"/Contents\s*\[([^\]]*)\]", body)
            if array:
                content_numbers.extend(int(ref) for ref in re.findall(rb"(\d+)\s+\d+\s+R", array.group(1)))
        content = b""
        for content_number in content_numbers:
            if content_number not in objects:
                raise DatumError("corrupt_pdf", "missing content stream")
            content += pdf_stream(objects[content_number]) + b"\n"
        lines = parse_content_stream(content) if content else []
        pages.append(
            {
                "width": number_token(width),
                "height": number_token(height),
                "text_lines": lines,
                "has_image": bool(re.search(rb"/XObject\b|/\w+\s+Do\b", body + content)),
            }
        )
    return pages


def build_ocr_pages(catalog: dict, source_sha: str, media_type: str) -> tuple[str, list[dict]]:
    entry = catalog.get("entries", {}).get(source_sha)
    if not entry:
        raise DatumError("ocr_fixture_missing", "no deterministic OCR fixture catalog entry for source hash")
    if entry.get("mediaType") != media_type:
        raise DatumError("corrupt_media", "fixture catalog media type mismatch")
    kind = entry.get("kind")
    if kind not in ("image", "scanned_pdf"):
        raise DatumError("corrupt_media", "fixture catalog kind mismatch")
    ocr_pages = []
    for page in entry.get("pages", []):
        lines = []
        for line in page.get("lines", []):
            lines.append(
                {
                    "text": line["text"],
                    "bbox": [round3(v) for v in line["bbox"]],
                    "confidence": round(float(line.get("confidence", 0.0)), 4),
                }
            )
        ocr_pages.append(
            {
                "width": page["width"],
                "height": page["height"],
                "rotation": int(page.get("rotation", 0)),
                "meanConfidence": float(page.get("meanConfidence", 0.0)),
                "blank": bool(page.get("blank", False)),
                "lines": lines,
            }
        )
    if not ocr_pages:
        raise DatumError("corrupt_media", "fixture catalog has no OCR pages")
    return kind, ocr_pages


def make_page(
    page_number: int,
    *,
    width: int | float,
    height: int | float,
    rotation: int,
    method: str,
    lines: list[dict],
    mean_confidence: float | None,
    blank: bool,
) -> tuple[dict, list[dict]]:
    text = "".join(line["text"] + "\n" for line in lines) if lines else ""
    page = {
        "pageNumber": page_number,
        "width": number_token(width),
        "height": number_token(height),
        "rotation": int(rotation),
        "method": method,
        "text": text,
        "textSha256": sha256_hex(text.encode("utf-8")),
        "charCount": len(text),
        "blank": bool(blank),
    }
    if mean_confidence is not None:
        page["meanConfidence"] = round(float(mean_confidence), 4)
    elements = []
    for index, line in enumerate(lines):
        element = {
            "page": page_number,
            "index": index,
            "type": "text_line",
            "bbox": [round3(v) for v in line["bbox"]],
            "text": line["text"],
        }
        if "confidence" in line and line["confidence"] is not None:
            element["confidence"] = round(float(line["confidence"]), 4)
        elements.append(element)
    return page, elements


def extract_document(
    doc_dir: pathlib.Path,
    doc_id: str,
    input_root: pathlib.Path,
    out_root: pathlib.Path,
    catalog: dict,
) -> None:
    sources = sorted(
        p for p in doc_dir.iterdir() if p.is_file() and p.name.startswith("source.") and not p.name.endswith(".json")
    )
    if not sources:
        sources = sorted(p for p in doc_dir.iterdir() if p.is_file() and p.suffix.lower() in (".pdf", ".png", ".jpg", ".jpeg"))
    if not sources:
        raise DatumError("missing_source", "document directory has no source file")
    source_path = sources[0]
    data = source_path.read_bytes()
    source_sha = sha256_hex(data)
    ext = source_path.suffix.lower()
    if ext == ".pdf":
        media_type = "application/pdf"
    elif ext == ".png":
        media_type = "image/png"
    elif ext in (".jpg", ".jpeg"):
        media_type = "image/jpeg"
    else:
        raise DatumError("unsupported_media_type", "unsupported document extension")

    pages: list[dict] = []
    all_elements: list[dict] = []

    if ext == ".pdf":
        parsed_pages = parse_pdf_pages(data)
        catalog_entry = catalog.get("entries", {}).get(source_sha)
        has_catalog = bool(catalog_entry)
        for page_index, parsed in enumerate(parsed_pages, start=1):
            digital_lines = []
            for text, x, y in parsed["text_lines"]:
                font_size = 12.0
                width = max(font_size, 6.0 * len(text))
                bbox = [round3(x), round3(y - font_size), round3(x + width), round3(y)]
                digital_lines.append({"text": text, "bbox": bbox})
            if digital_lines:
                page, elements = make_page(
                    page_index,
                    width=parsed["width"],
                    height=parsed["height"],
                    rotation=0,
                    method="pdf_text",
                    lines=digital_lines,
                    mean_confidence=None,
                    blank=False,
                )
            else:
                # Image-only page: the deterministic fixture OCR decoder
                # supplies the expected text/metadata for this source hash.
                if not has_catalog:
                    raise DatumError("ocr_fixture_missing", "image-only PDF page has no fixture catalog entry")
                ocr_pages = catalog_entry.get("pages", [])
                if page_index > len(ocr_pages):
                    raise DatumError("corrupt_pdf", "image-only PDF page count disagrees with fixture catalog")
                ocr = ocr_pages[page_index - 1]
                page, elements = make_page(
                    page_index,
                    width=ocr["width"],
                    height=ocr["height"],
                    rotation=int(ocr.get("rotation", 0)),
                    method="ocr",
                    lines=list(ocr.get("lines", [])),
                    mean_confidence=float(ocr.get("meanConfidence", 0.0)),
                    blank=bool(ocr.get("blank", False)),
                )
            pages.append(page)
            all_elements.extend(elements)
        if all(page["method"] == "pdf_text" for page in pages):
            kind = "digital_pdf"
        else:
            kind = "scanned_pdf"
    else:
        if ext == ".png":
            if not data.startswith(b"\x89PNG\r\n\x1a\n"):
                raise DatumError("corrupt_image", "invalid PNG signature")
        kind, ocr_pages = build_ocr_pages(catalog, source_sha, media_type)
        for page_index, ocr in enumerate(ocr_pages, start=1):
            page, elements = make_page(
                page_index,
                width=ocr["width"],
                height=ocr["height"],
                rotation=ocr["rotation"],
                method="ocr",
                lines=ocr["lines"],
                mean_confidence=ocr["meanConfidence"],
                blank=ocr["blank"],
            )
            pages.append(page)
            all_elements.extend(elements)

    extractor = {
        "name": EXTRACTOR_NAME,
        "version": EXTRACTOR_VERSION,
        "imageDigest": os.environ.get("IMAGE_DIGEST", ""),
    }
    source_file = source_path.relative_to(input_root).as_posix()
    extract_doc = {
        "schemaVersion": 1,
        "documentId": doc_id,
        "sourceFile": source_file,
        "sourceSha256": source_sha,
        "mediaType": media_type,
        "kind": kind,
        "pageCount": len(pages),
        "extractor": extractor,
        "pages": pages,
        "warnings": [],
    }

    char_count = sum(page["charCount"] for page in pages)
    confidences = [page["meanConfidence"] for page in pages if "meanConfidence" in page]
    mean_confidence = round(sum(confidences) / len(confidences), 4) if confidences else None
    summary = {
        "schemaVersion": 1,
        "documentId": doc_id,
        "pageCount": len(pages),
        "charCount": char_count,
        "meanConfidence": mean_confidence,
        "blankPageCount": sum(1 for page in pages if page["blank"]),
        "failureReason": "",
    }

    doc_out = out_root / "docs" / doc_id
    if doc_out.exists():
        shutil.rmtree(doc_out)
    (doc_out / "pages").mkdir(parents=True, exist_ok=True)
    (doc_out / "extract.json").write_text(canonical_json(extract_doc), encoding="utf-8", newline="\n")
    (doc_out / "extract.summary.json").write_text(canonical_json(summary), encoding="utf-8", newline="\n")
    for page in pages:
        page_path = doc_out / "pages" / f"{page['pageNumber']:04d}.txt"
        page_path.write_text(page["text"], encoding="utf-8", newline="\n")
    with (doc_out / "elements.jsonl").open("w", encoding="utf-8", newline="\n") as handle:
        for element in all_elements:
            handle.write(compact_json(element))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic fixture extraction transform")
    parser.add_argument("--input", default=None, help="datum input directory (default $documents or /sandman/in/documents)")
    parser.add_argument("--out", default=None, help="output directory (default $OUT or /sandman/out)")
    parser.add_argument("--catalog", default=None, help="fixture OCR catalog JSON path")
    args = parser.parse_args(argv)

    input_root = pathlib.Path(args.input or os.environ.get("documents") or "/sandman/in/documents")
    out_root = pathlib.Path(args.out or os.environ.get("OUT") or "/sandman/out")
    catalog_path = pathlib.Path(args.catalog or os.environ.get("OCR_CATALOG") or DEFAULT_CATALOG)
    catalog = json.loads(catalog_path.read_text(encoding="utf-8"))

    docs_root = input_root / "docs"
    if not docs_root.is_dir():
        print(f"ERROR reason=missing_docs_dir document=-", file=sys.stderr)
        return 2

    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("ERROR reason=no_documents document=-", file=sys.stderr)
        return 2

    failures = 0
    for doc_dir in doc_dirs:
        doc_id = doc_dir.name
        try:
            extract_document(doc_dir, doc_id, input_root, out_root, catalog)
        except DatumError as exc:
            failures += 1
            print(f"ERROR reason={exc.reason} document={doc_id}", file=sys.stderr)
        except Exception as exc:  # internal failure: non-zero exit, no output
            failures += 1
            print(f"ERROR reason=internal_error document={doc_id}", file=sys.stderr)
            print(f"detail: {exc}", file=sys.stderr)
    return 2 if failures else 0


if __name__ == "__main__":
    raise SystemExit(main())
