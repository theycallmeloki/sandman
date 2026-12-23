#!/usr/bin/env bash
# Generate or verify the full documentation catalogue from the current docs
# tree (title and status metadata of every active page, plus checked-in
# machine-readable contracts and reference examples). --check fails when the
# committed catalogue is missing or stale.
#
# Usage:
#   scripts/documentation-catalogue.sh [--check|--write] [--output FILE]
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

MODE="check"
OUTPUT="docs/reference/documentation-catalogue.md"

usage() {
  cat <<'USAGE'
Usage: scripts/documentation-catalogue.sh [--check|--write] [--output FILE]

Modes:
  --check         regenerate in memory and fail if the committed catalogue is
                  missing or stale (default)
  --write         write the regenerated catalogue

Options:
  --output FILE   catalogue path (default: docs/reference/documentation-catalogue.md)
  -h, --help      show this help

The generator reads Markdown titles and Status metadata from docs/ and the
checked-in example READMEs. It never includes frozen archive records; the
engineering archive index is linked only as historical evidence.
USAGE
}

die() {
  echo "documentation-catalogue: FAIL: $*" >&2
  exit 1
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --check)
      MODE="check"
      shift
      ;;
    --write)
      MODE="write"
      shift
      ;;
    --output)
      [ "$#" -ge 2 ] || die "--output requires a path"
      OUTPUT="$2"
      shift 2
      ;;
    --output=*)
      OUTPUT="${1#--output=}"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      die "unknown argument: $1"
      ;;
  esac
done

command -v python3 >/dev/null 2>&1 || die "python3 is required"

python3 - "$MODE" "$OUTPUT" "$REPO_ROOT" <<'PY'
import os
import re
import sys

mode, output_path, repo_root = sys.argv[1:4]
CATALOGUE_REL = "docs/reference/documentation-catalogue.md"

SECTIONS = [
    ("Getting started", "getting-started", "docs/getting-started", "First-run installation, quickstarts, and local workflow paths."),
    ("Concepts", "concepts", "docs/concepts", "Product positioning, workspace model, and threat model."),
    ("Guides", "guides", "docs/guides", "Task-oriented user and operator workflows."),
    ("Reference", "reference", "docs/reference", "Commands, schemas, JSON contracts, and compatibility contracts."),
    ("Operations", "operations", "docs/operations", "Operator procedures, runbooks, retention, backup, and recovery."),
    ("Architecture", "architecture", "docs/architecture", "System structure, lifecycle, invariants, and boundary records."),
    ("Connectors", "connectors", "docs/connectors", "Source-connector operator guides and shared contracts."),
    ("Examples", "examples", "docs/examples", "Reference-example specifications and runnable example projects."),
    ("Architecture decision records", "architecture-decision-records", "docs/adr", "Numbered design decisions and their status."),
    ("Contributing", "contributing", "docs/contributing", "Contributor procedures, policies, harnesses, and evidence maps."),
]

CANONICAL = ("Stable", "Preview", "Experimental", "Design", "Historical", "Generated")
ADR_STATUS = re.compile(r"^\s*[-*]\s+Status:\s*(.+?)\s*$")
STATUS_RE = re.compile(r"^Status:\s+(.+?)\s*$")


def read_lines(path):
    with open(path, encoding="utf-8") as handle:
        return handle.read().splitlines()


def parse_metadata(rel):
    lines = read_lines(os.path.join(repo_root, rel))
    title = None
    title_index = None
    for index, line in enumerate(lines):
        if line.startswith("# "):
            title = line[2:].strip()
            title_index = index
            break
    if not title:
        base = os.path.splitext(os.path.basename(rel))[0]
        title = base.replace("-", " ").capitalize()

    status = None
    search_start = (title_index + 1) if title_index is not None else 0
    for index in range(search_start, len(lines)):
        line = lines[index]
        match = ADR_STATUS.match(line)
        if match:
            status = match.group(1).strip()
            break
        match = STATUS_RE.match(line)
        if match:
            parts = [match.group(1).strip()]
            for continuation in lines[index + 1:]:
                if not continuation.strip() or continuation.startswith(("#", "-", "*", "|", "Status:")):
                    break
                parts.append(continuation.strip())
            status = " ".join(parts).strip()
            break
    label = None
    if status:
        label = status.split()[0]
        if label.endswith(":") or label.endswith(","):
            label = label[:-1]
    elif any(
        "generated from" in line.lower() and "do not edit" in line.lower()
        for line in lines[search_start:search_start + 12]
    ):
        # Legacy generated pages state provenance in a banner instead of an
        # inline Status line; surface them as Generated without editing them.
        label = "Generated"
    return title, label


def doc_link(rel):
    return os.path.relpath(rel, os.path.dirname(CATALOGUE_REL)).replace(os.sep, "/")


def entry(rel, indent=""):
    title, label = parse_metadata(rel)
    suffix = f" — {label}" if label else ""
    return f"{indent}- [{title}]({doc_link(rel)}){suffix}"


