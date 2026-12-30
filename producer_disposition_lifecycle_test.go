package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/consistency"
	"sandman/internal/disposition"
)

func dispositionLifecycleRecord(t *testing.T, repo, commitID, jobID string, inputCommits []string, completeness, pub, lifecycle, code string, blocking []string) *disposition.Record {
	t.Helper()
	if blocking == nil {
		blocking = []string{}
	}
	sort.Strings(blocking)
	if inputCommits == nil {
		inputCommits = []string{}
	}
	sort.Strings(inputCommits)
	state, outcome := disposition.StateSuccess, "success"
	if completeness != disposition.CompletenessComplete {
		state, outcome = disposition.StateFailure, "failure"
	}
	rec := &disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          repo,
		OutputCommit:  commitID,
		OutputBranch:  defaultBranch,
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind:     disposition.ProducerJob,
			JobID:    jobID,
			Pipeline: repo,
		},
		Execution: disposition.Execution{
			State:   state,
			Outcome: outcome,
			Datums:  disposition.Datums{},
		},
		Completeness:    completeness,
		Reason:          disposition.Reason{Code: code, Message: "fixture disposition"},
		BlockingReasons: blocking,
		Publication: disposition.Publication{
			Outcome:               pub,
			OutputCommitLifecycle: lifecycle,
		},
		Quality: disposition.Quality{
			EvidenceState: disposition.QualityPassed,
			FailedChecks:  []string{},
		},
		Inputs: disposition.Inputs{
			Bindings:     []disposition.Binding{},
			InputCommits: inputCommits,
		},
		Digests: disposition.Digests{Scheme: disposition.DigestScheme},
		Timestamps: disposition.Timestamps{
			FinishedAt: "2026-01-01T00:00:00Z",
			RecordedAt: "2026-01-01T00:00:00Z",
		},
		Source: disposition.SourceSettlement,
	}
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		t.Fatalf("seal disposition: %v", err)
	}
	if err := disposition.Validate(rec); err != nil {
		t.Fatalf("validate disposition: %v", err)
	}
	return rec
}

func dispositionTestCommit(t *testing.T, d *daemon, repo, branch string, files map[string]string, managedJobID string) client.Commit {
	t.Helper()
	var cm client.Commit
	var err error
	if managedJobID != "" {
		cm, err = d.store.StartManagedCommit(repo, branch, "", managedJobID, repo)
	} else {
		cm, err = d.store.StartCommit(repo, branch, "")
	}
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := d.store.OverwriteFile(cm.ID, p, []byte(files[p])); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	fin, err := d.store.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish commit %s: %v", cm.ID, err)
	}
	return fin
}

func writeRawJobRecord(t *testing.T, d *daemon, rec *jobRec) {
	t.Helper()
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	d.jobIndex().Clear()
}

func loadProducerDispositionForTest(t *testing.T, d *daemon, repo, commitID, jobID string) (*disposition.Record, []byte) {
	t.Helper()
	rec, raw, err := d.loadJobProducerDisposition(repo, commitID, jobID)
	if err != nil {
		t.Fatalf("load disposition %s/%s/%s: %v", repo, commitID, jobID, err)
	}
	return rec, raw
}

