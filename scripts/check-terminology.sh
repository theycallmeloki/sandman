#!/usr/bin/env bash
# Deterministic terminology guard for current user-facing docs and product
# strings/CLI descriptions. Implements the rule in
# docs/naming-and-archive-policy.md: active product surfaces name behavior,
# contracts, and external versions rather than development history (audit-round
# ordinals, milestone/gate codes, bead IDs, or finding/phase/batch labels).
#
# What it scans:
#   - tracked Markdown documents (all *.md files, including docs/, root
#     README/CONTRIBUTING, and operator/example READMEs), except narrow
#     path/term-class allowlist entries;
#   - non-test Go product code lines with comments stripped, so user-facing
#     strings and CLI descriptions are checked without flagging pending
#     development comments.
#
# Historical/archive records, generated documents, policy definitions, ADR
# design records, and current regression maps have explicit, per-path and
# per-term-class allowlist entries in scripts/terminology-allowlist.txt with
# rationale, owner, and removal condition. Product semantics that merely share
# words (mutation/promotion/security/federation audit, Backblaze B2, P1/P2
# tiers, PGM/PPM formats, data batches, job phases, schema/protocol versions)
# are not matched by the narrow patterns.
#
# Usage:
#   scripts/check-terminology.sh [--root DIR] [--allowlist FILE]
#   scripts/check-terminology.sh --help

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if ! command -v python3 >/dev/null 2>&1; then
  echo "terminology: python3 is required" >&2
  exit 2
fi

exec python3 - "$REPO_ROOT" "$@" <<'PY'
import fnmatch
import os
import re
import subprocess
import sys

DEFAULT_ROOT = sys.argv[1]
ARGS = sys.argv[2:]

USAGE = """Usage: scripts/check-terminology.sh [--root DIR] [--allowlist FILE]

Checks current user-facing docs and non-test Go product code for
development-history terminology forbidden by docs/naming-and-archive-policy.md.
Allowlist rows are path/term-class exceptions with rationale, owner, and
removal condition (scripts/terminology-allowlist.txt).
"""


def fail_usage(message):
    print(f"terminology: {message} (try --help)", file=sys.stderr)
    raise SystemExit(2)


def parse_args():
    root = DEFAULT_ROOT
    allowlist = os.path.join(DEFAULT_ROOT, "scripts", "terminology-allowlist.txt")
    i = 0
    while i < len(ARGS):
        arg = ARGS[i]
        if arg in ("-h", "--help"):
            print(USAGE, end="")
            raise SystemExit(0)
        if arg in ("--root", "--allowlist"):
            if i + 1 >= len(ARGS):
                fail_usage(f"{arg} requires a path")
            value = ARGS[i + 1]
            i += 2
            if arg == "--root":
                root = value
            else:
                allowlist = value
            continue
        if arg.startswith("--root="):
            root = arg.split("=", 1)[1]
            i += 1
            continue
        if arg.startswith("--allowlist="):
            allowlist = arg.split("=", 1)[1]
            i += 1
            continue
        fail_usage(f"unknown argument: {arg}")
    return os.path.abspath(root), os.path.abspath(allowlist)


CLASSES = (
    "audit-round",
    "milestone-code",
    "bead-id",
    "finding-label",
    "process-label",
)

BEAD_WORDS = (
    "1bl|1ev|1fh|1hh|29x|2s6|4aq6|4c0g|4nk|5hz|5qs|5r1|5uu|6au|6do|71e|"
    "77t|828|837|846|8lv|8o5|8t7|9j9|aiq|ajr|b2l|bhn|bi2|ce1|cfy|d7i|d8ff|"
    "ebj|e1z|fsl|g9o|gtz|hb7y|hca|hzvq|ihj|j1r|jdrp|jyr|khh|l9m|m8l|otq|"
    "p7y|sb054|tkoj|ubui|v3d|v99|w53|wcb|we0f|wyl|xfa2|xix|xnrx|z0f|q9y|"
    "jtla|izo"
)

