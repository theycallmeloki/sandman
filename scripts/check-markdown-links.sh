#!/usr/bin/env bash
# Deterministic internal Markdown relative-link and heading-anchor checker.
#
# Scope (working tree):
#   - root README.md, CONTRIBUTING.md, SECURITY.md;
#   - all Markdown files under docs/, deploy/, and examples/.
#
# What it checks:
#   - relative file targets resolve to an existing path inside the repository;
#   - heading fragments (#fragment) resolve to a GitHub heading slug in the
#     target Markdown file, including GitHub's -1, -2, ... duplicate suffixes;
#   - Markdown images and HTML <img> tags have non-empty alt text and local
#     image targets resolve;
#   - external URLs, mailto: links, and fenced/inline code examples are ignored.
#
# Frozen prose under docs/audits/archive/ is exempt from anchor validation (see
# docs/documentation-conventions.md), but relative file targets in archive
# Markdown must still resolve so the archive index and evidence links work.
#
# Failures are reported as deterministic file:line diagnostics with the
# resolved target and a fix hint. See docs/contributing/link-checking.md.
#
# Usage:
#   scripts/check-markdown-links.sh [--root DIR]
#   scripts/check-markdown-links.sh --help

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if ! command -v python3 >/dev/null 2>&1; then
  echo "link-check: python3 is required" >&2
  exit 2
fi

exec python3 - "$REPO_ROOT" "$@" <<'PY'
import bisect
import difflib
import html
import os
import posixpath
import re
import sys
import unicodedata
import urllib.parse

DEFAULT_ROOT = sys.argv[1]
ARGS = sys.argv[2:]

USAGE = """Usage: scripts/check-markdown-links.sh [--root DIR]

Checks internal relative file links and GitHub heading anchors in README.md,
CONTRIBUTING.md, SECURITY.md, docs/**, deploy/**, and examples/**.

Frozen archive prose (docs/audits/archive/**) is checked for relative file
targets only; its heading fragments are exempt per docs/documentation-conventions.md.
"""

ROOT_FILES = ("README.md", "CONTRIBUTING.md", "SECURITY.md")
SCOPE_DIRS = ("docs", "deploy", "examples")
ARCHIVE_PREFIX = "docs/audits/archive/"

SCHEME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9+.-]*:")
FENCE_RE = re.compile(r"^\s*(`{3,}|~{3,})")
ATX_RE = re.compile(r"^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$")
SETEXT_RE = re.compile(r"^ {0,3}(=+|-+)[ \t]*$")


def fail_usage(message):
    print(f"link-check: {message} (try --help)", file=sys.stderr)
    raise SystemExit(2)


def parse_args():
    root = DEFAULT_ROOT
    i = 0
    while i < len(ARGS):
        arg = ARGS[i]
        if arg in ("-h", "--help"):
            print(USAGE, end="")
            raise SystemExit(0)
        if arg == "--root":
            if i + 1 >= len(ARGS):
                fail_usage("--root requires a path")
            root = ARGS[i + 1]
            i += 2
            continue
        if arg.startswith("--root="):
            root = arg.split("=", 1)[1]
            i += 1
            continue
        fail_usage(f"unknown argument: {arg}")
    root = os.path.abspath(root)
    if not os.path.isdir(root):
        fail_usage(f"root is not a directory: {root}")
    return root


def discover_markdown_files(root):
    """Return sorted repo-relative paths in the documented checker scope."""
    paths = []
    for name in ROOT_FILES:
        if os.path.isfile(os.path.join(root, name)):
            paths.append(name)
    for scope_dir in SCOPE_DIRS:
        full_dir = os.path.join(root, scope_dir)
        if not os.path.isdir(full_dir):
            continue
        for dirpath, dirnames, filenames in os.walk(full_dir):
            dirnames[:] = sorted(d for d in dirnames if d not in (".git", "node_modules"))
            for filename in sorted(filenames):
                if not filename.endswith(".md"):
                    continue
                full = os.path.join(dirpath, filename)
                rel = os.path.relpath(full, root).replace(os.sep, "/")
                paths.append(rel)
    return sorted(set(paths))


def split_lines(text):
    return text.splitlines()


def fence_flags(lines):
    """Mark lines that are fenced code (including fence delimiters)."""
    flags = [False] * len(lines)
    fence = None
    for i, raw in enumerate(lines):
        line = raw.rstrip("\r")
        if fence is not None:
            flags[i] = True
            m = FENCE_RE.match(line)
            if m:
                marker = m.group(1)
                if marker[0] == fence[0] and len(marker) >= fence[1]:
                    # Closing fence must be only the fence marker and whitespace.
                    if re.match(r"^\s*" + re.escape(marker[0]) + r"{" + str(len(marker)) + r",}\s*$", line):
                        fence = None
            continue
        m = FENCE_RE.match(line)
        if m:
            marker = m.group(1)
            fence = (marker[0], len(marker))
            flags[i] = True
    return flags


