#!/usr/bin/env python3
"""Deterministic no-daemon runner for the distributed GPU inference example.

Mirrors Sandman datum execution for the inference stage (one datum per
``records/<recordId>`` directory, isolated input root, ``$records`` and
``$OUT`` bindings, no merged output from failed datums) and the whole-commit
aggregate stage.  It requires no daemon, Docker, network, or GPU and is used
by the example driver for offline golden digest checks.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
DEFAULT_DATASET = ROOT / "fixtures" / "dataset-v1"
DEFAULT_FAULT_RECORD = "rec-05"
REASON_RE = re.compile(r"^ERROR reason=([a-z0-9_]+)(?: record=([^\s]+))?", re.MULTILINE)


def canonical_json(document: object) -> str:
    return json.dumps(document, indent=2, sort_keys=True, ensure_ascii=False) + "\n"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def tree_digest(root: pathlib.Path) -> str:
    lines: list[str] = []
    for path in sorted(p for p in root.rglob("*") if p.is_file() and not p.is_symlink()):
        rel = path.relative_to(root).as_posix()
        data = path.read_bytes()
        lines.append(f"{rel}\t{len(data)}\t{sha256_hex(data)}\n")
    return sha256_hex("".join(lines).encode("utf-8"))


def base_env() -> dict[str, str]:
    env = {k: v for k, v in os.environ.items() if not k.startswith("SANDMAN_")}
    for key in list(env):
        if key.startswith("INFER_FAULT_") or key == "INFER_DEVICE":
            del env[key]
    env.update(
        {
            "PYTHONDONTWRITEBYTECODE": "1",
            "PYTHONHASHSEED": "0",
            "TZ": "UTC",
            "LC_ALL": "C.UTF-8",
            "LANG": "C.UTF-8",
            "INFER_DEVICE": "cpu",
            # With attempts 0 infer.py ignores every fault variable.
            "INFER_FAULT_ATTEMPTS": "0",
        }
    )
    return env


def run_script(script: pathlib.Path, env: dict[str, str], timeout: float) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(script)],
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=timeout,
    )


def run_infer(
    dataset_root: pathlib.Path,
    out_root: pathlib.Path,
    fault_record: str,
    timeout: float,
) -> tuple[list[dict], dict[str, str]]:
    infer_script = ROOT / "scripts" / "infer.py"
    records_root = dataset_root / "records"
    record_dirs = sorted(p for p in records_root.iterdir() if p.is_dir())
    if not record_dirs:
        raise RuntimeError("dataset has no record directories")
    merged = out_root / "infer"
    partial = out_root / "partial"
    for path in (merged, partial):
        if path.exists():
            shutil.rmtree(path)
        path.mkdir(parents=True, exist_ok=True)
    outcomes: list[dict] = []
    with tempfile.TemporaryDirectory(prefix="distributed-gpu-local-") as tmp_text:
        tmp_root = pathlib.Path(tmp_text)
        for record_dir in record_dirs:
            record_id = record_dir.name
            datum_in = tmp_root / f"in-{record_id}"
            datum_out = tmp_root / f"out-{record_id}"
            target = datum_in / "records" / record_id / "input.json"
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(record_dir / "input.json", target)
            datum_out.mkdir(parents=True, exist_ok=True)
            env = base_env()
            env["records"] = str(datum_in)
            env["OUT"] = str(datum_out)
            proc = run_script(infer_script, env, timeout)
            reason = ""
            for found_reason, found_record in REASON_RE.findall(proc.stderr):
                if not found_record or found_record == record_id:
                    reason = found_reason
                    break
            if proc.returncode == 0:
                prediction = datum_out / "predictions" / f"{record_id}.json"
                if not prediction.is_file():
                    raise RuntimeError(f"{record_id}: exited 0 without predictions/{record_id}.json")
                dst = merged / "predictions" / f"{record_id}.json"
                dst.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(prediction, dst)
                if record_id != fault_record:
                    pdst = partial / "predictions" / f"{record_id}.json"
                    pdst.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(prediction, pdst)
                outcomes.append(
                    {
                        "recordId": record_id,
                        "outcome": "success",
                        "exitCode": 0,
                        "reason": "",
                    }
                )
            else:
                outcomes.append(
                    {
                        "recordId": record_id,
                        "outcome": "failed",
                        "exitCode": proc.returncode,
                        "reason": reason or "unknown_failure",
                    }
                )
    return outcomes, {"infer": str(merged), "partial": str(partial)}


def run_aggregate(input_root: pathlib.Path, out_root: pathlib.Path, timeout: float) -> subprocess.CompletedProcess[str]:
    aggregate_script = ROOT / "scripts" / "aggregate.py"
    if out_root.exists():
        shutil.rmtree(out_root)
    out_root.mkdir(parents=True, exist_ok=True)
    env = base_env()
    env["predictions"] = str(input_root)
    env["OUT"] = str(out_root)
    return run_script(aggregate_script, env, timeout)


def run_check(script: pathlib.Path, root: pathlib.Path, timeout: float) -> subprocess.CompletedProcess[str]:
    env = base_env()
    return subprocess.run(
        [sys.executable, str(script), "--root", str(root)],
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=timeout,
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="run the distributed GPU example offline without a daemon")
    parser.add_argument("--dataset", default=str(DEFAULT_DATASET), help="dataset snapshot directory")
    parser.add_argument("--out", required=True, help="output directory for golden stage trees")
    parser.add_argument("--fault-record", default=DEFAULT_FAULT_RECORD, help="record excluded from the partial tree")
    parser.add_argument("--timeout", type=float, default=60.0)
    args = parser.parse_args(argv)
    dataset_root = pathlib.Path(args.dataset).resolve()
    out_root = pathlib.Path(args.out).resolve()
    if out_root.exists():
        shutil.rmtree(out_root)
    out_root.mkdir(parents=True, exist_ok=True)

    snapshot = out_root / "dataset"
    shutil.copytree(dataset_root, snapshot)

    try:
        outcomes, trees = run_infer(dataset_root, out_root, args.fault_record, args.timeout)
    except RuntimeError as exc:
        print(f"run_local: ERROR: {exc}", file=sys.stderr)
        return 1
    failed = [item for item in outcomes if item["outcome"] != "success"]
    if failed:
        print(
            "run_local: ERROR: inference datums failed with INFER_FAULT_ATTEMPTS=0: "
            + ", ".join(f"{item['recordId']}={item['reason']}" for item in failed),
            file=sys.stderr,
        )
        return 1

    infer_root = pathlib.Path(trees["infer"])
    partial_root = pathlib.Path(trees["partial"])
    aggregate_root = out_root / "aggregate"
    proc = run_aggregate(infer_root, aggregate_root, args.timeout)
    if proc.returncode != 0:
        print(f"run_local: ERROR: aggregate failed: {proc.stderr.strip()}", file=sys.stderr)
        return 1

    for label, script, target in (
        ("infer", ROOT / "scripts" / "check_infer.py", infer_root),
        ("partial", ROOT / "scripts" / "check_infer.py", partial_root),
        ("aggregate", ROOT / "scripts" / "check_aggregate.py", aggregate_root),
    ):
        check = run_check(script, target, args.timeout)
        if check.returncode != 0:
            print(f"run_local: ERROR: {label} contract check failed: {check.stderr.strip()}", file=sys.stderr)
            return 1

    report = {
        "schemaVersion": 1,
        "runner": "deterministic-project-local",
        "datums": outcomes,
        "partialExcluded": [args.fault_record],
        "trees": {
            "dataset": tree_digest(snapshot),
            "partialInference": tree_digest(partial_root),
            "completeInference": tree_digest(infer_root),
            "aggregate": tree_digest(aggregate_root),
        },
        "files": {
            "results.json": sha256_hex((aggregate_root / "results.json").read_bytes()),
            "results.summary.json": sha256_hex((aggregate_root / "results.summary.json").read_bytes()),
        },
    }
    sys.stdout.write(canonical_json(report))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