def sorted_docs(directory):
    full = os.path.join(repo_root, directory)
    if not os.path.isdir(full):
        return []
    names = sorted(
        name for name in os.listdir(full)
        if name.endswith(".md") and os.path.isfile(os.path.join(full, name))
    )
    rels = [f"{directory}/{name}" for name in names]
    readme = f"{directory}/README.md"
    if readme in rels:
        rels.remove(readme)
        rels.insert(0, readme)
    return rels


lines = []
lines.append("# Documentation catalogue")
lines.append("")
lines.append(f"Status: Generated — derived from the docs tree by `scripts/documentation-catalogue.sh`; do not edit by hand.")
lines.append("")
lines.append("This is the complete index of active Sandman documentation, generated from")
lines.append("page titles and `Status:` metadata. Start with the curated [docs home](../README.md),")
lines.append("the root [README](../../README.md), [CONTRIBUTING.md](../../CONTRIBUTING.md), or")
lines.append("[SECURITY.md](../../SECURITY.md). Frozen point-in-time records are not listed")
lines.append("here; see the [engineering archive](../audits/archive/README.md) only as")
lines.append("historical evidence.")
lines.append("")
lines.append("## Contents")
lines.append("")
for heading, anchor, _, _ in SECTIONS:
    lines.append(f"- [{heading}](#{anchor})")
lines.append("- [Documentation policies and conventions](#documentation-policies-and-conventions)")
lines.append("- [Machine-readable contracts](#machine-readable-contracts)")
lines.append("- [Historical records](#historical-records)")
lines.append("- [Regenerating this catalogue](#regenerating-this-catalogue)")
lines.append("")

for heading, anchor, directory, blurb in SECTIONS:
    lines.append(f"## {heading}")
    lines.append("")
    lines.append(blurb)
    lines.append("")
    rels = sorted_docs(directory)
    rels = [rel for rel in rels if rel != CATALOGUE_REL]
    if directory == "docs/examples":
        for extra in sorted(
            os.path.join("examples", name, "README.md")
            for name in os.listdir(os.path.join(repo_root, "examples"))
            if os.path.isfile(os.path.join(repo_root, "examples", name, "README.md"))
        ):
            rels.append(extra)
    if not rels:
        lines.append("_No pages in this category._")
    else:
        for rel in rels:
            lines.append(entry(rel))
    lines.append("")

lines.append("## Documentation policies and conventions")
lines.append("")
lines.append("Conventions that apply across the documentation set:")
lines.append("")
top_level = sorted(
    name for name in os.listdir(os.path.join(repo_root, "docs"))
    if name.endswith(".md") and name != "README.md"
    and os.path.isfile(os.path.join(repo_root, "docs", name))
)
for name in top_level:
    lines.append(entry(f"docs/{name}"))
lines.append("")

lines.append("## Machine-readable contracts")
lines.append("")
lines.append("Schemas and generated registries that documentation links to:")
lines.append("")
json_files = sorted(
    name for name in os.listdir(os.path.join(repo_root, "docs"))
    if name.endswith(".json") and os.path.isfile(os.path.join(repo_root, "docs", name))
)
for name in json_files:
    lines.append(f"- [`{name}`]({doc_link('docs/' + name)})")
lines.append("")

lines.append("## Historical records")
lines.append("")
lines.append("Dated audit, verification, recheck, acceptance, planning, benchmark-investigation,")
lines.append("and manual-test records are frozen and non-authoritative in the")
lines.append("[engineering archive](../audits/archive/README.md). See the archive index for")
lines.append("original paths and provenance; current behavior is documented by the active pages")
lines.append("above and by [documentation-history-policy.md](../contributing/documentation-history-policy.md).")
lines.append("")

lines.append("## Regenerating this catalogue")
lines.append("")
lines.append("After adding, removing, renaming, or reclassifying a documentation page, refresh")
lines.append("this file from the tree:")
lines.append("")
lines.append("```sh")
lines.append("scripts/documentation-catalogue.sh --write")
lines.append("scripts/documentation-catalogue.sh --check")
lines.append("```")
lines.append("")
lines.append("The generator is deterministic and reads each page's H1 title and `Status:` line;")
lines.append("it does not rewrite page content or copy frozen archive records.")
lines.append("")

rendered = "\n".join(lines)
if not rendered.endswith("\n"):
    rendered += "\n"

target = os.path.join(repo_root, output_path)
if mode == "write":
    os.makedirs(os.path.dirname(target), exist_ok=True)
    with open(target, "w", encoding="utf-8", newline="\n") as handle:
        handle.write(rendered)
    print(f"documentation-catalogue: wrote {output_path}")
else:
    if not os.path.isfile(target):
        print(f"documentation-catalogue: FAIL: missing {output_path}; run scripts/documentation-catalogue.sh --write", file=sys.stderr)
        raise SystemExit(1)
    with open(target, encoding="utf-8") as handle:
        current = handle.read()
    if current != rendered:
        print(f"documentation-catalogue: FAIL: {output_path} is stale; run scripts/documentation-catalogue.sh --write", file=sys.stderr)
        raise SystemExit(1)
    print(f"documentation-catalogue: OK ({output_path} is current)")
PY
