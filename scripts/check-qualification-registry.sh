#!/usr/bin/env bash
# Validate the machine-readable qualification registry (docs/qualification-registry.json)
# against its documented schema and verify that cited repository paths and named
# tests exist. Static and offline; reads files only.
#
# Usage:
#   scripts/check-qualification-registry.sh [--registry FILE]
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

REGISTRY="docs/qualification-registry.json"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --registry)
      [ "$#" -ge 2 ] || { echo "check-qualification-registry: --registry requires a path" >&2; exit 2; }
      REGISTRY="$2"
      shift 2
      ;;
    --registry=*)
      REGISTRY="${1#--registry=}"
      shift
      ;;
    -h|--help)
      sed -n '2,10p' "$0"
      exit 0
      ;;
    *)
      echo "check-qualification-registry: unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

command -v python3 >/dev/null 2>&1 || {
  echo "check-qualification-registry: python3 is required" >&2
  exit 2
}

[ -r "$REGISTRY" ] || {
  echo "check-qualification-registry: FAIL: registry not readable: $REGISTRY" >&2
  exit 1
}

python3 - "$REGISTRY" "$REPO_ROOT" <<'PY'
import json
import os
import sys

registry_path, repo_root = sys.argv[1:3]
errors = []

def err(msg):
    errors.append(msg)

try:
    with open(registry_path, encoding="utf-8") as fh:
        doc = json.load(fh)
except Exception as exc:
    print(f"check-qualification-registry: FAIL: invalid JSON: {exc}", file=sys.stderr)
    sys.exit(1)

if doc.get("schemaVersion") != 1:
    err(f"{registry_path}: schemaVersion = {doc.get('schemaVersion')!r}, want 1")
if doc.get("kind") != "sandman-qualification-registry":
    err(f"{registry_path}: kind = {doc.get('kind')!r}, want 'sandman-qualification-registry'")

levels = doc.get("levels")
level_ids = [f"L{i}" for i in range(1, 7)]
if not isinstance(levels, list):
    err("levels must be a list")
    levels = []
seen_levels = []
for i, level in enumerate(levels):
    if not isinstance(level, dict):
        err(f"levels[{i}] must be an object")
        continue
    lid = level.get("id")
    seen_levels.append(lid)
    if lid not in level_ids:
        err(f"levels[{i}].id = {lid!r}, want one of {level_ids}")
    for field in ("name", "summary", "requiredEvidence"):
        if not level.get(field):
            err(f"levels[{i}] missing non-empty {field}")
    req = level.get("requiredEvidence")
    if not isinstance(req, list) or not req or not all(isinstance(x, str) and x.strip() for x in req):
        err(f"levels[{i}].requiredEvidence must be a non-empty string list")
if seen_levels != level_ids:
    err(f"levels must define exactly {level_ids} in order, got {seen_levels}")

features = doc.get("features")
if not isinstance(features, list) or not features:
    err("features must be a non-empty list")
    features = []

seen_ids = set()
counts = {}
for idx, feature in enumerate(features):
    if not isinstance(feature, dict):
        err(f"features[{idx}] must be an object")
        continue
    fid = feature.get("id")
    label = fid or f"features[{idx}]"
    if not isinstance(fid, str) or not fid.strip():
        err(f"{label}: missing id")
    elif fid in seen_ids:
        err(f"{label}: duplicate feature id")
    else:
        seen_ids.add(fid)
    for field in ("name", "area", "observedLevel", "summary"):
        if not isinstance(feature.get(field), str) or not feature.get(field).strip():
            err(f"{label}: missing non-empty {field}")
    observed = feature.get("observedLevel")
    if observed not in level_ids:
        err(f"{label}: observedLevel = {observed!r}, want one of {level_ids}")
        continue
    counts[observed] = counts.get(observed, 0) + 1
    gaps = feature.get("gaps")
    if not isinstance(gaps, list) or not gaps or not all(isinstance(g, str) and g.strip() for g in gaps):
        err(f"{label}: gaps must be a non-empty string list")
    evidence = feature.get("evidence")
    if not isinstance(evidence, dict):
        err(f"{label}: evidence must be an object")
        continue
    allowed = set(level_ids[: level_ids.index(observed) + 1])
    for lvl, items in evidence.items():
        if lvl not in level_ids:
            err(f"{label}: unknown evidence level {lvl!r}")
            continue
        if lvl not in allowed:
            err(f"{label}: evidence for {lvl} exceeds observedLevel {observed}")
        if not isinstance(items, list) or not items:
            err(f"{label}: evidence[{lvl}] must be a non-empty list")
            continue
        for j, ev in enumerate(items):
            where = f"{label}: evidence[{lvl}][{j}]"
            if not isinstance(ev, dict):
                err(f"{where}: must be an object")
                continue
            kind = ev.get("kind")
            if not isinstance(kind, str) or not kind:
                err(f"{where}: missing kind")
            path = ev.get("path")
            if not isinstance(path, str) or not path:
                err(f"{where}: missing path")
                continue
            full = os.path.join(repo_root, path)
            if not os.path.exists(full):
                err(f"{where}: cited path does not exist: {path}")
                continue
            name = ev.get("name")
            if kind in ("test", "benchmark", "script") and name:
                if os.path.isdir(full):
                    err(f"{where}: named evidence points to directory {path}")
                else:
                    try:
                        text = open(full, encoding="utf-8", errors="ignore").read()
                    except OSError as exc:
                        err(f"{where}: cannot read {path}: {exc}")
                        continue
                    if name not in text:
                        err(f"{where}: name {name!r} not found in {path}")
    for lvl in level_ids[: level_ids.index(observed) + 1]:
        if not evidence.get(lvl):
            err(f"{label}: observedLevel {observed} requires evidence for {lvl}")

if errors:
    for e in errors:
        print(f"check-qualification-registry: FAIL: {e}", file=sys.stderr)
    sys.exit(1)

summary = ", ".join(f"{k}={counts.get(k, 0)}" for k in level_ids)
print(f"check-qualification-registry: OK: {len(features)} features ({summary}) using {registry_path}")
PY
