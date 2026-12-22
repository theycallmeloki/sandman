#!/usr/bin/env bash
# Generate or verify the derived feature qualification matrix from the
# machine-readable qualification registry (docs/qualification-registry.json).
#
# The matrix explicitly separates implementation status (executable evidence
# present) from qualification level (L1-L6 recorded in the registry), validates
# the registry and its evidence structure without promoting any feature above
# its recorded observedLevel, and renders deterministic JSON and Markdown
# artifacts. --check fails when either committed artifact is stale.
#
# Usage:
#   scripts/qualification-matrix.sh [--check|--write]
#       [--registry FILE] [--json FILE] [--docs FILE]
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

MODE="check"
REGISTRY="docs/qualification-registry.json"
JSON_OUT="docs/qualification-matrix.json"
DOCS_OUT="docs/contributing/qualification-matrix.md"

usage() {
  cat <<'USAGE'
Usage: scripts/qualification-matrix.sh [--check|--write] [options]

Modes:
  --check           regenerate in memory and fail if the committed JSON or
                    Markdown artifact is missing or stale (default)
  --write           write the regenerated JSON and Markdown artifacts

Options:
  --registry FILE   qualification registry (default: docs/qualification-registry.json)
  --json FILE       matrix JSON output (default: docs/qualification-matrix.json)
  --docs FILE       matrix Markdown output (default: docs/contributing/qualification-matrix.md)
  -h, --help        show this help

The generator is offline and static: it validates the registry, verifies the
minimum machine-checkable evidence shape for each achieved level, and never
promotes a feature above the registry's observedLevel.
USAGE
}

die() {
  echo "qualification-matrix: FAIL: $*" >&2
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
    --registry)
      [ "$#" -ge 2 ] || die "--registry requires a path"
      REGISTRY="$2"
      shift 2
      ;;
    --registry=*)
      REGISTRY="${1#--registry=}"
      shift
      ;;
    --json)
      [ "$#" -ge 2 ] || die "--json requires a path"
      JSON_OUT="$2"
      shift 2
      ;;
    --json=*)
      JSON_OUT="${1#--json=}"
      shift
      ;;
    --docs)
      [ "$#" -ge 2 ] || die "--docs requires a path"
      DOCS_OUT="$2"
      shift 2
      ;;
    --docs=*)
      DOCS_OUT="${1#--docs=}"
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

for tool in python3; do
  command -v "$tool" >/dev/null 2>&1 || die "$tool is required"
done
[ -r "$REGISTRY" ] || die "registry not readable: $REGISTRY"

# Reuse the standalone registry validator first so the matrix never derives
# from a registry with missing paths/tests or unsupported level evidence.
if ! scripts/check-qualification-registry.sh --registry "$REGISTRY"; then
  die "registry validation failed; refusing to generate a qualification matrix"
fi

python3 - "$MODE" "$REGISTRY" "$JSON_OUT" "$DOCS_OUT" "$REPO_ROOT" <<'PY'
import hashlib
import json
import os
import sys

mode, registry_path, json_out, docs_out, repo_root = sys.argv[1:6]
LEVEL_IDS = [f"L{i}" for i in range(1, 7)]
IMPLEMENTATION_KINDS = {"test", "benchmark", "script", "gate", "ci", "baseline"}
MIN_LEVEL_KINDS = {
    "L1": {"doc", "adr", "schema"},
    "L2": {"test", "ci", "script"},
    "L3": {"test", "script", "gate", "ci"},
    "L4": {"test", "benchmark", "script", "gate", "ci"},
}

errors = []


def err(msg):
    errors.append(msg)


with open(registry_path, encoding="utf-8") as fh:
    doc = json.load(fh)

if doc.get("schemaVersion") != 1:
    err(f"{registry_path}: schemaVersion must be 1")
if doc.get("kind") != "sandman-qualification-registry":
    err(f"{registry_path}: kind must be sandman-qualification-registry")

levels = doc.get("levels") or []
levels_by_id = {lvl.get("id"): lvl for lvl in levels if isinstance(lvl, dict)}
if [lvl.get("id") for lvl in levels if isinstance(lvl, dict)] != LEVEL_IDS:
    err("levels must define exactly L1-L6 in order")

features = doc.get("features")
if not isinstance(features, list) or not features:
    err("features must be a non-empty list")
    features = []

canonical_registry = json.dumps(doc, sort_keys=True, separators=(",", ":")).encode("utf-8")
registry_digest = hashlib.sha256(canonical_registry).hexdigest()


