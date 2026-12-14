package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
)

func writeRetentionJob(t *testing.T, d *daemon, id, state, finished string, oldMtime bool) string {
	t.Helper()
	dir := d.jobDir(id)
	for _, sub := range []string{"in", "out", "view", "datum", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, "x"), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(&jobRec{ID: id, Pipeline: "p", State: state, Finished: finished})
	if err != nil {
		t.Fatal(err)
	}
	jobPath := filepath.Join(dir, "job.json")
	if err := os.WriteFile(jobPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if oldMtime {
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(jobPath, old, old); err != nil {
			t.Fatal(err)
		}
	}
	return jobPath
}

func TestPruneJobScratchSelection(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{state: dir, running: map[string]*runningJob{}}

	oldFinished := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	recentFinished := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)

	oldJob := writeRetentionJob(t, d, "old", stateSuccess, oldFinished, false)
	recentJob := writeRetentionJob(t, d, "recent", stateSuccess, recentFinished, false)
	runningRec := writeRetentionJob(t, d, "running", stateRunning, oldFinished, false)
	queuedJob := writeRetentionJob(t, d, "queued", stateQueued, oldFinished, false)
	legacyJob := writeRetentionJob(t, d, "legacy", stateSuccess, "", true)
	liveJob := writeRetentionJob(t, d, "live", stateSuccess, oldFinished, false)
	d.running["live"] = &runningJob{}

	logPath := filepath.Join(dir, "logs", "old.jsonl")
	if err := os.WriteFile(logPath, []byte("line\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	n, err := d.pruneJobScratch(24*time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("dry-run pruned = %d, want 2", n)
	}
	for _, p := range []string{filepath.Join(d.jobDir("old"), "in"), filepath.Join(d.jobDir("legacy"), "in")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("dry run removed %s: %v", p, err)
		}
	}

	n, err = d.pruneJobScratch(24*time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("pruned = %d, want 2", n)
	}
	for _, id := range []string{"old", "legacy"} {
		for _, sub := range []string{"in", "out", "view", "datum", "tmp"} {
			if _, err := os.Stat(filepath.Join(d.jobDir(id), sub)); !os.IsNotExist(err) {
				t.Fatalf("%s/%s still exists (err=%v)", id, sub, err)
			}
		}
		if _, err := os.Stat(filepath.Join(d.jobDir(id), "job.json")); err != nil {
			t.Fatalf("%s job.json removed: %v", id, err)
		}
	}
	for _, p := range []string{
		filepath.Join(d.jobDir("recent"), "in"),
		filepath.Join(d.jobDir("running"), "in"),
		filepath.Join(d.jobDir("queued"), "in"),
		filepath.Join(d.jobDir("live"), "in"),
		filepath.Join(d.jobDir("recent"), "view"),
		filepath.Join(d.jobDir("running"), "datum"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s should survive: %v", p, err)
		}
	}
	for _, p := range []string{oldJob, recentJob, runningRec, queuedJob, legacyJob, liveJob} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("job record %s removed: %v", p, err)
		}
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("job log removed: %v", err)
	}
	n, err = d.pruneJobScratch(24*time.Hour, false)
	if err != nil || n != 0 {
		t.Fatalf("second prune = (%d, %v), want (0, nil)", n, err)
	}
	if _, err := d.pruneJobScratch(0, false); err == nil {
		t.Fatal("zero retention should be rejected")
	}
}

func TestPruneJobViewsSelection(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{state: dir, running: map[string]*runningJob{}}

	oldFinished := time.Now().Add(-12 * time.Hour).UTC().Format(time.RFC3339Nano)
	recentFinished := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	oldJob := writeRetentionJob(t, d, "old", stateSuccess, oldFinished, false)
	recentJob := writeRetentionJob(t, d, "recent", stateSuccess, recentFinished, false)
	runningJob := writeRetentionJob(t, d, "running", stateRunning, oldFinished, false)

	logPath := filepath.Join(dir, "logs", "old.jsonl")
	if err := os.WriteFile(logPath, []byte("line\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	n, err := d.pruneJobViews(6*time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("dry-run views = %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(d.jobDir("old"), "view")); err != nil {
		t.Fatalf("dry run removed old view: %v", err)
	}

	n, err = d.pruneJobViews(6*time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pruned views = %d, want 1", n)
	}
	for _, sub := range []string{"view", "datum", "tmp"} {
		if _, err := os.Stat(filepath.Join(d.jobDir("old"), sub)); !os.IsNotExist(err) {
			t.Fatalf("old/%s survived view prune (err=%v)", sub, err)
		}
		if _, err := os.Stat(filepath.Join(d.jobDir("recent"), sub)); err != nil {
			t.Fatalf("recent/%s should survive: %v", sub, err)
		}
		if _, err := os.Stat(filepath.Join(d.jobDir("running"), sub)); err != nil {
			t.Fatalf("running/%s should survive: %v", sub, err)
		}
	}
	for _, p := range []string{oldJob, recentJob, runningJob, logPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s should survive view prune: %v", p, err)
		}
	}
	n, err = d.pruneJobViews(6*time.Hour, false)
	if err != nil || n != 0 {
		t.Fatalf("second view prune = (%d, %v), want (0, nil)", n, err)
	}
	if _, err := d.pruneJobViews(0, false); err == nil {
		t.Fatal("zero view retention should be rejected")
	}
}

func TestPruneJobsAPI(t *testing.T) {
	d, addr, cleanup := setupTestDaemon(t)
	defer cleanup()

	oldFinished := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	writeRetentionJob(t, d, "old", stateSuccess, oldFinished, false)
	inDir := filepath.Join(d.jobDir("old"), "in")

	c := client.New(addr)
	res, err := c.PruneJobs(24*time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Jobs != 1 || !res.DryRun {
		t.Fatalf("dry-run = %+v, want one job", res)
	}
	if _, err := os.Stat(inDir); err != nil {
		t.Fatalf("dry run removed scratch: %v", err)
	}

	res, err = c.PruneJobs(24*time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Jobs != 1 || res.DryRun {
		t.Fatalf("prune = %+v, want one job", res)
	}
	if _, err := os.Stat(inDir); !os.IsNotExist(err) {
		t.Fatalf("scratch survived real prune (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(d.jobDir("old"), "job.json")); err != nil {
		t.Fatalf("job.json removed: %v", err)
	}

	if _, err := c.PruneJobs(0, false); err == nil {
		t.Fatal("prune with no retention configured should fail")
	}
}
