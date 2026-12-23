package cli

// Clean-environment execution of the documented README binary installation
// and first-run workflow.
//
// The test reads the README Installation shell block, substitutes the
// documented release-version and platform-asset placeholders for a local
// fixture built from the current test binary, and runs the block verbatim in
// a fresh temporary HOME/working directory. A curl shim serves only the
// documented release URL from the local fixture (no network), and the
// existing docker CLI shim keeps init/validate/dev --once offline. It then
// verifies the installed binary, generated project, and dev output.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func readmeInstallationBlock(t *testing.T, readme string) string {
	t.Helper()
	const heading = "## Installation"
	start := strings.Index(readme, heading)
	if start < 0 {
		t.Fatalf("README.md missing %q section", heading)
	}
	rest := readme[start+len(heading):]
	if next := strings.Index(rest, "\n## "); next >= 0 {
		rest = rest[:next]
	}
	blockStart := strings.Index(rest, "```sh\n")
	if blockStart < 0 {
		t.Fatal("README.md Installation section has no ```sh block")
	}
	body := rest[blockStart+len("```sh\n"):]
	blockEnd := strings.Index(body, "\n```")
	if blockEnd < 0 {
		t.Fatal("README.md Installation shell block is unterminated")
	}
	return body[:blockEnd]
}

func readmeCurlShim() string {
	return `#!/usr/bin/env python3
import os
import re
import shutil
import sys

fixture = os.environ.get("README_FIXTURE_DIR", "")
base = os.environ.get("README_RELEASE_BASE", "")
if not fixture or not base:
    sys.stderr.write("curl shim: fixture environment is not configured\n")
    sys.exit(2)
urls = []
for arg in sys.argv[1:]:
    if arg.startswith("-"):
        if not re.fullmatch(r"-[fsSLO]+", arg):
            sys.stderr.write("curl shim: unsupported option %s\n" % arg)
            sys.exit(2)
        continue
    urls.append(arg)
if not urls:
    sys.stderr.write("curl shim: no URL\n")
    sys.exit(2)
for url in urls:
    if not url.startswith(base):
        sys.stderr.write("curl shim: offline failure (refusing URL %s)\n" % url)
        sys.exit(22)
    name = url[len(base):]
    if "/" in name or name in ("", ".", ".."):
        sys.stderr.write("curl shim: invalid asset name %s\n" % name)
        sys.exit(22)
    src = os.path.join(fixture, name)
    if not os.path.isfile(src):
        sys.stderr.write("curl shim: 404 %s\n" % url)
        sys.exit(22)
    shutil.copyfile(src, name)
`
}

