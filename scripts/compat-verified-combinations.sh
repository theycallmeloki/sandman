#!/usr/bin/env bash
# Generate, validate, and summarize the verified-combinations report for
# moving compatibility qualification (docs/contributing/compatibility-support-policy.md
# section 5.3). No network access, Docker, or release download is used.
#
# The report format is `sandman-verified-combinations`, version 1. It records
# exactly which required moving scenarios passed, the resolved support window
# and per-scenario role tags, platform, active-job image/availability, result
# summaries, and result artifact/run references. Missing or failed required
# scenarios are listed explicitly and make the report status `fail`.
#
# Usage:
#   scripts/compat-verified-combinations.sh generate [flags]
#   scripts/compat-verified-combinations.sh validate --report FILE [flags]
#   scripts/compat-verified-combinations.sh check-result --scenario NAME --result FILE [flags]
#   scripts/compat-verified-combinations.sh check-schema --result FILE
#   scripts/compat-verified-combinations.sh summary --report FILE
#   scripts/compat-verified-combinations.sh --help
set -euo pipefail
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
command -v python3 >/dev/null 2>&1 || {
  echo "compat-verified-combinations: python3 is required" >&2
  exit 2
}
python3 - "$repo_root" "$@" <<'PY'
import argparse
import json
import os
import re
import sys
import datetime

REPO_ROOT = sys.argv[1]
ARGV = sys.argv[2:]
POLICY_PATH = "docs/contributing/compatibility-support-policy.md"
REPORT_FORMAT = "sandman-verified-combinations"
REPORT_VERSION = 1
RESULT_FORMAT = "sandman-binary-compatibility-results"
RESULT_VERSIONS = (1, 2)
SELECTION_FORMAT = "sandman-compat-selection"
CASE_GROUPS = (
    "previous-cli-current-daemon",
    "current-cli-previous-daemon",
    "previous-worker-current-daemon",
    "current-worker-previous-daemon",
    "mixed-fleet-rolling-upgrade",
    "previous-state-backup-current-daemon",
    "current-state-backup-previous-binary",
)
# Isolated historical version-1 reader table: deterministic mapping from the
# retired tracker-bead case field to the behavior caseGroup. Only read-only
# validation of historical version-1 result documents uses it; current
# scenario declarations pass `caseGroup` directly with no tracker lookup, and
# version-2 documents emit `caseGroup` only and reject any `bead` field.
CASE_GROUP_BY_BEAD = {
    "sandman-xix": "previous-cli-current-daemon",
    "sandman-ajr": "current-cli-previous-daemon",
    "sandman-4nk": "previous-worker-current-daemon",
    "sandman-ihj": "current-worker-previous-daemon",
    "sandman-837": "mixed-fleet-rolling-upgrade",
    "sandman-z0f": "previous-state-backup-current-daemon",
    "sandman-1hh": "current-state-backup-previous-binary",
}
BASELINE_SCENARIO = "fixed-historical-regression-pair"
BASELINE_ID = "fixed-baseline-v0.3.30-v0.3.31"
BASELINE_PREVIOUS = "v0.3.30"
BASELINE_CURRENT = "v0.3.31"
MOVING_SCENARIOS = [
    "previous-release-to-current",
    "oldest-supported-to-current",
    "current-daemon-previous-worker",
    "previous-daemon-current-worker",
    "historical-backup-to-current",
]
ALL_SCENARIOS = MOVING_SCENARIOS + [BASELINE_SCENARIO]
TAG_RE = re.compile(r"^v[0-9][0-9A-Za-z._-]*$")
SUMMARY_KEYS = ("total", "pass", "fail", "unsupported", "matched", "mismatches")
ZERO_SUMMARY = {key: 0 for key in SUMMARY_KEYS}

USAGE = """usage: scripts/compat-verified-combinations.sh <subcommand> [flags]

subcommands:
  generate      build a verified-combinations report from per-scenario result JSON
  validate      fail unless a report is well-formed, pass, and complete
  check-result  validate one scenario result document strictly
  check-schema  validate result format, schema version, and caseGroup rules only
  summary       print a Markdown summary of a report (for workflow step summaries)

generate flags:
  --results-dir DIR           directory containing <scenario>.json result files
                              (default artifact reference: compat-results/<scenario>.json)
  --result SCENARIO=FILE      explicit per-scenario result path (repeatable; wins over --results-dir)
  --selection FILE            selection plan JSON from scripts/compat-matrix-select.sh
  --window K=V,...            explicit support window: current=,previous=,oldestSupported=
  --window-json FILE          JSON file with the support window object
  --release-tag TAG           release tag being qualified (default from selection/window/results)
  --platform OS-ARCH          required platform (default linux-amd64)
  --active-job-image IMAGE    required active-job image (default: read from results)
  --run-reference REF         run URL/ID recorded on each scenario entry
  --require-baseline          require the fixed historical baseline to have passed
  --generated-at TIMESTAMP    deterministic timestamp override (tests)
  --output FILE               report path (default compat-verified-combinations.json; '-' = stdout)
  --strict                    exit 1 when generated report status is fail

validate flags:
  --report FILE               report JSON to validate
  --release-tag TAG           require this release tag
  --require-baseline          require a passing fixed baseline entry
  --strict                    explicit strict gate (default behavior; accepted for parity)

 check-result flags:
  --scenario NAME             expected scenario
  --result FILE               result JSON path
  --platform OS-ARCH          required platform (default linux-amd64)
  --active-job-image IMAGE    required active-job image (optional if omitted)

check-schema flags:
  --result FILE               result JSON path

summary flags:
  --report FILE               report JSON path
"""


