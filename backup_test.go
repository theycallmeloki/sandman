package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// TestBackupExcludesSecrets pins the confidentiality contract: a backup
// never carries plaintext secret material — not the secret store
// (secrets/) and not the per-job bind dirs (jobs/<id>/secrets/) that
// hold mounted copies — while it does carry the rest of the job state.
func TestBackupExcludesSecrets(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, store: store.New(state)}

	const secretValue = "s3cr3t-value"
	if err := ensureSecretDir(filepath.Join(state, "secrets")); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretFile(filepath.Join(state, "secrets"), "webhook.json", `{"data":{"k":"`+secretValue+`"}}`); err != nil {
		t.Fatal(err)
	}
	// a job's mounted secret copy, plus ordinary job state
	jobDir := filepath.Join(state, "jobs", "job1")
	mountDir := filepath.Join(jobDir, "secrets", "0")
	if err := ensureSecretDir(mountDir); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretFile(mountDir, "k", secretValue); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "job.json"), []byte(`{"id":"job1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "logs", "job1.jsonl"), []byte(`{"line":"hello"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	sawJob, sawLog := false, false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		name := hdr.Name
		if name == "secrets/" || strings.HasPrefix(name, "secrets/") ||
			strings.Contains(name, "/secrets/") || strings.HasSuffix(name, "/secrets") {
			t.Fatalf("backup contains secret path %q", name)
		}
		if name == "jobs/job1/job.json" {
			sawJob = true
		}
		if strings.HasPrefix(name, "logs/") {
			sawLog = true
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(body), secretValue) {
			t.Fatalf("backup entry %q contains the secret value", name)
		}
	}
	if !sawJob {
		t.Fatal("backup dropped the job record (only the secret subtree should be pruned)")
	}
	if !sawLog {
		t.Fatal("backup dropped the logs")
	}
}

func TestBackupManifestIncludesRecoveryState(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, store: store.New(state)}
	for _, dir := range []string{
		"deliveries", "journal", "audit", "recovery", "transactions", "triggers",
		"pipelines", "dedup", "logs", "spout",
	} {
		if err := os.MkdirAll(filepath.Join(state, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, dir, "marker"), []byte("state-"+dir), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	body := rec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(body)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var manifest backupManifest
	manifestFound := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == backupManifestName {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &manifest); err != nil {
				t.Fatal(err)
			}
			manifestFound = true
		}
	}
	_ = gz.Close()
	if !manifestFound {
		t.Fatal("backup has no manifest")
	}
	if manifest.Format != backupManifestFormat || manifest.Version != backupManifestVersion {
		t.Fatalf("manifest format/version = %q/%d", manifest.Format, manifest.Version)
	}
	states := map[string]bool{}
	for _, s := range manifest.State {
		states[s] = true
	}
	for _, want := range []string{
		"repos", "tags", "jobs", "pipelines", "dedup", "logs", "spout",
		"triggers", "transactions", "deliveries", "journal", "audit", "recovery",
	} {
		if !states[want] {
			t.Errorf("manifest missing authoritative state %q", want)
		}
	}
	entries := map[string]backupEntry{}
	for _, e := range manifest.Entries {
		entries[e.Path] = e
	}
	for _, want := range []string{
		"deliveries/marker", "journal/marker", "audit/marker", "recovery/marker",
		"transactions/marker", "triggers/marker",
	} {
		e, ok := entries[want]
		if !ok {
			t.Errorf("manifest missing entry %q", want)
			continue
		}
		if e.Size != int64(len("state-"+filepath.Dir(want))) {
			t.Errorf("manifest entry %q size = %d", want, e.Size)
		}
		if len(e.SHA256) != 64 {
			t.Errorf("manifest entry %q has invalid sha256 %q", want, e.SHA256)
		}
	}
}

