#!/usr/bin/env bash
# Bounded clean-environment verification for the Sandman Python SDK (sandman-pipelines distribution).
#
# Builds (or reuses with SANDMAN_SDK_DIST_DIR) the wheel and sdist, writes and
# verifies the per-file .sha256 checksums exactly as documented in
# sdk/python/README.md, installs the wheel offline into a clean virtual
# environment and the sdist into a second clean virtual environment, and
# verifies the distribution identity, version, public import, lazy optional
# dependencies, extras metadata/behavior, and README install instructions.
# Extras are installed against local stub wheels so no network or publishing
# service is required. Set SANDMAN_SDK_PYTHON to choose the interpreter used to
# build artifacts and create virtual environments (default: python3).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PYTHON="${SANDMAN_SDK_PYTHON:-python3}"
STEP_TIMEOUT="${SANDMAN_SDK_STEP_TIMEOUT:-300}"

fail() {
  echo "verify-sdk-clean-env: FAIL: $*" >&2
  exit 1
}

command -v "$PYTHON" >/dev/null 2>&1 || fail "python interpreter not found: $PYTHON"
command -v timeout >/dev/null 2>&1 || fail "timeout is required for bounded steps"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required for checksum verification"

run() {
  timeout "${STEP_TIMEOUT}s" "$@"
}

# Clean environment for child Python processes: no ambient PYTHONPATH,
# user-site, virtualenv, or pip configuration leakage.
clean_python() {
  env -u PYTHONPATH -u PYTHONHOME -u VIRTUAL_ENV \
    PYTHONNOUSERSITE=1 \
    PIP_CONFIG_FILE=/dev/null \
    PIP_DISABLE_PIP_VERSION_CHECK=1 \
    PIP_NO_INPUT=1 \
    "$@"
}

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-sdk-clean-env.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

SDK_ROOT="$ROOT/sdk/python"
README="$SDK_ROOT/README.md"
[ -f "$SDK_ROOT/pyproject.toml" ] || fail "missing $SDK_ROOT/pyproject.toml"
[ -f "$README" ] || fail "missing $README"

version="$(run "$PYTHON" - "$SDK_ROOT/src/sandman/_version.py" <<'PY'
import re, sys
text = open(sys.argv[1], encoding="utf-8").read()
match = re.search(r'^__version__\s*=\s*"([^"]+)"', text, re.MULTILINE)
if not match:
    raise SystemExit("version file does not define __version__")
print(match.group(1))
PY
)"
[ -n "$version" ] || fail "could not determine SDK version"

wheel_name="sandman_pipelines-${version}-py3-none-any.whl"
sdist_name="sandman_pipelines-${version}.tar.gz"

# README instructions that must stay in sync with the built artifacts.
for needle in \
  'sandman-pipelines' \
  'from sandman import Sandman' \
  'pip install ./sdk/python' \
  'pip install "./sdk/python[pandas]"' \
  'pip install "./sdk/python[pyarrow]"' \
  'pip install "./sdk/python[data]"' \
  "pip install ${wheel_name}" \
  "pip install \"./${wheel_name}[pandas]\"" \
  "sha256sum -c ${wheel_name}.sha256" \
  'sandman.extras.to_dataframe' \
  'sandman.extras.to_arrow_table'; do
  grep -Fq -- "$needle" "$README" || fail "README is missing expected instruction: $needle"
done
echo "==> README install/checksum instructions match version $version"

# Locate an already-installed hatchling backend so sdist builds/installs can
# stay offline; otherwise use standard isolated PEP 517 builds.
backend_site="$(run "$PYTHON" -c 'import hatchling, os; print(os.path.dirname(os.path.dirname(hatchling.__file__)))' 2>/dev/null || true)"

dist="${SANDMAN_SDK_DIST_DIR:-}"
if [ -n "$dist" ]; then
  [ -d "$dist" ] || fail "SANDMAN_SDK_DIST_DIR is not a directory: $dist"
  echo "==> verifying prebuilt artifacts in $dist"