func TestDispositionLifecycleDeleteJobGuardPreservesAndMaterializesAuthority(t *testing.T) {
	t.Run("existing sealed disposition survives job deletion byte-identically", func(t *testing.T) {
		d := newHealthTestDaemon(t)
		cm := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"result.txt": "kept"}, "node-0123456789ab")
		beforeCommit, err := d.store.LoadCommitByID(cm.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec := dispositionLifecycleRecord(t, "out", cm.ID, "node-0123456789ab", nil,
			disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
			"producer_complete", []string{})
		sealed, err := d.saveProducerDisposition(rec)
		if err != nil {
			t.Fatalf("save disposition: %v", err)
		}
		job := &jobRec{
			ID: "node-0123456789ab", Pipeline: "out", State: stateSuccess,
			OutputCommit: cm.ID, Started: now(), ExecutionStarted: now(), Finished: now(),
			DispositionID: rec.ID, DispositionHash: rec.RecordHash,
		}
		writeRawJobRecord(t, d, job)
		if err := d.deleteJob(job.ID); err != nil {
			t.Fatalf("deleteJob: %v", err)
		}
		if _, err := os.Stat(d.jobDir(job.ID)); !os.IsNotExist(err) {
			t.Fatalf("job dir survived deletion: %v", err)
		}
		_, after := loadProducerDispositionForTest(t, d, "out", cm.ID, job.ID)
		if !bytes.Equal(sealed, after) {
			t.Fatal("deleteJob rewrote or truncated the sealed disposition")
		}
		afterCommit, err := d.store.LoadCommitByID(cm.ID)
		if err != nil {
			t.Fatalf("output commit removed by job deletion: %v", err)
		}
		if afterCommit.ID != beforeCommit.ID || afterCommit.ManagedJobID != beforeCommit.ManagedJobID || !afterCommit.Finished {
			t.Fatalf("output commit changed by job deletion: before=%+v after=%+v", beforeCommit, afterCommit)
		}
		body, err := d.store.GetFile(cm.ID, "result.txt")
		if err != nil || string(body) != "kept" {
			t.Fatalf("output contents changed by job deletion: %q, %v", body, err)
		}
		// Restart preserves the same bytes and no startup path invents a
		// replacement record.
		restarted := &daemon{state: d.state, name: "restart", store: d.store, running: map[string]*runningJob{}}
		restarted.reconcileManagedOutputCommits()
		_, afterRestart := loadProducerDispositionForTest(t, restarted, "out", cm.ID, job.ID)
		if !bytes.Equal(sealed, afterRestart) {
			t.Fatal("restart rewrote the sealed disposition")
		}
	})

	t.Run("missing disposition is materialized before job deletion", func(t *testing.T) {
		d := newHealthTestDaemon(t)
		cm := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"result.txt": "kept"}, "node-0123456789ac")
		job := &jobRec{
			ID: "node-0123456789ac", Pipeline: "out", State: stateSuccess,
			OutputCommit: cm.ID, Started: now(), ExecutionStarted: now(), Finished: now(),
		}
		writeRawJobRecord(t, d, job)
		if _, _, err := d.loadJobProducerDisposition("out", cm.ID, job.ID); err == nil {
			t.Fatal("fixture unexpectedly had a disposition before deletion")
		}
		if err := d.deleteJob(job.ID); err != nil {
			t.Fatalf("deleteJob: %v", err)
		}
		rec, raw := loadProducerDispositionForTest(t, d, "out", cm.ID, job.ID)
		if _, err := disposition.Decode(raw); err != nil {
			t.Fatalf("materialized disposition does not decode: %v", err)
		}
		if rec.OutputCommit != cm.ID || rec.Producer.JobID != job.ID || rec.Ownership != disposition.OwnershipManaged {
			t.Fatalf("materialized disposition identity = %+v", rec)
		}
		body, err := d.store.GetFile(cm.ID, "result.txt")
		if err != nil || string(body) != "kept" {
			t.Fatalf("output contents changed by guarded deletion: %q, %v", body, err)
		}
	})
}

