package cli

// Behavioral verification of the documented binary installation commands
// using real curl, checksum, and shell tools against a local release fixture
// server under ordinary reader shell semantics (no injected set -e). The
// published commands must download into a fresh temporary directory, abort
// immediately on either failed download, verify the newly downloaded pair, and
// leave any existing destination untouched on failure. The legacy two-URL curl
// invocation remains pinned as a regression: curl writes only the first URL to
// disk and prints the checksum to stdout, so checksum verification fails before
// installation.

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
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}

	for _, tc := range []struct {
		name   string
		reused bool
	}{
		{name: "clean directory"},
		{name: "reused directory with stale matching files", reused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := startReleaseFixture(t, version)
			fixture.setRelease(asset, binBytes)
			script := documentedInstallScript(t, block, version, asset, fixture.baseURL)

			root := t.TempDir()
			home := filepath.Join(t.TempDir(), "home")
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			var staleAsset, staleChecksum []byte
			if tc.reused {
				staleAsset, staleChecksum = writeStaleRelease(t, root, asset)
				writeDestination(t, home, []byte("older installed sandman binary\n"), 0o750)
			}
			tmpDir := t.TempDir()
			hostState := filepath.Join(t.TempDir(), "host-state")
			env := installTestEnv(home, tmpDir, hostState, "")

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
			if tc.reused {
				assertFileBytes(t, filepath.Join(root, asset), staleAsset)
				assertFileBytes(t, filepath.Join(root, asset+".sha256"), staleChecksum)
			} else {
				for _, name := range []string{asset, asset + ".sha256"} {
					if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
						t.Fatalf("installation guide left downloaded %s in the working directory (stat error: %v)", name, err)
					}
				}
			}
			assertNoInstallTempDirs(t, tmpDir)
			if entries, _ := os.ReadDir(home); len(entries) != 1 || entries[0].Name() != ".local" {
				t.Fatalf("installation guide wrote unexpected entries under HOME: %v", entries)
			}
			if _, err := os.Stat(hostState); !os.IsNotExist(err) {
				t.Fatalf("installation guide touched host state: %v", err)
			}
		})
	}
}

func TestBinaryInstallChecksumFailureLeavesDestinationUntouched(t *testing.T) {
	requireBinaryInstallTools(t)
	asset := hostReleaseAsset(t)
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	goodSum := sha256.Sum256(binBytes)
	goodChecksum := []byte(hex.EncodeToString(goodSum[:]) + "  " + asset + "\n")

	const version = "9.9.9"
	previous := []byte("previous installed sandman binary\n")
	cases := []struct {
		name               string
		prepare            func(*releaseFixture)
		wantCombined       []string
		wantStderr         []string
		wantAssetRequests  int
		wantChecksumReqs   int
		wantNoChecksumFail bool
	}{
		{
			name: "missing first download asset",
			prepare: func(f *releaseFixture) {
				f.removeFile(asset)
				f.setFile(asset+".sha256", goodChecksum)
			},
			wantCombined:       []string{"404"},
			wantStderr:         []string{"curl:", "download failed: " + asset},
			wantAssetRequests:  1,
			wantChecksumReqs:   0,
			wantNoChecksumFail: true,
		},
		{
			name: "missing second download checksum",
			prepare: func(f *releaseFixture) {
				f.setFile(asset, binBytes)
				f.removeFile(asset + ".sha256")
			},
			wantCombined:       []string{"404"},
			wantStderr:         []string{"curl:", "download failed: " + asset + ".sha256"},
			wantAssetRequests:  1,
			wantChecksumReqs:   1,
			wantNoChecksumFail: true,
		},
		{
			name: "mismatched checksum",
			prepare: func(f *releaseFixture) {
				f.setFile(asset, binBytes)
				f.setFile(asset+".sha256", []byte(strings.Repeat("0", 64)+"  "+asset+"\n"))
			},
			wantCombined:      []string{"FAILED"},
			wantStderr:        []string{"checksum verification failed"},
			wantAssetRequests: 1,
			wantChecksumReqs:  1,
		},
		{
			name: "corrupt asset",
			prepare: func(f *releaseFixture) {
				f.setFile(asset, binBytes[:len(binBytes)/2])
				f.setFile(asset+".sha256", goodChecksum)
			},
			wantCombined:      []string{"FAILED"},
			wantStderr:        []string{"checksum verification failed"},
			wantAssetRequests: 1,
			wantChecksumReqs:  1,
		},
	}
	for _, doc := range documentedInstallBlocks(t) {
		for _, tc := range cases {
			t.Run(doc.name+"/"+tc.name, func(t *testing.T) {
				fixture := startReleaseFixture(t, version)
				tc.prepare(fixture)
				script := documentedInstallScript(t, doc.block, version, asset, fixture.baseURL)

				root := t.TempDir()
				home := filepath.Join(t.TempDir(), "home")
				if err := os.MkdirAll(home, 0o755); err != nil {
					t.Fatal(err)
				}
				dest := writeDestination(t, home, previous, 0o750)
				destDir := filepath.Dir(dest)
				tmpDir := t.TempDir()
				env := installTestEnv(home, tmpDir, filepath.Join(t.TempDir(), "host-state"), "")

				stdout, stderr, err := runBashScript(t, root, script, env)
				if err == nil {
					t.Fatalf("%s install unexpectedly succeeded\nstdout:\n%s\nstderr:\n%s", tc.name, stdout, stderr)
				}
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
					t.Fatalf("%s install did not fail with a nonzero exit status: %v", tc.name, err)
				}
				combined := stdout + stderr
				for _, want := range tc.wantCombined {
					if !strings.Contains(combined, want) {
						t.Fatalf("%s diagnostic missing %q:\nstdout:\n%s\nstderr:\n%s", tc.name, want, stdout, stderr)
					}
				}
				for _, want := range tc.wantStderr {
					if !strings.Contains(stderr, want) {
						t.Fatalf("%s stderr missing %q:\n%s", tc.name, want, stderr)
					}
				}
				if tc.wantNoChecksumFail {
					if strings.Contains(combined, "FAILED") || strings.Contains(combined, "checksum verification failed") {
						t.Fatalf("%s did not abort before checksum verification:\nstdout:\n%s\nstderr:\n%s", tc.name, stdout, stderr)
					}
				}
				if fixture.requestCount(asset) != tc.wantAssetRequests || fixture.requestCount(asset+".sha256") != tc.wantChecksumReqs {
					t.Fatalf("%s request counts: asset=%d (want %d) checksum=%d (want %d)",
						tc.name, fixture.requestCount(asset), tc.wantAssetRequests,
						fixture.requestCount(asset+".sha256"), tc.wantChecksumReqs)
				}
				assertFileBytes(t, dest, previous)
				info, err := os.Stat(dest)
				if err != nil {
					t.Fatalf("%s stat destination: %v", tc.name, err)
				}
				if info.Mode().Perm() != 0o750 {
					t.Fatalf("%s modified existing destination mode: got %o, want 750", tc.name, info.Mode().Perm())
				}
				entries, err := os.ReadDir(destDir)
				if err != nil {
					t.Fatalf("%s read destination directory: %v", tc.name, err)
				}
				if len(entries) != 1 || entries[0].Name() != "sandman" {
					t.Fatalf("%s left unexpected files in destination directory: %v", tc.name, entries)
				}
				assertNoInstallTempDirs(t, tmpDir)
			})
		}
	}
}