def fail_usage(message):
    print(f"compat-verified-combinations: {message} (try --help)", file=sys.stderr)
    raise SystemExit(2)


def print_usage():
    print(USAGE, end="")


def valid_tag(tag):
    return isinstance(tag, str) and bool(TAG_RE.match(tag))


def parse_kv_window(text):
    values = {}
    for part in text.split(","):
        if not part.strip():
            continue
        if "=" not in part:
            fail_usage(f"invalid --window entry (expected key=value): {part}")
        key, value = part.split("=", 1)
        key = key.strip()
        value = value.strip()
        if key not in ("current", "previous", "oldestSupported"):
            fail_usage(f"unknown --window key: {key} (expected current, previous, oldestSupported)")
        if not valid_tag(value):
            fail_usage(f"invalid tag for --window {key}: {value}")
        values[key] = value
    for key in ("current", "previous", "oldestSupported"):
        if key not in values:
            fail_usage(f"--window requires {key}=TAG")
    return values


def load_json(path, label):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            return json.load(fh)
    except FileNotFoundError:
        return None
    except OSError as exc:
        raise RuntimeError(f"could not read {label} {path}: {exc}")
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"invalid JSON in {label} {path}: {exc}")


def normalize_window(value):
    if not isinstance(value, dict):
        return None
    out = {}
    for key in ("current", "previous", "oldestSupported"):
        tag = value.get(key)
        if not valid_tag(tag):
            return None
        out[key] = tag
    return out


def summary_of(doc):
    if not isinstance(doc, dict):
        return dict(ZERO_SUMMARY)
    summary = doc.get("summary")
    out = {}
    if isinstance(summary, dict):
        for key in SUMMARY_KEYS:
            val = summary.get(key)
            out[key] = val if isinstance(val, int) and not isinstance(val, bool) and val >= 0 else 0
    else:
        out = dict(ZERO_SUMMARY)
    return out


def roles_for(scenario, window, previous, current):
    if scenario == BASELINE_SCENARIO:
        return {"previous": BASELINE_PREVIOUS, "current": BASELINE_CURRENT}
    if window:
        if scenario == "oldest-supported-to-current":
            return {"oldestSupported": window["oldestSupported"], "current": window["current"]}
        if scenario == "current-daemon-previous-worker":
            return {"daemon": window["current"], "worker": window["previous"]}
        if scenario == "previous-daemon-current-worker":
            return {"daemon": window["previous"], "worker": window["current"]}
        if scenario == "historical-backup-to-current":
            backups = [window["previous"]]
            if window["oldestSupported"] and window["oldestSupported"] not in backups:
                backups.append(window["oldestSupported"])
            return {"current": window["current"], "backupReleases": backups}
        return {"previous": window["previous"], "current": window["current"]}
    return {"previous": previous, "current": current}


def expected_pair(scenario, window):
    if scenario == BASELINE_SCENARIO:
        return BASELINE_PREVIOUS, BASELINE_CURRENT
    if not window:
        return None, None
    if scenario == "oldest-supported-to-current":
        return window["oldestSupported"], window["current"]
    return window["previous"], window["current"]


def normalize_case_group(case, version=None):
    """Return (caseGroup, errors) for one result case.

    Schema version 2 requires caseGroup and rejects any historical bead field.
    Historical version 1 documents remain readable through the deterministic
    bead -> caseGroup mapping (bead-only or caseGroup plus a consistent bead).
    """
    errors = []
    group = case.get("caseGroup")
    has_bead = "bead" in case
    bead = case.get("bead")
    mapped = None
    if version == 2:
        if has_bead:
            errors.append(
                f"case {case.get('id')!r} carries historical bead {bead!r}, which schema version 2 removes"
            )
    elif bead is not None:
        if not isinstance(bead, str) or bead not in CASE_GROUP_BY_BEAD:
            errors.append(f"case {case.get('id')!r} has unknown historical bead {bead!r}")
        else:
            mapped = CASE_GROUP_BY_BEAD[bead]
    if group is not None:
        if not isinstance(group, str) or group not in CASE_GROUPS:
            errors.append(
                f"case {case.get('id')!r} caseGroup is {group!r}, want one of {', '.join(CASE_GROUPS)}"
            )
        elif mapped is not None and group != mapped:
            errors.append(
                f"case {case.get('id')!r} caseGroup {group!r} does not match historical bead {bead!r} ({mapped!r})"
            )
    elif version == 2:
        errors.append(f"case {case.get('id')!r} is missing caseGroup (required by schema version 2)")
    elif mapped is None:
        errors.append(f"case {case.get('id')!r} is missing caseGroup and has no readable historical bead")
    return group if group is not None else mapped, errors


