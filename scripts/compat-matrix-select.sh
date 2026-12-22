#!/usr/bin/env bash
# Dynamic release discovery and moving-scenario selection for the released-binary
# compatibility harness (docs/contributing/compatibility-support-policy.md).
#
# Discovers published release tags (non-draft, non-prerelease v* releases) from
# GitHub releases/tags metadata or an offline JSON file, resolves the
# {N, N-1, N-2} support window, and selects the requested scenario's release
# pair/roles. Explicit overrides and the fixed v0.3.30 -> v0.3.31 baseline are
# preserved. Selection fails closed when a required release lacks a pinned
# fixture, published asset/checksum metadata, or harness isolation support.
#
# Usage:
#   scripts/compat-matrix-select.sh select [flags]
#   scripts/compat-matrix-select.sh releases [flags]
#   scripts/compat-matrix-select.sh --help
#
# Requires python3. No network access is used when --releases-file is supplied.
set -euo pipefail
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
if ! command -v python3 >/dev/null 2>&1; then
  echo "compat-matrix-select: python3 is required" >&2
  exit 2
fi
stdin_file=""
cleanup_stdin() {
  if [ -n "$stdin_file" ]; then
    rm -f "$stdin_file"
  fi
}
trap cleanup_stdin EXIT
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --releases-file)
      if [ "$#" -ge 2 ] && [ "$2" = "-" ]; then
        stdin_file=$(mktemp "${TMPDIR:-/tmp}/sandman-compat-metadata.XXXXXX")
        cat > "$stdin_file"
        args+=(--releases-file "$stdin_file")
        shift 2
      else
        args+=("$1")
        shift
        if [ "$#" -gt 0 ]; then
          args+=("$1")
          shift
        fi
      fi
      ;;
    --releases-file=-)
      stdin_file=$(mktemp "${TMPDIR:-/tmp}/sandman-compat-metadata.XXXXXX")
      cat > "$stdin_file"
      args+=(--releases-file "$stdin_file")
      shift
      ;;
    *)
      args+=("$1")
      shift
      ;;
  esac
done
python3 - "$repo_root" "${args[@]}" <<'PY'
import json
import os
import re
import sys
import urllib.error
import urllib.request

REPO_ROOT = sys.argv[1]
ARGV = sys.argv[2:]

DEFAULT_RELEASES_API = "https://api.github.com/repos/theycallmeloki/sandman/releases?per_page=100"
DEFAULT_TAGS_API = "https://api.github.com/repos/theycallmeloki/sandman/tags?per_page=100"
DEFAULT_FIXED_PREVIOUS = "v0.3.30"
DEFAULT_FIXED_CURRENT = "v0.3.31"
DEFAULT_BASELINE = "fixed-baseline-v0.3.30-v0.3.31"
DEFAULT_MIN_ISOLATION_TAG = "v0.3.30"
DEFAULT_HISTORICAL_FIXTURE_TAGS = ["v0.3.9", "v0.3.18", "v0.3.21"]

SCENARIOS = [
    "previous-release-to-current",
    "oldest-supported-to-current",
    "current-daemon-previous-worker",
    "previous-daemon-current-worker",
    "historical-backup-to-current",
    "fixed-historical-regression-pair",
]
MOVING_SCENARIOS = SCENARIOS[:-1]
ALL_CASE_GROUPS = [
    "previous-cli-current-daemon",
    "current-cli-previous-daemon",
    "previous-worker-current-daemon",
    "current-worker-previous-daemon",
    "mixed-fleet-rolling-upgrade",
    "previous-state-backup-current-daemon",
    "current-state-backup-previous-binary",
]
SCENARIO_CASE_GROUPS = {
    "previous-release-to-current": ALL_CASE_GROUPS,
    "oldest-supported-to-current": ALL_CASE_GROUPS,
    "current-daemon-previous-worker": ["previous-worker-current-daemon"],
    "previous-daemon-current-worker": ["current-worker-previous-daemon"],
    "historical-backup-to-current": ["previous-state-backup-current-daemon"],
    "fixed-historical-regression-pair": ALL_CASE_GROUPS,
}

