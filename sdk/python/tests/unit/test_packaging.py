"""Packaging metadata and built-artifact checks for the sandman-pipelines SDK."""

from __future__ import annotations

import hashlib
import os
from pathlib import Path
import re
import tarfile
import unittest
import zipfile

try:  # Python 3.11+
    import tomllib
except ImportError:  # pragma: no cover - Python 3.10 without tomli
    try:
        import tomli as tomllib  # type: ignore[no-redef]
    except ImportError:  # pragma: no cover
        tomllib = None  # type: ignore[assignment]

SDK_ROOT = Path(__file__).resolve().parents[2]
PYPROJECT = SDK_ROOT / "pyproject.toml"
README = SDK_ROOT / "README.md"
VERSION_FILE = SDK_ROOT / "src" / "sandman" / "_version.py"
DIST_ENV = "SANDMAN_SDK_DIST_DIR"


def _load_pyproject() -> dict:
    if tomllib is None:
        raise unittest.SkipTest("tomllib/tomli is unavailable")
    with PYPROJECT.open("rb") as fh:
        return tomllib.load(fh)


def _version() -> str:
    text = VERSION_FILE.read_text(encoding="utf-8")
    match = re.search(r'^__version__\s*=\s*"([^"]+)"', text, re.MULTILINE)
    if not match:
        raise AssertionError("_version.py does not define __version__")
    return match.group(1)


class PackageMetadataTests(unittest.TestCase):
    def test_pyproject_keeps_distribution_and_import_names_aligned(self) -> None:
        config = _load_pyproject()
        project = config["project"]
        self.assertEqual(project["name"], "sandman-pipelines")
        self.assertEqual(project["dependencies"], [])
        self.assertEqual(project["readme"], "README.md")
        self.assertTrue(README.is_file())
        self.assertTrue(VERSION_FILE.is_file())
        self.assertEqual(config["tool"]["hatch"]["version"]["path"], "src/sandman/_version.py")
        self.assertEqual(
            config["tool"]["hatch"]["build"]["targets"]["wheel"]["packages"],
            ["src/sandman"],
        )
        sdist_include = set(config["tool"]["hatch"]["build"]["targets"]["sdist"]["include"])
        self.assertTrue({"/src", "/README.md", "/pyproject.toml"} <= sdist_include)
        self.assertTrue((SDK_ROOT / "src" / "sandman" / "py.typed").is_file())

    def test_optional_extras_are_declared_and_isolated_from_base(self) -> None:
        project = _load_pyproject()["project"]
        extras = project["optional-dependencies"]
        self.assertEqual(set(extras), {"pandas", "pyarrow", "data", "dev"})
        self.assertEqual(extras["pandas"], ["pandas>=2.0"])
        self.assertEqual(extras["pyarrow"], ["pyarrow>=14"])
        self.assertEqual(extras["data"], ["pandas>=2.0", "pyarrow>=14"])
        self.assertIn("pytest>=8", extras["dev"])


class BuiltArtifactTests(unittest.TestCase):
    def setUp(self) -> None:
        dist_dir = os.environ.get(DIST_ENV)
        if not dist_dir:
            self.skipTest(f"{DIST_ENV} is not set; build artifacts first")
        self.dist = Path(dist_dir)
        if not self.dist.is_dir():
            self.fail(f"{DIST_ENV} does not point to a directory: {self.dist}")

    def _artifact(self, pattern: str) -> Path:
        matches = sorted(self.dist.glob(pattern))
        if len(matches) != 1:
            self.fail(f"expected exactly one {pattern!r} in {self.dist}, found {matches}")
        return matches[0]

    def _assert_checksum(self, artifact: Path) -> None:
        checksum_file = artifact.with_name(artifact.name + ".sha256")
        self.assertTrue(checksum_file.is_file(), f"missing {checksum_file.name}")
        fields = checksum_file.read_text(encoding="utf-8").split()
        self.assertEqual(len(fields), 2)
        self.assertEqual(fields[1], artifact.name)
        digest = hashlib.sha256(artifact.read_bytes()).hexdigest()
        self.assertEqual(fields[0], digest)

    def test_wheel_metadata_import_compatibility_and_checksum(self) -> None:
        wheel = self._artifact("sandman_pipelines-*.whl")
        self._assert_checksum(wheel)
        with zipfile.ZipFile(wheel) as archive:
            names = set(archive.namelist())
            self.assertIn("sandman/__init__.py", names)
            self.assertIn("sandman/py.typed", names)
            metadata_names = [name for name in names if name.endswith(".dist-info/METADATA")]
            self.assertEqual(len(metadata_names), 1)
            metadata = archive.read(metadata_names[0]).decode("utf-8")
        self.assertRegex(metadata, r"(?m)^Name: sandman-pipelines$")
        self.assertRegex(metadata, rf"(?m)^Version: {re.escape(_version())}$")
        for extra in ("pandas", "pyarrow", "data", "dev"):
            self.assertRegex(metadata, rf"(?m)^Provides-Extra: {extra}$")

    def test_sdist_metadata_contents_and_checksum(self) -> None:
        sdist = self._artifact("sandman_pipelines-*.tar.gz")
        self._assert_checksum(sdist)
        with tarfile.open(sdist, "r:gz") as archive:
            members = {member.name: member for member in archive.getmembers() if member.isfile()}
        suffixes = {name.split("/", 1)[-1] for name in members}
        self.assertIn("PKG-INFO", suffixes)
        self.assertIn("pyproject.toml", suffixes)
        self.assertIn("README.md", suffixes)
        self.assertIn("src/sandman/__init__.py", suffixes)
        self.assertIn("src/sandman/py.typed", suffixes)
        pkg_info_member = next(name for name in members if name.endswith("PKG-INFO"))
        with tarfile.open(sdist, "r:gz") as archive:
            pkg_info = archive.extractfile(members[pkg_info_member]).read().decode("utf-8")
        self.assertRegex(pkg_info, r"(?m)^Name: sandman-pipelines$")
        self.assertRegex(pkg_info, rf"(?m)^Version: {re.escape(_version())}$")
