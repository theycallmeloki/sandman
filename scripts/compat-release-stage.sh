#!/usr/bin/env bash
# Stage a local release-asset base and GitHub-releases-shaped metadata for
# release qualification of a tag that is about to be published.
#
# The released-binary compatibility harness downloads assets from a release
# base URL and verifies each binary against both the published .sha256 and the
# pinned testdata/compatibility/release-<tag>.json fixture. For a tag being
# published, the tag asset does not exist on GitHub yet, so this script builds
# a private file:// base containing:
#   - the freshly built current-tag asset and its .sha256 (checked against the
#     pinned current release fixture before qualification proceeds);
#   - the two preceding published releases' assets/checksums downloaded from
#     the configured source release base and verified against their fixtures;
#   - releases.json metadata that records the current tag in published order
#     followed by the discovered published releases, so moving-window selection
#     resolves exactly the {N, N-1, N-2} window for the tag under publication.
#
# It fails closed on missing fixtures, missing published predecessors, checksum
# mismatches, or an empty/non-new output directory. Network access is limited
# to the metadata source and the published predecessor downloads; --releases-file
# and file:// --source-base-url make it fully offline for tests.
#
# Usage:
#   scripts/compat-release-stage.sh --tag v0.3.65 \
#     --asset compat-build/sandman-linux-amd64 \
#     [--checksum-file compat-build/sandman-linux-amd64.sha256] \
#     --output-dir compat-release-base --platform linux-amd64 \
#     [--fixtures-dir testdata/compatibility] \
#     [--releases-file releases.json] [--releases-api-url URL] \
#     [--source-base-url URL]
set -euo pipefail
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
command -v python3 >/dev/null 2>&1 || {
  echo "compat-release-stage: python3 is required" >&2
  exit 2
}
python3 - "$repo_root" "$@" <<'PY'
import argparse
import hashlib
import json
import os
import re
import shutil
import sys
import urllib.error
import urllib.parse
import urllib.request

REPO_ROOT = sys.argv[1]
ARGV = sys.argv[2:]
DEFAULT_RELEASES_API = "https://api.github.com/repos/theycallmeloki/sandman/releases?per_page=100"
DEFAULT_SOURCE_BASE = "https://github.com/theycallmeloki/sandman/releases/download"
TAG_RE = re.compile(r"^v[0-9][0-9A-Za-z._-]*$")
PLATFORM_RE = re.compile(r"^[a-z0-9]+-[a-z0-9_]+$")

USAGE = """usage: scripts/compat-release-stage.sh --tag TAG --asset FILE --output-dir DIR [flags]

  --tag TAG                 release tag being qualified (v<version>)
  --asset FILE              built current-tag sandman-<platform> binary
  --checksum-file FILE      optional .sha256 file to cross-check the asset
  --output-dir DIR          new/empty directory for the staged release base
  --platform OS-ARCH        asset platform (default linux-amd64)
  --fixtures-dir DIR        pinned release fixture dir (default testdata/compatibility)
  --releases-file FILE      offline GitHub-releases-shaped metadata JSON
  --releases-api-url URL    releases metadata API URL (default GitHub releases API)
  --source-base-url URL     published asset base URL (default GitHub releases download URL);
                            file:// URLs are supported for offline tests
  --timeout SECONDS         metadata/download timeout (default 60)
  -h, --help                show this help
"""


def fail_usage(message):
    print(f"compat-release-stage: {message} (try --help)", file=sys.stderr)
    raise SystemExit(2)


def fail(message):
    print(f"compat-release-stage: ERROR: {message}", file=sys.stderr)
    raise SystemExit(1)