// TestBinaryInstallStaleDirectoryFailedDownloads reproduces the reported
// stale-install scenario: a reused working directory holds an older matching
// asset and checksum that verify, and both documented downloads fail. Under
// ordinary shell semantics the install must exit nonzero before verification
// and leave the existing destination binary untouched instead of verifying
// the stale pair and installing the older binary.
func TestBinaryInstallStaleDirectoryFailedDownloads(t *testing.T) {
	requireBinaryInstallTools(t)
	asset := hostReleaseAsset(t)
	const version = "9.9.9"
	previous := []byte("previous installed sandman binary\n")
	for _, doc := range documentedInstallBlocks(t) {
		t.Run(doc.name, func(t *testing.T) {
			fixture := startReleaseFixture(t, version) // both release files absent: HTTP 404
			script := documentedInstallScript(t, doc.block, version, asset, fixture.baseURL)

			root := t.TempDir()
			staleAsset, staleChecksum := writeStaleRelease(t, root, asset)
			home := filepath.Join(t.TempDir(), "home")
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			dest := writeDestination(t, home, previous, 0o750)
			tmpDir := t.TempDir()
			env := installTestEnv(home, tmpDir, filepath.Join(t.TempDir(), "host-state"), "")

			stdout, stderr, err := runBashScript(t, root, script, env)
			if err == nil {
				t.Fatalf("stale-directory install unexpectedly succeeded (older binary installed)\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
			}
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
				t.Fatalf("stale-directory install did not fail with a nonzero exit status: %v", err)
			}
			combined := stdout + stderr
			for _, want := range []string{"download failed: " + asset, "404"} {
				if !strings.Contains(combined, want) {
					t.Fatalf("stale-directory install diagnostic missing %q:\nstdout:\n%s\nstderr:\n%s", want, stdout, stderr)
				}
			}
			if strings.Contains(combined, "FAILED") || strings.Contains(combined, "checksum verification failed") {
				t.Fatalf("stale-directory install verified files after a failed download:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
			}
			if fixture.requestCount(asset) != 1 || fixture.requestCount(asset+".sha256") != 0 {
				t.Fatalf("stale-directory install did not abort on first failed download: asset=%d checksum=%d",
					fixture.requestCount(asset), fixture.requestCount(asset+".sha256"))
			}
			assertFileBytes(t, dest, previous)
			info, err := os.Stat(dest)
			if err != nil {
				t.Fatalf("stat destination: %v", err)
			}
			if info.Mode().Perm() != 0o750 {
				t.Fatalf("modified existing destination mode: got %o, want 750", info.Mode().Perm())
			}
			assertFileBytes(t, filepath.Join(root, asset), staleAsset)
			assertFileBytes(t, filepath.Join(root, asset+".sha256"), staleChecksum)
			assertNoInstallTempDirs(t, tmpDir)
		})
	}
}