func TestReadmeBinaryInstallWorkflowCleanEnv(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required for the docker and curl shims")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is required to execute the README shell block")
	}
	_, sha256sumErr := exec.LookPath("sha256sum")
	_, shasumErr := exec.LookPath("shasum")
	if sha256sumErr != nil && shasumErr != nil {
		t.Skip("sha256sum or shasum is required to verify the release checksum")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:14242")
	if err != nil {
		t.Skipf("documented dev default port 127.0.0.1:14242 is not free: %v", err)
	}
	_ = ln.Close()

	repoRoot := moduleRoot()
	readmeBytes, err := os.ReadFile(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	block := readmeInstallationBlock(t, string(readmeBytes))
	asset := "sandman-" + runtime.GOOS + "-" + runtime.GOARCH
	switch asset {
	case "sandman-linux-amd64", "sandman-linux-arm64", "sandman-darwin-amd64", "sandman-darwin-arm64":
	default:
		t.Skipf("no documented release asset for host %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if !strings.Contains(block, asset) {
		t.Fatalf("README Installation block does not document host asset %s:\n%s", asset, block)
	}
	for _, want := range []string{
		"VERSION=x.y.z",
		"curl -fsSLO \"$base/$asset\" \"$base/$asset.sha256\"",
		"sha256sum -c \"$asset.sha256\" || shasum -a 256 -c \"$asset.sha256\"",
		"mkdir -p \"$HOME/.local/bin\" && install -m 0755 \"$asset\" \"$HOME/.local/bin/sandman\"",
		"export PATH=\"$HOME/.local/bin:$PATH\"",
		"sandman init python-etl python-etl-demo && cd python-etl-demo",
		"sandman validate sandman.yaml && sandman dev --once",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("README Installation block is missing referenced command %q:\n%s", want, block)
		}
	}

	const version = "9.9.9"
	var scriptLines []string
	var sawVersion, sawAsset bool
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "VERSION="):
			scriptLines = append(scriptLines, "VERSION="+version)
			sawVersion = true
		case strings.HasPrefix(trimmed, "asset="):
			scriptLines = append(scriptLines, "asset="+asset)
			sawAsset = true
		default:
			scriptLines = append(scriptLines, line)
		}
	}
	if !sawVersion || !sawAsset {
		t.Fatalf("README Installation block missing VERSION/asset declarations:\n%s", block)
	}

	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	hostState := filepath.Join(t.TempDir(), "host-state")
	fixtureDir := t.TempDir()
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fixtureDir, asset), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binBytes)
	checksum := hex.EncodeToString(sum[:]) + "  " + asset + "\n"
	if err := os.WriteFile(filepath.Join(fixtureDir, asset+".sha256"), []byte(checksum), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(workflowFakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte(readmeCurlShim()), 0o755); err != nil {
		t.Fatal(err)
	}
	releaseBase := fmt.Sprintf("https://github.com/theycallmeloki/sandman/releases/download/v%s/", version)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmpDir)
	t.Setenv("SANDMAN_STATE", hostState)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"))
	t.Setenv("README_FIXTURE_DIR", fixtureDir)
	t.Setenv("README_RELEASE_BASE", releaseBase)
	env := cleanSandmanEnv("SANDMAN_STATE=" + hostState)

	scriptPath := filepath.Join(root, "readme-install.sh")
	script := "set -e\n" + strings.Join(scriptLines, "\n") + "\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scriptPath)
	cmd.Dir = root
	cmd.Env = env
	var out, errB bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errB
	if err := cmd.Run(); err != nil {
		t.Fatalf("README installation workflow failed: %v\nstderr:\n%s\nstdout:\n%s", err, errB.String(), out.String())
	}
	if sha256sumErr == nil && strings.TrimSpace(errB.String()) != "" {
		t.Fatalf("README installation workflow stderr:\n%s", errB.String())
	}
	stdout := out.String()
	for _, want := range []string{
		"Initialized python-etl project python-etl-demo",
		"created   sandman.yaml",
		"ok: sandman.yaml",
		"phase 1/6 preflight: checking project and prerequisites",
		"prerequisites: docker=ok",
		"output: transform@master commit ",
		"files=clean.csv, summary.json",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("README installation workflow output missing %q:\n%s", want, stdout)
		}
	}

	installed := filepath.Join(home, ".local", "bin", "sandman")
	info, err := os.Stat(installed)
	if err != nil {
		t.Fatalf("README workflow did not install %s: %v", installed, err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed sandman is not executable: %v", info.Mode())
	}
	installedBytes, err := os.ReadFile(installed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installedBytes, binBytes) {
		t.Fatalf("installed binary bytes do not match the verified release fixture")
	}
	versionCmd := exec.Command(installed, "version")
	versionCmd.Dir = root
	versionCmd.Env = env
	versionOut, err := versionCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("installed sandman version failed: %v\n%s", err, versionOut)
	}
	if !strings.Contains(string(versionOut), "sandman ") {
		t.Fatalf("installed sandman version output unexpected:\n%s", versionOut)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 1 || entries[0].Name() != ".local" {
		t.Fatalf("README workflow wrote unexpected entries under HOME: %v", entries)
	}
	projectDir := filepath.Join(root, "python-etl-demo")
	for _, rel := range []string{
		"sandman.yaml", "data/orders.csv", ".sandman/contexts.yaml",
		".sandman/workspace.yaml", ".sandman/dev/state",
	} {
		if _, err := os.Stat(filepath.Join(projectDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("README workflow did not produce %s: %v", rel, err)
		}
	}
	if _, err := os.Stat(hostState); !os.IsNotExist(err) {
		t.Fatalf("README workflow touched host state: %v", err)
	}
}
