#!/usr/bin/env bash
# Emit a Markdown "Feature qualification changes" section for release notes by
# comparing the current qualification registry with a previous snapshot.
#
# Usage:
#   scripts/qualification-release-notes.sh [--previous-ref REF]
#   scripts/qualification-release-notes.sh --current FILE --previous FILE
#
# With no --current/--previous files, the current registry is
# docs/qualification-registry.json and the previous snapshot is read from
# REF:docs/qualification-registry.json (default: previous git tag). The current
# registry must pass scripts/check-qualification-registry.sh; a missing
# previous snapshot is reported explicitly instead of inferred. Output is
# deterministic Markdown suitable for appending to release notes.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

usage() {
  cat >&2 <<'EOF'
usage: scripts/qualification-release-notes.sh [--previous-ref REF]
       scripts/qualification-release-notes.sh --current FILE --previous FILE

  --previous-ref REF   git ref/tag of previous registry (default: previous tag)
  --current FILE       current registry JSON (default: docs/qualification-registry.json)
  --previous FILE      previous registry JSON snapshot
  -h, --help           show this help
EOF
}

current="docs/qualification-registry.json"
previous=""
prev_ref=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --current)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      current=$2; shift 2 ;;
    --current=*)
      current=${1#--current=}; shift ;;
    --previous)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      previous=$2; shift 2 ;;
    --previous=*)
      previous=${1#--previous=}; shift ;;
    --previous-ref)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      prev_ref=$2; shift 2 ;;
    --previous-ref=*)
      prev_ref=${1#--previous-ref=}; shift ;;
    -h|--help)
      usage; exit 0 ;;
    *)
      echo "qualification-release-notes: unknown argument: $1" >&2
      usage; exit 2 ;;
  esac
done

command -v python3 >/dev/null 2>&1 || {
  echo "qualification-release-notes: python3 is required" >&2
  exit 2
}
[ -r "$current" ] || {
  echo "qualification-release-notes: FAIL: current registry not readable: $current" >&2
  exit 1
}
if [ -n "$previous" ] && [ ! -r "$previous" ]; then
  echo "qualification-release-notes: FAIL: previous registry not readable: $previous" >&2
  exit 1
fi

# Current registry must be valid and its evidence must not overclaim.
./scripts/check-qualification-registry.sh --registry "$current" >/dev/null || {
  echo "qualification-release-notes: FAIL: current qualification registry failed validation" >&2
  exit 1
}

if [ -z "$previous" ]; then
  if [ -z "$prev_ref" ]; then
    prev_ref=$(git tag --merged HEAD^ --sort=-creatordate 2>/dev/null | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -n1 || true)
  fi
  if [ -n "$prev_ref" ] && git cat-file -e "${prev_ref}:docs/qualification-registry.json" 2>/dev/null; then
    tmp_prev=$(mktemp)
    trap 'rm -f "$tmp_prev"' EXIT
    git show "${prev_ref}:docs/qualification-registry.json" > "$tmp_prev"
    previous="$tmp_prev"
  fi
fi

echo "## Feature qualification changes"
echo
if [ -n "$previous" ]; then
  if [ -n "$prev_ref" ]; then
    echo "Compared with \`$prev_ref\`."
  else
    echo "Compared with the previous qualification registry."
  fi
else
  if [ -n "$prev_ref" ]; then
    echo "No qualification registry snapshot exists at \`$prev_ref\`; reporting the current declared snapshot."
  else
    echo "No previous qualification registry snapshot available; reporting the current declared snapshot."
  fi
fi
echo

python3 - "$current" "$previous" <<'PY'
import json
import sys

current_path, previous_path = sys.argv[1:3]

def load(path):
    with open(path, encoding="utf-8") as fh:
        doc = json.load(fh)
    if doc.get("schemaVersion") != 1 or doc.get("kind") != "sandman-qualification-registry":
        raise SystemExit(f"qualification-release-notes: FAIL: unsupported registry kind/schema in {path}")
    features = {}
    for f in doc.get("features", []):
        fid = f.get("id")
        if not isinstance(fid, str) or not fid:
            raise SystemExit(f"qualification-release-notes: FAIL: registry feature missing id in {path}")
        lvl = f.get("observedLevel")
        if lvl not in {f"L{i}" for i in range(1, 7)}:
            raise SystemExit(f"qualification-release-notes: FAIL: feature {fid} has invalid observedLevel {lvl!r}")
        features[fid] = {
            "name": f.get("name", fid),
            "area": f.get("area", ""),
            "level": lvl,
            "evidence": sum(len(v) for v in (f.get("evidence") or {}).values() if isinstance(v, list)),
        }
    return features

cur = load(current_path)
prev = load(previous_path) if previous_path else {}

def level_counts(features):
    counts = {f"L{i}": 0 for i in range(1, 7)}
    for f in features.values():
        counts[f["level"]] += 1
    return counts

counts = level_counts(cur)
print("Current declared levels: " + ", ".join(f"{k}={counts[k]}" for k in sorted(counts)) + ".")
print()

if not previous_path:
    print("| Feature | Area | Declared level | Evidence records |")
    print("| --- | --- | --- | ---: |")
    for fid in sorted(cur):
        f = cur[fid]
        print(f"| `{fid}` | {f['area']} | {f['level']} | {f['evidence']} |")
else:
    changed = []
    for fid in sorted(set(prev) | set(cur)):
        p = prev.get(fid)
        c = cur.get(fid)
        plvl = p["level"] if p else None
        clvl = c["level"] if c else None
        if plvl == clvl:
            continue
        if p is None:
            change = "added"
        elif c is None:
            change = "removed"
        elif int(clvl[1:]) > int(plvl[1:]):
            change = "raised"
        else:
            change = "lowered"
        name = (c or p)["name"]
        area = (c or p)["area"]
        changed.append((fid, name, area, plvl or "-", clvl or "-", change))
    if not changed:
        print("No declared qualification level changes.")
    else:
        print("| Feature | Area | Previous | Current | Change |")
        print("| --- | --- | --- | --- | --- |")
        for fid, _name, area, plvl, clvl, change in changed:
            print(f"| `{fid}` | {area} | {plvl} | {clvl} | {change} |")
PY
