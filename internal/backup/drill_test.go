package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func writeDrillArchive(t *testing.T, files map[string]string, manifestOverride func(*Manifest)) string {
	t.Helper()
	entries := make([]Entry, 0, len(files))
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := []byte(files[name])
		sum := sha256.Sum256(data)
		entries = append(entries, Entry{Path: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
	}
	m := Manifest{
		Format:    ManifestFormat,
		Version:   ManifestVersion,
		CreatedAt: "2026-12-18T00:00:00Z",
		State:     StateRoots(),
		Excluded:  ExcludedRoots(),
		Entries:   entries,
	}
	if manifestOverride != nil {
		manifestOverride(&m)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		data := []byte(files[name])
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: ManifestName, Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(mb); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "backup.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func drillFixture() map[string]string {
	return map[string]string{
		"metadata/versions.json": `{"metadata":{"version":1}}`,
		"jobs/j1/job.json":       `{"id":"j1","pipeline":"p","state":"success"}`,
		"repos/data.txt":         "hello",
	}
}

func TestRunDrillSuccessAndCleanup(t *testing.T) {
	archive := writeDrillArchive(t, drillFixture(), nil)
	res, err := RunDrill(DrillOptions{ArchivePath: archive})
	if err != nil {
		t.Fatalf("drill: %v", err)
	}
	if res.Status != "success" || res.RestoredFiles != 3 || res.RecordsChecked != 2 ||
		!res.StateInventoryOK || res.ManifestFormat != ManifestFormat || res.InvalidRecords != nil {
		t.Fatalf("result = %+v", res)
	}
	if res.Kept {
		t.Fatalf("default temp target should be removed: %+v", res)
	}
	if _, err := os.Stat(res.Target); !os.IsNotExist(err) {
		t.Fatalf("temporary drill directory survived: %v", err)
	}

	keepRes, err := RunDrill(DrillOptions{ArchivePath: archive, Keep: true})
	if err != nil {
		t.Fatalf("keep drill: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(keepRes.Target) })
	if !keepRes.Kept {
		t.Fatalf("keep result = %+v", keepRes)
	}
	got, err := os.ReadFile(filepath.Join(keepRes.Target, "repos", "data.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("restored file = %q, %v", got, err)
	}

	explicit := filepath.Join(t.TempDir(), "restore")
	explicitRes, err := RunDrill(DrillOptions{ArchivePath: archive, TargetDir: explicit})
	if err != nil || !explicitRes.Kept {
		t.Fatalf("explicit target drill = %+v, %v", explicitRes, err)
	}
	if _, err := os.Stat(filepath.Join(explicit, "jobs", "j1", "job.json")); err != nil {
		t.Fatalf("explicit target missing restored record: %v", err)
	}
}

func TestRunDrillRejectsUnsafeArchiveAndNonEmptyTarget(t *testing.T) {
	// Traversal path is listed in the manifest so verification passes, but
	// extraction must refuse it and leave nothing outside or inside target.
	archive := writeDrillArchive(t, map[string]string{
		"../escape.txt":          "bad",
		"metadata/versions.json": `{}`,
	}, func(m *Manifest) {
		m.State = StateRoots()
	})
	escape := filepath.Join(filepath.Dir(archive), "..", "escape.txt")
	_ = os.Remove(escape)
	res, err := RunDrill(DrillOptions{ArchivePath: archive})
	if err == nil || res.ErrorCode != "extract_failed" {
		t.Fatalf("unsafe archive drill = %+v, %v", res, err)
	}
	if _, statErr := os.Stat(escape); !os.IsNotExist(statErr) {
		t.Fatalf("traversal entry escaped target: %v", statErr)
	}
	if res.Target != "" {
		if _, statErr := os.Stat(res.Target); !os.IsNotExist(statErr) {
			t.Fatalf("failed drill left target: %v", statErr)
		}
	}

	good := writeDrillArchive(t, drillFixture(), nil)
	nonEmpty := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonEmpty, "live-state"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = RunDrill(DrillOptions{ArchivePath: good, TargetDir: nonEmpty})
	if err == nil || res.ErrorCode != "invalid_target" {
		t.Fatalf("nonempty target drill = %+v, %v", res, err)
	}
	raw, readErr := os.ReadFile(filepath.Join(nonEmpty, "live-state"))
	if readErr != nil || string(raw) != "keep" {
		t.Fatalf("non-empty target was modified: %q, %v", raw, readErr)
	}
}

func TestRunDrillCorruptArchiveAndInvalidRecord(t *testing.T) {
	good := writeDrillArchive(t, drillFixture(), nil)
	raw, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(t.TempDir(), "corrupt.tar.gz")
	if err := os.WriteFile(corrupt, raw[:len(raw)-20], 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := RunDrill(DrillOptions{ArchivePath: corrupt})
	if err == nil || res.ErrorCode != "verification_failed" {
		t.Fatalf("corrupt drill = %+v, %v", res, err)
	}
	if res.Target != "" {
		if _, statErr := os.Stat(res.Target); !os.IsNotExist(statErr) {
			t.Fatalf("corrupt drill created target %q", res.Target)
		}
	}

	bad := writeDrillArchive(t, map[string]string{
		"metadata/versions.json": `{}`,
		"jobs/bad/job.json":      `{not json`,
	}, nil)
	res, err = RunDrill(DrillOptions{ArchivePath: bad, TargetDir: filepath.Join(t.TempDir(), "explicit-bad")})
	if err == nil || res.ErrorCode != "record_check_failed" || len(res.InvalidRecords) != 1 ||
		res.InvalidRecords[0] != "jobs/bad/job.json" {
		t.Fatalf("invalid record drill = %+v, %v", res, err)
	}
	if !strings.Contains(err.Error(), "jobs/bad/job.json") {
		t.Fatalf("record error = %v", err)
	}
	if _, statErr := os.Stat(res.Target); !os.IsNotExist(statErr) {
		t.Fatalf("failed explicit target was left behind: %v", statErr)
	}
}
