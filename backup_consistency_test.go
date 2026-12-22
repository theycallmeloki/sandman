package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/backup"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

func backupBodyForTest(t *testing.T, d *daemon) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	return rec.Body.Bytes()
}

// TestBackupSemanticConsistencyDanglingJobOutputFixture is the permanent
// semantic-consistency regression fixture: a finished job record names an output commit that is absent from
// the archive (the exact skew produced when repos are captured before a job
// finishes and the job record is captured afterwards). The archive manifest
// and checksums are valid, so only semantic verification can catch it.
func TestBackupSemanticConsistencyDanglingJobOutputFixture(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, store: store.New(state)}
	jobDir := filepath.Join(state, stateinventory.RootJobs, "j1")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	job := `{"id":"j1","pipeline":"r","state":"success","outputCommit":"ffffffffffffffff"}`
	if err := os.WriteFile(filepath.Join(jobDir, "job.json"), []byte(job), 0o644); err != nil {
		t.Fatal(err)
	}

	body := backupBodyForTest(t, d)
	err := verifyBackupArchive(bytes.NewReader(body))
	if err == nil {
		t.Fatal("verify passed for a dangling job output commit")
	}
	if !strings.Contains(err.Error(), "missing_output_commit") || !strings.Contains(err.Error(), "jobs/j1/job.json") {
		t.Fatalf("verify error = %v, want missing_output_commit for jobs/j1/job.json", err)
	}
}

// TestBackupSemanticConsistencyConcurrentJobFinishIsConsistent exercises the metadata barrier:
// the job's output commit is open when metadata is captured; the job finishes
// the output commit and rewrites its job record between the metadata capture
// and the store (repos/tags) capture. The archive must not contain a job
// record whose output commit is absent from the repo capture.
func TestBackupSemanticConsistencyConcurrentJobFinishIsConsistent(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, store: store.New(state)}
	if err := d.store.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	in, err := d.store.StartCommit("r", "master", "input")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutFile(in.ID, "in.txt", []byte("in")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishCommit(in.ID, "", false); err != nil {
		t.Fatal(err)
	}
	out, err := d.store.StartCommit("r", "master", "job output")
	if err != nil {
		t.Fatal(err)
	}
	jobDir := filepath.Join(state, stateinventory.RootJobs, "j1")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJob := func(record string) error {
		tmp := filepath.Join(jobDir, "job.json.tmp")
		if err := os.WriteFile(tmp, []byte(record), 0o644); err != nil {
			return err
		}
		return os.Rename(tmp, filepath.Join(jobDir, "job.json"))
	}
	running := `{"id":"j1","pipeline":"r","state":"running","inputCommits":["` + in.ID + `"],"outputCommit":"` + out.ID + `"}`
	if err := writeJob(running); err != nil {
		t.Fatal(err)
	}

	finished := false
	d.setBackupCaptureHooks(backupCaptureHooks{beforeStore: func() {
		// Job finishes after the metadata roots were captured but before the
		// store-locked repos/tags tree is captured.
		if err := d.store.PutFile(out.ID, "out.txt", []byte("out")); err != nil {
			t.Errorf("put output: %v", err)
			return
		}
		if _, err := d.store.FinishCommit(out.ID, "", false); err != nil {
			t.Errorf("finish output: %v", err)
			return
		}
		success := `{"id":"j1","pipeline":"r","state":"success","inputCommits":["` + in.ID + `"],"outputCommit":"` + out.ID + `"}`
		if err := writeJob(success); err != nil {
			t.Errorf("write success job: %v", err)
			return
		}
		finished = true
	}})
	t.Cleanup(func() { d.setBackupCaptureHooks(backupCaptureHooks{}) })

	body := backupBodyForTest(t, d)
	if !finished {
		t.Fatal("capture barrier hook was not invoked")
	}
	if err := verifyBackupArchive(bytes.NewReader(body)); err != nil {
		t.Fatalf("verify archive after concurrent job finish: %v", err)
	}
	archivePath := filepath.Join(t.TempDir(), "concurrent-backup.tar.gz")
	if err := os.WriteFile(archivePath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	drill, err := backup.RunDrill(backup.DrillOptions{ArchivePath: archivePath})
	if err != nil {
		t.Fatalf("restore drill after concurrent capture: %v", err)
	}
	if drill.Status != "success" || !drill.SemanticChecked {
		t.Fatalf("drill result = %+v", drill)
	}
	files := backupFilesForTest(t, body)
	if _, ok := files["repos/r/commits/"+out.ID+".json"]; !ok {
		t.Fatalf("repo capture is missing the job output commit %s", out.ID)
	}
	var job map[string]any
	if err := json.Unmarshal(files["jobs/j1/job.json"], &job); err != nil {
		t.Fatalf("decode archived job: %v", err)
	}
	if got := job["outputCommit"]; got != out.ID {
		t.Fatalf("archived job outputCommit = %v, want %s", got, out.ID)
	}
	// The manifest records the reference-before-target snapshot model.
	var manifest backupManifest
	if err := json.Unmarshal(files[backupManifestName], &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.Snapshot == nil || manifest.Snapshot.Model != backup.SnapshotModel {
		t.Fatalf("manifest snapshot = %+v", manifest.Snapshot)
	}
	jobsAt, reposAt := -1, -1
	for i, root := range manifest.Snapshot.Order {
		switch root {
		case stateinventory.RootJobs:
			jobsAt = i
		case stateinventory.RootRepos:
			reposAt = i
		}
	}
	if jobsAt < 0 || reposAt < 0 || jobsAt > reposAt {
		t.Fatalf("snapshot order = %v, want jobs before repos", manifest.Snapshot.Order)
	}
}

// TestBackupSemanticConsistencyScheduleVerifiesSemanticInconsistency proves the scheduled
// backup verification path runs semantic checks and fails closed with
// structured failure reporting.
func TestBackupSemanticConsistencyScheduleVerifiesSemanticInconsistency(t *testing.T) {
	d, state, h := newBackupScheduleTestDaemon(t)
	jobDir := filepath.Join(state, stateinventory.RootJobs, "bad")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "job.json"),
		[]byte(`{"id":"bad","pipeline":"r","state":"success","outputCommit":"ffffffffffffffff"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := scheduleCfg(false, "1h", "24h", 3, 64<<20, true)
	if code, _, body := putSchedule(t, h, cfg); code != 200 {
		t.Fatalf("PUT schedule: %d %s", code, body)
	}
	code, run, body := runScheduleNow(t, h)
	if code != 200 || run.Status != backupRunStatusFailed || run.Verification != backupVerifyFailed ||
		run.FailureCode != backupFailVerification {
		t.Fatalf("run-now = %d %+v %s", code, run, body)
	}
	if run.Artifact != "" {
		t.Fatalf("failed semantic verification published artifact %q", run.Artifact)
	}
	_ = d
}
