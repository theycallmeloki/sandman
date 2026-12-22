#!/usr/bin/env bash
# Generate user-facing GitHub release notes from the commits in a release
# range, the declared feature qualification changes, and the verified
# compatibility-combinations report.
#
# Usage:
#   scripts/release-notes.sh [options]
#   scripts/release-notes.sh --self-check
#
# Output is deterministic Markdown suitable for a GitHub release body with
# stable sections:
#   New functionality, Correctness fixes, Operational changes,
#   Compatibility/migrations, Known limitations, Verified configurations,
#   and Full change history (compare link).
#
# Commits are classified deterministically (see docs/contributing/release-qualification.md):
#   1. explicit --override TARGET=CATEGORY or Release-Note-Category trailer;
#   2. breaking-change markers or compatibility/migration scopes and paths;
#   3. docs/test-only paths are omitted from user-facing sections;
#   4. conventional type rules (feat, fix, perf, ci/build/chore, ...);
#   5. operational-path and subject-keyword fallback rules.
#
# All user-facing text passes through user_facing_text() before rendering so
# terminology or redaction policy has one hook without changing classification.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

usage() {
  cat >&2 <<'EOF'
usage: scripts/release-notes.sh [options]

  --previous-ref REF             previous release tag or commit
                                 (default: previous tag reachable from current)
  --current-ref REF              current release tag or commit (default: HEAD)
  --repository OWNER/REPO        GitHub repository for commit and compare links
                                 (default: origin remote)
  --compare-url URL              explicit full compare URL (overrides repository)
  --verified-combinations FILE   verified-combinations report JSON to display
  --qualification-current FILE   current qualification registry JSON
  --qualification-previous FILE  previous qualification registry JSON snapshot
  --skip-qualification           omit the declared qualification changes subsection
  --override TARGET=CATEGORY     explicit commit classification override
                                 (TARGET is a SHA, SHA prefix, or commit subject;
                                 CATEGORY is a section key or skip; repeatable)
  --output FILE                  write notes to FILE instead of stdout
  --self-check                   run deterministic classifier/renderer checks
  -h, --help                     show this help

Section keys for --override and Release-Note-Category trailers:
  new-functionality, correctness-fixes, operational-changes,
  compatibility-migrations, known-limitations, skip
EOF
}

prev_ref=""
current_ref="HEAD"
repository=""
compare_url=""
verified_report=""
qual_current=""
qual_previous=""
skip_qualification=0
output=""
self_check=0
overrides=()

while [ "$#" -gt 0 ]; do
  case "$1" in
    --previous-ref)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      prev_ref=$2; shift 2 ;;
    --previous-ref=*)
      prev_ref=${1#--previous-ref=}; shift ;;
    --current-ref)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      current_ref=$2; shift 2 ;;
    --current-ref=*)
      current_ref=${1#--current-ref=}; shift ;;
    --repository)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      repository=$2; shift 2 ;;
    --repository=*)
      repository=${1#--repository=}; shift ;;
    --compare-url)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      compare_url=$2; shift 2 ;;
    --compare-url=*)
      compare_url=${1#--compare-url=}; shift ;;
    --verified-combinations)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      verified_report=$2; shift 2 ;;
    --verified-combinations=*)
      verified_report=${1#--verified-combinations=}; shift ;;
    --qualification-current)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      qual_current=$2; shift 2 ;;
    --qualification-current=*)
      qual_current=${1#--qualification-current=}; shift ;;
    --qualification-previous)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      qual_previous=$2; shift 2 ;;
    --qualification-previous=*)
      qual_previous=${1#--qualification-previous=}; shift ;;
    --skip-qualification)
      skip_qualification=1; shift ;;
    --override)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      overrides+=("$2"); shift 2 ;;
    --override=*)
      overrides+=("${1#--override=}"); shift ;;
    --output)
      [ "$#" -ge 2 ] || { usage; exit 2; }
      output=$2; shift 2 ;;
    --output=*)
      output=${1#--output=}; shift ;;
    --self-check)
      self_check=1; shift ;;
    -h|--help)
      usage; exit 0 ;;
    *)
      echo "release-notes: unknown argument: $1" >&2
      usage; exit 2 ;;
  esac
