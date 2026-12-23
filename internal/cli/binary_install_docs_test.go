package cli

// Behavioral verification of the documented binary installation commands
// using real curl, checksum, and shell tools against a local release fixture
// server. The legacy two-URL curl invocation is pinned as a regression: curl
// writes only the first URL to disk and prints the checksum to stdout, so
// checksum verification fails before installation.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyTwoURLCurlInstallFailsChecksum(t *testing.T) {
	requireBinaryInstallTools(t)
	asset := hostReleaseAsset(t)
	const version = "9.9.9"
	fixture := startReleaseFixture(t, version)
	fixture.setRelease(asset, []byte("legacy fixture binary\n"))

	script := fmt.Sprintf("set -e\nVERSION=%s\nasset=%s\nbase=%q\n"+
		"curl -fsSLO \"$base/$asset\" \"$base/$asset.sha256\"\n"+
		"sha256sum -c \"$asset.sha256\" || shasum -a 256 -c \"$asset.sha256\"\n"+
		"mkdir -p \"$HOME/.local/bin\" && install -m 0755 \"$asset\" \"$HOME/.local/bin/sandman\"\n",
		version, asset, fixture.baseURL)
	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	env := installTestEnv(home, t.TempDir(), filepath.Join(t.TempDir(), "host-state"), "")

	stdout, stderr, err := runBashScript(t, root, script, env)
	if err == nil {
		t.Fatalf("legacy two-URL curl install unexpectedly succeeded\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	if _, statErr := os.Stat(filepath.Join(root, asset)); statErr != nil {
		t.Fatalf("legacy curl did not save the first asset: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, asset+".sha256")); !os.IsNotExist(statErr) {
		t.Fatalf("legacy curl unexpectedly saved checksum file (stat error: %v)", statErr)
	}
	if !strings.Contains(stdout, asset) {
		t.Fatalf("legacy curl did not print checksum body to stdout:\n%s", stdout)
	}
	if fixture.requestCount(asset) != 1 || fixture.requestCount(asset+".sha256") != 1 {
		t.Fatalf("legacy curl did not request both documented URLs: asset=%d checksum=%d",
			fixture.requestCount(asset), fixture.requestCount(asset+".sha256"))
	}
	if _, statErr := os.Stat(filepath.Join(home, ".local", "bin", "sandman")); !os.IsNotExist(statErr) {
		t.Fatalf("legacy install created a destination binary after failed checksum verification (stat error: %v)", statErr)
	}
}

func TestInstallationGuideBinaryInstallCleanEnv(t *testing.T) {
	requireBinaryInstallTools(t)
	repoRoot := moduleRoot()
	docBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs/getting-started/installation.md"))
	if err != nil {
		t.Fatalf("read installation guide: %v", err)
	}
	block := markdownShellBlock(t, string(docBytes), "## Install the binary")
	asset := hostReleaseAsset(t)
	if !strings.Contains(block, asset) {
		t.Fatalf("installation guide install block does not document host asset %s:\n%s", asset, block)
	}

	const version = "9.9.9"
	fixture := startReleaseFixture(t, version)
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	fixture.setRelease(asset, binBytes)
	script := documentedInstallScript(t, block, version, asset, fixture.baseURL)

	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	hostState := filepath.Join(t.TempDir(), "host-state")
	env := installTestEnv(home, t.TempDir(), hostState, "")

	stdout, stderr, err := runBashScript(t, root, script, env)
	if err != nil {
		t.Fatalf("installation guide workflow failed: %v\nstderr:\n%s\nstdout:\n%s", err, stderr, stdout)
	}
	if !strings.Contains(stdout, "sandman ") {
		t.Fatalf("installation guide version output missing sandman version:\n%s", stdout)
	}
	if fixture.requestCount(asset) != 1 || fixture.requestCount(asset+".sha256") != 1 {
		t.Fatalf("installation guide did not download asset and checksum separately: asset=%d checksum=%d",
			fixture.requestCount(asset), fixture.requestCount(asset+".sha256"))
	}
	installed := filepath.Join(home, ".local", "bin", "sandman")
	info, err := os.Stat(installed)
	if err != nil {
		t.Fatalf("installation guide did not install %s: %v", installed, err)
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
	for _, name := range []string{asset, asset + ".sha256"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("installation guide did not leave downloaded %s in the working directory: %v", name, err)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 1 || entries[0].Name() != ".local" {
		t.Fatalf("installation guide wrote unexpected entries under HOME: %v", entries)
	}
	if _, err := os.Stat(hostState); !os.IsNotExist(err) {
		t.Fatalf("installation guide touched host state: %v", err)
	}
}

func TestBinaryInstallChecksumFailureLeavesDestinationUntouched(t *testing.T) {
	requireBinaryInstallTools(t)
	repoRoot := moduleRoot()
	docBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs/getting-started/installation.md"))
	if err != nil {
		t.Fatalf("read installation guide: %v", err)
	}
	block := markdownShellBlock(t, string(docBytes), "## Install the binary")
	asset := hostReleaseAsset(t)
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	goodSum := sha256.Sum256(binBytes)
	goodChecksum := []byte(hex.EncodeToString(goodSum[:]) + "  " + asset + "\n")

	const version = "9.9.9"
	const previous = "previous installed sandman binary\n"
	cases := []struct {
		name       string
		prepare    func(*releaseFixture)
		wantOutput string
		wantStderr string
	}{
		{
			name: "missing checksum",
			prepare: func(f *releaseFixture) {
				f.setFile(asset, binBytes)
				f.removeFile(asset + ".sha256")
			},
			wantStderr: "curl:",
			wantOutput: "404",
		},
		{
			name: "mismatched checksum",
			prepare: func(f *releaseFixture) {
				f.setFile(asset, binBytes)
				f.setFile(asset+".sha256", []byte(strings.Repeat("0", 64)+"  "+asset+"\n"))
			},
			wantOutput: "FAILED",
			wantStderr: "checksum verification failed",
		},
		{
			name: "corrupt asset",
			prepare: func(f *releaseFixture) {
				f.setFile(asset, binBytes[:len(binBytes)/2])
				f.setFile(asset+".sha256", goodChecksum)
			},
			wantOutput: "FAILED",
			wantStderr: "checksum verification failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := startReleaseFixture(t, version)
			tc.prepare(fixture)
			script := documentedInstallScript(t, block, version, asset, fixture.baseURL)

			root := t.TempDir()
			home := filepath.Join(t.TempDir(), "home")
			destDir := filepath.Join(home, ".local", "bin")
			if err := os.MkdirAll(destDir, 0o755); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(destDir, "sandman")
			if err := os.WriteFile(dest, []byte(previous), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dest, 0o750); err != nil {
				t.Fatal(err)
			}
			env := installTestEnv(home, t.TempDir(), filepath.Join(t.TempDir(), "host-state"), "")

			stdout, stderr, err := runBashScript(t, root, script, env)
			if err == nil {
				t.Fatalf("%s install unexpectedly succeeded\nstdout:\n%s\nstderr:\n%s", tc.name, stdout, stderr)
			}
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
				t.Fatalf("%s install did not fail with a nonzero exit status: %v", tc.name, err)
			}
			combined := stdout + stderr
			if !strings.Contains(combined, tc.wantOutput) {
				t.Fatalf("%s diagnostic missing %q:\nstdout:\n%s\nstderr:\n%s", tc.name, tc.wantOutput, stdout, stderr)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("%s stderr missing %q:\n%s", tc.name, tc.wantStderr, stderr)
			}
			gotBytes, err := os.ReadFile(dest)
			if err != nil {
				t.Fatalf("%s read destination: %v", tc.name, err)
			}
			if string(gotBytes) != previous {
				t.Fatalf("%s modified existing destination binary contents: %q", tc.name, gotBytes)
			}
			info, err := os.Stat(dest)
			if err != nil {
				t.Fatalf("%s stat destination: %v", tc.name, err)
			}
			if info.Mode().Perm() != 0o750 {
				t.Fatalf("%s modified existing destination mode: got %o, want 750", tc.name, info.Mode().Perm())
			}
		})
	}
}