def validate_result_cases(cases, version=None):
    errors = []
    if cases is None:
        return ["result cases is missing"]
    if not isinstance(cases, list):
        return ["result cases is not a list"]
    seen = set()
    for case in cases:
        if not isinstance(case, dict):
            errors.append(f"result case is not an object: {case!r}")
            continue
        cid = case.get("id")
        if not isinstance(cid, str) or not cid:
            errors.append(f"result case id is invalid: {cid!r}")
        elif cid in seen:
            errors.append(f"result case id is duplicated: {cid!r}")
        else:
            seen.add(cid)
        _, case_errors = normalize_case_group(case, version)
        errors.extend(case_errors)
    return errors


def validate_result_schema(doc):
    errors = []
    if not isinstance(doc, dict):
        return ["result document is not a JSON object"]
    if doc.get("format") != RESULT_FORMAT:
        errors.append(f"result format is {doc.get('format')!r}, want {RESULT_FORMAT!r}")
    version = doc.get("version")
    if version not in RESULT_VERSIONS or isinstance(version, bool):
        errors.append(f"result version is {version!r}, want one of {', '.join(str(v) for v in RESULT_VERSIONS)}")
    errors.extend(validate_result_cases(doc.get("cases"), version))
    return errors


def validate_result_doc(doc, scenario, platform, active_job_image="", window=None, require_window=True):
    """Return a list of contract errors for one compatibility result document."""
    errors = []
    if not isinstance(doc, dict):
        return ["result document is not a JSON object"]
    if doc.get("format") != RESULT_FORMAT:
        errors.append(f"result format is {doc.get('format')!r}, want {RESULT_FORMAT!r}")
    version = doc.get("version")
    if version not in RESULT_VERSIONS or isinstance(version, bool):
        errors.append(f"result version is {version!r}, want one of {', '.join(str(v) for v in RESULT_VERSIONS)}")
    if doc.get("status") != "pass":
        detail = doc.get("error")
        errors.append(f"result status is {doc.get('status')!r}, want 'pass'" + (f" ({detail})" if detail else ""))
    if doc.get("scenario") != scenario:
        errors.append(f"result scenario is {doc.get('scenario')!r}, want {scenario!r}")
    if doc.get("platform") != platform:
        errors.append(f"result platform is {doc.get('platform')!r}, want {platform!r}")
    selection = doc.get("selection")
    if not isinstance(selection, dict):
        errors.append("result selection metadata is missing")
    else:
        mode = selection.get("mode")
        if scenario == BASELINE_SCENARIO:
            if mode != "fixed-baseline":
                errors.append(f"fixed baseline result selection.mode is {mode!r}, want 'fixed-baseline'")
        else:
            if mode != "moving":
                errors.append(
                    f"moving scenario result selection.mode is {mode!r}, want 'moving' "
                    "(explicit-manual runs are not qualification evidence)"
                )
            overrides = selection.get("overrides")
            if isinstance(overrides, dict):
                for key, value in overrides.items():
                    if value is not None:
                        errors.append(f"moving scenario result has explicit override {key}={value!r}")
    result_window = doc.get("supportWindow")
    if scenario == BASELINE_SCENARIO:
        if result_window is not None:
            errors.append("fixed baseline result must not claim a moving supportWindow")
        if doc.get("baseline") != BASELINE_ID:
            errors.append(f"fixed baseline result baseline is {doc.get('baseline')!r}, want {BASELINE_ID!r}")
        if doc.get("previous") != BASELINE_PREVIOUS or doc.get("current") != BASELINE_CURRENT:
            errors.append(
                f"fixed baseline result pair is {doc.get('previous')!r} -> {doc.get('current')!r}, "
                f"want {BASELINE_PREVIOUS} -> {BASELINE_CURRENT}"
            )
    else:
        if doc.get("baseline") is not None:
            errors.append(f"moving scenario result must not claim baseline {doc.get('baseline')!r}")
        if require_window:
            normalized = normalize_window(result_window)
            if normalized is None:
                errors.append("moving scenario result is missing resolved supportWindow {current, previous, oldestSupported}")
            elif window and normalized != window:
                errors.append(f"result supportWindow {normalized} does not match qualification window {window}")
    if isinstance(window, dict) and scenario != BASELINE_SCENARIO:
        exp_prev, exp_curr = expected_pair(scenario, window)
        if doc.get("previous") != exp_prev or doc.get("current") != exp_curr:
            errors.append(
                f"result resolved tags {doc.get('previous')!r} -> {doc.get('current')!r} "
                f"do not match scenario {scenario} window pair {exp_prev!r} -> {exp_curr!r}"
            )
    if not isinstance(doc.get("activeJobsAvailable"), bool):
        errors.append("result activeJobsAvailable is not a boolean")
    elif doc.get("activeJobsAvailable") is not True:
        reason = doc.get("activeJobsUnavailableReason") or "active-job cases were not executed"
        errors.append(f"active-job cases were not executed: {reason}")
    image = doc.get("activeJobImage")
    if not isinstance(image, str) or not image.strip():
        errors.append("result activeJobImage is missing")
    elif active_job_image and image != active_job_image:
        errors.append(f"result activeJobImage is {image!r}, want {active_job_image!r}")
    summary = doc.get("summary")
    if not isinstance(summary, dict):
        errors.append("result summary is missing")
    else:
        for key in SUMMARY_KEYS:
            val = summary.get(key)
            if not isinstance(val, int) or isinstance(val, bool) or val < 0:
                errors.append(f"result summary.{key} is invalid: {val!r}")
        if summary.get("mismatches") != 0:
            errors.append(f"result summary.mismatches is {summary.get('mismatches')!r}, want 0")
        total = summary.get("total")
        if isinstance(total, int) and total <= 0:
            errors.append("result summary.total is 0; required scenario executed no cases")
        if summary.get("matched") != total:
            errors.append(f"result summary.matched={summary.get('matched')!r} does not equal total={total!r}")
        counts_sum = sum(
            summary.get(k, 0) for k in ("pass", "fail", "unsupported")
            if isinstance(summary.get(k), int) and not isinstance(summary.get(k), bool)
        )
        if isinstance(total, int) and total > 0 and counts_sum != total:
            errors.append("result summary pass+fail+unsupported does not equal total")
    errors.extend(validate_result_cases(doc.get("cases"), version))
    return errors


