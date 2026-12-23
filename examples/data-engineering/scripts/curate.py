#!/usr/bin/env python3
"""Deterministic raw-shard-to-curated-shard transform.

Reads one matched raw NDJSON shard from ``$raw_shards`` (the datum input
directory preserves the view path, for example
``$raw_shards/rows/shards/shard-04.ndjson``), verifies each line is a JSON
object with exactly the expected raw keys, maps rows to the canonical curated
record, sorts records by ``orderId``, and writes compact sorted-key
UTF-8/LF JSONL to ``$OUT/orders/shard-NN.jsonl``.

Business-invalid values (for example non-positive ``amountCents``) are
deliberately carried through: the pipeline quality gate is the rejection
boundary. Structural schema mismatch is a datum failure (exit 2).
"""

from __future__ import annotations

import json
import os
import pathlib
import re
import sys

RAW_KEYS = {"id", "updated_at", "customer_id", "status", "amount_cents"}
SHARD_RE = re.compile(r"^shard-([0-9]{2})\.ndjson$")


def schema_mismatch(datum: str) -> int:
    print(f"ERROR reason=schema_mismatch datum={datum}", file=sys.stderr)
    return 2


def main() -> int:
    input_root = pathlib.Path(os.environ.get("raw_shards", ""))
    out_root = pathlib.Path(os.environ.get("OUT", ""))
    if not input_root.is_dir():
        return schema_mismatch("raw_shards")
    files = sorted(
        p for p in input_root.rglob("*.ndjson") if p.is_file() and not p.is_symlink()
    )
    if len(files) != 1:
        return schema_mismatch("raw_shards")
    source = files[0]
    datum = source.relative_to(input_root).as_posix()
    match = SHARD_RE.match(source.name)
    if match is None:
        return schema_mismatch(datum)

    records: list[dict[str, object]] = []
    try:
        text = source.read_text(encoding="utf-8")
    except OSError:
        return schema_mismatch(datum)
    for line in text.splitlines():
        try:
            row = json.loads(line)
        except json.JSONDecodeError:
            return schema_mismatch(datum)
        if not isinstance(row, dict) or set(row.keys()) != RAW_KEYS:
            return schema_mismatch(datum)
        order_id = row["id"]
        amount = row["amount_cents"]
        if not isinstance(order_id, int) or isinstance(order_id, bool):
            return schema_mismatch(datum)
        if not isinstance(amount, int) or isinstance(amount, bool):
            return schema_mismatch(datum)
        for key in ("updated_at", "customer_id", "status"):
            if not isinstance(row[key], str):
                return schema_mismatch(datum)
        records.append(
            {
                "amountCents": amount,
                "currency": "USD",
                "customerId": row["customer_id"],
                "orderId": order_id,
                "schemaVersion": 1,
                "status": row["status"],
                "updatedAt": row["updated_at"],
            }
        )
    records.sort(key=lambda record: int(record["orderId"]))

    target = out_root / "orders" / f"shard-{match.group(1)}.jsonl"
    target.parent.mkdir(parents=True, exist_ok=True)
    with target.open("w", encoding="utf-8", newline="\n") as handle:
        for record in records:
            handle.write(json.dumps(record, sort_keys=True, separators=(",", ":"), ensure_ascii=False))
            handle.write("\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