def l5_evidence_supported(items):
    for ev in items:
        if ev.get("kind") in IMPLEMENTATION_KINDS:
            return True
        text = " ".join(
            str(ev.get(k, ""))
            for k in ("path", "name", "doc", "command", "note", "caveat")
        ).lower()
        if any(tok in text for tok in ("operator-experience", "qualification", "baseline", "clean-env")):
            return True
    return False


def l6_evidence_supported(items):
    for ev in items:
        if ev.get("kind") in {"gate", "ci"}:
            return True
        text = " ".join(
            str(ev.get(k, ""))
            for k in ("command", "step", "note", "path")
        ).lower()
        if "release-qualify" in text or "release-check" in text or "release-qualif" in text:
            return True
    return False


def validate_feature_evidence(feature):
    fid = feature.get("id", "<unknown>")
    observed = feature.get("observedLevel")
    if observed not in LEVEL_IDS:
        err(f"{fid}: invalid observedLevel {observed!r}")
        return
    evidence = feature.get("evidence")
    if not isinstance(evidence, dict):
        err(f"{fid}: evidence must be an object")
        return
    observed_idx = LEVEL_IDS.index(observed) + 1
    for lvl in LEVEL_IDS[:observed_idx]:
        items = evidence.get(lvl)
        if not isinstance(items, list) or not items:
            err(f"{fid}: observedLevel {observed} has no evidence for {lvl}")
            continue
        kinds = {ev.get("kind") for ev in items if isinstance(ev, dict)}
        if lvl in MIN_LEVEL_KINDS and not (kinds & MIN_LEVEL_KINDS[lvl]):
            err(
                f"{fid}: {lvl} evidence lacks a supporting machine-readable kind "
                f"(need one of {sorted(MIN_LEVEL_KINDS[lvl])}, got {sorted(str(k) for k in kinds)})"
            )
        if lvl == "L5" and not l5_evidence_supported(items):
            err(f"{fid}: L5 evidence does not identify an operator baseline/qualification record")
        if lvl == "L6" and not l6_evidence_supported(items):
            err(f"{fid}: L6 evidence does not identify a release gate (gate/ci or release-qualify/release-check)")
        for idx, ev in enumerate(items):
            if not isinstance(ev, dict):
                err(f"{fid}: evidence[{lvl}][{idx}] must be an object")
                continue
            if ev.get("kind") == "benchmark":
                if not isinstance(ev.get("command"), str) or not ev["command"].strip():
                    err(f"{fid}: evidence[{lvl}][{idx}] benchmark is missing command")
                if not isinstance(ev.get("caveat"), str) or not ev["caveat"].strip():
                    err(f"{fid}: evidence[{lvl}][{idx}] benchmark is missing caveat")
    for lvl in LEVEL_IDS[observed_idx:]:
        if evidence.get(lvl):
            err(f"{fid}: evidence for {lvl} exceeds observedLevel {observed}")


def normalize_evidence(ev):
    return {key: ev[key] for key in sorted(ev)}


feature_rows = []
seen_ids = set()
for feature in features:
    if not isinstance(feature, dict):
        err("feature must be an object")
        continue
    fid = feature.get("id")
    if not isinstance(fid, str) or not fid.strip():
        err("feature missing id")
        continue
    if fid in seen_ids:
        err(f"{fid}: duplicate feature id")
    seen_ids.add(fid)
    validate_feature_evidence(feature)

if errors:
    for e in errors:
        print(f"qualification-matrix: FAIL: {e}", file=sys.stderr)
    sys.exit(1)