def result_entry(scenario, path, artifact_ref, doc, load_error, platform, active_job_image,
                 window, run_reference, required=True):
    status = "missing"
    errors = []
    summary = dict(ZERO_SUMMARY)
    prev = None
    curr = None
    roles = roles_for(scenario, window, prev, curr)
    entry_image = active_job_image
    entry_active = False
    selection = None
    result_window = None
    if doc is None and (load_error is None):
        errors.append(f"result document missing: {path or artifact_ref or scenario}")
    elif load_error is not None:
        status = "fail"
        errors.append(load_error)
    else:
        status = "pass"
        prev = doc.get("previous") if isinstance(doc, dict) else None
        curr = doc.get("current") if isinstance(doc, dict) else None
        roles = roles_for(scenario, window, prev, curr)
        errors.extend(validate_result_doc(doc, scenario, platform, active_job_image, window=window,
                                          require_window=(scenario != BASELINE_SCENARIO)))
        summary = summary_of(doc)
        if isinstance(doc, dict):
            entry_image = doc.get("activeJobImage") or active_job_image
            entry_active = doc.get("activeJobsAvailable") is True
            selection = doc.get("selection") if isinstance(doc.get("selection"), dict) else None
            result_window = doc.get("supportWindow")
        if errors:
            status = "fail"
    entry = {
        "scenario": scenario,
        "required": bool(required),
        "status": status,
        "previous": prev,
        "current": curr,
        "roles": roles,
        "resolvedTags": [t for t in [prev, curr] if isinstance(t, str)],
        "supportWindow": result_window if isinstance(result_window, dict) else window,
        "platform": platform,
        "activeJobImage": entry_image or "",
        "activeJobsAvailable": entry_active,
        "selection": selection,
        "summary": summary,
        "resultArtifact": artifact_ref,
        "runReference": run_reference,
    }
    if scenario == BASELINE_SCENARIO:
        entry["baseline"] = (
            doc.get("baseline") if isinstance(doc, dict) and doc.get("baseline") else BASELINE_ID
        )
    if errors:
        entry["error"] = "; ".join(errors)
    return entry


def parse_result_args(paths):
    mapping = {}
    for spec in paths or []:
        if "=" not in spec:
            fail_usage(f"--result expects SCENARIO=FILE: {spec}")
        scenario, path = spec.split("=", 1)
        if scenario not in ALL_SCENARIOS:
            fail_usage(f"unknown --result scenario: {scenario}")
        if not path:
            fail_usage(f"--result for {scenario} has an empty path")
        mapping[scenario] = path
    return mapping