func TestBackupVerifyDetectsCorruptAndMissingEntries(t *testing.T) {
	makeArchive := func(files map[string]string, manifest backupManifest) []byte {
		var raw bytes.Buffer
		gz := gzip.NewWriter(&raw)
		tw := tar.NewWriter(gz)
		for name, content := range files {
			if err := tw.WriteHeader(&tar.Header{
				Name: name, Mode: 0o644, Size: int64(len(content)),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		b, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: backupManifestName, Mode: 0o644, Size: int64(len(b)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return raw.Bytes()
	}
	base := backupManifest{
		Format:  backupManifestFormat,
		Version: backupManifestVersion,
		State:   []string{"repos"},
		Entries: []backupEntry{{Path: "a.txt", Size: 5, SHA256: "deadbeef"}},
	}
	corrupt := makeArchive(map[string]string{"a.txt": "hello"}, base)
	if err := verifyBackupArchive(bytes.NewReader(corrupt)); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("corrupt archive verify error = %v, want corrupt", err)
	}
	missingManifest := base
	missingManifest.Entries = []backupEntry{{Path: "missing.txt", Size: 1, SHA256: "00"}}
	missing := makeArchive(map[string]string{}, missingManifest)
	if err := verifyBackupArchive(bytes.NewReader(missing)); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing archive verify error = %v, want missing", err)
	}
}

func TestBackupRestoreRecoversInterruptedPublication(t *testing.T) {
	state := t.TempDir()
	st := store.New(state)
	d := &daemon{
		state: state, name: "backup-origin", store: st,
		running: map[string]*runningJob{},
	}
	if err := st.CreateRepo("backup-in"); err != nil {
		t.Fatal(err)
	}
	down := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "backup-down",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: "backup-in", Branch: "master", Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State: stateRunning, Version: 1,
	}
	if err := d.savePipeline(down); err != nil {
		t.Fatal(err)
	}
	d.runtime().publicationFault = func(step string, cm client.Commit) error {
		if step == publicationAfterHead {
			return errors.New("injected after head")
		}
		return nil
	}
	cm, err := d.publishCommit(&commitPublication{
		Repo: "backup-in", Branch: "master", Notify: true,
		Provenance: []string{"source-commit"},
		Write: func(id string) error {
			return st.OverwriteFile(id, "f.txt", []byte("payload"))
		},
	})
	if err == nil {
		t.Fatal("publication fault was not surfaced")
	}
	d.runtime().publicationFault = nil
	if got := st.HeadCommit("backup-in", "master"); got != cm.ID {
		t.Fatalf("head = %q, want %q", got, cm.ID)
	}
	key := publicationKey("backup-in", "master", cm.ID)
	if rec, ok := d.loadCommitDelivery(key); !ok || rec.State != deliveryPending {
		t.Fatalf("delivery after crash = %+v (found %t), want pending", rec, ok)
	}

	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := rec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	restore := t.TempDir()
	extractBackupForTest(t, restore, archive)
	restored := &daemon{
		state: restore, name: "backup-restored", store: store.New(restore),
		running: map[string]*runningJob{},
	}
	if _, err := os.Stat(restored.operationJournalPath(opKindPublication, cm.ID)); err != nil {
		t.Fatalf("restored backup is missing publication operation journal: %v", err)
	}
	if _, ok := restored.loadCommitDelivery(key); !ok {
		t.Fatal("restored backup is missing pending delivery record")
	}
	restored.reconcileTransactions()
	restored.reconcileCommitDeliveries()
	job := waitP1Job(t, restored, "backup-down")
	if job.State != stateFailure {
		t.Fatalf("restored job state = %s, want refused-dispatch failure", job.State)
	}
	found := false
	for _, id := range job.InputCommits {
		if id == cm.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("restored job inputs = %v, want %q", job.InputCommits, cm.ID)
	}
	if rec2, ok := restored.loadCommitDelivery(key); !ok || rec2.State != deliveryDelivered {
		t.Fatalf("restored delivery = %+v (found %t), want delivered", rec2, ok)
	}
}

func extractBackupForTest(t *testing.T, dst string, body []byte) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(filepath.Join(dst, filepath.FromSlash(hdr.Name)), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		p := filepath.Join(dst, filepath.FromSlash(hdr.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSkipJobSecretMounts pins the prune predicate: exactly the bind
// subtree under a job is skipped, never a same-named directory elsewhere.
func TestSkipJobSecretMounts(t *testing.T) {
	skip := map[string]bool{
		"job1/secrets":        true,
		"job1/secrets/0":      true,
		"job2/secrets/a/b":    true,
		"job1/out/secrets":    false,
		"job1/job.json":       false,
		"job1/secretsfoo":     false,
		"secrets":             false, // not under a job
		"job1/volumes/secret": false,
	}
	for rel, want := range skip {
		if got := skipJobSecretMounts(rel, true); got != want {
			t.Errorf("skipJobSecretMounts(%q) = %v, want %v", rel, got, want)
		}
	}
}
