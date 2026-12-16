package retention

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
)

func TestScratchSafetyDryRunAndApply(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-time.Hour).Format(time.RFC3339Nano)
	stateDir := t.TempDir()

	jobs := newFakeJobs(
		client.Job{ID: "old-success", Pipeline: "p", State: "success", Finished: old},
		client.Job{ID: "old-legacy", Pipeline: "p", State: "success"},
		client.Job{ID: "recent-success", Pipeline: "p", State: "success", Finished: recent},
		client.Job{ID: "old-running", Pipeline: "p", State: "running", Finished: old},
		client.Job{ID: "old-queued", Pipeline: "p", State: "queued", Finished: old},
		client.Job{ID: "old-standby", Pipeline: "p", State: "standby", Finished: old},
		client.Job{ID: "old-paused", Pipeline: "p", State: "paused", Finished: old},
		client.Job{ID: "old-live", Pipeline: "p", State: "success", Finished: old},
		client.Job{ID: "old-missing-dirs", Pipeline: "p", State: "success", Finished: old},
	)
	jobs.live["old-live"] = true
	for _, j := range jobs.jobs {
		mod := time.Time{}
		if j.ID == "old-legacy" {
			mod = now.Add(-72 * time.Hour)
		}
		if j.ID == "old-missing-dirs" {
			writeTestFile(t, filepath.Join(stateDir, "jobs", j.ID, "job.json"), []byte(`{}`), time.Time{})
			continue
		}
		writeJobFixture(t, stateDir, j, mod)
	}
	legacyJobPath := filepath.Join(stateDir, "jobs", "old-legacy", "job.json")
	if err := os.Chtimes(legacyJobPath, now.Add(-72*time.Hour), now.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}

	cat, err := PlanJobScratch(stateDir, jobs, now, 24*time.Hour, 6*time.Hour)
	if err != nil {
		t.Fatalf("PlanJobScratch: %v", err)
	}
	if cat.Name != "terminal_jobs_scratch" || cat.Remove != 2 || cat.Protected != 5 || cat.Retained != 2 {
		t.Fatalf("scratch plan = %+v, want remove 2 protected 5 retained 2", cat)
	}
	if cat.RemoveBytes <= 0 {
		t.Fatalf("scratch plan bytes = %d, want > 0", cat.RemoveBytes)
	}

	n, next, err := PruneJobDirs(stateDir, jobs, now, 24*time.Hour, true, ScratchDirs(), 0, "", nil)
	if err != nil || n != 2 || next != "" {
		t.Fatalf("scratch dry-run = (%d, %q, %v), want (2, \"\", nil)", n, next, err)
	}
	for _, id := range []string{"old-success", "old-legacy"} {
		for _, sub := range ScratchDirs() {
			p := filepath.Join(stateDir, "jobs", id, sub)
			if !fileExists(p) {
				t.Fatalf("dry-run removed %s/%s", id, sub)
			}
		}
	}

	// Pagination is deterministic and resumes from the last processed id.
	total := 0
	cursor := ""
	for range 10 {
		n, next, err := PruneJobDirs(stateDir, jobs, now, 24*time.Hour, true, ScratchDirs(), 1, cursor, nil)
		if err != nil {
			t.Fatal(err)
		}
		total += n
		if next == "" {
			break
		}
		cursor = next
	}
	if total != 2 {
		t.Fatalf("paged scratch dry-run total = %d, want 2", total)
	}

	n, _, err = PruneJobDirs(stateDir, jobs, now, 24*time.Hour, false, ScratchDirs(), 0, "", nil)
	if err != nil || n != 2 {
		t.Fatalf("scratch apply = (%d, %v), want (2, nil)", n, err)
	}
	for _, id := range []string{"old-success", "old-legacy"} {
		for _, sub := range ScratchDirs() {
			if fileExists(filepath.Join(stateDir, "jobs", id, sub)) {
				t.Fatalf("apply kept %s/%s", id, sub)
			}
		}
		if !fileExists(filepath.Join(stateDir, "jobs", id, "job.json")) {
			t.Fatalf("apply removed %s/job.json", id)
		}
	}
	for _, id := range []string{"recent-success", "old-running", "old-queued", "old-standby", "old-paused", "old-live"} {
		if !fileExists(filepath.Join(stateDir, "jobs", id, "out")) {
			t.Fatalf("apply removed protected/recent %s/out", id)
		}
	}
	if !fileExists(filepath.Join(stateDir, "jobs", "old-missing-dirs", "job.json")) {
		t.Fatal("apply removed old-missing-dirs job record")
	}
	if _, _, err := PruneJobDirs(stateDir, jobs, now, 24*time.Hour, false, ScratchDirs(), 0, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := PruneJobDirs(stateDir, jobs, now, 0, false, ScratchDirs(), 0, "", nil); err == nil {
		t.Fatal("zero job retention returned nil error")
	}
	if _, _, err := PruneJobDirs(stateDir, jobs, now, time.Hour, false, ScratchDirs(), -1, "", nil); err == nil {
		t.Fatal("negative limit returned nil error")
	}
}