PATTERNS = {
    "audit-round": [
        re.compile(r"(?i:\b(?:first|second|third|fourth|fifth|sixth)[-_ ]audit\b)"),
        re.compile(r"\bTest(?:Third|Fourth|Fifth)Audit[A-Za-z0-9_]*"),
        re.compile(r"\bBenchmark(?:Third|Fourth|Fifth)Audit[A-Za-z0-9_]*"),
        re.compile(r"\b(?:third|fourth|fifth)_audit_[A-Za-z0-9_]+"),
    ],
    "milestone-code": [
        re.compile(r"(?<![A-Za-z0-9])M(?:1[0-4]|[1-9])(?![A-Za-z0-9])"),
        re.compile(r"(?<![A-Za-z0-9])m(?:10|11|13|14)(?![A-Za-z0-9])"),
    ],
    "bead-id": [
        re.compile(r"(?<![A-Za-z0-9])sandman-(?:" + BEAD_WORDS + r")(?:\.[0-9]+)*(?![A-Za-z0-9_])"),
        re.compile(r"\b(?:Bead|Beads)\s*:"),
    ],
    "finding-label": [
        re.compile(r"\b(?:A|B|C)(?:1[0-2]|[1-9])\s*[-–—]\s*(?:A|B|C)?(?:1[0-2]|[1-9])\b"),
        re.compile(r"\b(?:finding|findings|finding-resolution)\b[^\n]{0,40}\b(?:A|B|C)(?:1[0-2]|[1-9])\b"),
        re.compile(r"\b(?:audit|fixtures?)\s+(?:A|B|C)(?:1[0-2]|[1-9])\b"),
        re.compile(r"\((?:A|B|C)(?:1[0-2]|[1-9])\)"),
        re.compile(r"\b[a-zA-Z0-9]+(?:_[a-zA-Z0-9]+)*_[abc]\d+(?:_[abc]\d+)*_test\.go\b"),
        re.compile(r"#[^\s)\]]*(?<![A-Za-z0-9])[abc](?:1[0-2]|[1-9])(?![A-Za-z0-9])"),
    ],
    "process-label": [
        re.compile(r"\bBatch B\b"),
        re.compile(r"\bbatchb_test\.go\b"),
        re.compile(r"(?<!sandman-)[Qq]9y"),
        re.compile(r"\bD3\b"),
        re.compile(r"\b[A-Za-z0-9_]+_p[12](?:_test)?\.go\b"),
        re.compile(r"\bP[12]\s+(?:phase|prompt|batch|milestone)\b"),
        re.compile(r"\b(?:phase|stage)\s+P[12]\b"),
    ],
}


MATCHERS = {
    cls: re.compile("|".join("(?:" + pattern.pattern + ")" for pattern in patterns))
    for cls, patterns in PATTERNS.items()
}


def load_allowlist(path):
    if not os.path.isfile(path):
        fail_usage(f"allowlist does not exist: {path}")
    rules = []
    with open(path, encoding="utf-8") as handle:
        for lineno, raw in enumerate(handle, 1):
            line = raw.rstrip("\n")
            if not line.strip() or line.lstrip().startswith("#"):
                continue
            fields = line.split("\t")
            if len(fields) != 5:
                fail_usage(f"{path}:{lineno}: expected 5 tab-separated fields, got {len(fields)}")
            class_field, glob, rationale, owner, removal = [f.strip() for f in fields]
            if class_field == "*":
                classes = {"*"}
            else:
                classes = {c.strip() for c in class_field.split(",") if c.strip()}
                bad = sorted(classes - set(CLASSES))
                if bad:
                    fail_usage(f"{path}:{lineno}: unknown term class(es): {', '.join(bad)}")
                if not classes:
                    fail_usage(f"{path}:{lineno}: empty class list")
            if not glob or not rationale or not owner or not removal:
                fail_usage(f"{path}:{lineno}: empty allowlist field")
            rules.append({"classes": classes, "glob": glob})
    return rules


def discover_files(root):
    paths = []
    try:
        out = subprocess.run(
            ["git", "-C", root, "rev-parse", "--show-toplevel"],
            check=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            text=True,
        ).stdout.strip()
        if os.path.realpath(out) == os.path.realpath(root):
            raw = subprocess.run(
                ["git", "-C", root, "ls-files", "-z"],
                check=True,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
            ).stdout
            paths = [p.decode("utf-8", "surrogateescape") for p in raw.split(b"\0") if p]
    except (OSError, subprocess.CalledProcessError):
        paths = []
    if not paths:
        for dirpath, dirnames, filenames in os.walk(root):
            dirnames[:] = sorted(d for d in dirnames if d not in (".git", "node_modules"))
            for name in filenames:
                full = os.path.join(dirpath, name)
                paths.append(os.path.relpath(full, root).replace(os.sep, "/"))
    return sorted(set(paths))