def mask_inline_code(text):
    """Replace inline code spans with spaces, preserving newlines/offsets."""
    chars = list(text)
    n = len(text)
    i = 0
    while i < n:
        if text[i] != "`":
            i += 1
            continue
        j = i
        while j < n and text[j] == "`":
            j += 1
        run = j - i
        k = j
        end = -1
        while k < n:
            if text[k] != "`":
                k += 1
                continue
            m = k
            while m < n and text[m] == "`":
                m += 1
            if m - k == run:
                end = m
                break
            k = m
        if end == -1:
            i = j
            continue
        for p in range(i, end):
            if chars[p] != "\n":
                chars[p] = " "
        i = end
    return "".join(chars)


def mask_html_comments(text):
    def repl(match):
        return "".join(ch if ch == "\n" else " " for ch in match.group(0))

    return re.sub(r"<!--.*?-->", repl, text, flags=re.S)


def build_link_text(lines, fenced):
    kept = []
    for line, is_fenced in zip(lines, fenced):
        kept.append("" if is_fenced else line)
    text = "\n".join(kept)
    text = mask_inline_code(text)
    return mask_html_comments(text)


def line_starts(text):
    starts = [0]
    for idx, ch in enumerate(text):
        if ch == "\n":
            starts.append(idx + 1)
    return starts


def line_number(starts, offset):
    return bisect.bisect_right(starts, offset)


def escaped(text, pos):
    backslashes = 0
    k = pos - 1
    while k >= 0 and text[k] == "\\":
        backslashes += 1
        k -= 1
    return backslashes % 2 == 1


def extract_inline_links(text):
    """Yield (line_number, destination) for inline Markdown links/images."""
    starts = line_starts(text)
    n = len(text)
    i = 0
    while True:
        close_idx = text.find("](", i)
        if close_idx == -1:
            break
        if escaped(text, close_idx):
            i = close_idx + 1
            continue
        # Find the matching opening bracket for the link/image text.
        depth = 0
        k = close_idx - 1
        start = -1
        while k >= 0:
            ch = text[k]
            if not escaped(text, k):
                if ch == "]":
                    depth += 1
                elif ch == "[":
                    if depth == 0:
                        start = k
                        break
                    depth -= 1
            k -= 1
        if start == -1:
            i = close_idx + 1
            continue

        pos = close_idx + 2
        while pos < n and text[pos] in " \t\r\n":
            pos += 1
        if pos >= n or text[pos] == ")":
            i = close_idx + 1
            continue

        if text[pos] == "<":
            end = pos + 1
            while end < n and text[end] != ">":
                if text[end] == "\\" and end + 1 < n:
                    end += 2
                    continue
                if text[end] == "\n":
                    break
                end += 1
            if end >= n or text[end] != ">":
                i = close_idx + 1
                continue
            dest = text[pos + 1:end]
            after = end + 1
        else:
            depth = 0
            end = pos
            while end < n:
                ch = text[end]
                if ch == "\\" and end + 1 < n:
                    end += 2
                    continue
                if ch == "(":
                    depth += 1
                elif ch == ")":
                    if depth == 0:
                        break
                    depth -= 1
                elif ch in " \t\r\n" and depth == 0:
                    break
                end += 1
            dest = text[pos:end].strip()
            after = end

        p = after
        while p < n and text[p] in " \t\r\n":
            p += 1
        if p < n and text[p] in ("\"", "'"):
            quote = text[p]
            p += 1
            while p < n:
                if text[p] == "\\" and p + 1 < n:
                    p += 2
                    continue
                if text[p] == quote:
                    p += 1
                    break
                p += 1
            while p < n and text[p] in " \t\r\n":
                p += 1
        elif p < n and text[p] == "(" and after != pos:
            # Optional parenthesized title after the destination.
            depth = 0
            while p < n:
                if text[p] == "(":
                    depth += 1
                elif text[p] == ")":
                    depth -= 1
                    if depth == 0:
                        p += 1
                        break
                p += 1
            while p < n and text[p] in " \t\r\n":
                p += 1

        if p < n and text[p] == ")":
            is_image = start > 0 and text[start - 1] == "!" and not escaped(text, start - 1)
            alt = text[start + 1:close_idx]
            yield line_number(starts, start), dest, is_image, alt
            i = p + 1
        else:
            i = close_idx + 1


