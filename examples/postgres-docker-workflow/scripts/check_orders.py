#!/usr/bin/env python3
"""Deterministic quality check for the curated orders dataset.

Scans ``orders/shard-*.jsonl`` under ``--root`` in sorted path order and
validates every record against the curated orders schema: exact key set,
schemaVersion 1, unique positive orderId, customerId pattern, allowed status,
USD currency, positive amountCents, and UTC RFC3339-seconds updatedAt.
"""

from __future__ import annotations

import argparse
import json
import pathlib
import re
import sys

CURATED_KEYS = {
    "amountCents",
    "currency",
    "customerId",
    "orderId",
    "schemaVersion",
    "status",
    "updatedAt",
}
STATUSES = {"new", "paid", "shipped", "cancelled"}
CUSTOMER_RE = re.compile(r"^cust-[0-9]{2}$")
UPDATED_RE = re.compile(r"^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$")


def check_record(record: object, seen_ids: set[int]) -> list[tuple[str, str, str]]:
    errors: list[tuple[str, str, str]] = []
    if not isinstance(record, dict):
        return [("<unknown>", "invalid_record", "record must be a JSON object")]
    order_id = record.get("orderId")
    label = str(order_id) if order_id is not None else "<unknown>"
    if set(record.keys()) != CURATED_KEYS:
        errors.append((label, "key_set_mismatch", f"expected {sorted(CURATED_KEYS)}"))
        return errors
    if record.get("schemaVersion") != 1:
        errors.append((label, "schema_version_invalid", f"{record.get('schemaVersion')!r} != 1"))
    if not isinstance(order_id, int) or isinstance(order_id, bool) or order_id <= 0:
        errors.append((label, "order_id_not_positive", f"{order_id!r} <= 0"))
    else:
        if order_id in seen_ids:
            errors.append((label, "order_id_duplicate", f"{order_id}"))
        seen_ids.add(order_id)
    customer_id = record.get("customerId")
    if not isinstance(customer_id, str) or CUSTOMER_RE.match(customer_id) is None:
        errors.append((label, "customer_id_invalid", repr(customer_id)))
    status = record.get("status")
    if status not in STATUSES:
        errors.append((label, "status_invalid", repr(status)))
    currency = record.get("currency")
    if currency != "USD":
        errors.append((label, "currency_invalid", repr(currency)))
    amount = record.get("amountCents")
    if not isinstance(amount, int) or isinstance(amount, bool) or amount <= 0:
        errors.append((label, "amount_not_positive", f"{amount} <= 0"))
    updated_at = record.get("updatedAt")
    if not isinstance(updated_at, str) or UPDATED_RE.match(updated_at) is None:
        errors.append((label, "updated_at_invalid", repr(updated_at)))
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="check curated orders output")
    parser.add_argument("--root", default=".", help="output tree root")
    args = parser.parse_args(argv)
    root = pathlib.Path(args.root)
    errors: list[tuple[str, str, str]] = []
    seen_ids: set[int] = set()
    for path in sorted(root.glob("orders/shard-*.jsonl")):
        if not path.is_file():
            continue
        try:
            text = path.read_text(encoding="utf-8")
        except OSError as exc:
            errors.append((path.name, "unreadable", str(exc)))
            continue
        for line in text.splitlines():
            try:
                record = json.loads(line)
            except json.JSONDecodeError as exc:
                errors.append((path.name, "invalid_json", str(exc)))
                continue
            errors.extend(check_record(record, seen_ids))
    for order_id, reason, detail in errors:
        print(f"check_orders: orderId={order_id} {reason} ({detail})", file=sys.stderr)
    if errors:
        print(f"check_orders: FAILED with {len(errors)} error(s)", file=sys.stderr)
        return 1
    print("check_orders: OK")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
