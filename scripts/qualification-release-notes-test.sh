#!/usr/bin/env bash
# Offline tests for scripts/qualification-release-notes.sh.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
prev="$tmp/prev.json"
cur="$tmp/cur.json"
cp docs/qualification-registry.json "$prev"
cp docs/qualification-registry.json "$cur"

# Lower one existing L4 feature to L3 in the current snapshot: still valid and
# not an overclaim, and must appear as a lowered change in the notes.
python3 - "$cur" <<'PY'
import json, sys
path = sys.argv[1]
with open(path, encoding="utf-8") as fh:
    doc = json.load(fh)
changed = False
for f in doc["features"]:
    if f.get("observedLevel") == "L4":
        f["observedLevel"] = "L3"
        ev = f.get("evidence")
        if isinstance(ev, dict):
            ev.pop("L4", None)
        changed = True
        print(f["id"], file=sys.stderr)
        break
if not changed:
    raise SystemExit("no L4 feature found to modify")
with open(path, "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2)
    fh.write("\n")
PY
fid=$(python3 - "$prev" "$cur" <<'PY'
import json, sys
a = json.load(open(sys.argv[1]))
b = json.load(open(sys.argv[2]))
a_lv = {f["id"]: f["observedLevel"] for f in a["features"]}
for f in b["features"]:
    if a_lv.get(f["id"]) != f["observedLevel"]:
        print(f["id"])
        break
PY
)
out=$(scripts/qualification-release-notes.sh --previous "$prev" --current "$cur")
echo "$out" | grep -q '^## Feature qualification changes$'
echo "$out" | grep -q "| \`$fid\` |"
echo "$out" | grep -q 'L4 | L3 | lowered |'
echo "$out" | grep -q 'Current declared levels:'

# No change case.
same=$(scripts/qualification-release-notes.sh --previous "$prev" --current "$prev")
echo "$same" | grep -q 'No declared qualification level changes.'

# Initial snapshot case (missing previous ref/path).
initial=$(scripts/qualification-release-notes.sh --previous-ref 'refs/tags/does-not-exist' --current "$prev")
echo "$initial" | grep -q 'No qualification registry snapshot exists at'
echo "$initial" | grep -q '| Feature | Area | Declared level | Evidence records |'

# Invalid current registry must fail (missing/stale declaration gate).
printf '{"schemaVersion":1,"kind":"sandman-qualification-registry","levels":[],"features":[]}\n' > "$tmp/bad.json"
if scripts/qualification-release-notes.sh --previous "$prev" --current "$tmp/bad.json" >/dev/null 2>&1; then
  echo "qualification-release-notes-test: invalid current registry was accepted" >&2
  exit 1
fi

echo "qualification-release-notes-test: OK"