def strip_go_line(line, state):
    """Remove Go line/block comments while preserving string literals."""
    out = []
    i = 0
    n = len(line)
    while i < n:
        if state["block"]:
            if line.startswith("*/", i):
                state["block"] = False
                i += 2
            else:
                i += 1
            continue
        if state["raw"]:
            c = line[i]
            out.append(c)
            if c == "`":
                state["raw"] = False
            i += 1
            continue
        c = line[i]
        if c == "/" and i + 1 < n and line[i + 1] == "*":
            state["block"] = True
            i += 2
            continue
        if c == "/" and i + 1 < n and line[i + 1] == "/":
            break
        if c == "`":
            state["raw"] = True
            out.append(c)
            i += 1
            continue
        if c in ('"', "'"):
            quote = c
            out.append(c)
            i += 1
            while i < n:
                ch = line[i]
                out.append(ch)
                i += 1
                if ch == "\\" and i < n:
                    out.append(line[i])
                    i += 1
                elif ch == quote:
                    break
            continue
        out.append(c)
        i += 1
    return "".join(out)


def active_classes_for(path, rules):
    allowed = set()
    for rule in rules:
        if not fnmatch.fnmatchcase(path, rule["glob"]):
            continue
        if "*" in rule["classes"]:
            return []
        allowed.update(rule["classes"])
    return [cls for cls in CLASSES if cls not in allowed]


def main():
    root, allowlist_path = parse_args()
    if not os.path.isdir(root):
        fail_usage(f"root is not a directory: {root}")
    rules = load_allowlist(allowlist_path)
    files = discover_files(root)
    # A tracked file deleted in the working tree (for example a retired source
    # file whose declarations moved) is no longer an active product surface.
    files = [rel for rel in files if os.path.isfile(os.path.join(root, rel))]

    doc_files = []
    go_files = []
    for rel in files:
        if rel.endswith(".md"):
            doc_files.append(rel)
        elif rel.endswith(".go") and not rel.endswith("_test.go"):
            go_files.append(rel)

    violations = []
    for rel in doc_files:
        active = active_classes_for(rel, rules)
        if not active:
            continue
        full = os.path.join(root, rel)
        try:
            with open(full, encoding="utf-8", errors="replace") as handle:
                for lineno, line in enumerate(handle, 1):
                    for cls in active:
                        match = MATCHERS[cls].search(line)
                        if match:
                            violations.append((rel, lineno, cls, match.group(0), line.strip()))
        except OSError as exc:
            print(f"terminology: cannot read {rel}: {exc}", file=sys.stderr)
            return 2

    for rel in go_files:
        active = active_classes_for(rel, rules)
        if not active:
            continue
        full = os.path.join(root, rel)
        state = {"block": False, "raw": False}
        try:
            with open(full, encoding="utf-8", errors="replace") as handle:
                for lineno, raw_line in enumerate(handle, 1):
                    code = strip_go_line(raw_line.rstrip("\n"), state)
                    if not code.strip():
                        continue
                    for cls in active:
                        match = MATCHERS[cls].search(code)
                        if match:
                            violations.append((rel, lineno, cls, match.group(0), code.strip()))
        except OSError as exc:
            print(f"terminology: cannot read {rel}: {exc}", file=sys.stderr)
            return 2

    violations.sort(key=lambda v: (v[0], v[1], CLASSES.index(v[2]), v[3]))
    if violations:
        for rel, lineno, cls, matched, text in violations:
            if len(text) > 160:
                text = text[:157] + "..."
            print(
                f"terminology: FAIL: {rel}:{lineno}: [{cls}] matched '{matched}': {text}",
                file=sys.stderr,
            )
        print(
            f"terminology: FAILED: {len(violations)} active-surface violation(s); "
            "rename to behavior/contract/version wording or add a narrow, documented "
            "allowlist entry with rationale, owner, and removal condition",
            file=sys.stderr,
        )
        return 1

    print(
        f"terminology: OK: scanned {len(doc_files)} Markdown docs and "
        f"{len(go_files)} non-test Go product files with {len(rules)} allowlist rule(s)"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
PY