def resolve_selection(args):
    window = None
    release_tag = args.release_tag or ""
    selection_error = None
    selection_mode = None
    if args.window:
        window = parse_kv_window(args.window)
        if args.window_json:
            fail_usage("--window and --window-json are mutually exclusive")
    if args.window_json:
        doc = load_json(args.window_json, "window JSON")
        if doc is None:
            raise RuntimeError(f"window JSON file not found: {args.window_json}")
        window = normalize_window(doc.get("supportWindow") if isinstance(doc, dict) and "supportWindow" in doc else doc)
        if window is None:
            raise RuntimeError(f"invalid support window JSON: {args.window_json}")
    if args.selection:
        doc = load_json(args.selection, "selection plan")
        if doc is None:
            raise RuntimeError(f"selection plan not found: {args.selection}")
        if not isinstance(doc, dict) or doc.get("format") != SELECTION_FORMAT:
            raise RuntimeError(f"selection plan {args.selection} is not {SELECTION_FORMAT}")
        status = doc.get("status")
        sel = doc.get("selection") if isinstance(doc.get("selection"), dict) else {}
        selection_mode = sel.get("mode")
        if status != "selected":
            selection_error = f"scenario selection blocked: {doc.get('error') or 'selection did not succeed'}"
        else:
            if selection_mode != "moving":
                selection_error = (
                    f"selection mode is {selection_mode!r}, want 'moving' for required qualification"
                )
            sel_window = normalize_window(doc.get("supportWindow"))
            if sel_window is None:
                selection_error = selection_error or "selection plan has no resolved moving supportWindow"
            elif window is not None and sel_window != window:
                selection_error = selection_error or (
                    f"selection window {sel_window} conflicts with explicit window {window}"
                )
            else:
                window = sel_window
            sel_tag = doc.get("current") or (sel_window or {}).get("current")
            if not release_tag and sel_tag:
                release_tag = sel_tag
            elif release_tag and sel_tag and release_tag != sel_tag:
                selection_error = selection_error or (
                    f"--release-tag {release_tag} does not match selection current tag {sel_tag}"
                )
    return window, release_tag, selection_error, selection_mode


def cmd_generate(args):
    platform = args.platform
    result_map = parse_result_args(args.result)

    def result_path(scenario):
        if scenario in result_map:
            return result_map[scenario], result_map[scenario]
        if args.results_dir:
            return os.path.join(args.results_dir, scenario + ".json"), f"compat-results/{scenario}.json"
        return "", f"compat-results/{scenario}.json"

    window, release_tag, selection_error, _ = resolve_selection(args)

    loaded = {}
    for scenario in ALL_SCENARIOS:
        path, artifact = result_path(scenario)
        doc = None
        load_error = None
        if path and os.path.exists(path):
            try:
                doc = load_json(path, "compatibility result")
            except RuntimeError as exc:
                load_error = str(exc)
        loaded[scenario] = (path, artifact, doc, load_error)

    # Infer the window/release tag from results when no selection or explicit
    # window was supplied. Mixed windows across scenarios is a fail-closed error.
    if window is None and selection_error is None:
        windows = []
        currents = []
        for scenario in MOVING_SCENARIOS:
            doc = loaded[scenario][2]
            if isinstance(doc, dict):
                norm = normalize_window(doc.get("supportWindow"))
                if norm is not None:
                    windows.append((scenario, norm))
                if isinstance(doc.get("current"), str):
                    currents.append(doc["current"])
        unique = []
        for _, candidate in windows:
            if candidate not in unique:
                unique.append(candidate)
        if len(unique) == 1:
            window = unique[0]
            if not release_tag:
                release_tag = window["current"]
        elif len(unique) > 1:
            selection_error = f"scenario results resolved inconsistent support windows: {unique}"
        if not release_tag and len(set(currents)) == 1 and currents:
            release_tag = currents[0]

    entries = []
    for scenario in MOVING_SCENARIOS:
        path, artifact, doc, load_error = loaded[scenario]
        entries.append(result_entry(scenario, path, artifact, doc, load_error, platform,
                                    args.active_job_image, window, args.run_reference, required=True))

    baseline_entry = None
    bpath, bartifact, bdoc, bload_error = loaded[BASELINE_SCENARIO]
    if bpath and (os.path.exists(bpath) or bdoc is not None or bload_error is not None):
        baseline_entry = result_entry(BASELINE_SCENARIO, bpath, bartifact, bdoc, bload_error,
                                      platform, args.active_job_image, None, args.run_reference,
                                      required=True)
    elif args.require_baseline:
        baseline_entry = result_entry(BASELINE_SCENARIO, bpath, bartifact, None, None,
                                      platform, args.active_job_image, None, args.run_reference,
                                      required=True)

    if selection_error:
        for entry in entries:
            if entry["status"] == "pass":
                entry["status"] = "fail"
                entry["error"] = selection_error
            elif entry.get("error"):
                entry["error"] = selection_error + "; " + entry["error"]
    missing = [e["scenario"] for e in entries if e["status"] == "missing"]
    if baseline_entry is not None and baseline_entry["status"] == "missing" and args.require_baseline:
        missing.append(BASELINE_SCENARIO)
    counts = {"pass": 0, "fail": 0, "missing": 0}
    for entry in entries:
        counts[entry["status"]] = counts.get(entry["status"], 0) + 1
    if baseline_entry is not None:
        counts[baseline_entry["status"]] = counts.get(baseline_entry["status"], 0) + 1

    status = "pass"
    if selection_error:
        status = "fail"
    if any(e["status"] != "pass" for e in entries):
        status = "fail"
    if baseline_entry is not None and baseline_entry["status"] != "pass":
        status = "fail"
    if args.require_baseline and baseline_entry is None:
        status = "fail"
    if not release_tag:
        status = "fail"
    if window is None:
        status = "fail"

    active_image = args.active_job_image
    if not active_image:
        images = {
            e.get("activeJobImage") for e in entries + ([baseline_entry] if baseline_entry else [])
            if e.get("activeJobImage")
        }
        if len(images) == 1:
            active_image = next(iter(images))

    report = {
        "format": REPORT_FORMAT,
        "version": REPORT_VERSION,
        "status": status,
        "generatedAt": args.generated_at or datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "releaseTag": release_tag,
        "release": release_tag,
        "supportWindow": window,
        "policy": POLICY_PATH,
        "policyReference": POLICY_PATH,
        "platform": platform,
        "activeJobImage": active_image or "",
        "runReference": args.run_reference,
        "requiredScenarios": list(MOVING_SCENARIOS),
        "scenarios": entries,
        "baseline": baseline_entry,
        "baselineRequired": bool(args.require_baseline),
        "missingRequiredScenarios": missing,
        "summary": {
            "required": len(MOVING_SCENARIOS) + (1 if args.require_baseline else 0),
            "present": sum(1 for e in entries if e["status"] != "missing")
            + (1 if baseline_entry is not None and baseline_entry["status"] != "missing" else 0),
            "passed": counts.get("pass", 0),
            "failed": counts.get("fail", 0),
            "missing": counts.get("missing", 0),
        },
    }
    if selection_error:
        report["error"] = selection_error
    payload = json.dumps(report, indent=2) + "\n"
    if args.output == "-":
        sys.stdout.write(payload)
    else:
        parent = os.path.dirname(os.path.abspath(args.output))
        if parent:
            os.makedirs(parent, exist_ok=True)
        with open(args.output, "w", encoding="utf-8") as fh:
            fh.write(payload)
        print(
            f"compat-verified-combinations: wrote {args.output} "
            f"(status={status}, release={release_tag or 'unknown'}, "
            f"passed={counts.get('pass', 0)}, failed={counts.get('fail', 0)}, "
            f"missing={counts.get('missing', 0)})",
            file=sys.stderr,
        )
    if args.strict and status != "pass":
        return 1
    return 0