else
  dist="$tmp/dist"
  mkdir -p "$dist"
  run "$PYTHON" -m build --version >/dev/null 2>&1 || \
    fail "$PYTHON -m build is required to build wheel and sdist (or set SANDMAN_SDK_DIST_DIR)"
  if [ -n "$backend_site" ]; then
    echo "==> building wheel and sdist offline with $PYTHON -m build --no-isolation"
    env -u PYTHONPATH -u PYTHONHOME -u VIRTUAL_ENV PIP_CONFIG_FILE=/dev/null \
      PIP_DISABLE_PIP_VERSION_CHECK=1 PIP_NO_INPUT=1 PIP_NO_INDEX=1 \
      timeout "${STEP_TIMEOUT}s" "$PYTHON" -m build --no-isolation "$SDK_ROOT" --outdir "$dist"
  else
    echo "==> building wheel and sdist with $PYTHON -m build"
    run "$PYTHON" -m build "$SDK_ROOT" --outdir "$dist"
  fi
fi

[ -f "$dist/$wheel_name" ] || fail "missing built wheel: $dist/$wheel_name"
[ -f "$dist/$sdist_name" ] || fail "missing built sdist: $dist/$sdist_name"

if [ -z "${SANDMAN_SDK_DIST_DIR:-}" ]; then
  (cd "$dist" && for artifact in "$wheel_name" "$sdist_name"; do
    sha256sum "$artifact" > "$artifact.sha256"
  done)
fi
for artifact in "$wheel_name" "$sdist_name"; do
  [ -f "$dist/$artifact.sha256" ] || fail "missing checksum file: $dist/$artifact.sha256"
done
echo "==> verifying checksums with sha256sum -c"
(cd "$dist" && run sha256sum -c "$wheel_name.sha256" && run sha256sum -c "$sdist_name.sha256")