func TestScratchViewRetentionAndDisabledPlan(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	jobs := newFakeJobs(
		client.Job{ID: "old", Pipeline: "p", State: "success", Finished: now.Add(-12 * time.Hour).Format(time.RFC3339Nano)},
		client.Job{ID: "recent", Pipeline: "p", State: "success", Finished: now.Add(-time.Hour).Format(time.RFC3339Nano)},
	)
	for _, j := range jobs.jobs {
		writeJobFixture(t, stateDir, j, time.Time{})
	}
	if n, _, err := PruneJobDirs(stateDir, jobs, now, 6*time.Hour, false, ViewDirs(), 0, "", nil); err != nil || n != 1 {
		t.Fatalf("view prune = (%d, %v), want (1, nil)", n, err)
	}
	for _, sub := range ViewDirs() {
		if fileExists(filepath.Join(stateDir, "jobs", "old", sub)) {
			t.Fatalf("view prune kept old/%s", sub)
		}
		if !fileExists(filepath.Join(stateDir, "jobs", "recent", sub)) {
			t.Fatalf("view prune removed recent/%s", sub)
		}
	}
	for _, sub := range []string{"in", "out"} {
		if !fileExists(filepath.Join(stateDir, "jobs", "old", sub)) {
			t.Fatalf("view prune removed old/%s", sub)
		}
	}
	disabled, err := PlanJobScratch(stateDir, jobs, now, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Remove != 0 || disabled.Detail != "job scratch retention disabled" {
		t.Fatalf("disabled job scratch plan = %+v", disabled)
	}
}

func TestLogRetentionSafetyDryRunAndApply(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	recent := now.Add(-time.Minute)
	stateDir := t.TempDir()
	jobs := newFakeJobs(
		client.Job{ID: "old-term", Pipeline: "p", State: "success", Finished: old.Format(time.RFC3339Nano)},
		client.Job{ID: "running", Pipeline: "p", State: "running", Started: old.Format(time.RFC3339Nano)},
		client.Job{ID: "live-term", Pipeline: "p", State: "success", Finished: old.Format(time.RFC3339Nano)},
		client.Job{ID: "recent", Pipeline: "p", State: "success", Finished: recent.Format(time.RFC3339Nano)},
		client.Job{ID: "old-finished-recent-log", Pipeline: "p", State: "success", Finished: old.Format(time.RFC3339Nano)},
	)
	jobs.live["live-term"] = true

	paths := map[string]string{}
	mk := func(id, suffix string, mod time.Time) string {
		writeLogFixture(t, stateDir, id, suffix, `{"t":"2026-06-01T00:00:00Z","line":"x"}`+"\n", mod)
		p := filepath.Join(stateDir, "logs", id+".jsonl"+suffix)
		paths[id+suffix] = p
		return p
	}
	mk("old-term", "", old)
	mk("old-term", ".1", old.Add(-time.Minute))
	mk("running", "", old)
	mk("live-term", "", old)
	mk("recent", "", recent)
	mk("orphan", "", old)
	mk("old-finished-recent-log", "", recent)
	writeLogFixture(t, stateDir, "ignore", ".bad", "x", old)
	writeTestFile(t, filepath.Join(stateDir, "logs", "notes.txt"), []byte("x"), old)

	cat, err := PlanLogs(stateDir, jobs, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("PlanLogs: %v", err)
	}
	if cat.Name != "logs" || cat.Remove != 3 || cat.Protected != 2 || cat.Retained != 2 {
		t.Fatalf("logs plan = %+v, want remove 3 protected 2 retained 2", cat)
	}
	if cat.RemoveBytes <= 0 {
		t.Fatalf("logs plan bytes = %d, want >0", cat.RemoveBytes)
	}

	n, next, err := PruneLogs(stateDir, jobs, now, 24*time.Hour, true, 0, "")
	if err != nil || n != 2 || next != "" {
		t.Fatalf("logs dry-run = (%d, %q, %v), want (2, \"\", nil)", n, next, err)
	}
	for id, p := range paths {
		if !fileExists(p) {
			t.Fatalf("log dry-run removed %s", id)
		}
	}

	n, _, err = PruneLogs(stateDir, jobs, now, 24*time.Hour, false, 0, "")
	if err != nil || n != 2 {
		t.Fatalf("logs apply = (%d, %v), want (2, nil)", n, err)
	}
	for _, gone := range []string{"old-term", "old-term.1", "orphan"} {
		if fileExists(paths[gone]) {
			t.Fatalf("log apply kept %s", gone)
		}
	}
	for _, keep := range []string{"running", "live-term", "recent", "old-finished-recent-log"} {
		if !fileExists(paths[keep]) {
			t.Fatalf("log apply removed %s", keep)
		}
	}
	if !fileExists(filepath.Join(stateDir, "logs", "notes.txt")) || !fileExists(filepath.Join(stateDir, "logs", "ignore.jsonl.bad")) {
		t.Fatal("log apply removed unrelated file")
	}

	// Pagination visits id-sorted ids and resumes with the cursor.
	for i, id := range []string{"page-a", "page-b", "page-c"} {
		writeLogFixture(t, stateDir, id, "", "line\n", old)
		if i == 2 {
			want := filepath.Join(stateDir, "logs", id+".jsonl")
			if !fileExists(want) {
				t.Fatal("fixture missing")
			}
		}
	}
	total := 0
	cursor := ""
	for range 5 {
		n, next, err := PruneLogs(stateDir, jobs, now, 24*time.Hour, false, 1, cursor)
		if err != nil {
			t.Fatal(err)
		}
		total += n
		if next == "" {
			break
		}
		cursor = next
	}
	if total != 3 {
		t.Fatalf("paged log prune total = %d, want 3", total)
	}
	if _, _, err := PruneLogs(stateDir, jobs, now, 0, false, 0, ""); err == nil {
		t.Fatal("zero log retention returned nil error")
	}
	if _, _, err := PruneLogs(stateDir, jobs, now, time.Hour, false, -1, ""); err == nil {
		t.Fatal("negative log limit returned nil error")
	}
	disabled, err := PlanLogs(stateDir, jobs, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Detail != "log retention disabled" {
		t.Fatalf("disabled log plan = %+v", disabled)
	}
}