def heading_plain_text(raw):
    """Approximate the rendered text GitHub slugifies for a heading."""
    spans = []

    def keep(span):
        spans.append(span.group(2))
        return f"\x00{len(spans) - 1}\x00"

    text = re.sub(r"(`+)(.*?)\1", keep, raw, flags=re.S)
    # Reduce images and inline links to their visible text.
    text = re.sub(r"!\[([^\]]*)\]\([^)]*\)", r"\1", text)
    text = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", text)
    # Remove HTML tags (protected code spans keep angle-bracket literals).
    text = re.sub(r"<[^>]+>", "", text)
    # Remove Markdown escape backslashes.
    text = re.sub(r"\\([\\`*_{}\[\]()#+\-.!&])", r"\1", text)
    # Remove emphasis markers that do not carry slug characters.
    text = re.sub(r"\*\*(.+?)\*\*", r"\1", text)
    text = re.sub(r"(?<!\w)__(.+?)__(?!\w)", r"\1", text)
    text = re.sub(r"\*(.+?)\*", r"\1", text)
    text = re.sub(r"(?<!\w)_(.+?)_(?!\w)", r"\1", text)
    text = re.sub(r"(\x00\d+\x00)", lambda m: spans[int(m.group(0)[1:-1])], text)
    text = html.unescape(text)
    return text.strip()


def github_slugify(text):
    text = heading_plain_text(text).lower()
    cleaned = []
    for ch in text:
        if ch in (" ", "-", "_"):
            cleaned.append(ch)
            continue
        category = unicodedata.category(ch)
        if category[0] in ("L", "N", "M"):
            cleaned.append(ch)
    return "".join(cleaned).replace(" ", "-")


def extract_headings(lines, fenced):
    slugs = set()
    occurrences = {}
    i = 0
    while i < len(lines):
        if fenced[i]:
            i += 1
            continue
        line = lines[i].rstrip("\r")
        match = ATX_RE.match(line)
        heading = None
        if match:
            heading = (match.group(2) or "").strip()
            heading = re.sub(r"[ \t]+#+[ \t]*$", "", heading).strip()
            i += 1
        elif (
            i + 1 < len(lines)
            and not fenced[i + 1]
            and line.strip()
            and not re.match(r"^ {0,3}(?:[-*+]|\d+[.)])\s", line)
            and not line.startswith(("    ", "\t"))
            and not re.match(r"^ {0,3}(?:>|#|<)", line)
            and SETEXT_RE.match(lines[i + 1].rstrip("\r"))
        ):
            heading = line.strip()
            i += 2
        else:
            i += 1
            continue

        if heading is None:
            continue
        base = github_slugify(heading)
        if base in occurrences:
            count = occurrences[base]
            while True:
                count += 1
                candidate = f"{base}-{count}"
                if candidate not in occurrences:
                    break
            occurrences[base] = count
            slug = candidate
        else:
            slug = base
        occurrences[slug] = 0
        slugs.add(slug)
    return slugs


anchor_cache = {}


def anchors_for(root, rel):
    if rel in anchor_cache:
        return anchor_cache[rel]
    full = os.path.join(root, rel.replace("/", os.sep))
    try:
        with open(full, encoding="utf-8", errors="replace") as handle:
            text = handle.read()
    except OSError:
        anchor_cache[rel] = None
        return None
    lines = split_lines(text)
    fenced = fence_flags(lines)
    anchors = extract_headings(lines, fenced)
    anchor_cache[rel] = anchors
    return anchors


def classify_destination(dest):
    dest = dest.strip()
    if dest.startswith("<") and dest.endswith(">"):
        dest = dest[1:-1].strip()
    return dest


HTML_IMG_RE = re.compile(r"<img\b[^>]*>", re.IGNORECASE | re.DOTALL)
HTML_ATTR_RE = re.compile(
    r"""([A-Za-z_:][-A-Za-z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+))"""
)


def html_img_attrs(tag):
    attrs = {}
    for match in HTML_ATTR_RE.finditer(tag):
        value = match.group(2)
        if value is None:
            value = match.group(3)
        if value is None:
            value = match.group(4)
        attrs[match.group(1).lower()] = value
    return attrs