# Build the derived matrix only after validation succeeds.
area_counts = {}
kind_counts = {}
row_by_id = {}
for feature in features:
    fid = feature["id"]
    observed = feature["observedLevel"]
    observed_idx = LEVEL_IDS.index(observed) + 1
    evidence = feature["evidence"]
    evidence_counts = {lvl: 0 for lvl in LEVEL_IDS}
    by_kind = {}
    executable_by_kind = {}
    executable_count = 0
    normalized_evidence = {}
    for lvl in LEVEL_IDS[:observed_idx]:
        items = evidence[lvl]
        evidence_counts[lvl] = len(items)
        normalized = []
        for ev in items:
            normalized.append(normalize_evidence(ev))
            kind = ev["kind"]
            by_kind[kind] = by_kind.get(kind, 0) + 1
            kind_counts[kind] = kind_counts.get(kind, 0) + 1
            if kind in IMPLEMENTATION_KINDS:
                executable_by_kind[kind] = executable_by_kind.get(kind, 0) + 1
                executable_count += 1
        normalized_evidence[lvl] = normalized
    implemented = executable_count > 0
    area = feature["area"]
    area_counts[area] = area_counts.get(area, 0) + 1
    next_level = LEVEL_IDS[observed_idx] if observed_idx < len(LEVEL_IDS) else None
    row = {
        "id": fid,
        "name": feature["name"],
        "area": area,
        "summary": feature["summary"],
        "implemented": implemented,
        "implementation": {
            "status": "implemented" if implemented else "documented-only",
            "basis": (
                "At least one executable evidence record (test, benchmark, script, gate, or ci) is recorded."
                if implemented
                else "Only documentation/contract evidence is recorded; no executable implementation evidence is recorded."
            ),
            "executableEvidenceCount": executable_count,
            "executableEvidenceByKind": dict(sorted(executable_by_kind.items())),
        },
        "qualifiedLevel": observed,
        "qualification": {
            "levelsAchieved": LEVEL_IDS[:observed_idx],
            "levelStatus": {lvl: lvl in LEVEL_IDS[:observed_idx] for lvl in LEVEL_IDS},
            "operatorQualified": observed_idx >= 5,
            "releaseQualified": observed_idx >= 6,
            "nextLevel": next_level,
            "evidenceCounts": evidence_counts,
            "evidenceCountTotal": sum(evidence_counts.values()),
            "evidenceByKind": dict(sorted(by_kind.items())),
            "gaps": list(feature["gaps"]),
        },
        "evidence": normalized_evidence,
    }
    feature_rows.append(row)
    row_by_id[fid] = row

by_level = {lvl: 0 for lvl in LEVEL_IDS}
at_least = {lvl: 0 for lvl in LEVEL_IDS}
for row in feature_rows:
    observed = row["qualifiedLevel"]
    observed_idx = LEVEL_IDS.index(observed) + 1
    by_level[observed] += 1
    for lvl in LEVEL_IDS[:observed_idx]:
        at_least[lvl] += 1

highest = None
for lvl in reversed(LEVEL_IDS):
    if at_least[lvl] > 0:
        highest = lvl
        break

summary = {
    "features": len(feature_rows),
    "implemented": sum(1 for r in feature_rows if r["implemented"]),
    "documentedOnly": sum(1 for r in feature_rows if not r["implemented"]),
    "qualifiedByLevel": by_level,
    "qualifiedAtLeast": at_least,
    "operatorQualified": at_least["L5"],
    "releaseQualified": at_least["L6"],
    "highestObservedLevel": highest,
    "unearnedLevels": [lvl for lvl in LEVEL_IDS if at_least[lvl] == 0],
    "areas": dict(sorted(area_counts.items())),
    "evidenceRecords": sum(kind_counts.values()),
    "evidenceByKind": dict(sorted(kind_counts.items())),
}

matrix = {
    "schemaVersion": 1,
    "kind": "sandman-qualification-matrix",
    "source": {
        "registry": registry_path,
        "registryKind": doc.get("kind"),
        "registrySchemaVersion": doc.get("schemaVersion"),
        "registryDigestSha256": registry_digest,
        "levelDefinitions": [
            {
                "id": lvl["id"],
                "name": lvl["name"],
                "summary": lvl["summary"],
            }
            for lvl in levels
        ],
    },
    "definitions": {
        "implemented": "A registry feature is implemented when at least one executable evidence record (kind test, benchmark, script, gate, or ci) is recorded; documentation-only entries are documented-only and are not counted as implemented.",
        "qualifiedLevel": "The highest cumulative L1-L6 level recorded as observedLevel in the registry whose required evidence is present. The generator never promotes a feature above observedLevel.",
        "operatorQualified": "qualifiedLevel is L5 or higher (clean-environment operator qualified).",
        "releaseQualified": "qualifiedLevel is L6 (release-gate qualified).",
        "evidenceGaps": "Gaps and unearned levels are reported verbatim from the registry and summary; they are never filled in by inference.",
        "overclaimGuards": "Generation fails if registry validation fails, if an achieved level lacks the minimum machine-checkable evidence kind, if required L5/L6 baseline/gate evidence is absent, or if evidence exceeds observedLevel.",
    },
    "summary": summary,
    "features": feature_rows,
    "limitations": [
        "The matrix is derived mechanically from the qualification registry; it does not execute tests, benchmarks, clean-environment baselines, or release gates.",
        "Implemented means executable evidence is registered, not that every capability or edge case is complete.",
        "Qualification levels are capped by the registry observedLevel; L5/L6 evidence is never inferred from cleaner documentation or lower-level tests.",
        "Regenerate with scripts/qualification-matrix.sh --write and verify with scripts/qualification-matrix.sh --check.",
    ],
}