done

command -v python3 >/dev/null 2>&1 || {
  echo "release-notes: python3 is required" >&2
  exit 2
}

qual_temp=""
cleanup() {
  if [ -n "$qual_temp" ]; then
    rm -f "$qual_temp"
  fi
}
trap cleanup EXIT

if [ "$self_check" -eq 0 ]; then
  if [ -n "$verified_report" ] && [ ! -r "$verified_report" ]; then
    echo "release-notes: FAIL: verified-combinations report not readable: $verified_report" >&2
    exit 1
  fi
  if [ -n "$qual_current" ] && [ ! -r "$qual_current" ]; then
    echo "release-notes: FAIL: current qualification registry not readable: $qual_current" >&2
    exit 1
  fi
  if [ -n "$qual_previous" ] && [ ! -r "$qual_previous" ]; then
    echo "release-notes: FAIL: previous qualification registry not readable: $qual_previous" >&2
    exit 1
  fi

  command -v git >/dev/null 2>&1 || {
    echo "release-notes: git is required" >&2
    exit 2
  }
  if ! git rev-parse --verify "${current_ref}^{commit}" >/dev/null 2>&1; then
    echo "release-notes: FAIL: current ref is not a commit: $current_ref" >&2
    exit 1
  fi
  if [ -z "$prev_ref" ]; then
    prev_ref=$(git describe --tags --abbrev=0 "${current_ref}^" 2>/dev/null || true)
  fi
  if [ -n "$prev_ref" ] && ! git rev-parse --verify "${prev_ref}^{commit}" >/dev/null 2>&1; then
    echo "release-notes: FAIL: previous ref is not a commit: $prev_ref" >&2
    exit 1
  fi

  if [ "$skip_qualification" -eq 0 ]; then
    qual_temp=$(mktemp)
    qual_args=()
    if [ -n "$qual_previous" ]; then
      qual_args+=(--current "${qual_current:-docs/qualification-registry.json}" --previous "$qual_previous")
    else
      if [ -n "$qual_current" ]; then
        qual_args+=(--current "$qual_current")
      fi
      if [ -n "$prev_ref" ]; then
        qual_args+=(--previous-ref "$prev_ref")
      fi
    fi
    if ! ./scripts/qualification-release-notes.sh "${qual_args[@]}" > "$qual_temp"; then
      echo "release-notes: FAIL: qualification release notes generation failed" >&2
      exit 1
    fi
  fi
fi

py_args=(
  "$current_ref"
  "$prev_ref"
  "$repository"
  "$compare_url"
  "$verified_report"
  "$qual_temp"
  "$self_check"
  "$output"
)
for override in "${overrides[@]}"; do
  py_args+=("$override")
done

python3 - "${py_args[@]}" <<'PY'
import json
import re
import subprocess
import sys

(
    CURRENT_REF,
    PREVIOUS_REF,
    REPOSITORY,
    COMPARE_URL,
    VERIFIED_REPORT,
    QUALIFICATION_MARKDOWN,
    SELF_CHECK,
    OUTPUT_PATH,
) = sys.argv[1:9]
OVERRIDE_ARGS = sys.argv[9:]

SECTIONS = [
    ("new-functionality", "New functionality"),
    ("correctness-fixes", "Correctness fixes"),
    ("operational-changes", "Operational changes"),
    ("compatibility-migrations", "Compatibility/migrations"),
    ("known-limitations", "Known limitations"),
]
EXTRA_SECTIONS = ["Verified configurations", "Full change history"]
CATEGORY_ALIASES = {
    "new-functionality": "new-functionality",
    "new": "new-functionality",
    "feature": "new-functionality",
    "features": "new-functionality",
    "correctness-fixes": "correctness-fixes",
    "correctness": "correctness-fixes",
    "fixes": "correctness-fixes",
    "operational-changes": "operational-changes",
    "operations": "operational-changes",
    "operational": "operational-changes",
    "compatibility-migrations": "compatibility-migrations",
    "compatibility": "compatibility-migrations",
    "migrations": "compatibility-migrations",
    "known-limitations": "known-limitations",
    "limitations": "known-limitations",
    "skip": "skip",
}

