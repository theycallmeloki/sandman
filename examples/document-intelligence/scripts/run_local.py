#!/usr/bin/env python3
"""Deterministic project-local runner for the extract reference pipeline.

Mirrors Sandman datum execution for the CPU extraction transform: every
``docs/<documentId>`` directory in the raw input is one datum, materialized
into its own input directory, executed as an isolated subprocess with the
same deterministic environment and ``$OUT``/``$documents`` conventions, and
its successful output merged into a single output tree in sorted document
order.  Failed datums contribute no output and are recorded with their stable
reason.
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
REASON_RE = re.compile(r"^ERROR reason=([a-z0-9_]+) document=([^\s]+)$", re.MULTILINE)


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def run_extract(args: argparse.Namespace) -> int:
    raw_root = pathlib.Path(args.raw).resolve()
    out_root = pathlib.Path(args.out).resolve()
    script = pathlib.Path(args.script).resolve()
    catalog = pathlib.Path(args.catalog).resolve()
    outcomes_path = pathlib.Path(args.outcomes).resolve() if args.outcomes else None

    docs_root = raw_root / "docs"
    if not docs_root.is_dir():
        print(f"run_local: ERROR: raw input has no docs/ directory", file=sys.stderr)
        return 1
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("run_local: ERROR: raw input has no document directories", file=sys.stderr)
        return 1

    if out_root.exists():
        shutil.rmtree(out_root)
    out_root.mkdir(parents=True, exist_ok=True)

    outcomes = []
    with tempfile.TemporaryDirectory(prefix="doc-intel-local-") as tmp_text:
        tmp_root = pathlib.Path(tmp_text)
        for doc_dir in doc_dirs:
            doc_id = doc_dir.name
            datum_in = tmp_root / f"in-{doc_id}"
            datum_out = tmp_root / f"out-{doc_id}"
            shutil.copytree(doc_dir, datum_in / "docs" / doc_id)
            datum_out.mkdir(parents=True, exist_ok=True)
            env = {
                k: v
                for k, v in os.environ.items()
                if not k.startswith("SANDMAN_")
            }
            env.update(
                {
                    "OUT": str(datum_out),
                    "documents": str(datum_in),
                    "OCR_CATALOG": str(catalog),
                    "PYTHONHASHSEED": "0",
                    "TZ": "UTC",
                    "LC_ALL": "C.UTF-8",
                    "LANG": "C.UTF-8",
                }
            )
            proc = subprocess.run(
                [sys.executable, str(script)],
                cwd=str(datum_out),
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                timeout=args.timeout,
            )
            reasons = REASON_RE.findall(proc.stderr)
            reason = ""
            for found_reason, found_doc in reasons:
                if found_doc == doc_id:
                    reason = found_reason
                    break
            if proc.returncode == 0:
                staged = datum_out / "docs" / doc_id
                if staged.is_dir():
                    for source in sorted(p for p in staged.rglob("*") if p.is_file()):
                        rel = source.relative_to(datum_out)
                        target = out_root / rel
                        target.parent.mkdir(parents=True, exist_ok=True)
                        target.write_bytes(source.read_bytes())
                if not (out_root / "docs" / doc_id / "extract.json").is_file():
                    print(f"run_local: ERROR: {doc_id} exited 0 without extract.json", file=sys.stderr)
                    return 1
                outcomes.append(
                    {
                        "documentId": doc_id,
                        "outcome": "success",
                        "exitCode": 0,
                        "reason": "",
                    }
                )
            else:
                # A failed datum never contributes partial output.
                if (out_root / "docs" / doc_id).exists():
                    shutil.rmtree(out_root / "docs" / doc_id)
                outcomes.append(
                    {
                        "documentId": doc_id,
                        "outcome": "failed",
                        "exitCode": proc.returncode,
                        "reason": reason or "unknown_failure",
                    }
                )

    report = {
        "schemaVersion": 1,
        "runner": "deterministic-project-local",
        "datums": outcomes,
    }
    if outcomes_path is not None:
        outcomes_path.parent.mkdir(parents=True, exist_ok=True)
        outcomes_path.write_text(canonical_json(report), encoding="utf-8", newline="\n")
    else:
        sys.stdout.write(canonical_json(report))
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic local reference runner")
    sub = parser.add_subparsers(dest="command", required=True)
    extract = sub.add_parser("extract", help="run the extract transform per datum")
    extract.add_argument("--raw", required=True, help="raw documents-raw tree containing docs/")
    extract.add_argument("--out", required=True, help="output tree root")
    extract.add_argument("--script", default=str(ROOT / "scripts" / "extract.py"))
    extract.add_argument("--catalog", default=str(ROOT / "fixtures" / "ocr-catalog.json"))
    extract.add_argument("--outcomes", default=None, help="write deterministic outcomes JSON here")
    extract.add_argument("--timeout", type=float, default=30.0)
    extract.set_defaults(func=run_extract)

    args = parser.parse_args(argv)
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
