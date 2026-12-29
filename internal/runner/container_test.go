package runner

import (
	"os/exec"
	"strings"
	"testing"
)

// The container runner and spout both pass argv through /bin/sh.
func TestShellCommandPreservesArguments(t *testing.T) {
	args := []string{"", "two words", "don't", "$HOME", "line\nbreak", "*.go"}
	cmd := ShellCommand(append([]string{"printf", `%s\0`}, args...))
	out, err := exec.Command("sh", "-c", cmd).Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(args, "\x00") + "\x00"; string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// TestImageDigestSelection pins the RepoDigests selection rule: the entry
// naming the same repository wins over an unrelated digest, malformed
// entries are dropped, and a tag-only image still resolves through docker.
func TestImageDigestSelection(t *testing.T) {
	const want = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const other = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	got := chooseRepoDigest("registry.example:5000/app:tag", []string{
		"registry.example/other@" + other,
		"not-a-digest",
		"registry.example:5000/app@" + want,
	})
	if got != want {
		t.Fatalf("repo-matched digest = %q, want %q", got, want)
	}
	if got := chooseRepoDigest("app", []string{"app@" + want}); got != want {
		t.Fatalf("single repo digest = %q, want %q", got, want)
	}
	if got := chooseRepoDigest("app", []string{"app@sha256:xyz"}); got != "" {
		t.Fatalf("malformed digest accepted: %q", got)
	}
	if ImageRepository("registry.example:5000/app:tag") != "registry.example:5000/app" {
		t.Fatalf("ImageRepository mangled a host:port reference: %q", ImageRepository("registry.example:5000/app:tag"))
	}
	if !ValidImageDigest(want) || ValidImageDigest("sha256:short") {
		t.Fatal("digest validation does not enforce the contract shape")
	}
}

// TestIsProvisioningError pins the classifier: a pull that FAILED is a
// provisioning failure (crashes the pipeline), while a first-run pull
// that SUCCEEDED — docker prints "Unable to find image" as an
// informational notice even on success — followed by a user-code error
// must NOT be classified as provisioning (the pipeline would wrongly
// stop scheduling on a fixable transform).
func TestIsProvisioningError(t *testing.T) {
	provisioning := []string{
		"docker: invalid reference format",
		"Unable to find image 'nope/nope:latest' locally\ndocker: pull access denied for nope/nope",
		"failed to resolve reference \"nope/nope:latest\": not found",
		"manifest unknown: manifest unknown",
		"No such image: nope:latest",
	}
	for _, s := range provisioning {
		if !IsProvisioningError(s) {
			t.Errorf("IsProvisioningError(%q) = false, want true (pull failed)", s)
		}
	}
	userCode := []string{
		// a slow first pull that succeeded, then the real user-code failure
		"Unable to find image 'alpine:latest' locally\nPulling from library/alpine\n" +
			"55afa1ecc21d: Pull complete\nStatus: Downloaded newer image for alpine:latest\n" +
			"cat: read error: Is a directory",
		"Pulling from library/alpine\nPull complete\nsh: boom: not found",
		"Status: Downloaded newer image for alpine:latest\nexit status 1",
		"plain user-code failure with no image chatter",
	}
	for _, s := range userCode {
		if IsProvisioningError(s) {
			t.Errorf("IsProvisioningError(%q) = true, want false (pull succeeded / user code)", s)
		}
	}
}