COMPAT_SCOPES = {
    "compat",
    "compatibility",
    "migration",
    "migrations",
    "schema",
    "upgrade",
    "upgrades",
}
COMPAT_PATH_PREFIXES = (
    "internal/migrations/",
    "testdata/migrations/",
    "testdata/compatibility/",
    "docs/reference/compatibility.md",
    "docs/operations/migrations.md",
    "docs/contributing/compatibility-binary-matrix.md",
    "docs/contributing/compatibility-support-policy.md",
)
COMPAT_PATHS = {
    "internal/objectstore/migration.go",
}
OPERATIONAL_PATH_PREFIXES = (
    ".github/workflows/",
    "deploy/",
    "scripts/",
)
OPERATIONAL_PATHS = {"Makefile", "Dockerfile"}
TYPE_CATEGORIES = {
    "feat": "new-functionality",
    "feature": "new-functionality",
    "fix": "correctness-fixes",
    "bugfix": "correctness-fixes",
    "security": "correctness-fixes",
    "revert": "correctness-fixes",
    "perf": "operational-changes",
    "ci": "operational-changes",
    "build": "operational-changes",
    "chore": "operational-changes",
    "ops": "operational-changes",
    "deps": "operational-changes",
    "docs": "skip",
    "doc": "skip",
    "test": "skip",
    "tests": "skip",
    "style": "skip",
    "refactor": "skip",
}
SCENARIO_LABELS = {
    "previous-release-to-current": "Previous release to current",
    "oldest-supported-to-current": "Oldest supported release to current",
    "current-daemon-previous-worker": "Current daemon with previous worker",
    "previous-daemon-current-worker": "Previous daemon with current worker",
    "historical-backup-to-current": "Historical backup restored by current release",
    "fixed-historical-regression-pair": "Fixed historical regression pair",
}

CONVENTIONAL_RE = re.compile(
    r"^(?P<type>[A-Za-z][A-Za-z0-9_-]*)(?:\((?P<scope>[^)]*)\))?(?P<bang>!)?:\s*(?P<desc>.+)$"
)
TRAILER_CATEGORY_RE = re.compile(r"(?im)^Release-Note-Category:[ \t]*(.+?)[ \t]*$")
TRAILER_SUMMARY_RE = re.compile(r"(?im)^Release-Note-Summary:[ \t]*(.+?)[ \t]*$")
BREAKING_FOOTER_RE = re.compile(r"(?im)^BREAKING[ -]CHANGE:")


def fail(message):
    print(f"release-notes: FAIL: {message}", file=sys.stderr)
    raise SystemExit(1)


def user_facing_text(text):
    """Single hook for all user-facing note text.

    Classification and rendering call this function before emitting text, so
    terminology or redaction rules can be applied here without changing the
    classifier, section layout, or report rendering.
    """
    cleaned = []
    for ch in str(text):
        if ch in "\r\n\t":
            cleaned.append(" ")
        elif ord(ch) < 32 or ord(ch) == 127:
            continue
        else:
            cleaned.append(ch)
    return " ".join("".join(cleaned).split())


def user_facing_markdown(markdown):
    """Single hook for pre-rendered user-facing Markdown blocks.

    Qualification notes and verified-combinations summaries keep their table
    and heading layout; terminology or redaction policy can transform lines
    here without changing classification or section ordering.
    """
    return str(markdown).replace("\r\n", "\n").replace("\r", "\n")


def normalize_category(value, source):
    key = value.strip().lower().replace("_", "-").replace(" ", "-")
    if key not in CATEGORY_ALIASES:
        fail(f"unknown release-note category {value!r} in {source}")
    return CATEGORY_ALIASES[key]


def parse_overrides(args):
    overrides = []
    for item in args:
        if "=" not in item:
            fail(f"--override expects TARGET=CATEGORY: {item}")
        target, category = item.split("=", 1)
        target = target.strip()
        if not target:
            fail(f"--override has an empty target: {item}")
        overrides.append((target, normalize_category(category, "--override")))
    return overrides


