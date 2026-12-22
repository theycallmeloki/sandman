#!/usr/bin/env bash
# Validate the capability support matrix (docs/capability-support-matrix.json)
# against docs/reference/capability-support-matrix-schema.md and regenerate the
# derived human-readable matrix view (docs/reference/capability-support-matrix.md).
#
# Static, offline, and bounded: reads files only; no network, Docker, cluster,
# or test execution. Diagnostics use file:field: rule form.
#
# Usage:
#   scripts/check-capability-support-matrix.sh [--check|--write]
#       [--matrix FILE] [--doc FILE] [--registry FILE] [--repo-root DIR]
#       [--skip-doc-check]
#
# Modes:
#   --check           validate the matrix and fail when the generated Markdown
#                     view is missing or stale (default)
#   --write           validate the matrix and write the generated Markdown view
#
# Options:
#   --matrix FILE     matrix JSON (default: docs/capability-support-matrix.json)
#   --doc FILE        generated Markdown view
#                     (default: docs/reference/capability-support-matrix.md)
#   --registry FILE   qualification registry
#                     (default: docs/qualification-registry.json under repo root)
#   --repo-root DIR   repository root used to resolve cited paths
#   --skip-doc-check  validate the matrix only; do not check the Markdown view
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

MODE="check"
MATRIX="docs/capability-support-matrix.json"
DOC="docs/reference/capability-support-matrix.md"
REGISTRY=""
SKIP_DOC_CHECK=0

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
    --matrix)
      [ "$#" -ge 2 ] || { echo "check-capability-support-matrix: --matrix requires a path" >&2; exit 2; }
      MATRIX="$2"
      shift 2
      ;;
    --matrix=*)
      MATRIX="${1#--matrix=}"
      shift
      ;;
    --doc)
      [ "$#" -ge 2 ] || { echo "check-capability-support-matrix: --doc requires a path" >&2; exit 2; }
      DOC="$2"
      shift 2
      ;;
    --doc=*)
      DOC="${1#--doc=}"
      shift
      ;;
    --registry)
      [ "$#" -ge 2 ] || { echo "check-capability-support-matrix: --registry requires a path" >&2; exit 2; }
      REGISTRY="$2"
      shift 2
      ;;
    --registry=*)
      REGISTRY="${1#--registry=}"
      shift
      ;;
    --repo-root)
      [ "$#" -ge 2 ] || { echo "check-capability-support-matrix: --repo-root requires a path" >&2; exit 2; }
      REPO_ROOT="$2"
      shift 2
      ;;
    --repo-root=*)
      REPO_ROOT="${1#--repo-root=}"
      shift
      ;;
    --skip-doc-check)
      SKIP_DOC_CHECK=1
      shift
      ;;
    -h|--help)
      sed -n '2,27p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "check-capability-support-matrix: unknown argument: $1 (try --help)" >&2
      exit 2
      ;;
  esac
done

command -v python3 >/dev/null 2>&1 || {
  echo "check-capability-support-matrix: python3 is required" >&2
  exit 2
}

[ -d "$REPO_ROOT" ] || {
  echo "check-capability-support-matrix: repo root is not a directory: $REPO_ROOT" >&2
  exit 2
}
REPO_ROOT="$(cd "$REPO_ROOT" && pwd)"