# Shared assertions for an installed base environment (wheel or sdist).
verify_base_env() {
  local venv="$1"
  local mode="$2"
  echo "==> verifying installed $mode in clean environment"
  SDK_VERIFY_EXPECTED="$version" SDK_VERIFY_VENV="$venv" SDK_VERIFY_MODE="$mode" \
    clean_python "$venv/bin/python" - <<'PY'
import importlib.metadata as md
import importlib.util
import os
import pathlib
import re
import sys
import types


def check(cond, msg):
    if not cond:
        raise AssertionError(msg)


expected = os.environ["SDK_VERIFY_EXPECTED"]
venv = pathlib.Path(os.environ["SDK_VERIFY_VENV"]).resolve()
mode = os.environ["SDK_VERIFY_MODE"]

import sandman

check(sandman.__version__ == expected, f"sandman.__version__ {sandman.__version__!r} != {expected!r}")
check(md.version("sandman-pipelines") == expected, "distribution version mismatch")
dist = md.distribution("sandman-pipelines")
check(dist.metadata["Name"] == "sandman-pipelines", f"distribution name is {dist.metadata['Name']!r}")
check(
    md.packages_distributions().get("sandman") == ["sandman-pipelines"],
    "import package sandman must resolve to distribution sandman-pipelines",
)
sandman_file = pathlib.Path(sandman.__file__).resolve()
check(venv in sandman_file.parents, f"sandman imported outside clean venv: {sandman_file}")

from sandman import AsyncSandman, MissingOptionalDependencyError, Sandman

check(callable(Sandman) and callable(AsyncSandman), "Sandman/AsyncSandman not importable")
check("pandas" not in sys.modules, "base import loaded pandas")
check("pyarrow" not in sys.modules, "base import loaded pyarrow")
check(importlib.util.find_spec("pandas") is None, "clean environment unexpectedly has pandas")
check(importlib.util.find_spec("pyarrow") is None, "clean environment unexpectedly has pyarrow")

provides = set(dist.metadata.get_all("Provides-Extra") or ())
check({"pandas", "pyarrow", "data", "dev"} <= provides, f"missing extras in metadata: {provides}")
requires = dist.metadata.get_all("Requires-Dist") or ()
for requirement in requires:
    check("extra ==" in requirement, f"base install declares a required dependency: {requirement!r}")
expected_requires = {
    "pandas": {("pandas", "2.0")},
    "pyarrow": {("pyarrow", "14")},
    "data": {("pandas", "2.0"), ("pyarrow", "14")},
}
for extra, specs in expected_requires.items():
    for package, minimum in specs:
        pattern = re.compile(
            rf"^{re.escape(package)}>={re.escape(minimum)};\s*extra == ['\"]{extra}['\"]$"
        )
        check(
            any(pattern.match(requirement) for requirement in requires),
            f"metadata missing {package}>={minimum} for extra {extra}",
        )
check(
    any(r.startswith("pytest>=8;") and "extra == 'dev'" in r for r in requires),
    "metadata missing pytest>=8 for extra dev",
)

from sandman.extras import to_arrow_table, to_dataframe

check("pandas" not in sys.modules and "pyarrow" not in sys.modules, "extras module loaded optional deps")
for helper, extra, module in ((to_dataframe, "pandas", "pandas"), (to_arrow_table, "pyarrow", "pyarrow")):
    try:
        helper([{"a": 1}])
    except MissingOptionalDependencyError as exc:
        check(exc.details.get("extra") == extra, f"{extra} error details: {exc.details!r}")
        check(f"sandman-pipelines[{extra}]" in str(exc), f"{extra} error lacks install hint: {exc}")
    else:
        raise AssertionError(f"{helper.__name__} did not fail without {module}")
    check(module not in sys.modules, f"failed {helper.__name__} left {module} loaded")


class FakeDataFrame:
    def __init__(self, rows, columns=None):
        self.rows = rows
        self.columns = columns


class FakeTable:
    @classmethod
    def from_pylist(cls, rows, names=None):
        return {"rows": rows, "names": names}


fake_pandas = types.ModuleType("pandas")
fake_pandas.DataFrame = FakeDataFrame
fake_pyarrow = types.ModuleType("pyarrow")
fake_pyarrow.Table = FakeTable
saved = {name: sys.modules.get(name) for name in ("pandas", "pyarrow")}
try:
    sys.modules["pandas"] = fake_pandas
    sys.modules["pyarrow"] = fake_pyarrow
    df = to_dataframe([{"a": 1}, {"a": 2}], columns=["a"])
    check(df.columns == ["a"] and df.rows == [{"a": 1}, {"a": 2}], "to_dataframe lazy helper failed")
    table = to_arrow_table([{"a": 1, "b": 2}], columns=["a"])
    check(table == {"rows": [{"a": 1}], "names": ["a"]}, "to_arrow_table lazy helper failed")
finally:
    for name, previous in saved.items():
        if previous is None:
            sys.modules.pop(name, None)
        else:
            sys.modules[name] = previous

print(f"{mode}: identity/version/import/extras ok ({expected})")
PY
}

# 1. Wheel install: offline, no preinstalled optional dependencies.
wheel_venv="$tmp/venv-wheel"
run "$PYTHON" -m venv "$wheel_venv"
echo "==> installing wheel offline into clean venv"
(cd "$dist" && clean_python "$wheel_venv/bin/python" -m pip install --no-index "./$wheel_name")
verify_base_env "$wheel_venv" "wheel"

# 2. Sdist install: build the sdist in a clean venv. Use the local build
# backend without isolation when it is available in the build interpreter so
# the check remains offline; otherwise fall back to standard isolated build.
sdist_venv="$tmp/venv-sdist"
run "$PYTHON" -m venv "$sdist_venv"
echo "==> installing sdist into clean venv"
if [ -n "$backend_site" ]; then
  env -u PYTHONPATH -u PYTHONHOME -u VIRTUAL_ENV \
    PYTHONNOUSERSITE=1 PIP_CONFIG_FILE=/dev/null PIP_DISABLE_PIP_VERSION_CHECK=1 \
    PIP_NO_INPUT=1 PIP_NO_INDEX=1 PYTHONPATH="$backend_site" \
    timeout "${STEP_TIMEOUT}s" "$sdist_venv/bin/python" -m pip install --no-deps --no-build-isolation "$dist/$sdist_name"