def md_escape(value):
    return str(value).replace("\\", "\\\\").replace("|", "\\|").replace("\n", " ")


def render_docs(matrix):
    s = matrix["summary"]
    lines = []
    lines.append("# Feature qualification matrix")
    lines.append("")
    lines.append(
        "> Generated from `" + matrix["source"]["registry"] + "` "
        f"(canonical digest `{matrix['source']['registryDigestSha256']}`). "
        "Do not edit this file by hand; regenerate with "
        "`scripts/qualification-matrix.sh --write` and verify with "
        "`scripts/qualification-matrix.sh --check`."
    )
    lines.append("")
    lines.append(
        "This matrix is derived mechanically from the [qualification registry](qualification-levels.md) "
        "and its evidence records. It keeps **implementation status** separate from the "
        "**qualification level**: a feature can be implemented with executable evidence while "
        "still not being operator-qualified (L5) or release-qualified (L6)."
    )
    lines.append("")
    lines.append("## How to read this matrix")
    lines.append("")
    lines.append(
        "- **Implemented** means the registry records at least one executable evidence item "
        "(`test`, `benchmark`, `script`, `gate`, or `ci`). A contract-only entry is marked "
        "`documented-only`, never `implemented`."
    )
    lines.append(
        "- **Qualified level** is the cumulative L1-L6 level recorded in "
        "`docs/qualification-registry.json` (`observedLevel`). This generator never promotes "
        "a feature; evidence above the recorded level is rejected."
    )
    lines.append(
        "- **Operator qualified (L5)** requires a recorded clean-environment operator baseline; "
        "**release qualified (L6)** requires release-gate evidence and signoff. Missing levels "
        "appear as gaps and are never inferred."
    )
    lines.append("")
    lines.append("## Summary")
    lines.append("")
    lines.append("| Metric | Count |")
    lines.append("| --- | ---: |")
    lines.append(f"| Features registered | {s['features']} |")
    lines.append(f"| Implemented (executable evidence present) | {s['implemented']} |")
    lines.append(f"| Documented only | {s['documentedOnly']} |")
    lines.append(f"| Operator qualified (L5+) | {s['operatorQualified']} |")
    lines.append(f"| Release qualified (L6) | {s['releaseQualified']} |")
    lines.append(f"| Highest observed level | {s['highestObservedLevel'] or 'none'} |")
    unearned = ", ".join(s["unearnedLevels"]) if s["unearnedLevels"] else "none"
    lines.append(f"| Unearned levels | {unearned} |")
    lines.append(f"| Evidence records | {s['evidenceRecords']} |")
    lines.append("")
    lines.append("### Level distribution")
    lines.append("")
    lines.append("| Level | Name | Features at level | Features at or above |")
    lines.append("| --- | --- | ---: | ---: |")
    level_names = {lvl["id"]: lvl["name"] for lvl in matrix["source"]["levelDefinitions"]}
    for lvl in LEVEL_IDS:
        lines.append(
            f"| {lvl} | {md_escape(level_names.get(lvl, ''))} | "
            f"{s['qualifiedByLevel'][lvl]} | {s['qualifiedAtLeast'][lvl]} |"
        )
    lines.append("")
    lines.append("### Evidence records by kind")
    lines.append("")
    lines.append("| Kind | Records |")
    lines.append("| --- | ---: |")
    for kind, count in s["evidenceByKind"].items():
        lines.append(f"| `{md_escape(kind)}` | {count} |")
    lines.append("")
    lines.append("## Implemented vs qualified")
    lines.append("")
    lines.append(
        "| Feature | Area | Implemented | Qualified level | Operator (L5) | Release (L6) | Evidence records |"
    )
    lines.append("| --- | --- | --- | --- | --- | --- | ---: |")
    for row in matrix["features"]:
        impl = "yes" if row["implemented"] else "no (documented only)"
        q = row["qualification"]
        lines.append(
            f"| `{md_escape(row['id'])}` | {md_escape(row['area'])} | {impl} | "
            f"{row['qualifiedLevel']} | {'yes' if q['operatorQualified'] else 'no'} | "
            f"{'yes' if q['releaseQualified'] else 'no'} | {q['evidenceCountTotal']} |"
        )
    lines.append("")
    lines.append("## Feature detail")
    lines.append("")
    for row in matrix["features"]:
        q = row["qualification"]
        impl = row["implementation"]
        lines.append(f"### `{row['id']}`")
        lines.append("")
        lines.append(f"{md_escape(row['summary'])}")
        lines.append("")
        if row["implemented"]:
            kinds = ", ".join(
                f"{md_escape(kind)}={count}"
                for kind, count in impl["executableEvidenceByKind"].items()
            )
            lines.append(
                f"- **Implemented:** yes - {impl['executableEvidenceCount']} executable "
                f"evidence record(s) ({kinds})."
            )
        else:
            lines.append(f"- **Implemented:** no - {impl['basis']}")
        not_qualified = [
            lvl for lvl in LEVEL_IDS if lvl not in q["levelsAchieved"]
        ]
        if q["nextLevel"]:
            level_note = (
                f"{q['levelsAchieved'][0]}-{q['levelsAchieved'][-1]} satisfied; "
                f"next unearned level is {q['nextLevel']}"
            )
        else:
            level_note = "all levels L1-L6 satisfied"
        if not_qualified:
            level_note += f"; not qualified at {', '.join(not_qualified)}"
        lines.append(f"- **Qualified level:** **{row['qualifiedLevel']}** ({level_note}).")
        counts = ", ".join(
            f"{lvl}={q['evidenceCounts'][lvl]}"
            for lvl in q["levelsAchieved"]
        )
        lines.append(f"- **Evidence by level:** {counts}.")
        if q["gaps"]:
            lines.append("- **Recorded gaps:**")
            for gap in q["gaps"]:
                lines.append(f"  - {md_escape(gap)}")
        else:
            lines.append("- **Recorded gaps:** none.")
        lines.append("")
    lines.append("## Derivation and overclaim guards")
    lines.append("")
    for key in (
        "implemented",
        "qualifiedLevel",
        "operatorQualified",
        "releaseQualified",
        "evidenceGaps",
        "overclaimGuards",
    ):
        lines.append(f"- **{key}:** {matrix['definitions'][key]}")
    lines.append("")
    lines.append("Limitations:")
    lines.append("")
    for limitation in matrix["limitations"]:
        lines.append(f"- {limitation}")
    lines.append("")
    lines.append("## Related documents")
    lines.append("")
    lines.append("- [`qualification-levels.md`](qualification-levels.md): L1-L6 definitions, registry schema, and update procedure.")
    lines.append("- [`operator-experience-metrics.md`](operator-experience-metrics.md): operator metric definitions and isolated baseline procedure.")
    lines.append("- [`clean-environment-qualification.md`](clean-environment-qualification.md): reproducible clean-environment qualification runner and limitations.")
    lines.append("- [`release-qualification.md`](release-qualification.md): bounded release gates and CI/release-check wiring.")
    lines.append("")
    return "\n".join(lines)


