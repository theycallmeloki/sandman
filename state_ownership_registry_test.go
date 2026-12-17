package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

func registryTestDaemon(t *testing.T) (*daemon, string) {
	t.Helper()
	state := t.TempDir()
	d := &daemon{
		state:   state,
		name:    "state-ownership-test",
		store:   store.New(state),
		running: map[string]*runningJob{},
	}
	return d, state
}

func TestStateOwnershipBackupUsesRegistry(t *testing.T) {
	d, state := registryTestDaemon(t)

	// Seed every backup-included daemon-owned root plus every excluded root.
	for _, e := range stateinventory.All() {
		p := filepath.Join(state, e.Name)
		if e.Kind == stateinventory.KindFile {
			if err := os.WriteFile(p, []byte("state-"+e.Name), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if e.Name == stateinventory.RootRepos || e.Name == stateinventory.RootTags {
			continue // store-owned roots are covered by store backup tests
		}
		content := "state-" + e.Name
		if e.Name == stateinventory.RootSecrets {
			content = "s3cr3t-value"
		}
		if err := os.WriteFile(filepath.Join(p, "marker"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Per-job secret mount copy (excluded) next to the authoritative job record.
	jobDir := filepath.Join(state, stateinventory.RootJobs, "job1")
	if err := os.MkdirAll(filepath.Join(jobDir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "job.json"), []byte(`{"id":"job1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "secrets", "0"), []byte("s3cr3t-value"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := rec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	files := backupFilesForTest(t, archive)
	var manifest backupManifest
	if err := json.Unmarshal(files[backupManifestName], &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if !slices.Equal(manifest.State, stateinventory.BackupRoots()) {
		t.Fatalf("manifest state = %v, want registry backup roots %v", manifest.State, stateinventory.BackupRoots())
	}
	if !slices.Equal(manifest.Excluded, stateinventory.BackupExclusions()) {
		t.Fatalf("manifest excluded = %v, want registry exclusions %v", manifest.Excluded, stateinventory.BackupExclusions())
	}
	listed := map[string]bool{}
	for _, e := range manifest.Entries {
		listed[e.Path] = true
		if strings.Contains(string(files[e.Path]), "s3cr3t-value") {
			t.Fatalf("backup entry %q leaked secret material", e.Path)
		}
	}
	for _, e := range stateinventory.BackupEntries() {
		if e.Backup.Capture == stateinventory.CaptureStoreLocked {
			continue
		}
		want := e.Name + "/marker"
		if !listed[want] {
			t.Errorf("backup missing declared included root entry %q", want)
		}
	}
	if !listed["jobs/job1/job.json"] {
		t.Error("backup missing authoritative job record")
	}
	for _, forbidden := range []string{
		"secrets/marker", "replay-dedup/marker", "indexes/marker",
		"registry", "peers", "jobs/job1/secrets/0",
	} {
		if listed[forbidden] {
			t.Errorf("backup included excluded path %q", forbidden)
		}
	}

	// The verifier must reject a manifest that claims an excluded root as
	// part of the backed-up state inventory.
	bad := cloneBackupFilesForTest(files)
	badManifest := manifest
	badManifest.State = append(append([]string(nil), manifest.State...), stateinventory.RootSecrets)
	b, err := json.Marshal(badManifest)
	if err != nil {
		t.Fatal(err)
	}
	bad[backupManifestName] = b
	if err := verifyBackupArchive(bytes.NewReader(buildBackupForTest(t, bad))); err == nil ||
		!strings.Contains(err.Error(), "not declared as backup-included") {
		t.Fatalf("verify accepted excluded root in state inventory: %v", err)
	}
}

func TestStateOwnershipResetHonorsRegistry(t *testing.T) {
	d, state := registryTestDaemon(t)
	// Seed every declared daemon root/file plus a transient temp file.
	for _, e := range stateinventory.All() {
		p := filepath.Join(state, e.Name)
		if e.Kind == stateinventory.KindFile {
			if err := os.WriteFile(p, []byte("seed"), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Join(p, "nested"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "nested", "marker"), []byte("seed"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "registry.tmp"), []byte("tmp"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := d.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	for _, e := range stateinventory.All() {
		if e.Reset.Behavior != stateinventory.ResetWipe {
			continue
		}
		p := filepath.Join(state, e.Name)
		if e.Name == stateinventory.RootRepos {
			if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
				t.Fatalf("reset did not recreate repos root: %v", err)
			}
			continue
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("reset left declared wipe root %q behind (err=%v)", e.Name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "registry.tmp")); !os.IsNotExist(err) {
		t.Errorf("reset left transient temp entry behind (err=%v)", err)
	}
	if _, err := os.Stat(d.store.RepoDir("spec")); err != nil {
		t.Fatalf("reset did not recreate internal spec repo: %v", err)
	}
	// Idempotent second reset.
	if err := d.reset(); err != nil {
		t.Fatalf("second reset: %v", err)
	}
}
