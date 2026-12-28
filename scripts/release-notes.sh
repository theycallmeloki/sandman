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
# All user-facing text and embedded Markdown pass through user_facing_text()
# and user_facing_markdown() before rendering. Those hooks deterministically
# filter development-history terminology (see docs/documentation-conventions.md)
# from summaries, headings, bullets, table cells, and report-derived
# limitations; internal-only entries are omitted and the full compare link is
# always kept for raw history.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

usage() {
  cat >&2 <<'EOF'
usage: scripts/release-notes.sh [options]

  --previous-ref REF             previous release tag or commit
                                 (default: newest reachable core vX.Y.Z tag)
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
    # Previous core release only: skip sdk-v* SDK tags and other non-core tags.
    prev_ref=$(git tag --merged "${current_ref}^" --sort=-creatordate 2>/dev/null | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -n1 || true)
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


# --- Public release-note terminology filtering -----------------------------
#
# Release notes are a public product surface. Development-history terminology
# defined in docs/documentation-conventions.md (audit-round labels, milestone
# codes, tracker identifiers, finding labels, and process/worktree narration)
# must never be emitted, while product audit semantics, technical content,
# release/API versions, and false-positive product names are preserved. The
# filters below are deterministic and live only in the formatting hooks.

PUA_START = "\ue000"
PUA_END = "\ue001"
PLACEHOLDER_RE = re.compile(PUA_START + r"(\d+)" + PUA_END)

PROTECTED_PATTERNS = [
    # Public URLs (including the compare link) are kept verbatim and never
    # rewritten by terminology cleanup.
    re.compile(r"https?://[^\s<>()\[\]]+"),
    # Product/artifact names that merely share the sandman- prefix.
    re.compile(
        r"\bsandman-(?:worker|backup|auth|update|qualification|threat-model|"
        r"conformance|j1-0-1)(?:[.\-/][A-Za-z0-9._-]+)*"
    ),
    re.compile(r"\bsandman-(?:linux|darwin|windows)-(?:amd64|arm64)(?:[.\-/][A-Za-z0-9._-]+)*"),
    re.compile(r"\bsandman-v\d[A-Za-z0-9._-]*"),
    # Policy-protected product/domain false positives.
    re.compile(
        r"\bM[12](?:\s*/\s*M[12])*\s+(?:fixture(?:\s+payload)?|payload)\b"
    ),
    re.compile(r"\b(?:fixture|input_binding)\s+M[12]\b"),
    re.compile(r"\b(?:Backblaze\s+B2|B2\s+Backblaze)\b"),
]

PROCESS_LABELS = {
    "evidence",
    "design",
    "designs",
    "doc",
    "docs",
    "documentation",
    "notes",
    "note",
    "report",
    "reports",
    "qualification",
    "gate",
    "gates",
    "milestone",
    "milestones",
    "audit",
}

COMMON_WORDS = set(
    """
    add adds added fix fixes fixed new use uses used make makes run runs set sets
    get gets put puts map maps test tests test testing docs doc read reads write
    writes drop drops move moves show shows list lists type types code data file
    files name names path paths page pages plan plans role roles mode modes rule
    rules case cases time times user users load loads save saves sync syncs copy
    copies edit edits view views form forms call calls work works check checks gate
    gates audit audits release releases support supports wire wires remove removes
    update updates clean cleans align aligns keep keeps avoid avoids apply applies
    allow allows direct directs design designs evidence qualification report reports
    notes note build builds create creates enable enables disable disables expose
    exposes handle handles record records refactor refactors rename renames split
    splits merge merges improve improves reduce reduces ensure ensures enforce
    enforces preserve preserves prevent prevents verify verifies validate validates
    document documents
    """.split()
)

# Only used when a summary actually contained internal terminology: if little
# beyond process/development words remains, the whole summary is omitted rather
# than emitting awkward process narration.
PROCESS_WORDS = set(
    """
    a an the and or of for to in on at by with from into across as via plus per its
    their this that these those all both each every some any more most other others
    such than then when where while after before during over under up down out off
    again also only just not no yes new old current previous existing final initial
    first second third fourth fifth sixth several minor small additional further
    related remaining pending temporary transition window release releases
    qualification qualifications qualify qualified baseline baselines operations
    operation invariants invariant evidence verification verified verify acceptance
    scope deferrals recheck finding findings fixture fixtures map index indexes note
    notes docs doc documentation policy policies registry registries matrix matrices
    metadata report reports summary summaries record records identifier identifiers
    selector selectors alias aliases target targets label labels reference references
    link links anchor anchors prose text content file files path paths name names
    naming terminology migration migrations history historical legacy batch batches
    workflow workflows script scripts test tests testing coverage guard guards check
    checks gate gates rule rules helper helpers code codebase repository repo tree
    worktree branch branches tracker issue issues milestone milestones plan planning
    status table tables source sources entry entries section sections item items
    change changes list lists set sets use uses using used make makefile ci readme
    update updates updated add adds added remove removes removed delete deletes
    deleted rename renames renamed move moves moved archive archives archived clean
    cleans cleaned cleanup refresh refreshes refreshed align aligns aligned reconcile
    reconciled reorganize reorganized rewrite rewrites rewritten replace replaces
    replaced drop drops dropped mark marks marked fix fixes fixed adjust adjusted
    clarify clarified document documents documented record records recorded inventory
    inventories review reviews reviewed complete completes completed wire wires wired
    generate generates generated include includes included cut cuts land lands landed
    track tracked tracking keep keeps kept preserve preserves preserved avoid avoids
    avoided prevent prevents prevented ensure ensures ensured behaviorally coded
    derived named based bounded reviewer comment smaller larger minor
    """.split()
)

LEGACY_MCODE_TRANSLATIONS = [
    (re.compile(r"(?i)\bqualify-m10\b"), "qualify-promotion-quality"),
    (re.compile(r"(?i)\bqualify-m11\b"), "qualify-consistency"),
    (re.compile(r"(?i)\bbenchmark-m11\b"), "benchmark-qualification"),
    (re.compile(r"(?i)\bm10-qualification\b"), "promotion-qualification"),
    (re.compile(r"(?i)\bm11-qualification\b"), "consistency-qualification"),
    (
        re.compile(r"(?i)\bscripts/benchmark-budgets/m11\.yaml\b"),
        "scripts/benchmark-budgets/qualification.yaml",
    ),
    (re.compile(r"\bM11_BENCH_TIMEOUT\b"), "QUALIFICATION_BENCH_TIMEOUT"),
]


def _mcode_prefix_replacement(match):
    label = match.group(1).strip()
    if label.lower() in PROCESS_LABELS:
        return ""
    tokens = [part for part in re.split(r"\s*/\s*", label) if part]
    if tokens and all(
        len(part) <= 5 and part.lower() not in COMMON_WORDS for part in tokens
    ):
        return ""
    return f"{label}: "


FILTER_RULES = [
    # Internal archive and local workspace paths.
    (re.compile(r"\bdocs/audits(?:/[^\s)\],;:'\"]*)?"), ""),
    (
        re.compile(
            r"(?<![A-Za-z0-9])/(?:tmp/sandman[A-Za-z0-9._/-]*|"
            r"home/[^\s)\],;:'\"]+|Users/[^\s)\],;:'\"]+|"
            r"var/folders/[^\s)\],;:'\"]+)"
        ),
        "",
    ),
    # Ephemeral worktree/subagent/process narration.
    (re.compile(r"(?i)\bsub-?agents?\b"), ""),
    (
        re.compile(
            r"(?i)\bshared\s+(?:M\d+\s+)?worktree"
            r"(?:\s+with\s+uncommitted\s+sibling\s+edits?)?\b"
        ),
        "",
    ),
    (re.compile(r"(?i)\b(?:sub-?agent|worktree)\s*/\s*branch(?:\s+names?)?\b"), ""),
    (re.compile(r"(?i)\buncommitted\s+sibling\s+edits?\b"), ""),
    (re.compile(r"(?i)\bsibling\s+edits?\b"), ""),
    (re.compile(r"(?i)\bhost-specific\s+captures?\b"), ""),
    (re.compile(r"(?i)\btask-scoped\s+(?:narration|notes?|status)\b"), ""),
    (re.compile(r"(?i)\bcommit-range\s+notes?\b"), ""),
    (re.compile(r"(?i)\bstatus\s+tracker\b"), ""),
    (re.compile(r"(?i)\bworktree\s+narration\b"), ""),
    (re.compile(r"(?i)\b(?:task|epic)\s+(?:owner|owns|label|labels|scoped)\b"), ""),
    (re.compile(r"(?i)\bnot\s+edited\s+here\s+because\s+this\s+task\b"), ""),
    # Sprint/wave/batch/finding-phase process labels.
    (re.compile(r"(?i)\b(?:sprint|wave)[-_ ]?\d+(?:\s*[-–—]\s*\d+)?\b"), ""),
    (re.compile(r"(?i)\b(?:api|reviewer|implementation)\s+batch\s+\d+\s*:\s*"), ""),
    (re.compile(r"(?i)\breviewer\s+batch\s+B\s*:\s*"), ""),
    (re.compile(r"\bBatch B\b"), ""),
    (re.compile(r"(?i)\bP[12]\s+(?:phase|prompt|batch|milestone)\b"), ""),
    (re.compile(r"(?i)\b(?:phase|stage)\s+P[12]\b"), ""),
    (re.compile(r"(?i)\bq9y[a-z0-9_-]*\b"), ""),
    (re.compile(r"(?i)\b[A-Za-z0-9_]+_[abc]\d+(?:_[abc]\d+)*_test\.go\b"), ""),
    (re.compile(r"(?i)\b[A-Za-z0-9_]+_p[12](?:_test)?\.go\b"), ""),
    # Audit-round ordinals and related development artifacts.
    (
        re.compile(
            r"(?i)\b(?:first|second|third|fourth|fifth|sixth)"
            r"(?:\s*/\s*(?:first|second|third|fourth|fifth|sixth))+\s+audit\b"
        ),
        "",
    ),
    (
        re.compile(
            r"(?i)(?<![A-Za-z0-9_./-])(?:first|second|third|fourth|fifth|sixth)"
            r"[-_ ]audit\b"
            r"(?:\s+and\s+(?:milestone|planning|process|bead))?\b"
            r"(?:\s+(?:qualification|release|audit|findings?|evidence|verification|"
            r"acceptance|scope|recheck|post-implementation|fixtures?|docs?|documents?|"
            r"reports?|work|rounds?|gates?|operations|baselines?|items?)\b"
            r"(?:\s*/\s*(?:qualification|release|audit|findings?|evidence|verification|"
            r"acceptance|scope|recheck|post-implementation|fixtures?|docs?|documents?|"
            r"reports?|work|rounds?|gates?|operations|baselines?|items?)\b)*){0,4}"
            r"(?:\s+[ABC](?:1[0-2]|[1-9])(?:\s*[-–—]\s*(?:[ABC])?(?:1[0-2]|[1-9]))?)?"
        ),
        "",
    ),
    (
        re.compile(
            r"(?i)[A-Za-z0-9_./-]*(?:first|second|third|fourth|fifth|sixth)"
            r"[-_ ]audit[A-Za-z0-9_./-]*"
        ),
        "",
    ),
    (
        re.compile(
            r"(?i)\b(?:Test|Benchmark)(?:Second|Third|Fourth|Fifth|Sixth)"
            r"Audit[A-Za-z0-9_]*\b"
        ),
        "",
    ),
    (re.compile(r"(?i)\b(?:second|third|fourth|fifth|sixth)_audit_[A-Za-z0-9_]+\b"), ""),
    (re.compile(r"(?i)\baudit[- ]rounds?\b"), ""),
    (
        re.compile(
            r"(?i)\baudit[- ](?:recheck|derived|terminology|inventory|sign-?off|"
            r"scope|documents?)\b"
        ),
        "",
    ),
    (
        re.compile(
            r"(?i)\baudit\s+and\s+(?:planning|milestone|process|bead)"
            r"(?:\s+records?)?\b"
        ),
        "",
    ),
    (re.compile(r"(?i)\bpost-implementation\s+recheck\b"), ""),
    (re.compile(r"(?i)\baudit\s+and\s+milestone\b"), ""),
    (re.compile(r"(?i)\bfinding-resolution(?:[- ][A-Za-z0-9]+)*\b"), ""),
    (re.compile(r"(?i)\bmilestone[- ]coded\b"), ""),
    (re.compile(r"(?i)\bmilestone\s+(?:codes?|tags?|labels?|markers?)\b"), ""),
    # Milestone/gate codes and their legacy command names.
    *LEGACY_MCODE_TRANSLATIONS,
    (
        re.compile(
            r"(?i)(?<![A-Za-z0-9])M(?:1[0-4]|[1-9])\s+([A-Za-z0-9/]+)\s*:\s*"
        ),
        _mcode_prefix_replacement,
    ),
    (re.compile(r"(?i)(?<![A-Za-z0-9])M(?:1[0-4]|[1-9])\s*:\s*"), ""),
    (
        re.compile(
            r"(?i)(?<![A-Za-z0-9])M(?:1[0-4]|[1-9])\s+"
            r"(?:designs?|docs?|documentation|evidence|qualification|gates?|"
            r"milestones?|audit)\b"
        ),
        "",
    ),
    (re.compile(r"(?<![A-Za-z0-9])M(?:1[0-4]|[1-9])(?:[-_][A-Za-z0-9]+)+"), ""),
    (re.compile(r"(?i)\bm(?:10|11|13|14)-\*"), ""),
    (re.compile(r"(?i)\bm(?:10|11|13|14)[-_]"), ""),
    (re.compile(r"(?<![A-Za-z0-9])M(?:1[0-4]|[1-9])(?![A-Za-z0-9])"), ""),
    (re.compile(r"(?<![A-Za-z0-9])m(?:10|11|13|14)(?![A-Za-z0-9])"), ""),
    # Legacy tracker identifiers and metadata.
    (
        re.compile(
            r"(?i)\bimplements\s+beads?\b(?:\s+(?:sandman-)?[A-Za-z0-9_.-]+)?"
        ),
        "",
    ),
    (re.compile(r"(?i)\b(?:bead|beads)\s*:\s*"), ""),
    (
        re.compile(
            r"(?i)\b(?:bead|beads)\s+(?:id\s+)?(?:sandman-)?[A-Za-z0-9]+(?:\.[0-9]+)*"
        ),
        "",
    ),
    (re.compile(r"(?i)\bbeads?\b"), ""),
    (
        re.compile(
            r"(?<![A-Za-z0-9])sandman-(?:ax-artifact-smoke|sb054|[a-z0-9]{3,4})"
            r"(?:\.[0-9]+)*(?![A-Za-z0-9_-])"
        ),
        "",
    ),
    # Finding/phase/batch labels (product false positives are protected above).
    (
        re.compile(
            r"\b(?:A|B|C)(?:1[0-2]|[1-9])\s*[-–—]\s*(?:A|B|C)?(?:1[0-2]|[1-9])\b"
        ),
        "",
    ),
    (re.compile(r"(?i)\bfindings?\s+(?:A|B|C)(?:1[0-2]|[1-9])\b"), ""),
    (re.compile(r"(?i)\b(?:audit|fixtures?)\s+(?:A|B|C)(?:1[0-2]|[1-9])\b"), ""),
    (re.compile(r"\([ABC](?:1[0-2]|[1-9])\)"), ""),
    (
        re.compile(
            r"#[^\s)\]]*(?<![A-Za-z0-9])[abc](?:1[0-2]|[1-9])(?![A-Za-z0-9])"
        ),
        "",
    ),
    (
        re.compile(
            r"(?i)\b(?:pending|owner|owners|owned\s+by|cleanup|tracked\s+in)\s+"
            r"[ABC](?:1[0-2]|[1-9])(?:\s*/\s*[ABC](?:1[0-2]|[1-9]))*\b"
        ),
        "",
    ),
    (
        re.compile(
            r"(?i)\b[ABC](?:1[0-2]|[1-9])"
            r"(?:\s*/\s*[ABC](?:1[0-2]|[1-9]))*\s+"
            r"(?:owner|owners|batch|batches|cleanup|milestones?)\b"
        ),
        "",
    ),
    (re.compile(r"\bD3\b"), ""),
    # Development-process tracker wording.
    (
        re.compile(
            r"(?i)\bprivate\s+tracker(?:\s+(?:ids?|identifiers?|references?))?\b"
        ),
        "",
    ),
    (re.compile(r"(?i)\btracker\s+(?:ids?|identifiers?)\b"), ""),
    (
        re.compile(
            r"(?i)\bdevelopment\s+(?:process|history|batch|batches|notes?)\b"
        ),
        "",
    ),
    (re.compile(r"(?i)\bplanning\s+(?:records?|process|notes?)\b"), ""),
    (re.compile(r"(?i)\bengineering\s+archive\b"), ""),
    (re.compile(r"(?i)\bimplementation\s+milestones?\b"), ""),
]


def _protect_terms(text):
    saved = []

    def replace(match):
        saved.append(match.group(0))
        return f"{PUA_START}{len(saved) - 1}{PUA_END}"

    protected = text
    for pattern in PROTECTED_PATTERNS:
        protected = pattern.sub(replace, protected)
    return protected, saved


def _restore_terms(text, saved):
    def replace(match):
        idx = int(match.group(1))
        if 0 <= idx < len(saved):
            return saved[idx]
        return match.group(0)

    return PLACEHOLDER_RE.sub(replace, text)


def _cleanup_filtered_text(text):
    text = re.sub(r"\s+", " ", text).strip()
    text = re.sub(r"\s+([,.;:!?])", r"\1", text)
    text = re.sub(r"([,;:])(?:\s*[,;:])+", r"\1", text)
    text = re.sub(r"\(\s*[-–—/,;:]?\s*\)", "", text)
    text = re.sub(r"\[\s*[-–—/,;:]?\s*\]", "", text)
    text = re.sub(r"`\s*`", "", text)
    text = re.sub(r"(?<=\s)/(?=\s|$|[.,;:])", "", text)
    text = re.sub(r"(?<=\s)[,;:]+(?=\s|$)", "", text)
    text = re.sub(r"^[\s,;:/–—-]+", "", text)
    text = re.sub(r"[\s,;:/–—-]+$", "", text)
    previous = None
    while previous != text:
        previous = text
        clause = re.search(r"(?i)(?:,|;|\band\b)\s+([^,;]+)$", text)
        if clause and _is_process_only(clause.group(1)):
            text = text[: clause.start()].rstrip()
        text = re.sub(
            r"(?i)(?:\s*[,;]\s*|\s+(?:and|or|for|with|from|to|of|in|on|by|at|as|via|plus)\s*)$",
            "",
            text,
        )
        text = re.sub(r"^[\s,;:/–—-]+|[\s,;:/–—-]+$", "", text)
    text = re.sub(r"\s+", " ", text).strip()
    return text


def _is_process_only(text):
    if PLACEHOLDER_RE.search(text):
        return False
    tokens = [token.lower() for token in re.findall(r"[A-Za-z0-9]+", text)]
    if not tokens:
        return True
    meaningful = [
        token
        for token in tokens
        if not token.isdigit() and token not in PROCESS_WORDS
    ]
    return not meaningful


def filter_internal_terminology(text):
    """Deterministically remove internal development/process terminology.

    Returns "" when the text was entirely internal development narration so
    callers can omit the entry instead of rendering an empty or awkward note.
    """
    protected, saved = _protect_terms(text)
    filtered = protected
    for pattern, replacement in FILTER_RULES:
        filtered = pattern.sub(replacement, filtered)
    if filtered == protected:
        return text
    filtered = _cleanup_filtered_text(filtered)
    if not filtered or _is_process_only(filtered):
        return ""
    restored = _restore_terms(filtered, saved)
    return " ".join(restored.split())


def user_facing_text(text):
    """Single hook for all user-facing note text.

    Classification and rendering call this function before emitting text, so
    terminology or redaction rules can be applied here without changing the
    classifier, section layout, or report rendering. Development-history
    terminology is filtered according to docs/documentation-conventions.md;
    product audit semantics and technical content are preserved.
    """
    cleaned = []
    for ch in str(text):
        if ch in "\r\n\t":
            cleaned.append(" ")
        elif ord(ch) < 32 or ord(ch) == 127:
            continue
        else:
            cleaned.append(ch)
    normalized = " ".join("".join(cleaned).split())
    return filter_internal_terminology(normalized)


TABLE_SEPARATOR_RE = re.compile(
    r"^\s*\|?(?:\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$"
)
HEADING_RE = re.compile(r"^(#{1,6}\s+)(.*)$")
LIST_ITEM_RE = re.compile(r"^(\s*(?:[-*+]|\d+\.)\s+)(.*)$")
QUOTE_RE = re.compile(r"^(\s*>\s?)(.*)$")


def _filter_table_row(line):
    stripped = line.strip()
    leading_ws = line[: len(line) - len(line.lstrip())]
    parts = stripped.split("|")
    out = []
    for idx, part in enumerate(parts):
        if (idx == 0 or idx == len(parts) - 1) and not part.strip():
            out.append(part)
            continue
        cleaned = user_facing_text(part.strip())
        if not cleaned:
            cleaned = "-"
        out.append(f" {cleaned} ")
    return leading_ws + "|".join(out).strip()


def user_facing_markdown(markdown):
    """Single hook for pre-rendered user-facing Markdown blocks.

    Qualification notes and verified-combinations summaries keep their table,
    heading, list, and paragraph layout; development-history terminology is
    filtered line-by-line without changing classification or section ordering.
    """
    text = str(markdown).replace("\r\n", "\n").replace("\r", "\n")
    out = []
    for line in text.split("\n"):
        if not line.strip():
            out.append("")
            continue
        heading = HEADING_RE.match(line)
        if heading:
            cleaned = user_facing_text(heading.group(2))
            if cleaned:
                out.append(heading.group(1) + cleaned)
            continue
        if TABLE_SEPARATOR_RE.match(line):
            out.append(line)
            continue
        if line.lstrip().startswith("|") and "|" in line.lstrip()[1:]:
            out.append(_filter_table_row(line))
            continue
        item = LIST_ITEM_RE.match(line)
        if item:
            cleaned = user_facing_text(item.group(2))
            if cleaned:
                out.append(item.group(1) + cleaned)
            continue
        quote = QUOTE_RE.match(line)
        if quote:
            cleaned = user_facing_text(quote.group(2))
            if cleaned:
                out.append(quote.group(1) + cleaned)
            elif not quote.group(2).strip():
                out.append(quote.group(1))
            continue
        leading_ws = line[: len(line) - len(line.lstrip())]
        cleaned = user_facing_text(line.strip())
        if cleaned:
            out.append(leading_ws + cleaned)
    return "\n".join(out)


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
    """Return (category, summary) for one commit deterministically.

    A summary that filters down to nothing (entirely internal development
    narration) is omitted from the user-facing sections as ``skip``; the full
    compare link still exposes the raw history.
    """
    body = body or ""
    files = [path for path in (files or []) if path]
    summary = display_summary(subject, body)

    def result(category):
        if not summary:
            return "skip", ""
        return category, summary

    # 1. Explicit commit-message trailer override.
    trailer_category = None
    for match in TRAILER_CATEGORY_RE.finditer(body):
        trailer_category = normalize_category(match.group(1), f"commit {sha[:12]}")
    if trailer_category is not None:
        return result(trailer_category)

    # 2. Breaking changes and compatibility/migration surfaces.
    match = CONVENTIONAL_RE.match(subject)
    if match:
        scope = (match.group("scope") or "").lower()
        scopes = [part.strip() for part in re.split(r"[,/]", scope) if part.strip()]
        if match.group("bang") or any(s in COMPAT_SCOPES for s in scopes):
            return result("compatibility-migrations")
    if BREAKING_FOOTER_RE.search(body):
        return result("compatibility-migrations")
    if any(is_compat_path(path) for path in files):
        return result("compatibility-migrations")

    # 3. Docs/test-only commits stay out of user-facing sections.
    if files and all(is_docs_or_test_path(path) for path in files):
        return "skip", summary

    # 4. Conventional commit type rules.
    if match:
        commit_type = match.group("type").lower()
        mapped = TYPE_CATEGORIES.get(commit_type)
        if mapped is not None:
            return result(mapped)

    # 5. Operational-path and subject fallback rules.
    if any(is_operational_path(path) for path in files):
        return result("operational-changes")
    if re.search(r"(?i)\b(fix|fixes|fixed|correct|corrects|bug|bugs)\b", subject):
        return result("correctness-fixes")
    if re.match(
        r"(?i)^(add|adds|added|implement|implements|introduce|introduces|support|supports|new)\b",
        subject,
    ):
        return result("new-functionality")
    if re.match(
        r"(?i)^(remove|removes|deprecate|deprecates|drop|drops|rename|renames)\b",
        subject,
    ):
        return result("compatibility-migrations")
    return result("operational-changes")


def display_summary(subject, body):
    raw = None
    for match in TRAILER_SUMMARY_RE.finditer(body or ""):
        raw = match.group(1)
    if raw is None:
        match = CONVENTIONAL_RE.match(subject)
        raw = match.group("desc") if match else subject
    return user_facing_text(raw)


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
        rendered_entries = 0
        for entry in entries:
            subject = user_facing_text(entry["summary"])
            if not subject:
                continue
            rendered_entries += 1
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
                if limitation:
                    lines.append(f"- {limitation}")
            if not rendered_entries and not report_limitations:
                lines.append("No known limitations are recorded for this release.")
        elif not rendered_entries:
            lines.append("No changes recorded.")
        lines.append("")

        if key == "compatibility-migrations" and qualification_markdown:
            demoted = demote_headings(user_facing_markdown(qualification_markdown), 2)
            if demoted.strip():
                lines.extend(demoted.rstrip("\n").splitlines())
                lines.append("")

    add_section("Verified configurations")
    if verified_markdown:
        filtered_verified = user_facing_markdown(verified_markdown)
        if filtered_verified.strip():
            lines.extend(filtered_verified.rstrip("\n").splitlines())
        else:
            lines.append("No verified configurations are recorded for this release.")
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
            cleaned = user_facing_text(str(label))
            if cleaned:
                labels.append(cleaned)
        if labels:
            lines.append("Required compatibility checks missing: " + ", ".join(labels) + ".")
    error = report.get("error")
    if error:
        cleaned = user_facing_text(error)
        if cleaned:
            lines.append("Compatibility verification error: " + cleaned + ".")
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

    filter_cases = [
        ("M11: add streaming output", "add streaming output"),
        ("M11 add bounded stream cache", "add bounded stream cache"),
        ("qualify-m10 aggregate gates", "qualify-promotion-quality aggregate gates"),
        (
            "sandman-l9m: define Broker adapter boundary",
            "define Broker adapter boundary",
        ),
        ("Fix backup restore (sandman-4c0g.14.7)", "Fix backup restore"),
        ("Address fourth-audit finding C3 during restore", "Address during restore"),
        ("Update fourth-audit qualification evidence docs", ""),
        ("Shared subagent worktree at /tmp/sandman-fifth-i7", ""),
        (
            "Add fourth-audit verification/evidence index and C1-C8 fixture map",
            "",
        ),
        ("Add M10 qualification gate and update invariants/evidence", ""),
        ("reviewer batch B: 12 smaller fixes", ""),
        (
            "Document mutation audit trail and promotion audit manifest",
            "Document mutation audit trail and promotion audit manifest",
        ),
        (
            "Document sandman-auth and sandman-worker-v0.3.67",
            "Document sandman-auth and sandman-worker-v0.3.67",
        ),
        (
            "Support B2 Backblaze and P1 priority tiers",
            "Support B2 Backblaze and P1 priority tiers",
        ),
        ("Preserve M1/M2 fixture payload", "Preserve M1/M2 fixture payload"),
        (
            "wire M11 deep-check, property, compatibility, and benchmark gates",
            "wire deep-check, property, compatibility, and benchmark gates",
        ),
    ]
    for raw, want in filter_cases:
        got = user_facing_text(raw)
        if got != want:
            fail(
                f"self-check: filtered text for {raw!r} is {got!r}, want {want!r}"
            )

    got_category, got_summary = classify_commit(
        "eeeeeee",
        "Update fourth-audit qualification evidence docs",
        "",
        ["scripts/x.sh"],
    )
    if (got_category, got_summary) != ("skip", ""):
        fail(
            "self-check: internal-only summary was not omitted: "
            f"{got_category!r}, {got_summary!r}"
        )

    filtered_markdown = user_facing_markdown(
        "## M11 fourth-audit notes\n\n"
        "| Scenario | Error |\n"
        "| --- | --- |\n"
        "| `previous-release-to-current` | failed at /tmp/sandman-fifth-i7 "
        "with sandman-4c0g.14.7 |\n\n"
        "- M10: status `pass`\n"
    )
    for forbidden in ("M11", "M10", "fourth-audit", "sandman-4c0g", "/tmp/sandman"):
        if forbidden in filtered_markdown:
            fail(
                "self-check: markdown filter leaked internal term "
                f"{forbidden!r}: {filtered_markdown!r}"
            )
    for required in (
        "| Scenario | Error |",
        "| --- | --- |",
        "`previous-release-to-current`",
        "- status `pass`",
    ):
        if required not in filtered_markdown:
            fail(
                "self-check: markdown filter removed user-facing content "
                f"{required!r}: {filtered_markdown!r}"
            )

    groups = {key: [] for key, _ in SECTIONS}
    groups["new-functionality"].append(
        {"sha": "1111111111111111111111111111111111111111", "summary": "add streaming output"}
    )
    groups["new-functionality"].append(
        {"sha": "5555555555555555555555555555555555555555", "summary": "M11 add bounded stream cache"}
    )
    groups["operational-changes"].append(
        {"sha": "3333333333333333333333333333333333333333", "summary": "M11: update docs"}
    )
    groups["known-limitations"].append(
        {"sha": "2222222222222222222222222222222222222222", "summary": "GPU path remains unverified"}
    )
    groups["known-limitations"].append(
        {"sha": "4444444444444444444444444444444444444444", "summary": "fourth-audit qualification evidence docs"}
    )
    report = {
        "format": "sandman-verified-combinations",
        "status": "pass",
        "missingRequiredScenarios": [],
        "error": "failed in /tmp/sandman-fifth-i7/report.json (sandman-4c0g.14.7)",
    }
    rendered = render_notes(
        groups,
        "## Feature qualification changes\n\n### M10 notes\n\nNo declared qualification level changes.\n",
        "### Verified compatibility combinations\n\n- status: `pass`\n- note: M14 qualification evidence\n",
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
    for forbidden in ("M11", "M10", "M14", "fourth-audit", "sandman-4c0g", "/tmp/sandman"):
        if forbidden in rendered:
            fail(f"self-check: rendered notes leaked internal term {forbidden!r}")
    if "add bounded stream cache" not in rendered:
        fail("self-check: translated feature entry missing from rendered notes")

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