def is_compat_path(path):
    if path in COMPAT_PATHS:
        return True
    return any(path.startswith(prefix) for prefix in COMPAT_PATH_PREFIXES)


def is_operational_path(path):
    if path in OPERATIONAL_PATHS:
        return True
    return any(path.startswith(prefix) for prefix in OPERATIONAL_PATH_PREFIXES)


def is_docs_or_test_path(path):
    return (
        path.startswith("docs/")
        or path.startswith("testdata/")
        or path.endswith(".md")
        or path.endswith("_test.go")
    )


def classify_commit(sha, subject, body, files):
    """Return (category, summary) for one commit deterministically."""
    body = body or ""
    files = [path for path in (files or []) if path]

    # 1. Explicit commit-message trailer override.
    trailer_category = None
    for match in TRAILER_CATEGORY_RE.finditer(body):
        trailer_category = normalize_category(match.group(1), f"commit {sha[:12]}")
    if trailer_category is not None:
        return trailer_category, display_summary(subject, body)

    # 2. Breaking changes and compatibility/migration surfaces.
    match = CONVENTIONAL_RE.match(subject)
    if match:
        scope = (match.group("scope") or "").lower()
        scopes = [part.strip() for part in re.split(r"[,/]", scope) if part.strip()]
        if match.group("bang") or any(s in COMPAT_SCOPES for s in scopes):
            return "compatibility-migrations", display_summary(subject, body)
    if BREAKING_FOOTER_RE.search(body):
        return "compatibility-migrations", display_summary(subject, body)
    if any(is_compat_path(path) for path in files):
        return "compatibility-migrations", display_summary(subject, body)

    # 3. Docs/test-only commits stay out of user-facing sections.
    if files and all(is_docs_or_test_path(path) for path in files):
        return "skip", display_summary(subject, body)

    # 4. Conventional commit type rules.
    if match:
        commit_type = match.group("type").lower()
        mapped = TYPE_CATEGORIES.get(commit_type)
        if mapped is not None:
            return mapped, display_summary(subject, body)

    # 5. Operational-path and subject fallback rules.
    if any(is_operational_path(path) for path in files):
        return "operational-changes", display_summary(subject, body)
    if re.search(r"(?i)\b(fix|fixes|fixed|correct|corrects|bug|bugs)\b", subject):
        return "correctness-fixes", display_summary(subject, body)
    if re.match(
        r"(?i)^(add|adds|added|implement|implements|introduce|introduces|support|supports|new)\b",
        subject,
    ):
        return "new-functionality", display_summary(subject, body)
    if re.match(
        r"(?i)^(remove|removes|deprecate|deprecates|drop|drops|rename|renames)\b",
        subject,
    ):
        return "compatibility-migrations", display_summary(subject, body)
    return "operational-changes", display_summary(subject, body)


def display_summary(subject, body):
    summary = None
    for match in TRAILER_SUMMARY_RE.finditer(body or ""):
        summary = match.group(1)
    if not summary:
        match = CONVENTIONAL_RE.match(subject)
        summary = match.group("desc") if match else subject
    summary = user_facing_text(summary)
    if not summary:
        summary = user_facing_text(subject)
    return summary


def parse_commit_overrides(raw_overrides, commits):
    parsed = parse_overrides(raw_overrides)
    resolved = {}
    for target, category in parsed:
        matches = []
        for commit in commits:
            sha = commit["sha"]
            subject = commit["subject"]
            summary = display_summary(subject, commit.get("body", ""))
            if sha == target or subject == target or summary == target:
                matches.append(sha)
            elif re.fullmatch(r"[0-9a-fA-F]{7,40}", target) and sha.startswith(target.lower()):
                matches.append(sha)
        if not matches:
            fail(f"--override target matched no commit in range: {target}")
        if len(set(matches)) > 1:
            fail(f"--override target matched multiple commits: {target}")
        resolved[matches[0]] = category
    return resolved