def validate_report(report, expected_release_tag="", require_baseline=False):
    errors = []
    if not isinstance(report, dict):
        return ["report is not a JSON object"]
    if report.get("format") != REPORT_FORMAT:
        errors.append(f"report format is {report.get('format')!r}, want {REPORT_FORMAT!r}")
    if report.get("version") != REPORT_VERSION or isinstance(report.get("version"), bool):
        errors.append(f"report version is {report.get('version')!r}, want {REPORT_VERSION}")
    if report.get("status") != "pass":
        errors.append(f"report status is {report.get('status')!r}, want 'pass'" + (
            f" ({report.get('error')})" if report.get("error") else ""
        ))
    if not isinstance(report.get("generatedAt"), str) or not report["generatedAt"].strip():
        errors.append("report generatedAt is missing")
    release_tag = report.get("releaseTag") or report.get("release")
    if not valid_tag(release_tag):
        errors.append(f"report releaseTag is invalid: {release_tag!r}")
    if expected_release_tag and release_tag != expected_release_tag:
        errors.append(f"report releaseTag {release_tag!r} does not match expected {expected_release_tag!r}")
    window = normalize_window(report.get("supportWindow"))
    if window is None:
        errors.append("report supportWindow is missing or invalid")
    elif valid_tag(release_tag) and window.get("current") != release_tag:
        errors.append(
            f"report supportWindow.current {window.get('current')!r} does not match releaseTag {release_tag!r}"
        )
    policy = report.get("policy") or report.get("policyReference")
    if policy != POLICY_PATH:
        errors.append(f"report policy reference is {policy!r}, want {POLICY_PATH!r}")
    scenarios = report.get("scenarios")
    if not isinstance(scenarios, list):
        errors.append("report scenarios is not a list")
        scenarios = []
    by_scenario = {}
    for entry in scenarios:
        if not isinstance(entry, dict):
            errors.append("report scenarios[] entry is not an object")
            continue
        scenario = entry.get("scenario")
        if scenario in by_scenario:
            errors.append(f"duplicate scenario entry: {scenario}")
        by_scenario[scenario] = entry
        if entry.get("status") != "pass":
            errors.append(f"scenario {scenario} status is {entry.get('status')!r}, want 'pass'" + (
                f" ({entry.get('error')})" if entry.get("error") else ""
            ))
        if entry.get("activeJobsAvailable") is not True:
            errors.append(f"scenario {scenario} did not execute active-job cases")
        summary = entry.get("summary") if isinstance(entry.get("summary"), dict) else {}
        if summary.get("mismatches") != 0:
            errors.append(f"scenario {scenario} summary.mismatches is {summary.get('mismatches')!r}, want 0")
        if not entry.get("platform"):
            errors.append(f"scenario {scenario} platform is missing")
        elif report.get("platform") and entry.get("platform") != report.get("platform"):
            errors.append(
                f"scenario {scenario} platform {entry.get('platform')!r} does not match report platform {report.get('platform')!r}"
            )
        if not entry.get("resultArtifact") and not entry.get("runReference"):
            errors.append(f"scenario {scenario} has neither resultArtifact nor runReference")
        if window and scenario in MOVING_SCENARIOS:
            exp_prev, exp_curr = expected_pair(scenario, window)
            if entry.get("previous") != exp_prev or entry.get("current") != exp_curr:
                errors.append(f"scenario {scenario} tags do not match support window")
    for scenario in MOVING_SCENARIOS:
        if scenario not in by_scenario:
            errors.append(f"report is missing required scenario entry: {scenario}")
    if report.get("missingRequiredScenarios"):
        errors.append(f"report lists missing required scenarios: {report.get('missingRequiredScenarios')}")
    baseline = report.get("baseline")
    if require_baseline:
        if not isinstance(baseline, dict):
            errors.append("report baseline entry is required but missing")
        elif baseline.get("status") != "pass":
            errors.append(f"baseline status is {baseline.get('status')!r}, want 'pass'")
    elif isinstance(baseline, dict) and baseline.get("status") != "pass":
        errors.append(f"baseline status is {baseline.get('status')!r}, want 'pass'")
    if isinstance(baseline, dict):
        if baseline.get("previous") != BASELINE_PREVIOUS or baseline.get("current") != BASELINE_CURRENT:
            errors.append("baseline entry pair is not the pinned v0.3.30 -> v0.3.31 pair")
        if baseline.get("activeJobsAvailable") is not True:
            errors.append("baseline did not execute active-job cases")
    return errors


