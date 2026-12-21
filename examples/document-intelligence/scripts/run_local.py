#!/usr/bin/env python3
"""Deterministic project-local runner for the document-intelligence stages.

Mirrors Sandman datum execution for the extract, normalize, chunk, and embed
reference transforms: every ``docs/<documentId>`` directory in the input tree
is one datum, materialized into its own input directory, executed as an
isolated subprocess with the same deterministic environment and ``$OUT`` /
input-binding conventions, and its successful output merged into a single
output tree in sorted document order. Failed datums contribute no partial
output and are recorded with their stable reason.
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


def run_stage(
    *,
    input_root: pathlib.Path,
    out_root: pathlib.Path,
    script: pathlib.Path,
    input_env_name: str,
    required_file: str,
    extra_env: dict[str, str] | None,
    outcomes_path: pathlib.Path | None,
    timeout: float,
) -> int:
    docs_root = input_root / "docs"
    if not docs_root.is_dir():
        print(f"run_local: ERROR: input has no docs/ directory", file=sys.stderr)
        return 1
    doc_dirs = sorted(p for p in docs_root.iterdir() if p.is_dir())
    if not doc_dirs:
        print("run_local: ERROR: input has no document directories", file=sys.stderr)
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
                    input_env_name: str(datum_in),
                    "PYTHONHASHSEED": "0",
                    "TZ": "UTC",
                    "LC_ALL": "C.UTF-8",
                    "LANG": "C.UTF-8",
                }
            )
            if extra_env:
                env.update(extra_env)
            proc = subprocess.run(
                [sys.executable, str(script)],
                cwd=str(datum_out),
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                timeout=timeout,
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
                if not (out_root / "docs" / doc_id / required_file).is_file():
                    print(
                        f"run_local: ERROR: {doc_id} exited 0 without {required_file}",
                        file=sys.stderr,
                    )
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


def run_extract(args: argparse.Namespace) -> int:
    return run_stage(
        input_root=pathlib.Path(args.raw).resolve(),
        out_root=pathlib.Path(args.out).resolve(),
        script=pathlib.Path(args.script).resolve(),
        input_env_name="documents",
        required_file="extract.json",
        extra_env={"OCR_CATALOG": str(pathlib.Path(args.catalog).resolve())},
        outcomes_path=pathlib.Path(args.outcomes).resolve() if args.outcomes else None,
        timeout=args.timeout,
    )


def run_normalize(args: argparse.Namespace) -> int:
    return run_stage(
        input_root=pathlib.Path(args.input).resolve(),
        out_root=pathlib.Path(args.out).resolve(),
        script=pathlib.Path(args.script).resolve(),
        input_env_name="extractions",
        required_file="normalized.json",
        extra_env=None,
        outcomes_path=pathlib.Path(args.outcomes).resolve() if args.outcomes else None,
        timeout=args.timeout,
    )


def run_chunk(args: argparse.Namespace) -> int:
    return run_stage(
        input_root=pathlib.Path(args.input).resolve(),
        out_root=pathlib.Path(args.out).resolve(),
        script=pathlib.Path(args.script).resolve(),
        input_env_name="normalized",
        required_file="chunks.jsonl",
        extra_env=None,
        outcomes_path=pathlib.Path(args.outcomes).resolve() if args.outcomes else None,
        timeout=args.timeout,
    )


def run_embed(args: argparse.Namespace) -> int:
    extra = {}
    if args.model:
        extra["EMBED_MODEL"] = args.model
    if args.registry:
        extra["EMBED_MODEL_REGISTRY"] = str(pathlib.Path(args.registry).resolve())
    if args.device:
        extra["EMBED_DEVICE"] = args.device
    if args.cache_dir:
        extra["EMBED_CACHE_DIR"] = str(pathlib.Path(args.cache_dir).resolve())
    return run_stage(
        input_root=pathlib.Path(args.input).resolve(),
        out_root=pathlib.Path(args.out).resolve(),
        script=pathlib.Path(args.script).resolve(),
        input_env_name="chunks",
        required_file="embeddings.jsonl",
        extra_env=extra,
        outcomes_path=pathlib.Path(args.outcomes).resolve() if args.outcomes else None,
        timeout=args.timeout,
    )


def run_index(args: argparse.Namespace) -> int:
    input_root = pathlib.Path(args.input).resolve()
    out_root = pathlib.Path(args.out).resolve()
    if out_root.exists():
        shutil.rmtree(out_root)
    out_root.mkdir(parents=True, exist_ok=True)
    env = {
        k: v
        for k, v in os.environ.items()
        if not k.startswith("SANDMAN_")
    }
    env.update(
        {
            "OUT": str(out_root),
            "embeddings": str(input_root),
            "PYTHONHASHSEED": "0",
            "TZ": "UTC",
            "LC_ALL": "C.UTF-8",
            "LANG": "C.UTF-8",
        }
    )
    if args.source_embed_commit:
        env["embeddings_COMMIT"] = args.source_embed_commit
    if args.index_commit:
        env["OUTPUT_COMMIT"] = args.index_commit
    cmd = [sys.executable, str(pathlib.Path(args.script).resolve())]
    if args.chunks:
        cmd.extend(["--chunks-dir", str(pathlib.Path(args.chunks).resolve())])
    if args.normalized:
        cmd.extend(["--normalized-dir", str(pathlib.Path(args.normalized).resolve())])
    proc = subprocess.run(
        cmd,
        cwd=str(out_root),
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=args.timeout,
    )
    if proc.returncode != 0:
        if proc.stdout:
            sys.stdout.write(proc.stdout)
        if proc.stderr:
            sys.stderr.write(proc.stderr)
        return proc.returncode
    index_dir = out_root / "index"
    for required in ("manifest.json", "documents.jsonl", "vectors.jsonl", "schema.json"):
        if not (index_dir / required).is_file():
            print(
                f"run_local: ERROR: index output missing {required}",
                file=sys.stderr,
            )
            return 1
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

    normalize = sub.add_parser("normalize", help="run the normalize transform per datum")
    normalize.add_argument("--input", required=True, help="extract output tree containing docs/")
    normalize.add_argument("--out", required=True, help="output tree root")
    normalize.add_argument("--script", default=str(ROOT / "scripts" / "normalize.py"))
    normalize.add_argument("--outcomes", default=None, help="write deterministic outcomes JSON here")
    normalize.add_argument("--timeout", type=float, default=30.0)
    normalize.set_defaults(func=run_normalize)

    chunk = sub.add_parser("chunk", help="run the chunk transform per datum")
    chunk.add_argument("--input", required=True, help="normalized output tree containing docs/")
    chunk.add_argument("--out", required=True, help="output tree root")
    chunk.add_argument("--script", default=str(ROOT / "scripts" / "chunk.py"))
    chunk.add_argument("--outcomes", default=None, help="write deterministic outcomes JSON here")
    chunk.add_argument("--timeout", type=float, default=30.0)
    chunk.set_defaults(func=run_chunk)

    embed = sub.add_parser("embed", help="run the embed transform per datum")
    embed.add_argument("--input", required=True, help="chunk output tree containing docs/")
    embed.add_argument("--out", required=True, help="output tree root")
    embed.add_argument("--script", default=str(ROOT / "scripts" / "embed.py"))
    embed.add_argument("--model", default=None, help="EMBED_MODEL selection")
    embed.add_argument("--registry", default=None, help="model registry JSON path")
    embed.add_argument("--device", default=None, help="logical device selection")
    embed.add_argument("--cache-dir", default=None, help="embedding cache directory")
    embed.add_argument("--outcomes", default=None, help="write deterministic outcomes JSON here")
    embed.add_argument("--timeout", type=float, default=30.0)
    embed.set_defaults(func=run_embed)

    index = sub.add_parser("index", help="run the search-index transform over a whole embedding tree")
    index.add_argument("--input", required=True, help="embedding output tree containing docs/")
    index.add_argument("--chunks", default=None, help="chunk output tree containing docs/ (default: --input)")
    index.add_argument("--normalized", default=None, help="normalized output tree containing docs/ (default: --input)")
    index.add_argument("--out", required=True, help="output tree root")
    index.add_argument("--script", default=str(ROOT / "scripts" / "search_index.py"))
    index.add_argument("--source-embed-commit", default=None, help="deterministic embeddings_COMMIT value")
    index.add_argument("--index-commit", default=None, help="deterministic OUTPUT_COMMIT value")
    index.add_argument("--timeout", type=float, default=30.0)
    index.set_defaults(func=run_index)

    args = parser.parse_args(argv)
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