def run_git(args):
    proc = subprocess.run(
        ["git", *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if proc.returncode != 0:
        fail(f"git {' '.join(args)} failed: {proc.stderr.strip()}")
    return proc.stdout


def load_commits(previous_ref, current_ref):
    if not previous_ref:
        return []
    fmt = "%x1e%H%x1f%s%x1f%b%x1f"
    out = run_git(
        [
            "log",
            "--no-merges",
            f"--format={fmt}",
            "--name-only",
            f"{previous_ref}..{current_ref}",
        ]
    )
    commits = []
    for chunk in out.split("\x1e"):
        if not chunk.strip():
            continue
        fields = chunk.split("\x1f", 3)
        if len(fields) != 4:
            fail(f"unexpected git log record format: {chunk[:120]!r}")
        sha = fields[0].strip()
        if not sha:
            continue
        subject = fields[1].strip()
        body = fields[2]
        files = [line.strip() for line in fields[3].splitlines() if line.strip()]
        commits.append({"sha": sha, "subject": subject, "body": body, "files": files})
    return commits


def repository_slug(value):
    value = (value or "").strip()
    if not value:
        return ""
    if re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", value):
        return value[:-4] if value.endswith(".git") else value
    match = re.search(r"github\.com[:/]([^/]+/[^/]+?)(?:\.git)?/?$", value)
    if match:
        return match.group(1)
    return ""


def detect_repository():
    explicit = repository_slug(REPOSITORY)
    if explicit:
        return explicit
    try:
        proc = subprocess.run(
            ["git", "remote", "get-url", "origin"],
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            text=True,
        )
    except OSError:
        return ""
    if proc.returncode != 0:
        return ""
    return repository_slug(proc.stdout.strip())


def build_compare_url(repository, previous_ref, current_ref):
    if not repository or not previous_ref or not current_ref:
        return ""
    return f"https://github.com/{repository}/compare/{previous_ref}...{current_ref}"


def load_verified_report(path):
    if not path:
        return None
    try:
        with open(path, encoding="utf-8") as fh:
            report = json.load(fh)
    except (OSError, json.JSONDecodeError) as exc:
        fail(f"cannot read verified-combinations report {path}: {exc}")
    if not isinstance(report, dict):
        fail(f"verified-combinations report is not a JSON object: {path}")
    if report.get("format") != "sandman-verified-combinations":
        fail(f"verified-combinations report has unexpected format: {report.get('format')!r}")
    return report


def verified_summary(path):
    proc = subprocess.run(
        ["./scripts/compat-verified-combinations.sh", "summary", "--report", path],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout).strip()
        fail(f"verified-combinations summary failed for {path}: {detail}")
    return proc.stdout.rstrip("\n")


def render_notes(groups, qualification_markdown, verified_markdown, report,
                 compare_url, previous_ref, current_ref, repository):
    lines = []

    def add_section(title):
        lines.append(f"## {title}")
        lines.append("")

    for key, title in SECTIONS:
        add_section(title)
        entries = groups.get(key, [])
        for entry in entries:
            subject = user_facing_text(entry["summary"])
            sha = entry["sha"]
            short = sha[:7]
            if repository:
                lines.append(
                    f"- {subject} ([`{short}`](https://github.com/{repository}/commit/{sha}))"
                )
            else:
                lines.append(f"- {subject} (`{short}`)")
        if key == "known-limitations":
            report_limitations = report_limitations_lines(report)
            for limitation in report_limitations:
                lines.append(f"- {limitation}")
            if not entries and not report_limitations:
                lines.append("No known limitations are recorded for this release.")
        elif not entries:
            lines.append("No changes recorded.")
        lines.append("")

        if key == "compatibility-migrations" and qualification_markdown:
            demoted = demote_headings(user_facing_markdown(qualification_markdown), 2)
            if demoted.strip():
                lines.extend(demoted.rstrip("\n").splitlines())
                lines.append("")

    add_section("Verified configurations")
    if verified_markdown:
        lines.extend(user_facing_markdown(verified_markdown).rstrip("\n").splitlines())
    else:
        lines.append("No verified-configurations report was supplied for this release.")
    lines.append("")

    add_section("Full change history")
    if compare_url:
        label = (
            f"{previous_ref}...{current_ref}" if previous_ref else str(current_ref)
        )
        lines.append(f"Full change history link (compare): [{label}]({compare_url})")
    elif previous_ref:
        lines.append(
            f"Compare changes from `{previous_ref}` to `{current_ref}` "
            "(repository URL unavailable for a compare link)."
        )
    else:
        lines.append("No previous release tag was found; this release has no compare link.")
    lines.append("")
    return "\n".join(lines).rstrip("\n") + "\n"


def demote_headings(markdown, from_level):
    prefix = "#" * from_level
    out = []
    for line in markdown.splitlines():
        if line.startswith(prefix + " "):
            out.append("#" + line)
        else:
            out.append(line)
    return "\n".join(out) + "\n"


def report_limitations_lines(report):
    if not isinstance(report, dict):
        return []
    lines = []
    status = report.get("status")
    if status != "pass":
        lines.append(
            user_facing_text(
                f"Compatibility verification status is `{status}`; see Verified configurations."
            )
        )
    missing = report.get("missingRequiredScenarios") or []
    if isinstance(missing, list) and missing:
        labels = []
        for scenario in missing:
            label = SCENARIO_LABELS.get(scenario, f"`{scenario}`")
            labels.append(user_facing_text(str(label)))
        lines.append("Required compatibility checks missing: " + ", ".join(labels) + ".")
    error = report.get("error")
    if error:
        lines.append("Compatibility verification error: " + user_facing_text(error) + ".")
    return lines


def self_check():
    expected = [
        "New functionality",
        "Correctness fixes",
        "Operational changes",
        "Compatibility/migrations",
        "Known limitations",
        "Verified configurations",
        "Full change history",
    ]
    actual = [title for _, title in SECTIONS] + EXTRA_SECTIONS
    if actual != expected:
        fail(f"section layout mismatch: {actual!r}")

    cases = [
        ("1111111", "feat(cli): add streaming output", "", ["cli.go"], "new-functionality", "add streaming output"),
        ("2222222", "fix(store): avoid lost update", "", ["store.go"], "correctness-fixes", "avoid lost update"),
        ("3333333", "perf(store): reduce copies", "", ["store.go"], "operational-changes", "reduce copies"),
        ("4444444", "ci: add workflow timeout", "", [".github/workflows/go.yml"], "operational-changes", "add workflow timeout"),
        ("5555555", "feat!: change schema", "", ["schema.go"], "compatibility-migrations", "change schema"),
        ("5555556", "fix: migrate old records", "BREAKING CHANGE: state layout changed", ["x.go"], "compatibility-migrations", "migrate old records"),
        ("6666666", "fix: migrate old records", "", ["internal/migrations/x.go"], "compatibility-migrations", "migrate old records"),
        ("7777777", "fix(compatibility): refuse newer state", "", ["compat.go"], "compatibility-migrations", "refuse newer state"),
        ("8888888", "docs: update guide", "", ["docs/guide.md"], "skip", "update guide"),
        ("9999999", "test: add fixture", "", ["x_test.go"], "skip", "add fixture"),
        ("aaaaaaa", "feat: internal change", "Release-Note-Category: known-limitations\nRelease-Note-Summary: GPU path remains unverified", ["x.go"], "known-limitations", "GPU path remains unverified"),
        ("bbbbbbb", "Update runtime", "", ["deploy/k8s/x.yaml"], "operational-changes", "Update runtime"),
        ("ccccccc", "Add widget support", "", ["widget.go"], "new-functionality", "Add widget support"),
    ]
    for sha, subject, body, files, want_category, want_summary in cases:
        got_category, got_summary = classify_commit(sha, subject, body, files)
        if got_category != want_category:
            fail(
                f"self-check: {subject!r} classified as {got_category!r}, want {want_category!r}"
            )
        if got_summary != want_summary:
            fail(
                f"self-check: {subject!r} summary is {got_summary!r}, want {want_summary!r}"
            )

    got_category, _ = classify_commit(
        "ddddddd", "fix: bad value", "Release-Note-Category: new-functionality", ["x.go"]
    )
    if got_category != "new-functionality":
        fail("self-check: Release-Note-Category trailer override was not applied")

    resolved = parse_commit_overrides(
        ["ccccccc=skip"],
        [{"sha": "ccccccc1234567890", "subject": "Add widget support"}],
    )
    if resolved != {"ccccccc1234567890": "skip"}:
        fail(f"self-check: commit override resolution failed: {resolved!r}")

    url = build_compare_url("owner/repo", "v1.2.3", "v1.2.4")
    if url != "https://github.com/owner/repo/compare/v1.2.3...v1.2.4":
        fail(f"self-check: compare URL mismatch: {url}")
    if repository_slug("https://github.com/owner/repo.git") != "owner/repo":
        fail("self-check: repository slug parsing failed")
    if repository_slug("git@github.com:owner/repo.git") != "owner/repo":
        fail("self-check: ssh repository slug parsing failed")

    if user_facing_text("a\tb  c\n") != "a b c":
        fail("self-check: user_facing_text normalization failed")

    groups = {key: [] for key, _ in SECTIONS}
    groups["new-functionality"].append(
        {"sha": "1111111111111111111111111111111111111111", "summary": "add streaming output"}
    )
    groups["known-limitations"].append(
        {"sha": "2222222222222222222222222222222222222222", "summary": "GPU path remains unverified"}
    )
    report = {
        "format": "sandman-verified-combinations",
        "status": "pass",
        "missingRequiredScenarios": [],
    }
    rendered = render_notes(
        groups,
        "## Feature qualification changes\n\nNo declared qualification level changes.\n",
        "### Verified compatibility combinations\n\n- status: `pass`",
        report,
        url,
        "v1.2.3",
        "v1.2.4",
        "owner/repo",
    )
    for title in expected:
        if f"## {title}" not in rendered:
            fail(f"self-check: rendered notes missing section: {title}")
    if url not in rendered:
        fail("self-check: rendered notes missing full compare link")
    if "GPU path remains unverified" not in rendered:
        fail("self-check: rendered notes missing limitation entry")

    print("release-notes: self-check OK")
    return 0


def main():
    if str(SELF_CHECK) == "1":
        return self_check()

    repository = detect_repository()
    compare_url = COMPARE_URL.strip()
    if not compare_url and PREVIOUS_REF:
        compare_url = build_compare_url(repository, PREVIOUS_REF, CURRENT_REF)

    commits = load_commits(PREVIOUS_REF, CURRENT_REF)
    overrides = parse_commit_overrides(OVERRIDE_ARGS, commits)
    groups = {key: [] for key, _ in SECTIONS}
    for commit in commits:
        category, summary = classify_commit(
            commit["sha"],
            commit["subject"],
            commit["body"],
            commit["files"],
        )
        if commit["sha"] in overrides:
            category = overrides[commit["sha"]]
        if category == "skip":
            continue
        groups.setdefault(category, []).append({"sha": commit["sha"], "summary": summary})

    qualification_markdown = ""
    if QUALIFICATION_MARKDOWN:
        try:
            with open(QUALIFICATION_MARKDOWN, encoding="utf-8") as fh:
                qualification_markdown = fh.read()
        except OSError as exc:
            fail(f"cannot read qualification notes: {exc}")

    report = load_verified_report(VERIFIED_REPORT)
    verified_markdown = ""
    if VERIFIED_REPORT:
        verified_markdown = verified_summary(VERIFIED_REPORT)

    notes = render_notes(
        groups,
        qualification_markdown,
        verified_markdown,
        report,
        compare_url,
        PREVIOUS_REF,
        CURRENT_REF,
        repository,
    )
    if OUTPUT_PATH:
        try:
            with open(OUTPUT_PATH, "w", encoding="utf-8") as fh:
                fh.write(notes)
        except OSError as exc:
            fail(f"cannot write release notes to {OUTPUT_PATH}: {exc}")
    else:
        sys.stdout.write(notes)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
PY
