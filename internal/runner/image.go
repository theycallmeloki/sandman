package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// DigestFromImageRef returns the digest already pinned in an image
// reference (repo@sha256:...), or "" when the reference is tag-only.
func DigestFromImageRef(ref string) string {
	_, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return ""
	}
	if !ValidImageDigest(digest) {
		return ""
	}
	return digest
}

// ValidImageDigest accepts the OCI content-digest shape shared by the
// program-run and run-observability contracts: <algorithm>:<32..128 hex>.
func ValidImageDigest(digest string) bool {
	algorithm, hex, ok := strings.Cut(digest, ":")
	if !ok || algorithm == "" || len(hex) < 32 || len(hex) > 128 {
		return false
	}
	for _, r := range algorithm {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("+._-", r) {
			return false
		}
	}
	for _, r := range hex {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

// ImageRepository strips a tag or digest from an image reference, keeping
// a registry host's port intact (the colon after the last slash is the
// tag separator; an earlier one belongs to the host:port).
func ImageRepository(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		ref = ref[:colon]
	}
	return ref
}

// chooseRepoDigest selects the immutable digest for an image reference
// from the runtime's RepoDigests list: the entry naming the same
// repository wins, otherwise the first well-formed digest is the
// fallback. A malformed entry is never returned.
func chooseRepoDigest(image string, repoDigests []string) string {
	repo := ImageRepository(image)
	fallback := ""
	for _, entry := range repoDigests {
		entryRepo, digest, ok := strings.Cut(entry, "@")
		if !ok || !ValidImageDigest(digest) {
			continue
		}
		if entryRepo == repo {
			return digest
		}
		if fallback == "" {
			fallback = digest
		}
	}
	return fallback
}

// ImageDigest resolves the immutable repo digest docker holds for image.
// It reads local runtime state only (no registry call, no credential use).
// An image that is not present, has no repo digest, or was built locally
// without one yields an error; callers record that as explicit unknown.
func (Container) ImageDigest(image string) (string, error) {
	if image == "" {
		image = "alpine"
	}
	if digest := DigestFromImageRef(image); digest != "" {
		return digest, nil
	}
	// Bounded like the other runtime probes: a stalled docker daemon must
	// not hold a job's settlement (or a service start) open indefinitely.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image).Output()
	if err != nil {
		return "", fmt.Errorf("inspect image %q: %w", image, err)
	}
	var repoDigests []string
	if err := json.Unmarshal(bytes.TrimSpace(out), &repoDigests); err != nil {
		return "", fmt.Errorf("decode repo digests for %q: %w", image, err)
	}
	digest := chooseRepoDigest(image, repoDigests)
	if digest == "" {
		return "", fmt.Errorf("image %q has no immutable repo digest", image)
	}
	return digest, nil
}

// ImageAvailable verifies the pinned image is present in the local
// container runtime without pulling. It is used only by replay preflight
// so a missing recorded image is a clear synchronous error rather than a
// late provisioning failure.
func (Container) ImageAvailable(image string) error {
	if image == "" {
		image = "alpine"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}