USAGE = """usage: scripts/compat-matrix-select.sh [subcommand] [flags]

subcommands:
  select      resolve a scenario selection plan (default)
  releases    list discovered published releases

flags:
  --scenario NAME              scenario to select:
                               previous-release-to-current,
                               oldest-supported-to-current,
                               current-daemon-previous-worker,
                               previous-daemon-current-worker,
                               historical-backup-to-current,
                               fixed-historical-regression-pair
  --fixed-baseline             alias for --scenario fixed-historical-regression-pair;
                               never reads release metadata or the network
  --previous TAG               explicit previous/released override (N-1 role;
                               the fixed baseline refuses retargeting)
  --current TAG                explicit current override (N role; the fixed
                               baseline refuses retargeting)
  --oldest-supported TAG       explicit oldest-supported override (N-2 role)
  --source SOURCE              releases | tags | metadata (default: metadata when
                               --releases-file is set, else releases)
  --releases-file FILE         offline GitHub-releases-shaped JSON metadata ('-' = stdin)
  --releases-api-url URL       releases API URL (default GitHub releases API; env
                               COMPAT_RELEASES_API_URL)
  --tags-api-url URL           tags API URL (default GitHub tags API; env COMPAT_TAGS_API_URL)
  --fixtures-dir DIR           pinned release fixture directory
                               (default testdata/compatibility)
  --migration-fixtures-dir DIR historical migration fixture directory
                               (default testdata/migrations)
  --platform OS-ARCH           platform whose fixtures/assets are checked (default from uname)
  --minimum-isolation-tag TAG  earliest release with harness isolation flags
                               (default v0.3.30)
  --historical-fixture-tags CSV historical backup fixture releases
                               (default v0.3.9,v0.3.18,v0.3.21)
  --timeout SECONDS            metadata fetch timeout (default 30)
  -h, --help                   show this help
"""

class UsageError(Exception):
    pass

class DiscoveryError(Exception):
    pass

class Blocked(Exception):
    def __init__(self, message, limitations=None):
        super().__init__(message)
        self.message = message
        self.limitations = limitations or [message]


def norm_tag(value):
    value = (value or "").strip()
    if not value:
        return ""
    if not value.startswith("v"):
        value = "v" + value
    return value


def valid_tag(tag):
    return bool(re.match(r"^v[0-9][0-9A-Za-z._-]*$", tag or ""))


def natural_key(tag):
    parts = re.findall(r"[0-9]+|[A-Za-z]+", tag.lstrip("v"))
    key = []
    for part in parts:
        if part.isdigit():
            key.append((0, int(part)))
        else:
            key.append((1, part.lower()))
    return tuple(key) + ((2, tag),)


def is_draft(entry):
    value = entry.get("draft", False)
    return value is True or str(value).lower() == "true"


def is_prerelease(entry):
    value = entry.get("prerelease", False)
    return value is True or str(value).lower() == "true"


def entry_tag(entry):
    if isinstance(entry, str):
        return norm_tag(entry)
    if not isinstance(entry, dict):
        return ""
    raw = entry.get("tag_name") or entry.get("tagName") or entry.get("tag") or entry.get("name") or ""
    return norm_tag(str(raw))


def entry_timestamp(entry):
    if not isinstance(entry, dict):
        return ""
    for key in ("published_at", "publishedAt", "created_at", "createdAt"):
        value = entry.get(key)
        if value:
            return str(value)
    return ""


def entry_asset_names(entry):
    if not isinstance(entry, dict):
        return None
    raw = entry.get("assets")
    names = []
    if isinstance(raw, list):
        for item in raw:
            if isinstance(item, str):
                names.append(item)
            elif isinstance(item, dict):
                name = item.get("name") or item.get("asset") or ""
                if name:
                    names.append(str(name))
        return names
    if isinstance(raw, list) or raw is None:
        return None
    return None