def cmd_validate(args):
    if not args.report:
        fail_usage("validate requires --report FILE")
    report = load_json(args.report, "report")
    if report is None:
        print(f"compat-verified-combinations: FAIL: report not found: {args.report}", file=sys.stderr)
        return 1
    errors = validate_report(report, args.release_tag or "", args.require_baseline)
    if errors:
        for err in errors:
            print(f"compat-verified-combinations: FAIL: {err}", file=sys.stderr)
        return 1
    print(
        f"compat-verified-combinations: OK: release={report.get('releaseTag')} "
        f"scenarios={len(report.get('scenarios') or [])} baseline="
        f"{'pass' if isinstance(report.get('baseline'), dict) else 'not-run'}"
    )
    return 0


def cmd_check_result(args):
    if not args.scenario:
        fail_usage("check-result requires --scenario NAME")
    if args.scenario not in ALL_SCENARIOS:
        fail_usage(f"invalid --scenario: {args.scenario}")
    result_specs = args.result if isinstance(args.result, list) else ([args.result] if args.result else [])
    if not result_specs:
        fail_usage("check-result requires --result FILE")
    result_path = result_specs[-1]
    try:
        doc = load_json(result_path, "compatibility result")
    except RuntimeError as exc:
        print(f"compat-verified-combinations: FAIL: {exc}", file=sys.stderr)
        return 1
    if doc is None:
        print(f"compat-verified-combinations: FAIL: result not found: {result_path}", file=sys.stderr)
        return 1
    errors = validate_result_doc(
        doc, args.scenario, args.platform, args.active_job_image or "",
        window=None, require_window=(args.scenario != BASELINE_SCENARIO),
    )
    if errors:
        for err in errors:
            print(f"compat-verified-combinations: FAIL: {args.scenario}: {err}", file=sys.stderr)
        return 1
    print(
        f"compat-verified-combinations: OK: scenario={args.scenario} "
        f"previous={doc.get('previous')} current={doc.get('current')} "
        f"activeJobImage={doc.get('activeJobImage')} mismatches=0"
    )
    return 0


def cmd_check_schema(args):
    result_specs = args.result if isinstance(args.result, list) else ([args.result] if args.result else [])
    if not result_specs:
        fail_usage("check-schema requires --result FILE")
    result_path = result_specs[-1]
    try:
        doc = load_json(result_path, "compatibility result")
    except RuntimeError as exc:
        print(f"compat-verified-combinations: FAIL: {exc}", file=sys.stderr)
        return 1
    if doc is None:
        print(f"compat-verified-combinations: FAIL: result not found: {result_path}", file=sys.stderr)
        return 1
    errors = validate_result_schema(doc)
    if errors:
        for err in errors:
            print(f"compat-verified-combinations: FAIL: {err}", file=sys.stderr)
        return 1
    print(
        f"compat-verified-combinations: OK: schema version={doc.get('version')} "
        f"cases={len(doc.get('cases') or [])}"
    )
    return 0