def parse_args(argv):
    opts = {
        "tag": "",
        "asset": "",
        "checksum_file": "",
        "output_dir": "",
        "platform": "linux-amd64",
        "fixtures_dir": os.path.join(REPO_ROOT, "testdata", "compatibility"),
        "releases_file": "",
        "releases_api_url": os.environ.get("COMPAT_RELEASES_API_URL") or DEFAULT_RELEASES_API,
        "source_base_url": os.environ.get("COMPAT_SOURCE_BASE_URL") or DEFAULT_SOURCE_BASE,
        "timeout": 60,
    }
    i = 0
    while i < len(argv):
        arg = argv[i]
        if arg in ("-h", "--help"):
            print(USAGE, end="")
            raise SystemExit(0)
        if arg in ("--tag", "--asset", "--checksum-file", "--output-dir", "--platform",
                   "--fixtures-dir", "--releases-file", "--releases-api-url",
                   "--source-base-url", "--timeout"):
            if i + 1 >= len(argv):
                fail_usage(f"{arg} requires a value")
            value = argv[i + 1]
            i += 2
            if arg == "--tag":
                opts["tag"] = value if value.startswith("v") else "v" + value
            elif arg == "--asset":
                opts["asset"] = value
            elif arg == "--checksum-file":
                opts["checksum_file"] = value
            elif arg == "--output-dir":
                opts["output_dir"] = value
            elif arg == "--platform":
                opts["platform"] = value
            elif arg == "--fixtures-dir":
                opts["fixtures_dir"] = value
            elif arg == "--releases-file":
                opts["releases_file"] = value
            elif arg == "--releases-api-url":
                opts["releases_api_url"] = value
            elif arg == "--source-base-url":
                opts["source_base_url"] = value
            elif arg == "--timeout":
                try:
                    opts["timeout"] = int(value)
                except ValueError:
                    fail_usage("--timeout must be a positive integer")
                if opts["timeout"] < 1:
                    fail_usage("--timeout must be a positive integer")
            continue
        if arg.startswith("--") and "=" in arg:
            key, value = arg.split("=", 1)
            argv = argv[:i] + [key, value] + argv[i + 1:]
            continue
        fail_usage(f"unknown argument: {arg}")
    for required in ("tag", "asset", "output_dir"):
        if not opts[required]:
            fail_usage(f"--{required.replace('_', '-')} is required")
    if not TAG_RE.match(opts["tag"]):
        fail_usage(f"invalid --tag: {opts['tag']}")
    if not PLATFORM_RE.match(opts["platform"]):
        fail_usage(f"invalid --platform: {opts['platform']}")
    return opts


def read_local(path, label):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            return fh.read()
    except OSError as exc:
        fail(f"could not read {label} {path}: {exc}")