def extract_entries(doc, source):
    if isinstance(doc, list):
        raw = doc
    elif isinstance(doc, dict):
        raw = None
        for key in ("releases", "tags", "published", "items"):
            if isinstance(doc.get(key), list):
                raw = doc[key]
                break
        if raw is None:
            raise DiscoveryError("release metadata JSON has no releases/tags list")
    else:
        raise DiscoveryError("release metadata JSON must be an object or array")

    entries = []
    seen = {}
    for item in raw:
        tag = entry_tag(item)
        if not valid_tag(tag):
            continue
        if source in ("releases", "metadata"):
            if isinstance(item, dict) and (is_draft(item) or is_prerelease(item)):
                continue
        record = {
            "tag": tag,
            "timestamp": entry_timestamp(item),
            "assets": entry_asset_names(item),
        }
        if tag in seen:
            existing = seen[tag]
            if not existing["timestamp"] and record["timestamp"]:
                existing["timestamp"] = record["timestamp"]
            if existing["assets"] is None and record["assets"] is not None:
                existing["assets"] = record["assets"]
            continue
        seen[tag] = record
        entries.append(record)
    if not entries:
        raise DiscoveryError("no published v* releases discovered from %s" % source)
    return sort_entries(entries)


def sort_entries(entries):
    if all(e["timestamp"] for e in entries):
        return sorted(entries, key=lambda e: (e["timestamp"], natural_key(e["tag"])), reverse=True)
    return sorted(entries, key=lambda e: natural_key(e["tag"]), reverse=True)