case "$MATRIX" in
  /*) ;;
  *) MATRIX="$REPO_ROOT/$MATRIX" ;;
esac
case "$DOC" in
  /*) ;;
  *) DOC="$REPO_ROOT/$DOC" ;;
esac
if [ -z "$REGISTRY" ]; then
  REGISTRY="$REPO_ROOT/docs/qualification-registry.json"
else
  case "$REGISTRY" in
    /*) ;;
    *) REGISTRY="$REPO_ROOT/$REGISTRY" ;;
  esac
fi

exec python3 - "$MODE" "$MATRIX" "$DOC" "$REGISTRY" "$REPO_ROOT" "$SKIP_DOC_CHECK" <<'PY'
import html
import json
import os
import posixpath
import re
import sys
import unicodedata
import urllib.parse

mode, matrix_path, doc_path, registry_path, repo_root, skip_doc_check = sys.argv[1:7]
skip_doc_check = skip_doc_check == "1"
repo_root = os.path.abspath(repo_root)

MATURITY_RANK = {"Design": 0, "Experimental": 1, "Preview": 2, "Stable": 3}
MATURITY_LABELS = set(MATURITY_RANK)
AUTHORITY_BAD_LABELS = {"Historical", "Generated"}
ENV_KINDS = {"platform", "deployment-shape", "storage", "transport", "runtime"}
ENV_STATUSES = {"supported", "limited", "unverified", "unsupported"}
SEVERITIES = {"blocking", "limitation", "caveat"}
DURABILITIES = {"durable", "rebuildable", "ephemeral", "none"}
SURFACES = {
    "http-api",
    "cli",
    "json-contracts",
    "persisted-state",
    "worker-protocol",
    "config",
    "events",
    "metrics",
    "sdk",
}
SUPPORT_WINDOWS = {"supported-release-window", "current-release-only", "none"}
MIGRATION_PATHS = {"required", "documented-when-feasible", "none"}
EVIDENCE_KINDS = {
    "doc",
    "schema",
    "adr",
    "test",
    "benchmark",
    "script",
    "gate",
    "ci",
    "baseline",
}
EXECUTABLE_KINDS = {"test", "benchmark", "script", "gate", "ci", "baseline"}
ACTIVATION_MODES = {"default", "opt-in", "test-only", "none"}
KEBAB_RE = re.compile(r"^[a-z0-9]+(?:-[a-z0-9]+)*$")
STATUS_RE = re.compile(
    r"^Status:[ \t]+(Stable|Preview|Experimental|Design|Historical|Generated)([ \t]+[—-].*)?$"
)
SCHEME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9+.-]*:")
FENCE_RE = re.compile(r"^\s*(`{3,}|~{3,})")
ATX_RE = re.compile(r"^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$")
SETEXT_RE = re.compile(r"^ {0,3}(=+|-+)[ \t]*$")
MARKDOWN_LINK_RE = re.compile(
    r"!?\[[^\]]*\]\(([^)\s]+)(?:\s+(?:\"[^\"]*\"|'[^']*'))?\)"
)
INLINE_LINK_ANCHOR_RE = re.compile(r"\]\(#([^)\s]+)\)")

errors = []


def add(field, message):
    errors.append((field, message))


def nonempty_str(value):
    return isinstance(value, str) and bool(value.strip())


def is_str_list(value, allow_empty=True):
    if not isinstance(value, list):
        return False
    if not allow_empty and not value:
        return False
    return all(isinstance(item, str) and item.strip() for item in value)


def check_object(value, field):
    if not isinstance(value, dict):
        add(field, "must be an object")
        return False
    return True


def check_fields(obj, allowed, field):
    for key in obj:
        if key not in allowed:
            add(f"{field}.{key}", "unknown field")


def check_required(obj, required, field):
    for key in required:
        if key not in obj:
            add(f"{field}.{key}", "missing required field")


def split_target(target):
    if "#" in target:
        path, anchor = target.split("#", 1)
        return path, anchor
    return target, None


def path_within_repo(rel):
    if not isinstance(rel, str) or not rel.strip():
        return False
    if rel.startswith("/") or rel.startswith("\\") or "\\" in rel:
        return False
    if SCHEME_RE.match(rel) or rel.startswith("//"):
        return False
    norm = posixpath.normpath(rel)
    if norm == "." or norm == ".." or norm.startswith("../"):
        return False
    full = os.path.abspath(os.path.join(repo_root, norm))
    root_abs = os.path.abspath(repo_root)
    try:
        if os.path.commonpath([full, root_abs]) != root_abs:
            return False
    except ValueError:
        return False
    return True


def fenced_flags(lines):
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
                    if re.match(
                        r"^\s*" + re.escape(marker[0]) + r"{" + str(len(marker)) + r",}\s*$",
                        line,
                    ):
                        fence = None
            continue
        m = FENCE_RE.match(line)
        if m:
            marker = m.group(1)
            fence = (marker[0], len(marker))
            flags[i] = True
    return flags


def heading_plain_text(raw):
    spans = []

    def keep(span):
        spans.append(span.group(2))
        return f"\x00{len(spans) - 1}\x00"

    text = re.sub(r"(`+)(.*?)\1", keep, raw, flags=re.S)
    text = re.sub(r"!\[([^\]]*)\]\([^)]*\)", r"\1", text)
    text = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", text)
    text = re.sub(r"<[^>]+>", "", text)
    text = re.sub(r"\\([\\`*_{}\[\]()#+\-.!&])", r"\1", text)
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


def markdown_anchors(lines):
    flags = fenced_flags(lines)
    slugs = set()
    occurrences = {}
    i = 0
    while i < len(lines):
        if flags[i]:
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
            and not flags[i + 1]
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


def anchor_exists(full_path, anchor):
    if full_path not in anchor_cache:
        try:
            with open(full_path, encoding="utf-8", errors="ignore") as fh:
                anchor_cache[full_path] = markdown_anchors(fh.read().splitlines())
        except OSError:
            anchor_cache[full_path] = set()
    return anchor in anchor_cache[full_path]


def markdown_link_destinations(full_path):
    try:
        with open(full_path, encoding="utf-8", errors="ignore") as fh:
            text = fh.read()
    except OSError:
        return []
    lines = text.splitlines()
    flags = fenced_flags(lines)
    masked = "\n".join("" if flags[i] else line for i, line in enumerate(lines))
    masked = re.sub(
        r"<!--.*?-->",
        lambda m: "".join(ch if ch == "\n" else " " for ch in m.group(0)),
        masked,
        flags=re.S,
    )
    masked = re.sub(
        r"(`+)(.*?)\1",
        lambda m: "".join(ch if ch == "\n" else " " for ch in m.group(0)),
        masked,
        flags=re.S,
    )
    destinations = []
    for match in MARKDOWN_LINK_RE.finditer(masked):
        dest = match.group(1)
        if dest.startswith("<") and dest.endswith(">"):
            dest = dest[1:-1]
        destinations.append(dest)
    return destinations


def check_navigation_link(markdown_rel, target_rel, field):
    source = os.path.join(repo_root, markdown_rel)
    if not os.path.isfile(source):
        add(field, f"navigation document is missing: {markdown_rel}")
        return
    target = os.path.abspath(os.path.join(repo_root, posixpath.normpath(target_rel)))
    bad_anchor = None
    for dest in markdown_link_destinations(source):
        if SCHEME_RE.match(dest) or dest.startswith("//") or dest.startswith("#"):
            continue
        path, anchor = split_target(dest)
        path = urllib.parse.unquote(path)
        if not path or path.startswith("/") or path.startswith("\\") or "\\" in path:
            continue
        candidate = os.path.abspath(os.path.join(os.path.dirname(source), path))
        try:
            if os.path.commonpath([candidate, repo_root]) != repo_root:
                continue
        except ValueError:
            continue
        if os.path.normcase(candidate) == os.path.normcase(target):
            if anchor is None or anchor_exists(candidate, anchor):
                return
            bad_anchor = dest
    if bad_anchor is not None:
        add(
            field,
            f"link to the capability support matrix view has an unresolved heading anchor: {bad_anchor}",
        )
        return
    add(field, f"must link to the capability support matrix view: {target_rel}")


def check_link_path(value, field, markdown_required=False, under_adr=False):
    if not isinstance(value, str) or not value.strip():
        add(field, "must be a non-empty repo-relative path")
        return None
    path, anchor = split_target(value)
    if not path_within_repo(path):
        add(field, f"path must be repo-relative and inside the repository: {value!r}")
        return None
    full = os.path.join(repo_root, posixpath.normpath(path))
    if not os.path.exists(full):
        add(field, f"path does not exist: {path}")
        return None
    if markdown_required and not path.endswith(".md"):
        add(field, f"must be a Markdown path: {path}")
    if under_adr and (not path.startswith("docs/adr/") or not path.endswith(".md")):
        add(field, f"must be a Markdown path under docs/adr/: {path}")
    if anchor is not None:
        if not path.endswith(".md"):
            add(field, f"heading anchor requires a Markdown target: {value!r}")
        else:
            if not anchor or not anchor_exists(full, anchor):
                add(field, f"heading anchor does not resolve: {value!r}")
    return path


def status_label(full_path):
    try:
        with open(full_path, encoding="utf-8") as fh:
            lines = fh.read().splitlines()
    except OSError as exc:
        return None, f"cannot read authority document: {exc}"
    flags = fenced_flags(lines)
    found = []
    for i, line in enumerate(lines):
        if flags[i]:
            continue
        if line.startswith("Status:"):
            found.append(line.rstrip("\r"))
    if len(found) != 1:
        return None, f"authority document must carry exactly one canonical inline Status: line, found {len(found)}"
    m = STATUS_RE.match(found[0])
    if not m:
        return None, f"authority document Status: line is not canonical: {found[0]!r}"
    return m.group(1), None


def check_evidence_path(value, field, require_file=True):
    if not isinstance(value, str) or not value.strip():
        add(field, "must be a non-empty repo-relative path")
        return None
    path, anchor = split_target(value)
    if anchor is not None:
        add(field, "evidence path must not include a heading anchor")
        return None
    if not path_within_repo(path):
        add(field, f"path must be repo-relative and inside the repository: {value!r}")
        return None
    full = os.path.join(repo_root, posixpath.normpath(path))
    if not os.path.exists(full):
        add(field, f"path does not exist: {path}")
        return None
    if require_file and not os.path.isfile(full):
        add(field, f"evidence path is not a file: {path}")
        return None
    return full


def check_bounded_command(kind, name, command):
    if kind == "benchmark":
        if "-bench" not in command or name not in command:
            return "benchmark command must be a bounded -bench selector naming the benchmark"
        return None
    if kind == "test":
        if name not in command:
            return "test command must name the cited test"
        selectors = (
            re.search(r"(^|\s)-run(=|\s)", command),
            re.search(r"(^|\s)-test\.run(=|\s)", command),
            re.search(r"(^|\s)-k(=|\s)", command),
            "::" in command,
        )
        if not any(selectors):
            return "test command must be a bounded selector (-run, -test.run, -k, or node selector), not a full suite"
        return None
    return None


try:
    with open(matrix_path, encoding="utf-8") as fh:
        doc = json.load(fh)
except Exception as exc:
    print(f"{matrix_path}:root: cannot load matrix JSON: {exc}", file=sys.stderr)
    print(
        f"check-capability-support-matrix: FAIL: 1 validation error(s) in {matrix_path}",
        file=sys.stderr,
    )
    raise SystemExit(1)

if not isinstance(doc, dict):
    add("root", "document must be a JSON object")
    doc = {}

check_fields(doc, {"schemaVersion", "kind", "capabilities"}, "root")
check_required(doc, {"schemaVersion", "kind", "capabilities"}, "root")
if doc.get("schemaVersion") != 1:
    add("schemaVersion", f"must be 1, got {doc.get('schemaVersion')!r}")
if doc.get("kind") != "sandman-capability-support-matrix":
    add("kind", f"must be 'sandman-capability-support-matrix', got {doc.get('kind')!r}")

try:
    with open(registry_path, encoding="utf-8") as fh:
        registry = json.load(fh)
except Exception as exc:
    add("qualificationRegistry", f"cannot load qualification registry {registry_path}: {exc}")
    registry = {"features": []}
registry_features = registry.get("features") if isinstance(registry, dict) else []
if not isinstance(registry_features, list):
    registry_features = []
qual_feature_ids = {
    feat.get("id")
    for feat in registry_features
    if isinstance(feat, dict) and isinstance(feat.get("id"), str)
}
qual_areas = {
    feat.get("area")
    for feat in registry_features
    if isinstance(feat, dict) and isinstance(feat.get("area"), str)
}

capabilities = doc.get("capabilities")
if not isinstance(capabilities, list) or not capabilities:
    add("capabilities", "must be a non-empty array")
    capabilities = []

TOP_FIELDS = {
    "id",
    "name",
    "area",
    "summary",
    "maturity",
    "activation",
    "supportedEnvironments",
    "knownRestrictions",
    "recoverySemantics",
    "compatibilityGuarantees",
    "trustedNetworkAssumptions",
    "testCoverage",
    "links",
}
required_top = TOP_FIELDS

seen_caps = set()
cap_records = []
referenced_features = set()

for idx, cap in enumerate(capabilities):
    label = f"capabilities[{idx}]"
    if not check_object(cap, label):
        continue
    check_fields(cap, TOP_FIELDS, label)
    check_required(cap, required_top, label)
    cap_id = cap.get("id")
    if not nonempty_str(cap_id):
        add(f"{label}.id", "must be a non-empty string")
        cap_id = f"capabilities[{idx}]"
    else:
        if not KEBAB_RE.match(cap_id):
            add(f"{label}.id", f"must be lowercase kebab-case: {cap_id!r}")
        if cap_id in seen_caps:
            add(f"{label}.id", f"duplicate capability id: {cap_id}")
        else:
            seen_caps.add(cap_id)
    label = cap_id

    if not nonempty_str(cap.get("name")):
        add(f"{label}.name", "must be a non-empty string")
    if not nonempty_str(cap.get("summary")):
        add(f"{label}.summary", "must be a non-empty string")
    area = cap.get("area")
    if not nonempty_str(area):
        add(f"{label}.area", "must be a non-empty string")
    elif area not in qual_areas:
        add(f"{label}.area", f"area {area!r} is not present in the qualification registry")
    maturity = cap.get("maturity")
    if maturity not in MATURITY_LABELS:
        add(f"{label}.maturity", f"unknown maturity {maturity!r}")
        maturity = None
    is_design = maturity == "Design"

    # activation
    activation = cap.get("activation")
    act_mode = None
    check_object(activation, f"{label}.activation")
    if isinstance(activation, dict):
        check_fields(activation, {"mode", "gate"}, f"{label}.activation")
        check_required(activation, {"mode", "gate"}, f"{label}.activation")
        act_mode = activation.get("mode")
        gate = activation.get("gate")
        if act_mode not in ACTIVATION_MODES:
            add(f"{label}.activation.mode", f"unknown activation mode {act_mode!r}")
        if gate is not None and not nonempty_str(gate):
            add(f"{label}.activation.gate", "must be a non-empty string or null")
        if act_mode in ("opt-in", "test-only") and not nonempty_str(gate):
            add(f"{label}.activation.gate", f"must be non-empty for activation mode {act_mode}")
        if act_mode in ("default", "none") and gate is not None:
            add(f"{label}.activation.gate", f"must be null for activation mode {act_mode}")
        if maturity == "Stable" and act_mode not in ("default", "opt-in"):
            add(f"{label}.activation.mode", "Stable requires default or opt-in")
        if maturity == "Preview" and act_mode not in ("default", "opt-in"):
            add(f"{label}.activation.mode", "Preview requires default or opt-in")
        if maturity == "Experimental" and act_mode not in ("opt-in", "test-only"):
            add(f"{label}.activation.mode", "Experimental requires opt-in or test-only")
        if maturity == "Design" and act_mode != "none":
            add(f"{label}.activation.mode", "Design requires mode none")
        if act_mode == "none" and maturity != "Design":
            add(f"{label}.activation.mode", "mode none is allowed only for Design")
        if act_mode == "test-only" and maturity != "Experimental":
            add(f"{label}.activation.mode", "mode test-only is allowed only for Experimental")

    # supported environments
    envs = cap.get("supportedEnvironments")
    env_ids = []
    env_refs = []
    env_entries = []
    if not isinstance(envs, list):
        add(f"{label}.supportedEnvironments", "must be an array")
        envs = []
    for eidx, env in enumerate(envs):
        efield = f"{label}.supportedEnvironments[{eidx}]"
        if not check_object(env, efield):
            continue
        check_fields(
            env, {"kind", "id", "status", "conditions", "evidenceRefs"}, efield
        )
        check_required(env, {"kind", "id", "status", "conditions", "evidenceRefs"}, efield)
        kind = env.get("kind")
        eid = env.get("id")
        status = env.get("status")
        conditions = env.get("conditions")
        refs = env.get("evidenceRefs")
        if kind not in ENV_KINDS:
            add(f"{efield}.kind", f"unknown environment kind {kind!r}")
        if not nonempty_str(eid):
            add(f"{efield}.id", "must be a non-empty string")
        else:
            if not KEBAB_RE.match(eid):
                add(f"{efield}.id", f"must be lowercase kebab-case: {eid!r}")
            if eid in env_ids:
                add(f"{efield}.id", f"duplicate environment id: {eid}")
            env_ids.append(eid)
        if status not in ENV_STATUSES:
            add(f"{efield}.status", f"unknown environment status {status!r}")
        if conditions is None:
            conditions = []
        if not is_str_list(conditions):
            add(f"{efield}.conditions", "must be an array of non-empty strings")
            conditions = []
        if status == "limited" and not conditions:
            add(f"{efield}.conditions", "limited environments require non-empty conditions")
        if refs is None:
            refs = []
        if not is_str_list(refs):
            add(f"{efield}.evidenceRefs", "must be an array of non-empty strings")
            refs = []
        if status in ("supported", "limited") and not refs:
            add(f"{efield}.evidenceRefs", "supported and limited environments require evidenceRefs")
        env_refs.append((efield, refs))
        env_entries.append((efield, status, conditions, refs))
        if maturity == "Experimental" and status == "supported":
            add(f"{efield}.status", "Experimental capabilities cannot claim a supported environment")
    if maturity == "Design" and envs:
        add(f"{label}.supportedEnvironments", "Design capabilities must have an empty supportedEnvironments array")
    if maturity in ("Stable", "Preview"):
        if not any(status in ("supported", "limited") for _, status, _, _ in env_entries):
            add(f"{label}.supportedEnvironments", f"{maturity} requires at least one supported or limited environment")
    if maturity == "Experimental":
        if not any(status == "limited" for _, status, _, _ in env_entries):
            add(f"{label}.supportedEnvironments", "Experimental requires at least one limited evaluation environment")
        if any(status == "supported" for _, status, _, _ in env_entries):
            add(f"{label}.supportedEnvironments", "Experimental must not include supported environments")

    # compatibility (parsed before restrictions to validate restriction surfaces)
    compatibility = cap.get("compatibilityGuarantees")
    comp_surfaces = set()
    check_object(compatibility, f"{label}.compatibilityGuarantees")
    if isinstance(compatibility, dict):
        cfield = f"{label}.compatibilityGuarantees"
        check_fields(
            compatibility,
            {"surfaces", "supportWindow", "migrationPath", "statement", "exceptions"},
            cfield,
        )
        check_required(
            compatibility,
            {"surfaces", "supportWindow", "migrationPath", "statement"},
            cfield,
        )
        surfaces = compatibility.get("surfaces")
        if not isinstance(surfaces, list):
            add(f"{cfield}.surfaces", "must be an array")
            surfaces = []
        for sidx, surface in enumerate(surfaces):
            if surface not in SURFACES:
                add(f"{cfield}.surfaces[{sidx}]", f"unknown surface {surface!r}")
            elif surface in comp_surfaces:
                add(f"{cfield}.surfaces[{sidx}]", f"duplicate surface {surface!r}")
            else:
                comp_surfaces.add(surface)
        support_window = compatibility.get("supportWindow")
        migration_path = compatibility.get("migrationPath")
        statement = compatibility.get("statement")
        exceptions = compatibility.get("exceptions", [])
        if support_window not in SUPPORT_WINDOWS:
            add(f"{cfield}.supportWindow", f"unknown support window {support_window!r}")
        if migration_path not in MIGRATION_PATHS:
            add(f"{cfield}.migrationPath", f"unknown migration path {migration_path!r}")
        if not nonempty_str(statement):
            add(f"{cfield}.statement", "must be a non-empty string")
        if exceptions is not None and not is_str_list(exceptions):
            add(f"{cfield}.exceptions", "must be an array of non-empty strings")
        if maturity == "Stable":
            if not surfaces:
                add(f"{cfield}.surfaces", "Stable requires non-empty surfaces")
            if support_window != "supported-release-window":
                add(f"{cfield}.supportWindow", "Stable requires supported-release-window")
            if migration_path != "required":
                add(f"{cfield}.migrationPath", "Stable requires migrationPath required")
        elif maturity == "Preview":
            if not surfaces:
                add(f"{cfield}.surfaces", "Preview requires non-empty surfaces")
            if support_window != "current-release-only":
                add(f"{cfield}.supportWindow", "Preview requires current-release-only")
            if migration_path != "documented-when-feasible":
                add(f"{cfield}.migrationPath", "Preview requires migrationPath documented-when-feasible")
        elif maturity == "Experimental":
            if support_window != "none":
                add(f"{cfield}.supportWindow", "Experimental requires supportWindow none")
            if migration_path != "none":
                add(f"{cfield}.migrationPath", "Experimental requires migrationPath none")
        elif maturity == "Design":
            if surfaces:
                add(f"{cfield}.surfaces", "Design requires an empty surfaces array")
            if support_window != "none":
                add(f"{cfield}.supportWindow", "Design requires supportWindow none")
            if migration_path != "none":
                add(f"{cfield}.migrationPath", "Design requires migrationPath none")
        if maturity in ("Experimental", "Design") and nonempty_str(statement):
            if "no compatibility guarantee applies" not in statement.lower():
                add(
                    f"{cfield}.statement",
                    f"{maturity} statement must explicitly state that no compatibility guarantee applies",
                )

    # known restrictions
    restrictions = cap.get("knownRestrictions")
    restriction_ids = []
    restriction_env_refs = []
    if not isinstance(restrictions, list):
        add(f"{label}.knownRestrictions", "must be an array")
        restrictions = []
    for ridx, restriction in enumerate(restrictions):
        rfield = f"{label}.knownRestrictions[{ridx}]"
        if not check_object(restriction, rfield):
            continue
        check_fields(
            restriction,
            {"id", "summary", "severity", "environmentIds", "surfaces", "workaround", "reference"},
            rfield,
        )
        check_required(restriction, {"id", "summary", "severity"}, rfield)
        rid = restriction.get("id")
        if not nonempty_str(rid):
            add(f"{rfield}.id", "must be a non-empty string")
        else:
            if not KEBAB_RE.match(rid):
                add(f"{rfield}.id", f"must be lowercase kebab-case: {rid!r}")
            if rid in restriction_ids:
                add(f"{rfield}.id", f"duplicate restriction id: {rid}")
            restriction_ids.append(rid)
        if not nonempty_str(restriction.get("summary")):
            add(f"{rfield}.summary", "must be a non-empty string")
        if restriction.get("severity") not in SEVERITIES:
            add(f"{rfield}.severity", f"unknown severity {restriction.get('severity')!r}")
        renvs = restriction.get("environmentIds", [])
        if renvs is None:
            renvs = []
        if not is_str_list(renvs):
            add(f"{rfield}.environmentIds", "must be an array of non-empty strings")
            renvs = []
        if len(set(renvs)) != len(renvs):
            add(f"{rfield}.environmentIds", "environmentIds must be unique")
        restriction_env_refs.append((rfield, renvs))
        rsurfaces = restriction.get("surfaces")
        if rsurfaces is not None:
            if not isinstance(rsurfaces, list):
                add(f"{rfield}.surfaces", "must be an array")
            else:
                seen_surfaces = set()
                for sidx, surface in enumerate(rsurfaces):
                    if surface not in SURFACES:
                        add(f"{rfield}.surfaces[{sidx}]", f"unknown surface {surface!r}")
                    elif surface not in comp_surfaces:
                        add(
                            f"{rfield}.surfaces[{sidx}]",
                            f"surface {surface!r} is not listed in compatibilityGuarantees.surfaces",
                        )
                    elif surface in seen_surfaces:
                        add(f"{rfield}.surfaces[{sidx}]", f"duplicate surface {surface!r}")
                    else:
                        seen_surfaces.add(surface)
        if "workaround" in restriction and not nonempty_str(restriction.get("workaround")):
            add(f"{rfield}.workaround", "must be a non-empty string")
        if "reference" in restriction:
            check_link_path(restriction.get("reference"), f"{rfield}.reference")
    if maturity in ("Preview", "Experimental") and not restrictions:
        add(f"{label}.knownRestrictions", f"{maturity} requires at least one known restriction")

    # recovery semantics
    recovery = cap.get("recoverySemantics")
    durability = None
    procedure = None
    check_object(recovery, f"{label}.recoverySemantics")
    if isinstance(recovery, dict):
        rfield = f"{label}.recoverySemantics"
        check_fields(
            recovery,
            {"durability", "crashBehavior", "restartBehavior", "recoveryProcedure"},
            rfield,
        )
        check_required(
            recovery,
            {"durability", "crashBehavior", "restartBehavior", "recoveryProcedure"},
            rfield,
        )
        durability = recovery.get("durability")
        if durability not in DURABILITIES:
            add(f"{rfield}.durability", f"unknown durability {durability!r}")
        if not nonempty_str(recovery.get("crashBehavior")):
            add(f"{rfield}.crashBehavior", "must be a non-empty string")
        if not nonempty_str(recovery.get("restartBehavior")):
            add(f"{rfield}.restartBehavior", "must be a non-empty string")
        procedure = recovery.get("recoveryProcedure")
        if procedure is not None:
            check_link_path(procedure, f"{rfield}.recoveryProcedure")
        if maturity == "Design":
            if durability != "none":
                add(f"{rfield}.durability", "Design requires durability none")
            if procedure is not None:
                add(f"{rfield}.recoveryProcedure", "Design requires recoveryProcedure null")
        if durability in ("durable", "rebuildable") and maturity in ("Stable", "Preview", "Experimental"):
            if procedure is None:
                add(
                    f"{rfield}.recoveryProcedure",
                    f"{maturity} with durability {durability} requires a non-null recoveryProcedure",
                )
        if durability == "none" or maturity == "Design":
            crash = str(recovery.get("crashBehavior", "")).lower()
            restart = str(recovery.get("restartBehavior", "")).lower()
            if "no durable" not in crash or "no durable" not in restart:
                add(
                    f"{rfield}",
                    "durability none and Design must explicitly state that no durable capability state exists in crashBehavior and restartBehavior",
                )

    # trusted network assumptions
    trust = cap.get("trustedNetworkAssumptions")
    trusted_env_refs = []
    if not isinstance(trust, list):
        add(f"{label}.trustedNetworkAssumptions", "must be an array")
        trust = []
    for tidx, assumption in enumerate(trust):
        tfield = f"{label}.trustedNetworkAssumptions[{tidx}]"
        if not check_object(assumption, tfield):
            continue
        check_fields(
            assumption,
            {"statement", "requiredControls", "residualRisk", "environmentIds"},
            tfield,
        )
        check_required(
            assumption,
            {"statement", "requiredControls", "residualRisk"},
            tfield,
        )
        if not nonempty_str(assumption.get("statement")):
            add(f"{tfield}.statement", "must be a non-empty string")
        controls = assumption.get("requiredControls")
        if not is_str_list(controls):
            add(f"{tfield}.requiredControls", "must be an array of non-empty strings (use [] when none beyond baseline)")
        if not nonempty_str(assumption.get("residualRisk")):
            add(f"{tfield}.residualRisk", "must be a non-empty string")
        tenvs = assumption.get("environmentIds", [])
        if tenvs is None:
            tenvs = []
        if not is_str_list(tenvs):
            add(f"{tfield}.environmentIds", "must be an array of non-empty strings")
            tenvs = []
        if len(set(tenvs)) != len(tenvs):
            add(f"{tfield}.environmentIds", "environmentIds must be unique")
        trusted_env_refs.append((tfield, tenvs))
    if maturity in ("Stable", "Preview", "Experimental") and not trust:
        add(f"{label}.trustedNetworkAssumptions", f"{maturity} requires at least one trusted-network assumption")

    # test coverage and evidence
    coverage = cap.get("testCoverage")
    evidence_ids = []
    executable_present = False
    feature_refs = []
    check_object(coverage, f"{label}.testCoverage")
    if isinstance(coverage, dict):
        cfield = f"{label}.testCoverage"
        check_fields(coverage, {"qualificationFeatureRefs", "evidence"}, cfield)
        check_required(coverage, {"qualificationFeatureRefs", "evidence"}, cfield)
        refs = coverage.get("qualificationFeatureRefs")
        if not isinstance(refs, list):
            add(f"{cfield}.qualificationFeatureRefs", "must be an array")
            refs = []
        for fidx, ref in enumerate(refs):
            if not nonempty_str(ref):
                add(f"{cfield}.qualificationFeatureRefs[{fidx}]", "must be a non-empty string")
                continue
            if ref in feature_refs:
                add(f"{cfield}.qualificationFeatureRefs[{fidx}]", f"duplicate qualification feature reference: {ref}")
                continue
            feature_refs.append(ref)
            if ref not in qual_feature_ids:
                add(f"{cfield}.qualificationFeatureRefs[{fidx}]", f"unknown qualification feature: {ref}")
            else:
                referenced_features.add(ref)
        evidence = coverage.get("evidence")
        if not isinstance(evidence, list):
            add(f"{cfield}.evidence", "must be an array")
            evidence = []
        if maturity != "Design" and not evidence:
            add(f"{cfield}.evidence", "evidence must be non-empty for non-Design capabilities")
        if maturity == "Design" and not evidence:
            pass
        for ev_idx, ev in enumerate(evidence):
            ev_field = f"{cfield}.evidence[{ev_idx}]"
            if not check_object(ev, ev_field):
                continue
            check_fields(
                ev,
                {"id", "kind", "path", "name", "command", "note", "caveat"},
                ev_field,
            )
            check_required(ev, {"id", "kind", "path"}, ev_field)
            eid = ev.get("id")
            kind = ev.get("kind")
            path = ev.get("path")
            if not nonempty_str(eid):
                add(f"{ev_field}.id", "must be a non-empty string")
            else:
                if not KEBAB_RE.match(eid):
                    add(f"{ev_field}.id", f"must be lowercase kebab-case: {eid!r}")
                if eid in evidence_ids:
                    add(f"{ev_field}.id", f"duplicate evidence id: {eid}")
                evidence_ids.append(eid)
            if kind not in EVIDENCE_KINDS:
                add(f"{ev_field}.kind", f"unknown evidence kind {kind!r}")
            elif kind in EXECUTABLE_KINDS:
                executable_present = True
            full = check_evidence_path(
                path,
                f"{ev_field}.path",
                require_file=kind in ("test", "benchmark"),
            )
            name = ev.get("name")
            command = ev.get("command")
            if "name" in ev and not nonempty_str(name):
                add(f"{ev_field}.name", "must be a non-empty string")
            if "command" in ev and not nonempty_str(command):
                add(f"{ev_field}.command", "must be a non-empty string")
            if "note" in ev and not nonempty_str(ev.get("note")):
                add(f"{ev_field}.note", "must be a non-empty string")
            if "caveat" in ev and not nonempty_str(ev.get("caveat")):
                add(f"{ev_field}.caveat", "must be a non-empty string")
            if kind in ("test", "benchmark"):
                if not nonempty_str(name):
                    add(f"{ev_field}.name", f"{kind} evidence requires name")
                if not nonempty_str(command):
                    add(f"{ev_field}.command", f"{kind} evidence requires command")
                if nonempty_str(name) and nonempty_str(command):
                    cmd_err = check_bounded_command(kind, name, command)
                    if cmd_err:
                        add(f"{ev_field}.command", cmd_err)
                if nonempty_str(name) and full and os.path.isfile(full):
                    try:
                        with open(full, encoding="utf-8", errors="ignore") as fh:
                            text = fh.read()
                    except OSError as exc:
                        add(f"{ev_field}.path", f"cannot read cited file: {exc}")
                    else:
                        if name not in text:
                            add(f"{ev_field}.name", f"test/benchmark identifier {name!r} not found in {path}")
        if maturity in ("Stable", "Preview"):
            if not feature_refs and not executable_present:
                add(
                    f"{cfield}",
                    f"{maturity} requires non-empty qualificationFeatureRefs or at least one executable evidence record",
                )
        elif maturity == "Experimental":
            if not feature_refs and not evidence:
                add(
                    f"{cfield}",
                    "Experimental requires qualificationFeatureRefs or evidence",
                )

    # resolve environment/evidence references
    for efield, refs in env_refs:
        for ridx, ref in enumerate(refs):
            if ref not in evidence_ids:
                add(f"{efield}.evidenceRefs[{ridx}]", f"unresolved evidence reference: {ref}")
    for rfield, renvs in restriction_env_refs:
        for ridx, env_id in enumerate(renvs):
            if env_id not in env_ids:
                add(f"{rfield}.environmentIds[{ridx}]", f"unresolved environment reference: {env_id}")
    for tfield, tenvs in trusted_env_refs:
        for tidx, env_id in enumerate(tenvs):
            if env_id not in env_ids:
                add(f"{tfield}.environmentIds[{tidx}]", f"unresolved environment reference: {env_id}")

    # links
    links = cap.get("links")
    related_refs = []
    check_object(links, f"{label}.links")
    if isinstance(links, dict):
        lfield = f"{label}.links"
        check_fields(
            links,
            {"authority", "contracts", "operations", "adrs", "relatedCapabilities"},
            lfield,
        )
        check_required(links, {"authority"}, lfield)
        authority = links.get("authority")
        auth_path = check_link_path(authority, f"{lfield}.authority", markdown_required=True)
        if auth_path:
            full = os.path.join(repo_root, posixpath.normpath(auth_path))
            label_status, status_err = status_label(full)
            if status_err:
                add(f"{lfield}.authority", status_err)
            elif label_status in AUTHORITY_BAD_LABELS:
                add(
                    f"{lfield}.authority",
                    f"authority status {label_status} is not valid for links.authority",
                )
            elif maturity:
                if label_status not in MATURITY_RANK:
                    add(f"{lfield}.authority", f"authority status {label_status!r} is not a capability maturity label")
                else:
                    if maturity == "Design" and label_status != "Design":
                        add(
                            f"{lfield}.authority",
                            f"Design capabilities require a Design authority, found {label_status}",
                        )
                    if MATURITY_RANK[maturity] > MATURITY_RANK[label_status]:
                        add(
                            f"{lfield}.authority",
                            f"{maturity} maturity exceeds authority status {label_status}",
                        )
        for list_name, under_adr in (
            ("contracts", False),
            ("operations", False),
            ("adrs", True),
        ):
            values = links.get(list_name, [])
            if values is None:
                values = []
            if not isinstance(values, list):
                add(f"{lfield}.{list_name}", "must be an array of paths")
                continue
            for pidx, value in enumerate(values):
                check_link_path(
                    value,
                    f"{lfield}.{list_name}[{pidx}]",
                    markdown_required=under_adr,
                    under_adr=under_adr,
                )
        related = links.get("relatedCapabilities", [])
        if related is None:
            related = []
        if not isinstance(related, list):
            add(f"{lfield}.relatedCapabilities", "must be an array of capability ids")
            related = []
        for ridx, rid in enumerate(related):
            if not nonempty_str(rid):
                add(f"{lfield}.relatedCapabilities[{ridx}]", "must be a non-empty string")
                continue
            if rid == cap_id:
                add(f"{lfield}.relatedCapabilities[{ridx}]", "must not reference the capability itself")
            if rid in related_refs:
                add(f"{lfield}.relatedCapabilities[{ridx}]", f"duplicate related capability: {rid}")
            related_refs.append(rid)
    cap_records.append((label, related_refs))

# resolve related capabilities and qualification coverage
for cap_id, related_refs in cap_records:
    for ridx, rid in enumerate(related_refs):
        if rid not in seen_caps:
            add(f"{cap_id}.links.relatedCapabilities[{ridx}]", f"unresolved related capability: {rid}")

missing_features = sorted(qual_feature_ids - referenced_features)
for fid in missing_features:
    add(
        "capabilities",
        f"qualification feature {fid!r} is not referenced by any capability entry",
    )

# Publication navigation: the generated matrix view must stay linked from the
# root README and the docs home.
check_navigation_link(
    "README.md",
    "docs/reference/capability-support-matrix.md",
    "README.md",
)
check_navigation_link(
    "docs/README.md",
    "docs/reference/capability-support-matrix.md",
    "docs/README.md",
)


def fail():
    for field, message in errors:
        print(f"{matrix_path}:{field}: {message}", file=sys.stderr)
    print(
        f"check-capability-support-matrix: FAIL: {len(errors)} validation error(s) in {matrix_path}",
        file=sys.stderr,
    )
    raise SystemExit(1)


if errors:
    fail()


def escape_cell(value):
    return str(value).replace("|", "\\|").replace("\n", " ")


def rel_target(target, doc_abs):
    path, anchor = split_target(target)
    full = os.path.join(repo_root, posixpath.normpath(path))
    rel = os.path.relpath(full, os.path.dirname(doc_abs)).replace(os.sep, "/")
    if anchor is not None:
        return f"{rel}#{anchor}"
    return rel


def md_link(target, doc_abs):
    return f"[{target}]({rel_target(target, doc_abs)})"


def capability_heading(cap):
    return f"{cap['name']} (`{cap['id']}`)"


def capability_anchor_map(ordered):
    anchors = {}
    occurrences = {}
    for cap in ordered:
        base = github_slugify(capability_heading(cap))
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
        anchors[cap["id"]] = slug
    return anchors


def render(matrix, doc_abs):
    caps = matrix["capabilities"]
    capabilities_by_id = {cap["id"]: cap for cap in caps}
    matrix_rel = os.path.relpath(matrix_path, os.path.dirname(doc_abs)).replace(os.sep, "/")
    out = []
    out.append("# Capability support matrix")
    out.append("")
    out.append(
        "Status: Generated — derived from `docs/capability-support-matrix.json`; do not edit by hand."
    )
    out.append("")
    out.append(
        f"This page is the generated human-readable view of the machine-readable "
        f"[capability support matrix]({matrix_rel}). The JSON source and the linked "
        "authoritative contracts remain authoritative; the [summary](#summary) links "
        "to each capability entry, and related capabilities cross-link to their entries. "
        "Regenerate the view with `scripts/check-capability-support-matrix.sh --write`."
    )
    out.append("")
    out.append("## Summary")
    out.append("")
    out.append("| Capability | Area | Maturity | Activation | Support window | Durability |")
    out.append("| --- | --- | --- | --- | --- | --- |")
    ordered = sorted(caps, key=lambda c: (c["area"], c["id"]))
    anchors = capability_anchor_map(ordered)
    for cap in ordered:
        activation = cap["activation"]
        gate = activation["gate"]
        act = activation["mode"]
        if gate:
            act = f"{act} ({gate})"
        out.append(
            "| {name} | {area} | {maturity} | {activation} | {window} | {durability} |".format(
                name=escape_cell(
                    f"[{cap['name']} (`{cap['id']}`)](#{anchors[cap['id']]})"
                ),
                area=escape_cell(cap["area"]),
                maturity=cap["maturity"],
                activation=escape_cell(act),
                window=escape_cell(cap["compatibilityGuarantees"]["supportWindow"]),
                durability=escape_cell(cap["recoverySemantics"]["durability"]),
            )
        )
    out.append("")
    out.append("## Capabilities")
    out.append("")
    current_area = None
    for cap in ordered:
        if cap["area"] != current_area:
            current_area = cap["area"]
            out.append(f"### Area: `{current_area}`")
            out.append("")
        out.append(f"#### {capability_heading(cap)}")
        out.append("")
        out.append(cap["summary"])
        out.append("")
        activation = cap["activation"]
        gate = activation["gate"]
        act_line = f"**Maturity:** {cap['maturity']}. **Activation:** `{activation['mode']}`."
        if gate:
            act_line += f" Gate: {gate}."
        out.append(act_line)
        out.append("")
        out.append("**Supported environments:**")
        out.append("")
        if not cap["supportedEnvironments"]:
            out.append("- None claimed.")
        for env in cap["supportedEnvironments"]:
            line = (
                f"- `{env['id']}` ({env['kind']}): {env['status']}"
            )
            if env.get("conditions"):
                line += "; conditions: " + "; ".join(env["conditions"])
            if env.get("evidenceRefs"):
                line += "; evidence: " + ", ".join(f"`{r}`" for r in env["evidenceRefs"])
            out.append(line)
        out.append("")
        out.append("**Known restrictions:**")
        out.append("")
        if not cap["knownRestrictions"]:
            out.append("- None recorded.")
        for restriction in cap["knownRestrictions"]:
            line = f"- `{restriction['id']}` ({restriction['severity']}): {restriction['summary']}"
            if restriction.get("environmentIds"):
                line += "; environments: " + ", ".join(f"`{r}`" for r in restriction["environmentIds"])
            if restriction.get("surfaces"):
                line += "; surfaces: " + ", ".join(f"`{s}`" for s in restriction["surfaces"])
            if restriction.get("workaround"):
                line += f"; workaround: {restriction['workaround']}"
            if restriction.get("reference"):
                line += f"; reference: {md_link(restriction['reference'], doc_abs)}"
            out.append(line)
        out.append("")
        rec = cap["recoverySemantics"]
        out.append(
            f"**Recovery:** durability `{rec['durability']}`. Crash: {rec['crashBehavior']} "
            f"Restart: {rec['restartBehavior']}"
        )
        if rec.get("recoveryProcedure"):
            out.append("")
            out.append(f"- Procedure: {md_link(rec['recoveryProcedure'], doc_abs)}")
        out.append("")
        comp = cap["compatibilityGuarantees"]
        out.append(
            f"**Compatibility:** support window `{comp['supportWindow']}`, migration path "
            f"`{comp['migrationPath']}`. Surfaces: "
            + (", ".join(f"`{s}`" for s in comp["surfaces"]) if comp["surfaces"] else "none claimed")
            + f". {comp['statement']}"
        )
        if comp.get("exceptions"):
            out.append("")
            out.append("- Exceptions: " + "; ".join(comp["exceptions"]))
        out.append("")
        out.append("**Trusted-network assumptions:**")
        out.append("")
        if not cap["trustedNetworkAssumptions"]:
            out.append("- None recorded.")
        for trust in cap["trustedNetworkAssumptions"]:
            line = f"- {trust['statement']}"
            controls = trust.get("requiredControls") or []
            if controls:
                line += " Required controls: " + "; ".join(controls) + "."
            line += f" Residual risk: {trust['residualRisk']}"
            if trust.get("environmentIds"):
                line += " Environments: " + ", ".join(f"`{e}`" for e in trust["environmentIds"]) + "."
            out.append(line)
        out.append("")
        coverage = cap["testCoverage"]
        out.append("**Test coverage and evidence:**")
        out.append("")
        refs = coverage["qualificationFeatureRefs"]
        out.append(
            "- Qualification feature references: "
            + (", ".join(f"`{r}`" for r in refs) if refs else "none")
        )
        for ev in coverage["evidence"]:
            line = f"- `{ev['id']}` ({ev['kind']}): {md_link(ev['path'], doc_abs)}"
            if ev.get("name"):
                line += f"; identifier `{ev['name']}`"
            if ev.get("command"):
                line += f"; command `{ev['command']}`"
            if ev.get("note"):
                line += f"; note: {ev['note']}"
            if ev.get("caveat"):
                line += f"; caveat: {ev['caveat']}"
            out.append(line)
        out.append("")
        links = cap["links"]
        out.append("**Links:**")
        out.append("")
        out.append(f"- Authority: {md_link(links['authority'], doc_abs)}")
        for kind in ("contracts", "operations", "adrs"):
            values = links.get(kind, [])
            if values:
                out.append(f"- {kind.capitalize()}: " + ", ".join(md_link(v, doc_abs) for v in values))
        related = links.get("relatedCapabilities", [])
        if related:
            out.append(
                "- Related capabilities: "
                + ", ".join(
                    f"[{capabilities_by_id[rid]['name']} (`{rid}`)](#{anchors[rid]})"
                    for rid in related
                )
            )
        out.append("")
    return "\n".join(out).rstrip() + "\n"


def check_generated_view(rendered, ordered):
    heading_slugs = markdown_anchors(rendered.splitlines())
    anchors = capability_anchor_map(ordered)
    for cap in ordered:
        slug = anchors[cap["id"]]
        if slug not in heading_slugs:
            add("doc", f"generated view heading anchor does not resolve: #{slug}")
        if f"](#{slug})" not in rendered:
            add("doc", f"generated view missing per-capability link: #{slug}")
    for match in INLINE_LINK_ANCHOR_RE.finditer(rendered):
        anchor = match.group(1)
        if anchor not in heading_slugs:
            add("doc", f"generated view internal link does not resolve: #{anchor}")


rendered = render(doc, doc_path)
check_generated_view(
    rendered, sorted(doc.get("capabilities", []), key=lambda c: (c["area"], c["id"]))
)
if errors:
    fail()

if mode == "write":
    os.makedirs(os.path.dirname(doc_path), exist_ok=True)
    with open(doc_path, "w", encoding="utf-8") as fh:
        fh.write(rendered)
    print(
        f"check-capability-support-matrix: OK: validated {len(capabilities)} capabilities and wrote {doc_path}"
    )
    raise SystemExit(0)

if not skip_doc_check:
    if not os.path.isfile(doc_path):
        add("doc", f"generated Markdown view is missing: {doc_path}")
    else:
        with open(doc_path, encoding="utf-8") as fh:
            existing = fh.read()
        if existing != rendered:
            add(
                "doc",
                f"generated Markdown view is stale: {doc_path} (run scripts/check-capability-support-matrix.sh --write)",
            )
    if errors:
        fail()

print(
    f"check-capability-support-matrix: OK: {len(capabilities)} capabilities, "
    f"{len(referenced_features)} qualification feature references"
)
PY