func TestDispositionLifecycleRetentionAndGCPreserveDispositionAuthority(t *testing.T) {
	d := newHealthTestDaemon(t)
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	oldStr := old.Format(time.RFC3339Nano)

	input := dispositionTestCommit(t, d, "src", defaultBranch, map[string]string{"in.txt": "input"}, "")
	output := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"result.txt": "output"}, "node-0123456789ad")
	rec := dispositionLifecycleRecord(t, "out", output.ID, "node-0123456789ad", []string{input.ID},
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", []string{})
	sealed, err := d.saveProducerDisposition(rec)
	if err != nil {
		t.Fatalf("save disposition: %v", err)
	}
	job := &jobRec{
		ID: "node-0123456789ad", Pipeline: "out", State: stateSuccess,
		InputCommits: []string{input.ID}, OutputCommit: output.ID,
		Started: oldStr, ExecutionStarted: oldStr, Finished: oldStr,
	}
	writeRawJobRecord(t, d, job)
	for _, sub := range []string{"in", "out", "view", "datum", "tmp"} {
		p := filepath.Join(d.jobDir(job.ID), sub, "f")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("scratch-"+sub), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	logPath := d.logPath(job.ID)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte(`{"line":"old"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(logPath, old, old); err != nil {
		t.Fatal(err)
	}
	d.jobRetention = 24 * time.Hour
	d.jobViewRetention = 12 * time.Hour
	d.configureLogs(func(c *logConfig) { c.Retention = 24 * time.Hour })
	t.Setenv("SANDMAN_DELIVERY_RETENTION", "24h")

	// Retention pruning must reject non-scratch paths outright.
	if _, _, err := d.pruneJobDirsPage(24*time.Hour, false, []string{"dispositions"}, 0, ""); err == nil {
		t.Fatal("scratch retention accepted the authoritative dispositions root")
	}
	if _, _, err := d.pruneJobDirsPage(24*time.Hour, false, []string{"../dispositions"}, 0, ""); err == nil {
		t.Fatal("scratch retention accepted a traversal path")
	}

	// Retention plan/apply removes old scratch, logs, and an unreferenced
	// orphan blob, but keeps the disposition, job record, and protected blobs.
	orphanSHA, err := d.store.WriteBlob([]byte("orphan-disposition-test"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("applyRetention: %v", err)
	}
	if !res.Applied {
		t.Fatalf("retention apply did not commit cleanly: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(d.jobDir(job.ID), "out")); !os.IsNotExist(err) {
		t.Fatalf("old scratch survived retention: %v", err)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("old log survived retention: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.jobDir(job.ID), "job.json")); err != nil {
		t.Fatalf("job record pruned by retention: %v", err)
	}
	if _, err := os.Stat(d.store.ObjectPath(orphanSHA)); !os.IsNotExist(err) {
		t.Fatalf("unreferenced orphan blob survived GC: %v", err)
	}
	_, after := loadProducerDispositionForTest(t, d, "out", output.ID, job.ID)
	if !bytes.Equal(sealed, after) {
		t.Fatal("retention/GC rewrote or removed the disposition")
	}
	for _, p := range []string{d.store.ObjectPath(datasetTestSHA("input")), d.store.ObjectPath(datasetTestSHA("output"))} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("disposition-referenced blob removed by retention/GC: %s: %v", p, err)
		}
	}
	plan, err := d.gcPlan(now)
	if err != nil {
		t.Fatalf("gcPlan: %v", err)
	}
	if plan.Reachability.ProducerDispositions.Roots == 0 {
		t.Fatalf("GC plan did not report disposition reachability: %+v", plan.Reachability)
	}
}

func TestDispositionLifecycleUnreadableDispositionDefersBlobGCAndReports(t *testing.T) {
	d := newHealthTestDaemon(t)
	now := time.Now().UTC()
	output := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"result.txt": "output"}, "node-0123456789ae")
	rec := dispositionLifecycleRecord(t, "out", output.ID, "node-0123456789ae", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", []string{})
	if _, err := d.saveProducerDisposition(rec); err != nil {
		t.Fatalf("save disposition: %v", err)
	}
	corruptDir := filepath.Join(d.dispositionsRoot(), "ffffffffffffffff")
	if err := os.MkdirAll(corruptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(corruptDir, "job-bad.json")
	if err := os.WriteFile(corruptPath, []byte(`{"schemaVersion":1,"broken":`), 0o644); err != nil {
		t.Fatal(err)
	}
	orphanSHA, err := d.store.WriteBlob([]byte("orphan-must-survive"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := d.gcPlan(now)
	if err != nil {
		t.Fatalf("gcPlan: %v", err)
	}
	if plan.ReclaimableKnown || len(plan.BlobCandidates) != 0 {
		t.Fatalf("gcPlan with unreadable disposition = known %t candidates %+v", plan.ReclaimableKnown, plan.BlobCandidates)
	}
	if !strings.Contains(strings.Join(plan.Notes, " "), "disposition record(s) unreadable") {
		t.Fatalf("gcPlan notes missing disposition gap: %+v", plan.Notes)
	}
	rplan, err := d.retentionPlan(now)
	if err != nil {
		t.Fatalf("retentionPlan: %v", err)
	}
	for _, c := range rplan.Categories {
		if c.Name == "unreferenced_blobs" && (c.Remove != 0 || !strings.Contains(c.Detail, "deferred")) {
			t.Fatalf("retention blob category with unreadable disposition = %+v", c)
		}
	}
	if err := d.collectGarbageSafe(); err == nil || !strings.Contains(err.Error(), "disposition record(s) unreadable") {
		t.Fatalf("collectGarbageSafe with unreadable disposition error = %v", err)
	}
	if _, err := os.Stat(d.store.ObjectPath(orphanSHA)); err != nil {
		t.Fatalf("GC deleted a blob while disposition evidence was unreadable: %v", err)
	}
	res, err := d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("applyRetention: %v", err)
	}
	if res.Applied || !strings.Contains(strings.Join(res.Errors, " "), "refusing blob GC") {
		t.Fatalf("retention apply with unreadable disposition = %+v", res)
	}
	if _, err := os.Stat(d.store.ObjectPath(orphanSHA)); err != nil {
		t.Fatal("retention apply deleted a blob while disposition evidence was unreadable")
	}
	// The corrupt record remains for operator diagnosis and was not rewritten.
	if raw, err := os.ReadFile(corruptPath); err != nil || !bytes.Contains(raw, []byte("broken")) {
		t.Fatalf("corrupt disposition was removed or rewritten: %q, %v", raw, err)
	}
}

func TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed(t *testing.T) {
	d := newHealthTestDaemon(t)
	cm := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"result.txt": "backup-body"}, "node-0123456789af")
	rec := dispositionLifecycleRecord(t, "out", cm.ID, "node-0123456789af", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", []string{})
	sealed, err := d.saveProducerDisposition(rec)
	if err != nil {
		t.Fatalf("save disposition: %v", err)
	}

	var buf bytes.Buffer
	if err := d.writeBackupArchive(&buf); err != nil {
		t.Fatalf("writeBackupArchive: %v", err)
	}
	if err := verifyBackupArchive(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("backup verify rejected valid disposition archive: %v", err)
	}
	verifyF, err := os.CreateTemp(t.TempDir(), "backup-*.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyF.Write(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := verifyF.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := os.Open(verifyF.Name())
	if err != nil {
		t.Fatal(err)
	}
	verified, err := backup.Verify(opened)
	_ = opened.Close()
	if err != nil {
		t.Fatalf("backup.Verify: %v", err)
	}
	if verified.Semantic == nil || verified.Semantic.Dispositions != 1 {
		t.Fatalf("backup semantic dispositions = %+v", verified.Semantic)
	}

	// Restore into an isolated target: the sealed bytes and deep authority
	// invariants survive unchanged.
	target := filepath.Join(t.TempDir(), "restore")
	drillRes, err := backup.RunDrill(backup.DrillOptions{ArchivePath: verifyF.Name(), TargetDir: target, Deep: true})
	if err != nil {
		t.Fatalf("restore drill with disposition: %v (result=%+v)", err, drillRes)
	}
	restored, err := os.ReadFile(filepath.Join(target, "dispositions", cm.ID, rec.FileName()))
	if err != nil {
		t.Fatalf("restored disposition missing: %v", err)
	}
	if !bytes.Equal(sealed, restored) {
		t.Fatal("restored disposition bytes differ from the sealed original")
	}
	rep, err := consistency.Run(consistency.Options{StateDir: target})
	if err != nil || rep.Status != "passed" || !rep.Complete {
		t.Fatalf("deep check on restored disposition state = %+v err=%v", rep, err)
	}

	// A managed output commit restored without its disposition stays
	// fail-closed: deep check reports missing_producer_disposition and never
	// fabricates a complete record.
	if err := os.RemoveAll(dispositionCommitDir(d, cm.ID)); err != nil {
		t.Fatalf("remove disposition dir: %v", err)
	}
	var missingBuf bytes.Buffer
	if err := d.writeBackupArchive(&missingBuf); err != nil {
		t.Fatalf("write missing-disposition backup: %v", err)
	}
	missingArchive := filepath.Join(t.TempDir(), "missing.tar.gz")
	if err := os.WriteFile(missingArchive, missingBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	missingTarget := filepath.Join(t.TempDir(), "restore-missing")
	if _, err := backup.RunDrill(backup.DrillOptions{ArchivePath: missingArchive, TargetDir: missingTarget}); err != nil {
		t.Fatalf("pre-disposition archive should restore fail-closed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(missingTarget, "dispositions", cm.ID, rec.FileName())); !os.IsNotExist(err) {
		t.Fatalf("restore fabricated a disposition: %v", err)
	}
	repMissing, err := consistency.Run(consistency.Options{StateDir: missingTarget})
	if err != nil {
		t.Fatalf("deep check missing disposition: %v", err)
	}
	if repMissing.Status != "failed" {
		t.Fatalf("missing disposition restored as clean: %+v", repMissing.Checks)
	}
	found := false
	for _, f := range repMissing.Findings {
		if f.Code == "missing_producer_disposition" && f.Severity == consistency.SeverityViolation {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing disposition finding not reported: %+v", repMissing.Findings)
	}
}

func TestDispositionLifecycleResetWipesDispositionsAndCorruptAborts(t *testing.T) {
	d := newHealthTestDaemon(t)
	cm := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"result.txt": "reset-body"}, "")
	rec := dispositionLifecycleRecord(t, "out", cm.ID, "node-0123456789ag", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", []string{})
	if _, err := d.saveProducerDisposition(rec); err != nil {
		t.Fatalf("save disposition: %v", err)
	}
	corruptDir := filepath.Join(d.dispositionsRoot(), "cccccccccccccccc")
	if err := os.MkdirAll(corruptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(corruptDir, "job-bad.json")
	if err := os.WriteFile(corruptPath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.reset(); err == nil {
		t.Fatal("reset succeeded with corrupt disposition metadata")
	}
	if _, err := os.Stat(d.dispositionsRoot()); err != nil {
		t.Fatalf("aborted reset wiped dispositions root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.dispositionsRoot(), cm.ID, rec.FileName())); err != nil {
		t.Fatalf("aborted reset removed authoritative disposition: %v", err)
	}
	if err := os.Remove(corruptPath); err != nil {
		t.Fatal(err)
	}
	if err := d.reset(); err != nil {
		t.Fatalf("reset after removing corrupt disposition: %v", err)
	}
	if _, err := os.Stat(d.dispositionsRoot()); !os.IsNotExist(err) {
		t.Fatalf("reset did not wipe dispositions root: %v", err)
	}
}

func TestDispositionLifecyclePathAndSymlinkDenied(t *testing.T) {
	d := newHealthTestDaemon(t)
	const commitID = "0123456789abcdef"
	if p := d.dispositionPath("out", commitID, disposition.ProducerJob, "job-1", "job-job-1.json"); p == "" {
		t.Fatal("valid disposition path was refused")
	}
	cases := []struct {
		name   string
		repo   string
		commit string
		kind   string
		pid    string
		file   string
	}{
		{"traversal commit", "out", "../escape", disposition.ProducerJob, "job-1", "job-job-1.json"},
		{"traversal job", "out", commitID, disposition.ProducerJob, "../job-1", "job-job-1.json"},
		{"wrong filename", "out", commitID, disposition.ProducerJob, "job-1", "manual.json"},
		{"unknown kind", "out", commitID, "connector", "job-1", "job-job-1.json"},
		{"absolute repo", "/tmp", commitID, disposition.ProducerJob, "job-1", "job-job-1.json"},
	}
	for _, tc := range cases {
		if p := d.dispositionPath(tc.repo, tc.commit, tc.kind, tc.pid, tc.file); p != "" {
			t.Errorf("%s: dispositionPath = %q, want refusal", tc.name, p)
		}
	}

	// A symlink at the commit directory must not let the writer escape the
	// owner root.
	outside := t.TempDir()
	root := d.dispositionsRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	linkCommit := "aaaaaaaaaaaaaaaa"
	if err := os.Symlink(outside, filepath.Join(root, linkCommit)); err != nil {
		t.Fatal(err)
	}
	rec := dispositionLifecycleRecord(t, "out", linkCommit, "job-symlink", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", []string{})
	if _, err := d.saveProducerDisposition(rec); err == nil {
		t.Fatal("writer followed a symlinked commit directory")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("writer escaped disposition root: entries=%v err=%v", entries, err)
	}
}