def main():
    root = parse_args()
    files = discover_markdown_files(root)

    failures = []
    checked_links = 0
    checked_anchors = 0

    for rel in files:
        full = os.path.join(root, rel.replace("/", os.sep))
        try:
            with open(full, encoding="utf-8", errors="replace") as handle:
                text = handle.read()
        except OSError as exc:
            print(f"link-check: cannot read {rel}: {exc}", file=sys.stderr)
            return 2

        lines = split_lines(text)
        fenced = fence_flags(lines)
        link_text = build_link_text(lines, fenced)
        is_archive = rel.startswith(ARCHIVE_PREFIX)
        base_dir = posixpath.dirname(rel)

        for lineno, raw_dest, is_image, alt in extract_inline_links(link_text):
            dest = classify_destination(raw_dest)
            if is_image and not alt.strip():
                failures.append(
                    (rel, lineno, f"image '{dest or raw_dest}' has no alt text")
                )
            if not dest:
                continue
            if dest.startswith("//") or SCHEME_RE.match(dest):
                # External URL or other URI scheme.
                continue
            if dest.startswith("#"):
                # Anchor-only link.
                if is_archive:
                    continue
                target = rel
                fragment = urllib.parse.unquote(dest[1:])
                checked_links += 1
            else:
                if "#" in dest:
                    path_part, fragment = dest.split("#", 1)
                    fragment = urllib.parse.unquote(fragment)
                else:
                    path_part, fragment = dest, ""
                path_part = urllib.parse.unquote(path_part)
                if path_part == "":
                    target = rel
                elif path_part.startswith("/"):
                    target = posixpath.normpath(path_part.lstrip("/"))
                else:
                    target = posixpath.normpath(posixpath.join(base_dir, path_part))
                checked_links += 1
                if target == ".." or target.startswith("../"):
                    failures.append(
                        (
                            rel,
                            lineno,
                            f"broken relative link '{dest}': resolves outside the repository "
                            f"(path '{target}')",
                        )
                    )
                    continue
                target_full = os.path.join(root, target.replace("/", os.sep))
                if not os.path.exists(target_full):
                    base = base_dir if base_dir else "."
                    failures.append(
                        (
                            rel,
                            lineno,
                            f"broken relative link '{dest}': '{target}' does not exist "
                            f"(resolve paths relative to '{base}')",
                        )
                    )
                    continue
                if is_archive or not fragment or not target.endswith(".md"):
                    continue

            if not fragment:
                continue
            if not target.endswith(".md"):
                continue
            anchors = anchors_for(root, target)
            if anchors is None:
                failures.append(
                    (
                        rel,
                        lineno,
                        f"broken heading anchor '#{fragment}': cannot read target '{target}'",
                    )
                )
                continue
            checked_anchors += 1
            if fragment not in anchors:
                suggestion = ""
                matches = difflib.get_close_matches(
                    fragment, sorted(anchors), n=1, cutoff=0.6
                )
                if matches:
                    suggestion = f" (did you mean '#{matches[0]}'?)"
                failures.append(
                    (
                        rel,
                        lineno,
                        f"broken heading anchor '#{fragment}' in '{target}': "
                        f"no GitHub heading slug matches{suggestion}",
                    )
                )

        html_starts = line_starts(link_text)
        for match in HTML_IMG_RE.finditer(link_text):
            attrs = html_img_attrs(match.group(0))
            src = classify_destination(attrs.get("src", ""))
            alt = attrs.get("alt", "")
            lineno = line_number(html_starts, match.start())
            if not alt.strip():
                failures.append(
                    (rel, lineno, f"image '{src or '<img>'}' has no alt text")
                )
            if not src or src.startswith("//") or SCHEME_RE.match(src):
                continue
            path_part = urllib.parse.unquote(src.split("#", 1)[0])
            if path_part == "":
                target = rel
            elif path_part.startswith("/"):
                target = posixpath.normpath(path_part.lstrip("/"))
            else:
                target = posixpath.normpath(posixpath.join(base_dir, path_part))
            checked_links += 1
            if target == ".." or target.startswith("../"):
                failures.append(
                    (
                        rel,
                        lineno,
                        f"broken relative image '{src}': resolves outside the repository "
                        f"(path '{target}')",
                    )
                )
                continue
            target_full = os.path.join(root, target.replace("/", os.sep))
            if not os.path.exists(target_full):
                base = base_dir if base_dir else "."
                failures.append(
                    (
                        rel,
                        lineno,
                        f"broken relative image '{src}': '{target}' does not exist "
                        f"(resolve paths relative to '{base}')",
                    )
                )

    failures.sort(key=lambda item: (item[0], item[1], item[2]))
    if failures:
        for rel, lineno, message in failures:
            print(f"link-check: FAIL: {rel}:{lineno}: {message}", file=sys.stderr)
        print(
            f"link-check: FAILED: {len(failures)} issue(s) in "
            f"{len({item[0] for item in failures})} Markdown file(s); "
            "fix relative paths/anchors or see docs/contributing/link-checking.md",
            file=sys.stderr,
        )
        return 1

    print(
        f"link-check: OK: scanned {len(files)} Markdown files, "
        f"checked {checked_links} internal link(s) and {checked_anchors} heading anchor(s)"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
PY