def fetch_text(url, timeout):
    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "sandman-compat-release-stage",
    }
    parsed = urllib.parse.urlparse(url)
    token = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN")
    # Only present the token to the GitHub API host; release asset downloads
    # redirect to a storage host and do not need credentials.
    if token and parsed.scheme in ("http", "https") and parsed.hostname == "api.github.com":
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(url, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.read()
    except urllib.error.HTTPError as exc:
        fail(f"fetch failed ({url}): HTTP {exc.code} {exc.reason}")
    except Exception as exc:
        fail(f"fetch failed ({url}): {exc}")


def fetch_url_to_file(url, dest, timeout):
    data = fetch_text(url, timeout)
    with open(dest, "wb") as fh:
        fh.write(data)


def sha256_file(path):
    digest = hashlib.sha256()
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def natural_key(tag):
    parts = re.findall(r"[0-9]+|[A-Za-z]+", tag.lstrip("v"))
    key = []
    for part in parts:
        if part.isdigit():
            key.append((0, int(part)))
        else:
            key.append((1, part.lower()))
    return tuple(key) + ((2, tag),)


def entry_tag(entry):
    if isinstance(entry, str):
        tag = entry.strip()
    elif isinstance(entry, dict):
        tag = str(entry.get("tag_name") or entry.get("tagName") or entry.get("tag") or entry.get("name") or "")
    else:
        return ""
    tag = tag.strip()
    if tag and not tag.startswith("v"):
        tag = "v" + tag
    return tag


def entry_timestamp(entry):
    if not isinstance(entry, dict):
        return ""
    for key in ("published_at", "publishedAt", "created_at", "createdAt"):
        if entry.get(key):
            return str(entry[key])
    return ""


def entry_assets(entry):
    if not isinstance(entry, dict):
        return []
    raw = entry.get("assets")
    out = []
    if isinstance(raw, list):
        for item in raw:
            if isinstance(item, str):
                out.append({"name": item})
            elif isinstance(item, dict):
                name = item.get("name") or item.get("asset") or ""
                if name:
                    out.append(item)
    return out


def published_entries(doc):
    if isinstance(doc, list):
        raw = doc
    elif isinstance(doc, dict):
        raw = None
        for key in ("releases", "tags", "published", "items"):
            if isinstance(doc.get(key), list):
                raw = doc[key]
                break
        if raw is None:
            fail("release metadata JSON has no releases/tags list")
    else:
        fail("release metadata JSON must be an object or array")
    entries = []
    seen = set()
    for item in raw:
        tag = entry_tag(item)
        if not TAG_RE.match(tag):
            continue
        if isinstance(item, dict):
            if item.get("draft") is True or str(item.get("draft", "")).lower() == "true":
                continue
            if item.get("prerelease") is True or str(item.get("prerelease", "")).lower() == "true":
                continue
        if tag in seen:
            continue
        seen.add(tag)
        entries.append({
            "tag": tag,
            "timestamp": entry_timestamp(item),
            "assets": entry_assets(item),
        })
    if not entries:
        fail("no published v* releases discovered in release metadata")
    if all(e["timestamp"] for e in entries):
        entries.sort(key=lambda e: (e["timestamp"], natural_key(e["tag"])), reverse=True)
    else:
        entries.sort(key=lambda e: natural_key(e["tag"]), reverse=True)
    return entries


def load_fixture_digest(fixtures_dir, tag, platform):
    path = os.path.join(fixtures_dir, f"release-{tag}.json")
    if not os.path.isfile(path):
        fail(f"missing pinned release fixture: {path}")
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except Exception as exc:
        fail(f"invalid pinned release fixture {path}: {exc}")
    if doc.get("format") != "sandman-release-fixture" or doc.get("version") != 1:
        fail(f"invalid pinned release fixture {path}: expected format sandman-release-fixture version 1")
    if doc.get("tag") != tag:
        fail(f"pinned release fixture {path} tag {doc.get('tag')!r} does not match {tag}")
    version_number = doc.get("versionNumber")
    if version_number and version_number != tag[1:]:
        fail(f"pinned release fixture {path} versionNumber={version_number} does not match tag {tag}")
    assets = doc.get("assets")
    plat = assets.get(platform) if isinstance(assets, dict) else None
    if not isinstance(plat, dict):
        fail(f"pinned release fixture {path} has no asset entry for platform {platform}")
    sha = str(plat.get("sha256", ""))
    if not re.match(r"^[0-9a-f]{64}$", sha):
        fail(f"pinned release fixture {path} has no valid sha256 for platform {platform}")
    asset = plat.get("asset") or f"sandman-{platform}"
    checksum_asset = plat.get("checksumAsset") or asset + ".sha256"
    if asset != f"sandman-{platform}" or checksum_asset != f"sandman-{platform}.sha256":
        fail(
            f"pinned release fixture {path} asset names {asset!r}/{checksum_asset!r} do not match "
            f"sandman-{platform}/{platform}.sha256 expectations"
        )
    return path, sha


def verify_checksum_file(path, asset_name):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            lines = fh.read().strip().splitlines()
    except OSError as exc:
        fail(f"could not read checksum file {path}: {exc}")
    if not lines:
        fail(f"empty checksum file: {path}")
    parts = lines[0].split()
    if len(parts) < 2:
        fail(f"malformed checksum file {path}: expected '<sha256>  <asset>'")
    digest, label = parts[0], parts[1].lstrip("*")
    label = os.path.basename(label)
    if digest != digest.lower() or not re.match(r"^[0-9a-f]{64}$", digest):
        fail(f"malformed checksum file {path}: digest must be lowercase 64-hex")
    if label != asset_name:
        fail(f"checksum file {path} labels {label!r}, want {asset_name!r}")
    return digest


def main():
    opts = parse_args(ARGV)
    tag = opts["tag"]
    platform = opts["platform"]
    asset_name = f"sandman-{platform}"
    checksum_name = asset_name + ".sha256"
    source_base = opts["source_base_url"].rstrip("/")

    if not os.path.isfile(opts["asset"]):
        fail(f"current release asset not found: {opts['asset']}")
    output_dir = opts["output_dir"]
    if os.path.exists(output_dir):
        if not os.path.isdir(output_dir):
            fail(f"output path is not a directory: {output_dir}")
        if os.listdir(output_dir):
            fail(f"output directory must be new or empty: {output_dir}")
    else:
        os.makedirs(output_dir, mode=0o755)

    if opts["releases_file"]:
        raw = read_local(opts["releases_file"], "release metadata")
        try:
            metadata_doc = json.loads(raw)
        except Exception as exc:
            fail(f"could not parse release metadata as JSON: {exc}")
    else:
        raw = fetch_text(opts["releases_api_url"], opts["timeout"])
        try:
            metadata_doc = json.loads(raw.decode("utf-8"))
        except Exception as exc:
            fail(f"could not parse release metadata as JSON: {exc}")

    published = published_entries(metadata_doc)
    predecessors = [e for e in published if e["tag"] != tag]
    if not predecessors:
        fail(f"no published predecessor release found for {tag}; cannot resolve N-1")
    previous = predecessors[0]["tag"]
    oldest = predecessors[1]["tag"] if len(predecessors) >= 2 else predecessors[-1]["tag"]
    if previous == tag or oldest == tag:
        fail(f"predecessor resolution produced the current tag {tag}")
    tags = [tag, previous]
    if oldest not in tags:
        tags.append(oldest)

    # Stage the current tag asset and verify it against its checksum file (when
    # supplied) and pinned fixture before any qualification run starts.
    cur_dir = os.path.join(output_dir, tag)
    os.makedirs(cur_dir, exist_ok=True)
    cur_asset = os.path.join(cur_dir, asset_name)
    shutil.copyfile(opts["asset"], cur_asset)
    os.chmod(cur_asset, 0o755)
    cur_digest = sha256_file(cur_asset)
    if opts["checksum_file"]:
        given = verify_checksum_file(opts["checksum_file"], asset_name)
        if given != cur_digest:
            fail(
                f"current asset checksum mismatch: built {cur_digest}, checksum file {given}"
            )
    with open(os.path.join(cur_dir, checksum_name), "w", encoding="utf-8") as fh:
        fh.write(f"{cur_digest}  {asset_name}\n")
    cur_fixture, cur_fixture_digest = load_fixture_digest(opts["fixtures_dir"], tag, platform)
    if cur_digest != cur_fixture_digest:
        fail(
            f"current asset does not match pinned release fixture {cur_fixture}: "
            f"computed {cur_digest}, fixture {cur_fixture_digest}"
        )

    staged = {tag: cur_digest}
    for pred in (previous, oldest):
        if pred in staged:
            continue
        fixture_path, fixture_digest = load_fixture_digest(opts["fixtures_dir"], pred, platform)
        pred_dir = os.path.join(output_dir, pred)
        os.makedirs(pred_dir, exist_ok=True)
        pred_asset = os.path.join(pred_dir, asset_name)
        pred_checksum = os.path.join(pred_dir, checksum_name)
        fetch_url_to_file(f"{source_base}/{pred}/{asset_name}", pred_asset, opts["timeout"])
        fetch_url_to_file(f"{source_base}/{pred}/{checksum_name}", pred_checksum, opts["timeout"])
        os.chmod(pred_asset, 0o755)
        computed = sha256_file(pred_asset)
        published_digest = verify_checksum_file(pred_checksum, asset_name)
        if computed != published_digest:
            fail(
                f"{pred} asset checksum mismatch: computed {computed}, published .sha256 {published_digest}"
            )
        if computed != fixture_digest:
            fail(
                f"{pred} asset does not match pinned release fixture {fixture_path}: "
                f"computed {computed}, fixture {fixture_digest}"
            )
        staged[pred] = computed

    current_entry = {
        "tag_name": tag,
        "name": tag,
        "draft": False,
        "prerelease": False,
        "published_at": "9999-12-31T23:59:59Z",
        "created_at": "9999-12-31T23:59:59Z",
        "assets": [{"name": asset_name}, {"name": checksum_name}],
    }
    # Keep every discovered published release in release order, replacing any
    # pre-existing entry for the current tag with the staged asset metadata.
    metadata_releases = [current_entry]
    for entry in published:
        if entry["tag"] == tag:
            continue
        metadata_releases.append({
            "tag_name": entry["tag"],
            "name": entry["tag"],
            "draft": False,
            "prerelease": False,
            "published_at": entry["timestamp"],
            "created_at": entry["timestamp"],
            "assets": entry["assets"],
        })
    metadata_out = {
        "format": "sandman-compat-release-metadata",
        "version": 1,
        "tag": tag,
        "supportWindow": {"current": tag, "previous": previous, "oldestSupported": oldest},
        "releases": metadata_releases,
    }
    with open(os.path.join(output_dir, "releases.json"), "w", encoding="utf-8") as fh:
        json.dump(metadata_out, fh, indent=2)
        fh.write("\n")
    with open(os.path.join(output_dir, "staged-window.json"), "w", encoding="utf-8") as fh:
        json.dump({"tag": tag, "supportWindow": metadata_out["supportWindow"], "stagedTags": tags}, fh, indent=2)
        fh.write("\n")
    print(
        f"compat-release-stage: OK: staged {', '.join(tags)} for {tag} "
        f"(previous={previous}, oldestSupported={oldest}) in {output_dir}",
        file=sys.stderr,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
PY