else
  clean_python "$sdist_venv/bin/python" -m pip install --no-deps "$dist/$sdist_name"
fi
verify_base_env "$sdist_venv" "sdist"

# 3. Extras: create minimal local stub wheels so pip resolves the exact extra
# requirements from the built wheel without network access.
stub_house="$tmp/wheelhouse"
mkdir -p "$stub_house"
run "$PYTHON" - "$stub_house" <<'PY'
import pathlib, sys, zipfile

house = pathlib.Path(sys.argv[1])
stubs = {
    "pandas": ("2.0.0", "class DataFrame:\n    def __init__(self, rows, columns=None):\n        self.rows = rows\n        self.columns = columns\n"),
    "pyarrow": ("14.0.0", "class Table:\n    @classmethod\n    def from_pylist(cls, rows, names=None):\n        return {'rows': rows, 'names': names}\n"),
}
for name, (version, source) in stubs.items():
    wheel = house / f"{name}-{version}-py3-none-any.whl"
    with zipfile.ZipFile(wheel, "w") as archive:
        archive.writestr(f"{name}/__init__.py", source)
        archive.writestr(
            f"{name}-{version}.dist-info/METADATA",
            f"Metadata-Version: 2.1\nName: {name}\nVersion: {version}\n",
        )
        archive.writestr(
            f"{name}-{version}.dist-info/WHEEL",
            "Wheel-Version: 1.0\nGenerator: sandman-sdk-verify\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
        )
        archive.writestr(f"{name}-{version}.dist-info/RECORD", "")
PY

verify_extras_env() {
  local extra="$1"
  local venv="$tmp/venv-extra-$extra"
  run "$PYTHON" -m venv "$venv"
  echo "==> installing wheel [$extra] extra offline into clean venv"
  (cd "$dist" && clean_python "$venv/bin/python" -m pip install --no-index --find-links "$stub_house" "./${wheel_name}[$extra]")
  SDK_VERIFY_EXPECTED="$version" SDK_VERIFY_VENV="$venv" SDK_VERIFY_EXTRA="$extra" \
    clean_python "$venv/bin/python" - <<'PY'
import importlib.metadata as md
import importlib.util
import os
import pathlib


def check(cond, msg):
    if not cond:
        raise AssertionError(msg)


expected = os.environ["SDK_VERIFY_EXPECTED"]
extra = os.environ["SDK_VERIFY_EXTRA"]
venv = pathlib.Path(os.environ["SDK_VERIFY_VENV"]).resolve()

import sandman
from sandman import Sandman
from sandman.extras import to_arrow_table, to_dataframe

check(Sandman is not None, "Sandman import failed")
check(sandman.__version__ == expected, "version mismatch in extras environment")
check(md.version("sandman-pipelines") == expected, "distribution version mismatch in extras environment")
check(venv in pathlib.Path(sandman.__file__).resolve().parents, "extras import left clean venv")

if extra == "pandas":
    check(md.version("pandas") == "2.0.0", "pandas extra did not install pandas stub")
    check(importlib.util.find_spec("pyarrow") is None, "pandas extra unexpectedly installed pyarrow")
    df = to_dataframe([{"a": 1}, {"a": 2}], columns=["a"])
    check(df.columns == ["a"] and df.rows == [{"a": 1}, {"a": 2}], "to_dataframe failed with pandas extra")
else:
    check(md.version("pyarrow") == "14.0.0", "pyarrow extra did not install pyarrow stub")
    check(importlib.util.find_spec("pandas") is None, "pyarrow extra unexpectedly installed pandas")
    table = to_arrow_table([{"a": 1, "b": 2}], columns=["a"])
    check(table == {"rows": [{"a": 1}], "names": ["a"]}, "to_arrow_table failed with pyarrow extra")

print(f"extras[{extra}]: install/behavior ok ({expected})")
PY
}

verify_extras_env pandas
verify_extras_env pyarrow

echo "verify-sdk-clean-env: OK (sandman-pipelines ${version}; wheel, sdist, extras)"