def fetch_text(url, timeout):
    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "sandman-compat-matrix-select",
    }
    token = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN")
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(url, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.read().decode("utf-8")
    except urllib.error.HTTPError as exc:
        raise DiscoveryError("metadata fetch failed (%s): HTTP %s %s" % (url, exc.code, exc.reason))
    except Exception as exc:
        raise DiscoveryError("metadata fetch failed (%s): %s" % (url, exc))


def load_metadata(opts):
    source = opts["source"]
    if not source:
        source = "metadata" if opts["releases_file"] else "releases"
    if source == "metadata":
        if not opts["releases_file"]:
            raise UsageError("--source metadata requires --releases-file")
        raw = read_local_metadata(opts["releases_file"])
        kind = "metadata"
    elif source == "releases":
        if opts["releases_file"]:
            raw = read_local_metadata(opts["releases_file"])
            kind = "releases"
        else:
            url = opts["releases_api_url"] or os.environ.get("COMPAT_RELEASES_API_URL") or DEFAULT_RELEASES_API
            raw = fetch_text(url, opts["timeout"])
            kind = "releases"
    elif source == "tags":
        if opts["releases_file"]:
            raw = read_local_metadata(opts["releases_file"])
            kind = "tags"
        else:
            url = opts["tags_api_url"] or os.environ.get("COMPAT_TAGS_API_URL") or DEFAULT_TAGS_API
            raw = fetch_text(url, opts["timeout"])
            kind = "tags"
    else:
        raise UsageError("invalid --source: %s (expected releases, tags, or metadata)" % source)
    try:
        doc = json.loads(raw)
    except Exception as exc:
        raise DiscoveryError("could not parse release metadata as JSON: %s" % exc)
    entries = extract_entries(doc, kind)
    return source, entries


def read_local_metadata(path):
    if path == "-":
        return sys.stdin.read()
    try:
        with open(path, "r", encoding="utf-8") as fh:
            return fh.read()
    except OSError as exc:
        raise DiscoveryError("could not read release metadata %s: %s" % (path, exc))


def detect_platform():
    if sys.platform.startswith("linux"):
        osname = "linux"
    elif sys.platform == "darwin":
        osname = "darwin"
    else:
        raise UsageError("unsupported OS for release fixture selection: %s" % sys.platform)
    import platform as _platform
    machine = _platform.machine().lower()
    if machine in ("x86_64", "amd64"):
        arch = "amd64"
    elif machine in ("arm64", "aarch64"):
        arch = "arm64"
    else:
        raise UsageError("unsupported architecture for release fixture selection: %s" % machine)
    return osname + "-" + arch


def load_fixture(fixtures_dir, tag, platform):
    path = os.path.join(fixtures_dir, "release-%s.json" % tag)
    if not os.path.isfile(path):
        raise Blocked("missing pinned release fixture: %s" % path)
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except Exception as exc:
        raise Blocked("invalid pinned release fixture %s: %s" % (path, exc))
    if doc.get("format") != "sandman-release-fixture" or doc.get("version") != 1:
        raise Blocked("invalid pinned release fixture %s: expected format sandman-release-fixture version 1" % path)
    if doc.get("tag") != tag:
        raise Blocked("pinned release fixture %s tag %r does not match %s" % (path, doc.get("tag"), tag))
    version_number = doc.get("versionNumber")
    if version_number and version_number != tag[1:]:
        raise Blocked("pinned release fixture %s versionNumber=%s does not match tag %s" % (path, version_number, tag))
    assets = doc.get("assets")
    plat = assets.get(platform) if isinstance(assets, dict) else None
    if not isinstance(plat, dict):
        raise Blocked("pinned release fixture %s has no asset entry for platform %s" % (path, platform))
    sha = str(plat.get("sha256", ""))
    if not re.match(r"^[0-9a-f]{64}$", sha):
        raise Blocked("pinned release fixture %s has no valid sha256 for platform %s" % (path, platform))
    asset = plat.get("asset") or ("sandman-%s" % platform)
    checksum_asset = plat.get("checksumAsset") or (asset + ".sha256")
    return {
        "path": path,
        "asset": asset,
        "checksumAsset": checksum_asset,
        "harnessIsolation": doc.get("harnessIsolation"),
    }


def check_isolation(tag, fixture, min_tag):
    flag = fixture.get("harnessIsolation")
    if flag is True:
        return
    if flag is False:
        raise Blocked("release %s does not support harness isolation flags (fixture harnessIsolation=false)" % tag)
    if natural_key(tag) < natural_key(min_tag):
        raise Blocked(
            "release %s predates harness isolation flags (minimum %s); it is not a moving-window partner"
            % (tag, min_tag)
        )


def check_asset_metadata(tag, entry, fixture, source, explicit_manual):
    if entry is None:
        if explicit_manual:
            return "overrides tag %s is not in discovered release metadata; asset metadata not checked" % tag
        raise Blocked("required release %s is not present in discovered published release metadata" % tag)
    assets = entry.get("assets")
    if assets is None:
        if source == "tags":
            return "tag source has no asset list for %s; acquire_release verifies checksums at download" % tag
        if explicit_manual:
            return "release metadata has no asset list for %s; acquire_release verifies checksums at download" % tag
        raise Blocked("published release metadata has no asset list for required release %s" % tag)
    required = [fixture["asset"], fixture["checksumAsset"]]
    missing = [name for name in required if name not in assets]
    if missing:
        raise Blocked(
            "release %s metadata lacks required asset(s) for %s: %s"
            % (tag, fixture["asset"] + "/" + fixture["checksumAsset"], ", ".join(missing))
        )


def check_historical_fixtures(tags, migrations_dir):
    if not tags:
        return
    provenance = {}
    provenance_path = os.path.join(migrations_dir, "provenance.json")
    if os.path.isfile(provenance_path):
        try:
            with open(provenance_path, "r", encoding="utf-8") as fh:
                doc = json.load(fh)
            rels = doc.get("releases")
            if isinstance(rels, dict):
                provenance = rels
        except Exception:
            provenance = {}
    missing = []
    for tag in tags:
        if any(k == tag or norm_tag(k) == tag for k in provenance):
            continue
        if os.path.isdir(os.path.join(migrations_dir, norm_tag(tag).lstrip("v"))):
            continue
        if os.path.isdir(os.path.join(migrations_dir, tag)):
            continue
        missing.append(tag)
    if missing:
        raise Blocked("missing historical migration fixture release(s): %s" % ", ".join(missing))


def parse_args(argv):
    opts = {
        "subcommand": "",
        "scenario": "",
        "fixed_baseline": False,
        "previous": None,
        "current": None,
        "oldest_supported": None,
        "source": "",
        "releases_file": os.environ.get("COMPAT_RELEASES_FILE") or "",
        "releases_api_url": "",
        "tags_api_url": "",
        "fixtures_dir": os.environ.get("COMPAT_RELEASE_FIXTURES_DIR") or os.path.join(REPO_ROOT, "testdata", "compatibility"),
        "migration_fixtures_dir": os.path.join(REPO_ROOT, "testdata", "migrations"),
        "platform": os.environ.get("COMPAT_PLATFORM") or "",
        "minimum_isolation_tag": DEFAULT_MIN_ISOLATION_TAG,
        "historical_fixture_tags": list(DEFAULT_HISTORICAL_FIXTURE_TAGS),
        "timeout": 30,
    }
    if argv and not argv[0].startswith("-") and argv[0] not in ("select", "releases"):
        raise UsageError("unknown subcommand: %s (try --help)" % argv[0])
    i = 0
    if argv and argv[0] in ("select", "releases"):
        opts["subcommand"] = argv[0]
        i = 1
    while i < len(argv):
        arg = argv[i]
        if arg in ("-h", "--help"):
            print(USAGE, end="")
            raise SystemExit(0)
        if arg in ("--scenario", "--previous", "--current", "--oldest-supported", "--source",
                   "--releases-file", "--releases-api-url", "--tags-api-url", "--fixtures-dir",
                   "--migration-fixtures-dir", "--platform", "--minimum-isolation-tag",
                   "--historical-fixture-tags", "--timeout"):
            if i + 1 >= len(argv):
                raise UsageError("%s requires a value" % arg)
            value = argv[i + 1]
            i += 2
            if arg == "--scenario":
                opts["scenario"] = value
            elif arg == "--previous":
                opts["previous"] = norm_tag(value)
            elif arg == "--current":
                opts["current"] = norm_tag(value)
            elif arg == "--oldest-supported":
                opts["oldest_supported"] = norm_tag(value)
            elif arg == "--source":
                opts["source"] = value
            elif arg == "--releases-file":
                opts["releases_file"] = value
            elif arg == "--releases-api-url":
                opts["releases_api_url"] = value
            elif arg == "--tags-api-url":
                opts["tags_api_url"] = value
            elif arg == "--fixtures-dir":
                opts["fixtures_dir"] = value
            elif arg == "--migration-fixtures-dir":
                opts["migration_fixtures_dir"] = value
            elif arg == "--platform":
                opts["platform"] = value
            elif arg == "--minimum-isolation-tag":
                opts["minimum_isolation_tag"] = norm_tag(value)
            elif arg == "--historical-fixture-tags":
                if value.strip() == "":
                    opts["historical_fixture_tags"] = []
                else:
                    opts["historical_fixture_tags"] = [norm_tag(x.strip()) for x in value.split(",") if x.strip()]
            elif arg == "--timeout":
                try:
                    opts["timeout"] = int(value)
                except ValueError:
                    raise UsageError("--timeout must be a positive integer")
                if opts["timeout"] < 1:
                    raise UsageError("--timeout must be a positive integer")
            continue
        if arg == "--fixed-baseline":
            opts["fixed_baseline"] = True
            i += 1
            continue
        if arg.startswith("--") and "=" in arg:
            key, value = arg.split("=", 1)
            argv = argv[:i] + [key, value] + argv[i + 1:]
            continue
        raise UsageError("unknown argument: %s (try --help)" % arg)
    if not opts["subcommand"]:
        opts["subcommand"] = "select"
    for key in ("previous", "current", "oldest_supported", "minimum_isolation_tag"):
        value = opts.get(key)
        if value and not valid_tag(value):
            raise UsageError("invalid release tag for --%s: %s" % (key.replace("_", "-"), value))
    if opts["scenario"] and opts["scenario"] not in SCENARIOS:
        raise UsageError("invalid --scenario: %s (expected one of: %s)" % (opts["scenario"], ", ".join(SCENARIOS)))
    if opts["source"] and opts["source"] not in ("releases", "tags", "metadata"):
        raise UsageError("invalid --source: %s (expected releases, tags, or metadata)" % opts["source"])
    return opts


def releases_plan(opts):
    source, entries = load_metadata(opts)
    return {
        "format": "sandman-release-discovery",
        "version": 1,
        "status": "ok",
        "source": source,
        "published": [e["tag"] for e in entries],
    }


def select_plan(opts):
    scenario = opts["scenario"]
    if opts["fixed_baseline"]:
        if scenario and scenario != "fixed-historical-regression-pair":
            raise UsageError("--fixed-baseline conflicts with --scenario %s" % scenario)
        scenario = "fixed-historical-regression-pair"
    explicit_previous = opts["previous"]
    explicit_current = opts["current"]
    explicit_oldest = opts["oldest_supported"]
    overrides = {
        "previous": explicit_previous,
        "current": explicit_current,
        "oldestSupported": explicit_oldest,
    }
    any_override = any(v is not None for v in overrides.values())

    if not scenario:
        scenario = "previous-release-to-current"
    if scenario == "fixed-historical-regression-pair":
        if any_override:
            mismatches = []
            if explicit_previous and explicit_previous != DEFAULT_FIXED_PREVIOUS:
                mismatches.append("--previous %s" % explicit_previous)
            if explicit_current and explicit_current != DEFAULT_FIXED_CURRENT:
                mismatches.append("--current %s" % explicit_current)
            if explicit_oldest:
                mismatches.append("--oldest-supported %s" % explicit_oldest)
            if mismatches:
                raise Blocked(
                    "fixed-historical-regression-pair is pinned to %s -> %s and cannot be retargeted (%s)"
                    % (DEFAULT_FIXED_PREVIOUS, DEFAULT_FIXED_CURRENT, ", ".join(mismatches))
                )
        prev_tag = DEFAULT_FIXED_PREVIOUS
        curr_tag = DEFAULT_FIXED_CURRENT
        platform = opts["platform"] or detect_platform()
        limitations = []
        try:
            for tag in (prev_tag, curr_tag):
                fixture = load_fixture(opts["fixtures_dir"], tag, platform)
                # The fixed baseline is permanently pinned and independent of
                # moving-window configuration; only an explicit fixture
                # harnessIsolation=false or the pinned pair's own minimum can
                # reject it.
                check_isolation(tag, fixture, DEFAULT_MIN_ISOLATION_TAG)
        except Blocked as exc:
            return blocked_plan(opts, scenario, "fixed-baseline", "fixed-baseline",
                                overrides, None, DEFAULT_BASELINE, prev_tag, curr_tag, exc)
        plan = base_plan(opts, scenario, "fixed-baseline", "fixed-baseline", overrides, None,
                         DEFAULT_BASELINE, prev_tag, curr_tag)
        plan["roles"] = {"previous": prev_tag, "current": curr_tag}
        plan["requiredReleases"] = [prev_tag, curr_tag]
        plan["limitations"] = limitations
        return plan

    # Moving scenarios. Skip metadata fetching only when every role tag needed
    # by the scenario is explicitly supplied.
    platform = opts["platform"] or detect_platform()
    source, entries = None, None
    published = []
    window = None

    def need_metadata():
        nonlocal source, entries, published, window
        if source is None:
            source, entries = load_metadata(opts)
            published = [e["tag"] for e in entries]
            n = published[0]
            prev = published[1] if len(published) >= 2 else None
            oldest = published[2] if len(published) >= 3 else published[-1]
            window = {"current": n, "previous": prev, "oldestSupported": oldest}

    metadata_requested = bool(
        opts["releases_file"] or opts["source"] or opts["releases_api_url"] or opts["tags_api_url"]
    )
    if scenario == "historical-backup-to-current":
        # historical-backup-to-current needs current, previous, and oldest.
        if metadata_requested or not (explicit_current and explicit_previous and explicit_oldest):
            need_metadata()
    elif scenario == "oldest-supported-to-current":
        if metadata_requested or not (explicit_current and (explicit_oldest or explicit_previous)):
            need_metadata()
    else:
        if metadata_requested or not (explicit_current and explicit_previous):
            need_metadata()

    if window is not None:
        curr_default = window["current"]
        prev_default = window["previous"]
        oldest_default = window["oldestSupported"]
    else:
        curr_default = None
        prev_default = None
        oldest_default = None

    def relative_roles(curr):
        # Explicit --current overrides resolve their predecessor roles from the
        # discovered release order rather than reusing the latest window's N-1.
        if window is not None and curr in published:
            idx = published.index(curr)
            rel_prev = published[idx + 1] if idx + 1 < len(published) else None
            rel_oldest = published[idx + 2] if idx + 2 < len(published) else published[-1]
            return rel_prev, rel_oldest
        return prev_default, oldest_default

    roles = {}
    if scenario in ("previous-release-to-current", "current-daemon-previous-worker",
                    "previous-daemon-current-worker"):
        curr_tag = explicit_current or curr_default
        if explicit_previous:
            prev_tag = explicit_previous
        elif explicit_current:
            prev_tag = relative_roles(curr_tag)[0]
        else:
            prev_tag = prev_default
        if not curr_tag or not prev_tag:
            raise Blocked("scenario %s requires both current and previous published releases (found %s)" % (scenario, published or "no metadata"))
        if curr_tag == prev_tag:
            raise Blocked("scenario %s requires distinct previous and current releases (both %s)" % (scenario, curr_tag))
        if scenario == "current-daemon-previous-worker":
            roles = {"daemon": curr_tag, "worker": prev_tag}
        elif scenario == "previous-daemon-current-worker":
            roles = {"daemon": prev_tag, "worker": curr_tag}
        else:
            roles = {"previous": prev_tag, "current": curr_tag}
        required = [prev_tag, curr_tag]
    elif scenario == "oldest-supported-to-current":
        curr_tag = explicit_current or curr_default
        if explicit_oldest:
            older_tag = explicit_oldest
        elif explicit_previous:
            older_tag = explicit_previous
        elif explicit_current:
            older_tag = relative_roles(curr_tag)[1]
        else:
            older_tag = oldest_default
        if not curr_tag or not older_tag:
            raise Blocked("scenario oldest-supported-to-current requires current and oldest-supported releases (found %s)" % (published or "no metadata"))
        if curr_tag == older_tag:
            raise Blocked("scenario oldest-supported-to-current requires distinct oldest-supported and current releases (both %s)" % curr_tag)
        prev_tag, curr_tag = older_tag, curr_tag
        roles = {"oldestSupported": older_tag, "current": curr_tag}
        required = [older_tag, curr_tag]
    else:  # historical-backup-to-current
        curr_tag = explicit_current or curr_default
        if explicit_current and window is not None:
            rel_prev, rel_oldest = relative_roles(curr_tag)
        else:
            rel_prev, rel_oldest = prev_default, oldest_default
        if explicit_previous:
            prev_tag_role = explicit_previous
        else:
            prev_tag_role = rel_prev
        if explicit_oldest:
            oldest_tag = explicit_oldest
        else:
            oldest_tag = rel_oldest
        if not curr_tag or (not prev_tag_role and not oldest_tag):
            raise Blocked("scenario historical-backup-to-current requires current and prior backup releases (found %s)" % (published or "no metadata"))
        backup_releases = []
        for tag in (prev_tag_role, oldest_tag):
            if tag and tag != curr_tag and tag not in backup_releases:
                backup_releases.append(tag)
        if not backup_releases:
            raise Blocked("scenario historical-backup-to-current requires a backup release distinct from current %s" % curr_tag)
        prev_tag = backup_releases[0]
        roles = {"current": curr_tag, "backupReleases": backup_releases}
        required = []
        for tag in (curr_tag,) + tuple(backup_releases):
            if tag not in required:
                required.append(tag)

    mode = "explicit-manual" if any_override else "moving"
    effective_source = source if source is not None else "explicit"
    plan = base_plan(opts, scenario, mode, effective_source, overrides, window, None, prev_tag, curr_tag)
    plan["roles"] = roles
    plan["requiredReleases"] = required
    if scenario == "historical-backup-to-current":
        plan["backupReleases"] = backup_releases
        plan["historicalFixtureReleases"] = list(opts["historical_fixture_tags"])
    else:
        plan["backupReleases"] = []
        plan["historicalFixtureReleases"] = []

    limitations = []
    try:
        entry_by_tag = {}
        if entries is not None:
            entry_by_tag = {e["tag"]: e for e in entries}
        for tag in required:
            fixture = load_fixture(opts["fixtures_dir"], tag, platform)
            check_isolation(tag, fixture, opts["minimum_isolation_tag"])
            note = check_asset_metadata(tag, entry_by_tag.get(tag), fixture, effective_source, mode == "explicit-manual")
            if note:
                limitations.append(note)
        if scenario == "historical-backup-to-current":
            check_historical_fixtures(opts["historical_fixture_tags"], opts["migration_fixtures_dir"])
    except Blocked as exc:
        return blocked_plan(opts, scenario, mode, effective_source, overrides, window, None,
                            prev_tag, curr_tag, exc, roles=roles, required=required,
                            limitations=limitations, extra=plan)

    plan["limitations"] = limitations
    return plan


def base_plan(opts, scenario, mode, source, overrides, window, baseline, previous, current):
    return {
        "format": "sandman-compat-selection",
        "version": 1,
        "status": "selected",
        "scenario": scenario,
        "selection": {
            "mode": mode,
            "source": source,
            "overrides": {
                "previous": overrides["previous"],
                "current": overrides["current"],
                "oldestSupported": overrides["oldestSupported"],
            },
        },
        "supportWindow": window,
        "baseline": baseline,
        "roles": {"previous": previous, "current": current},
        "previous": previous,
        "current": current,
        "caseGroups": list(SCENARIO_CASE_GROUPS[scenario]),
        "requiredReleases": [previous, current],
        "backupReleases": [],
        "historicalFixtureReleases": [],
        "limitations": [],
    }


def blocked_plan(opts, scenario, mode, source, overrides, window, baseline,
                 previous, current, exc, roles=None, required=None, limitations=None, extra=None):
    if extra is not None:
        plan = dict(extra)
    else:
        plan = base_plan(opts, scenario, mode, source, overrides, window, baseline, previous, current)
    plan["status"] = "blocked"
    plan["error"] = exc.message
    merged = list(limitations or [])
    for item in exc.limitations or [exc.message]:
        if item not in merged:
            merged.append(item)
    plan["limitations"] = merged
    if roles is not None:
        plan["roles"] = roles
    if required is not None:
        plan["requiredReleases"] = required
    return plan


def main():
    try:
        opts = parse_args(ARGV)
        if opts["subcommand"] == "releases":
            plan = releases_plan(opts)
            print(json.dumps(plan, indent=2, sort_keys=False))
            return 0
        plan = select_plan(opts)
        print(json.dumps(plan, indent=2, sort_keys=False))
        if plan.get("status") == "blocked":
            sys.stderr.write("compat-matrix-select: ERROR: %s\n" % plan.get("error", "selection blocked"))
            return 1
        return 0
    except UsageError as exc:
        sys.stderr.write("compat-matrix-select: %s (try --help)\n" % exc)
        return 2
    except DiscoveryError as exc:
        sys.stderr.write("compat-matrix-select: ERROR: %s\n" % exc)
        return 1
    except Blocked as exc:
        scenario = ""
        try:
            scenario = opts.get("scenario", "")
            if opts.get("fixed_baseline"):
                scenario = "fixed-historical-regression-pair"
            if not scenario:
                scenario = "previous-release-to-current"
        except Exception:
            scenario = ""
        plan = {
            "format": "sandman-compat-selection",
            "version": 1,
            "status": "blocked",
            "scenario": scenario,
            "error": exc.message,
            "limitations": exc.limitations or [exc.message],
        }
        print(json.dumps(plan, indent=2, sort_keys=False))
        sys.stderr.write("compat-matrix-select: ERROR: %s\n" % exc.message)
        return 1


if __name__ == "__main__":
    sys.exit(main())
PY
