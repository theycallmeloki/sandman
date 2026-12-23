package main

// Mixed-tag fixture tests for release/version discovery: core tags vX.Y.Z
// must be selected over intervening sdk-v* SDK tags by the Makefile version
// default, the update lookup (covered in update_test.go), and release notes
// (covered by scripts/release-notes-test.sh). Also pins the release workflow
// tag families so SDK releases cannot trigger or publish core releases.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Release Fixture",
		"GIT_AUTHOR_EMAIL=release-fixture@example.invalid",
		"GIT_COMMITTER_NAME=Release Fixture",
		"GIT_COMMITTER_EMAIL=release-fixture@example.invalid",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func commitFixture(t *testing.T, dir, name, date string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", name)
	cmd := exec.Command("git", "commit", "-q", "-m", "fixture "+name)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Release Fixture",
		"GIT_AUTHOR_EMAIL=release-fixture@example.invalid",
		"GIT_COMMITTER_NAME=Release Fixture",
		"GIT_COMMITTER_EMAIL=release-fixture@example.invalid",
		"GIT_AUTHOR_DATE="+date+" +0000",
		"GIT_COMMITTER_DATE="+date+" +0000",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
}

func makefileVersion(t *testing.T, repoDir string, env []string) string {
	t.Helper()
	makefile, err := filepath.Abs("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	printMakefile := filepath.Join(t.TempDir(), "print.mk")
	if err := os.WriteFile(printMakefile, []byte("print-version:\n\t@echo \"$(VERSION)\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("make", "--no-print-directory", "-C", repoDir, "-f", makefile, "-f", printMakefile, "print-version")
	baseEnv := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "VERSION=") || strings.HasPrefix(kv, "MAKEFLAGS=") || strings.HasPrefix(kv, "MAKEOVERRIDES=") || strings.HasPrefix(kv, "MFLAGS=") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}
	cmd.Env = append(baseEnv, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make print-version: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestMakefileVersionDiscoveryMixedTags(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	commitFixture(t, repo, "a", "1767225600")
	runGit(t, repo, "tag", "v1.0.0")
	commitFixture(t, repo, "b", "1767225700")
	runGit(t, repo, "tag", "sdk-v0.5.0")
	commitFixture(t, repo, "c", "1767225800")
	runGit(t, repo, "tag", "v1.1.0")
	commitFixture(t, repo, "d", "1767225900")
	runGit(t, repo, "tag", "sdk-v0.6.0")

	got := makefileVersion(t, repo, nil)
	if got != "1.1.0-1-g"+gitShortSHA(t, repo) {
		t.Fatalf("VERSION = %q, want latest core tag with commit distance (not sdk-v0.6.0)", got)
	}

	// A repository whose only reachable tags are non-core falls back to the
	// release list, filtering out SDK tags from the API response.
	sdkOnly := t.TempDir()
	runGit(t, sdkOnly, "init", "-q")
	commitFixture(t, sdkOnly, "a", "1767225600")
	runGit(t, sdkOnly, "tag", "sdk-v0.9.0")
	binDir := t.TempDir()
	stub := "#!/bin/sh\nprintf '%s' '[{\"tag_name\":\"sdk-v0.9.0\"},{\"tag_name\":\"v0.4.0\"},{\"tag_name\":\"v0.3.9\"}]'\n"
	if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	got = makefileVersion(t, sdkOnly, []string{"PATH=" + binDir + ":" + os.Getenv("PATH")})
	if got != "0.4.0" {
		t.Fatalf("SDK-only VERSION fallback = %q, want 0.4.0", got)
	}
}

func gitShortSHA(t *testing.T, repo string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestWorkflowTagFamilies(t *testing.T) {
	release, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	sdk, err := os.ReadFile(".github/workflows/sdk.yml")
	if err != nil {
		t.Fatal(err)
	}
	releaseText := string(release)
	sdkText := string(sdk)

	if !strings.Contains(releaseText, `tags: ["v*"]`) {
		t.Fatal("release workflow must trigger on core v* tags")
	}
	if strings.Contains(releaseText, `- "sdk-v*"`) {
		t.Fatal("release workflow must not trigger on SDK sdk-v* tags")
	}
	if !strings.Contains(sdkText, `- "sdk-v*"`) {
		t.Fatal("SDK workflow must trigger on sdk-v* tags")
	}
	if strings.Contains(sdkText, `- "v*"`) {
		t.Fatal("SDK workflow must not trigger on core v* tags")
	}
	if !strings.Contains(sdkText, "startsWith(github.ref, 'refs/tags/sdk-v')") {
		t.Fatal("SDK workflow publish/verify gates must require refs/tags/sdk-v")
	}
}
