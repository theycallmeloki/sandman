package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"sandman/internal/backup"
)

// buildCLIArchive writes a tar.gz archive with the given manifest (or no
// manifest when nil), optionally adding entries absent from the manifest and
// omitting entries the manifest lists.
func buildCLIArchive(t *testing.T, files map[string]string, manifest *backup.Manifest, extra map[string]string, omitFromTar map[string]bool) []byte {
	t.Helper()
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	write := func(name, data string) {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if omitFromTar[name] {
			continue
		}
		write(name, files[name])
	}
	extraNames := make([]string, 0, len(extra))
	for name := range extra {
		extraNames = append(extraNames, name)
	}
	sort.Strings(extraNames)
	for _, name := range extraNames {
		write(name, extra[name])
	}
	if manifest != nil {
		b, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		write(backup.ManifestName, string(b))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func cliArchiveManifest(files map[string]string) backup.Manifest {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]backup.Entry, 0, len(names))
	for _, name := range names {
		data := []byte(files[name])
		sum := sha256.Sum256(data)
		entries = append(entries, backup.Entry{
			Path:   name,
			Size:   int64(len(data)),
			SHA256: hex.EncodeToString(sum[:]),
		})
	}
	return backup.Manifest{
		Format:    backup.ManifestFormat,
		Version:   backup.ManifestVersion,
		CreatedAt: "2026-01-02T03:04:05Z",
		State:     []string{"repos", "tags"},
		Excluded:  []string{"secrets"},
		Entries:   entries,
	}
}

func backupVerifyCLI(t *testing.T, path string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(binPath, "backup", "verify", path)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	code = 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running backup verify: %v", err)
		}
	}
	return out.String(), errOut.String(), code
}

func TestBackupVerifyCommand(t *testing.T) {
	files := map[string]string{
		"repos/r/refs/master": "0123456789abcdef",
		"tags/t1":             "deadbeef",
	}
	dir := t.TempDir()
	writeArchive := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	validManifest := cliArchiveManifest(files)
	valid := buildCLIArchive(t, files, &validManifest, nil, nil)
	validPath := writeArchive("valid.tar.gz", valid)
	stdout, stderr, code := backupVerifyCLI(t, validPath)
	if code != 0 {
		t.Fatalf("valid archive exit = %d, stderr = %q", code, stderr)
	}
	for _, want := range []string{"verified " + validPath, "sandman-backup v1", "2 entries", "24 bytes"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("valid verify output %q missing %q", stdout, want)
		}
	}

	corruptManifest := cliArchiveManifest(files)
	corruptManifest.Entries[0].SHA256 = strings.Repeat("0", 64)
	corruptPath := writeArchive("corrupt.tar.gz", buildCLIArchive(t, files, &corruptManifest, nil, nil))

	unexpectedPath := writeArchive("unexpected.tar.gz", buildCLIArchive(t, files, &validManifest, map[string]string{"extra.txt": "x"}, nil))

	missingEntryPath := writeArchive("missing-entry.tar.gz", buildCLIArchive(t, files, &validManifest, nil, map[string]bool{"tags/t1": true}))

	missingManifestPath := writeArchive("missing-manifest.tar.gz", buildCLIArchive(t, files, nil, nil, nil))

	truncatedPath := writeArchive("truncated.tar.gz", valid[:len(valid)-8])

	cases := []struct {
		name string
		path string
		want string
	}{
		{name: "corrupt-entry", path: corruptPath, want: "corrupt"},
		{name: "unexpected-entry", path: unexpectedPath, want: "unexpected"},
		{name: "missing-entry", path: missingEntryPath, want: "missing entry"},
		{name: "missing-manifest", path: missingManifestPath, want: "missing manifest.json"},
		{name: "truncated", path: truncatedPath, want: "truncated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := backupVerifyCLI(t, tc.path)
			if code == 0 {
				t.Fatalf("verify exit = 0 for %s, want nonzero (stdout %q)", tc.name, stdout)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("verify stderr = %q, want substring %q", stderr, tc.want)
			}
			if strings.TrimSpace(stdout) != "" {
				t.Fatalf("failure wrote stdout %q", stdout)
			}
		})
	}
}