json_text = json.dumps(matrix, indent=2, sort_keys=True) + "\n"
docs_text = render_docs(matrix)

if mode == "write":
    for path, text in ((json_out, json_text), (docs_out, docs_text)):
        parent = os.path.dirname(os.path.abspath(path))
        if parent and not os.path.isdir(parent):
            os.makedirs(parent, exist_ok=True)
        with open(path, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(text)
    print(
        f"qualification-matrix: wrote {json_out} and {docs_out} "
        f"({summary['features']} features: "
        + ", ".join(f"{lvl}={summary['qualifiedByLevel'][lvl]}" for lvl in LEVEL_IDS)
        + f"; implemented={summary['implemented']})"
    )
else:
    stale = []
    for path, text in ((json_out, json_text), (docs_out, docs_text)):
        if not os.path.isfile(path):
            stale.append(f"{path} is missing")
            continue
        with open(path, encoding="utf-8") as fh:
            actual = fh.read()
        if actual != text:
            stale.append(f"{path} does not match regenerated output")
    if stale:
        for item in stale:
            print(f"qualification-matrix: FAIL: stale matrix artifact: {item}", file=sys.stderr)
        print(
            "qualification-matrix: FAIL: run scripts/qualification-matrix.sh --write to regenerate",
            file=sys.stderr,
        )
        sys.exit(1)
    print(
        f"qualification-matrix: OK: {json_out} and {docs_out} up to date "
        f"({summary['features']} features: "
        + ", ".join(f"{lvl}={summary['qualifiedByLevel'][lvl]}" for lvl in LEVEL_IDS)
        + f"; implemented={summary['implemented']})"
    )
PY
