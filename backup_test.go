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
	"reflect"
	"sort"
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
	if err := store.EnsureSecretDir(filepath.Join(state, "secrets")); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteSecretFile(filepath.Join(state, "secrets"), "webhook.json", `{"data":{"k":"`+secretValue+`"}}`); err != nil {
		t.Fatal(err)
	}
	// a job's mounted secret copy, plus ordinary job state
	jobDir := filepath.Join(state, "jobs", "job1")
	mountDir := filepath.Join(jobDir, "secrets", "0")
	if err := store.EnsureSecretDir(mountDir); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteSecretFile(mountDir, "k", secretValue); err != nil {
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
		"pipelines", "dedup", "logs", "spout", "backfills",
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
		"artifacts", "backfills",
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
		"transactions/marker", "triggers/marker", "backfills/marker",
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

func backupFilesForTest(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = b
	}
}

func buildBackupForTest(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func cloneBackupFilesForTest(files map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for name, data := range files {
		out[name] = append([]byte(nil), data...)
	}
	return out
}

// TestBackupRestoreBackfillRecords pins durable backfill records as part of
// the backup inventory: active, completed, and cancelled records (plus the
// nested jobs/ state they reference) round-trip through backup and restore,
// and the verifier rejects missing, corrupt, unexpected, or undeclared
// backfill state.
func TestBackupRestoreBackfillRecords(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, name: "backup-bf", store: store.New(state), running: map[string]*runningJob{}}
	maSaveTerminalJob(t, d, &jobRec{
		ID: "bf-job-done", Pipeline: "proc", State: stateSuccess, OutputCommit: "done-output",
	})

	active := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-active",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: "rev-active", Branch: "master",
			DestinationBranch: "backfill", State: client.BackfillItemRunning,
			JobID: "bf-job-active", Provenance: []string{"rev-active"},
		}},
		Warnings: []string{},
	}
	completed := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-done",
		State: client.BackfillStateSucceeded, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: "rev-done", Branch: "master",
			DestinationBranch: "backfill", State: client.BackfillItemSuccess,
			JobID: "bf-job-done", OutputCommit: "done-output",
			Provenance: []string{"rev-done", "done-output"},
		}},
		Warnings: []string{},
	}
	cancelled := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-cancelled",
		State: client.BackfillStateCancelled, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(), FinishedAt: now(), CancelRequested: true,
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: "rev-cancel", Branch: "master",
			DestinationBranch: "backfill", State: client.BackfillItemSkipped,
			Reason: "cancelled before dispatch", Provenance: []string{"rev-cancel"},
		}},
		Warnings: []string{},
	}
	for _, rec := range []*client.BackfillRecord{&active, &completed, &cancelled} {
		if err := d.saveBackfill(rec); err != nil {
			t.Fatalf("save backfill %s: %v", rec.ID, err)
		}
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
	declared := map[string]bool{}
	for _, root := range manifest.State {
		declared[root] = true
	}
	if !declared["backfills"] {
		t.Fatalf("manifest state inventory missing backfills: %v", manifest.State)
	}
	listed := map[string]bool{}
	for _, e := range manifest.Entries {
		listed[e.Path] = true
	}
	for _, id := range []string{active.ID, completed.ID, cancelled.ID} {
		p := "backfills/" + id + ".json"
		if !listed[p] {
			t.Errorf("manifest entries missing %q", p)
		}
		if _, ok := files[p]; !ok {
			t.Errorf("backup archive missing %q", p)
		}
	}

	restoreDir := t.TempDir()
	extractBackupForTest(t, restoreDir, archive)
	restored := &daemon{state: restoreDir, name: "restored", store: store.New(restoreDir), running: map[string]*runningJob{}}
	for _, id := range []string{active.ID, completed.ID, cancelled.ID} {
		got, err := restored.loadBackfill(id)
		if err != nil {
			t.Fatalf("restored loadBackfill %s: %v", id, err)
		}
		want, err := d.loadBackfill(id)
		if err != nil {
			t.Fatalf("source loadBackfill %s: %v", id, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("restored backfill %s = %+v, want %+v", id, got, want)
		}
		raw, err := os.ReadFile(filepath.Join(restoreDir, "backfills", id+".json"))
		if err != nil {
			t.Fatalf("read restored backfill %s: %v", id, err)
		}
		if !bytes.Equal(raw, files["backfills/"+id+".json"]) {
			t.Errorf("restored backfill %s bytes changed", id)
		}
	}
	list, err := restored.listBackfills()
	if err != nil {
		t.Fatalf("list restored backfills: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("restored backfill count = %d, want 3: %+v", len(list), list)
	}
	if _, err := restored.loadJobRec("bf-job-done"); err != nil {
		t.Fatalf("restored nested job record missing: %v", err)
	}

	expectReject := func(name string, mutated map[string][]byte, want ...string) {
		t.Helper()
		err := verifyBackupArchive(bytes.NewReader(buildBackupForTest(t, mutated)))
		if err == nil {
			t.Fatalf("%s: verify accepted mutated archive", name)
		}
		for _, sub := range want {
			if !strings.Contains(err.Error(), sub) {
				t.Errorf("%s: verify error %q missing %q", name, err, sub)
			}
		}
	}
	missing := cloneBackupFilesForTest(files)
	delete(missing, "backfills/"+active.ID+".json")
	expectReject("missing-backfill", missing, "missing entry", "backfills/"+active.ID+".json")

	corrupt := cloneBackupFilesForTest(files)
	corruptPath := "backfills/" + completed.ID + ".json"
	corrupt[corruptPath][0] ^= 0x01
	expectReject("corrupt-backfill", corrupt, "corrupt entry", corruptPath)

	extra := cloneBackupFilesForTest(files)
	extra["backfills/bf-extra.json"] = []byte(`{"id":"bf-extra"}`)
	expectReject("unexpected-backfill", extra, "unexpected entry", "backfills/bf-extra.json")

	noInventory := cloneBackupFilesForTest(files)
	if err := json.Unmarshal(noInventory[backupManifestName], &manifest); err != nil {
		t.Fatalf("decode manifest for state mutation: %v", err)
	}
	roots := make([]string, 0, len(manifest.State))
	for _, root := range manifest.State {
		if root != "backfills" {
			roots = append(roots, root)
		}
	}
	manifest.State = roots
	b, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode mutated manifest: %v", err)
	}
	noInventory[backupManifestName] = b
	expectReject("missing-state-root", noInventory, "missing state root", `"backfills"`)
}

// TestBackupRestoreBackfillResumeNoDuplicateWork verifies that a running
// backfill restored from a backup resumes its pending item without
// re-dispatching the permanently completed item or duplicating its job.
func TestBackupRestoreBackfillResumeNoDuplicateWork(t *testing.T) {
	state := t.TempDir()
	st := store.New(state)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})

	d := &daemon{
		state: state, name: "backup-bf-resume", store: st,
		runner: &bfGateRunner{}, running: map[string]*runningJob{},
	}
	ibSavePipeline(t, d, client.Pipeline{
		Name:         "proc",
		Transform:    &client.Transform{Image: "alpine"},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	maSaveTerminalJob(t, d, &jobRec{
		ID: "bf-job-done", Pipeline: "proc", State: stateSuccess, OutputCommit: "done-output",
	})
	rec := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-restore-resume",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{
			{
				Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemSuccess, JobID: "bf-job-done", OutputCommit: "done-output",
				Provenance: []string{c1.ID, "done-output"},
			},
			{
				Pipeline: "proc", Revision: c2.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemPending, Provenance: []string{c2.ID},
			},
		},
		Warnings: []string{},
	}
	if err := d.saveBackfill(&rec); err != nil {
		t.Fatalf("save running backfill: %v", err)
	}

	backupRec := httptest.NewRecorder()
	if err := d.backupH(backupRec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := backupRec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	restoreDir := t.TempDir()
	extractBackupForTest(t, restoreDir, archive)

	d2 := &daemon{
		state: restoreDir, name: "backup-bf-restored", store: store.New(restoreDir),
		runner: &processRunner{}, running: map[string]*runningJob{},
	}
	if jobs := bfJobsForPipeline(d2, "proc"); len(jobs) != 1 {
		t.Fatalf("restored job count before resume = %d, want 1: %v", len(jobs), jobs)
	}
	d2.resumeBackfills()

	c := bfServer(t, d2)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 2 || final.Progress.Total != 2 {
		t.Fatalf("resumed backfill = %+v, want succeeded with 2 successes", final)
	}
	if final.Items[0].JobID != "bf-job-done" || final.Items[0].OutputCommit != "done-output" {
		t.Fatalf("resume rewrote completed item: %+v", final.Items[0])
	}
	if final.Items[1].State != client.BackfillItemSuccess || final.Items[1].JobID == "" || final.Items[1].JobID == "bf-job-done" {
		t.Fatalf("resumed pending item = %+v", final.Items[1])
	}
	if jobs := bfJobsForPipeline(d2, "proc"); len(jobs) != 2 {
		t.Fatalf("jobs after restored resume = %d, want 2 (no duplicate): %v", len(jobs), jobs)
	}
	d2.resumeBackfills()
	if jobs := bfJobsForPipeline(d2, "proc"); len(jobs) != 2 {
		t.Fatalf("re-resume after restore created duplicate work: %v", jobs)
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
	job := waitPublicationJob(t, restored, "backup-down")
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