def combos_text(entry):
    roles = entry.get("roles")
    if isinstance(roles, dict) and roles:
        parts = []
        for key in sorted(roles):
            value = roles[key]
            if isinstance(value, list):
                parts.append(f"{key}=" + "+".join(str(v) for v in value))
            else:
                parts.append(f"{key}={value}")
        return ", ".join(parts)
    if entry.get("previous") or entry.get("current"):
        return f"previous={entry.get('previous')} -> current={entry.get('current')}"
    return "-"


def cmd_summary(args):
    if not args.report:
        fail_usage("summary requires --report FILE")
    report = load_json(args.report, "report")
    if report is None:
        print(f"### Verified compatibility combinations\n\n- status: `fail`\n- error: report not found (`{args.report}`)")
        return 1
    print("### Verified compatibility combinations")
    print()
    print(f"- status: `{report.get('status')}`")
    print(f"- release: `{report.get('releaseTag') or report.get('release')}`")
    window = normalize_window(report.get("supportWindow"))
    if window:
        print(
            f"- support window: current=`{window['current']}`, "
            f"previous=`{window['previous']}`, oldest-supported=`{window['oldestSupported']}`"
        )
    else:
        print("- support window: `unresolved`")
    print(f"- platform: `{report.get('platform')}`")
    print(f"- active-job image: `{report.get('activeJobImage')}`")
    print(f"- policy: `{report.get('policy') or POLICY_PATH}`")
    if report.get("runReference"):
        print(f"- run reference: `{report.get('runReference')}`")
    if report.get("error"):
        print(f"- error: {report.get('error')}")
    print()
    print("| Scenario | Combinations | Status | Summary | Artifact |")
    print("| --- | --- | --- | --- | --- |")
    entries = list(report.get("scenarios") or [])
    if isinstance(report.get("baseline"), dict):
        entries.append(report["baseline"])
    for entry in entries:
        if not isinstance(entry, dict):
            continue
        summary = summary_of(entry)
        counts = (
            f"total={summary['total']}, pass={summary['pass']}, "
            f"expected-fail={summary['fail']}, unsupported={summary['unsupported']}, "
            f"mismatches={summary['mismatches']}"
        )
        artifact = entry.get("resultArtifact") or "-"
        status = entry.get("status") or "unknown"
        error = f" — {entry.get('error')}" if entry.get("error") else ""
        print(
            f"| `{entry.get('scenario')}` | {combos_text(entry)} | `{status}`{error} | "
            f"{counts} | `{artifact}` |"
        )
    missing = report.get("missingRequiredScenarios") or []
    if missing:
        print()
        print("Missing required scenarios: " + ", ".join(f"`{m}`" for m in missing))
    return 0


def build_parser():
    parser = argparse.ArgumentParser(add_help=False)
    parser.add_argument("subcommand", nargs="?")
    parser.add_argument("-h", "--help", action="store_true")
    parser.add_argument("--results-dir", default="")
    parser.add_argument("--result", action="append", default=[])
    parser.add_argument("--selection", default="")
    parser.add_argument("--window", default="")
    parser.add_argument("--window-json", default="")
    parser.add_argument("--release-tag", default="")
    parser.add_argument("--platform", default="linux-amd64")
    parser.add_argument("--active-job-image", default="")
    parser.add_argument("--run-reference", default=None)
    parser.add_argument("--require-baseline", action="store_true")
    parser.add_argument("--generated-at", default="")
    parser.add_argument("--output", default="compat-verified-combinations.json")
    parser.add_argument("--strict", action="store_true")
    parser.add_argument("--report", default="")
    parser.add_argument("--scenario", default="")
    return parser


def main():
    if not ARGV or ARGV[0] in ("-h", "--help"):
        print_usage()
        return 0
    args = build_parser().parse_args(ARGV)
    if args.help:
        print_usage()
        return 0
    if not args.subcommand:
        fail_usage("missing subcommand")
    if args.scenario and "=" in args.scenario:
        fail_usage("--scenario takes a scenario name, not SCENARIO=FILE")
    if args.subcommand == "generate":
        try:
            return cmd_generate(args)
        except RuntimeError as exc:
            print(f"compat-verified-combinations: ERROR: {exc}", file=sys.stderr)
            return 2
    if args.subcommand == "validate":
        try:
            return cmd_validate(args)
        except RuntimeError as exc:
            print(f"compat-verified-combinations: ERROR: {exc}", file=sys.stderr)
            return 2
    if args.subcommand == "check-result":
        return cmd_check_result(args)
    if args.subcommand == "check-schema":
        return cmd_check_schema(args)
    if args.subcommand == "summary":
        return cmd_summary(args)
    fail_usage(f"unknown subcommand: {args.subcommand}")


if __name__ == "__main__":
    sys.exit(main())
PY
