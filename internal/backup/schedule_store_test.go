package backup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func TestScheduleStoreDeadlineAcrossRestartAndConfigurationChanges(t *testing.T) {
	dir := t.TempDir()
	store := NewScheduleStore(dir)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	check := func(when, want time.Time) {
		t.Helper()
		got, err := store.NextRun(when)
		if err != nil || !got.Equal(want) {
			t.Fatalf("NextRun(%v) = %v, %v, want %v", when, got, err, want)
		}
	}
	cfg := DefaultScheduleConfig()
	configure := func(when time.Time) {
		t.Helper()
		if err := store.Configure(cfg, when); err != nil {
			t.Fatal(err)
		}
	}
	check(now, time.Time{})
	cfg.Enabled = true
	cfg.Interval = "1h"
	configure(now)
	check(now, now.Add(time.Hour))
	cfg.Verify = false
	configure(now.Add(time.Minute))
	store = NewScheduleStore(dir)
	check(now.Add(2*time.Minute), now.Add(time.Hour))
	cfg.Interval = "2h"
	configure(now.Add(3 * time.Minute))
	check(now.Add(4*time.Minute), now.Add(123*time.Minute))

	// A running manual archive can outlive a config change.
	cfg.Enabled = false
	configure(now.Add(5 * time.Minute))
	finished := now.Add(6 * time.Minute)
	run := client.BackupScheduleRun{Status: "success", FinishedAt: finished.Format(time.RFC3339Nano)}
	result, err := store.RecordRun(run, true, finished)
	if err != nil || result.NextRunAt != "" {
		t.Fatalf("disabled completion: %+v, %v", result, err)
	}
	check(finished, time.Time{})
}

func TestScheduleStoreHistoryAndAlertsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	store := NewScheduleStore(dir)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for i := 0; i < scheduleMaxRuns+2; i++ {
		finished := now.Add(time.Duration(i) * time.Minute)
		run := client.BackupScheduleRun{Status: "failed", FinishedAt: finished.Format(time.RFC3339Nano), FailureCode: "write_failed", DurationMS: int64(i)}
		if _, err := store.RecordRun(run, false, finished); err != nil {
			t.Fatal(err)
		}
	}
	store = NewScheduleStore(dir)
	st, err := store.Status(now, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Runs) != scheduleMaxRuns || st.Runs[0].DurationMS != 2 || st.ConsecutiveFailures != scheduleMaxRuns+2 || st.Alert.Status != client.AlertStatusCritical {
		t.Fatalf("after failures: %+v", st)
	}
	finished := now.Add(time.Hour)
	run := client.BackupScheduleRun{Status: "success", FinishedAt: finished.Format(time.RFC3339Nano)}
	if _, err := store.RecordRun(run, true, finished); err != nil {
		t.Fatal(err)
	}
	st, err = store.Status(finished, false)
	if err != nil || st.ConsecutiveFailures != 0 || st.Alert.Status != client.AlertStatusHealthy || st.LastFailureCode != "write_failed" {
		t.Fatalf("recovery: %+v, %v", st, err)
	}
}

func TestScheduleStorePublishCollisionAndRetention(t *testing.T) {
	dir := t.TempDir()
	store := NewScheduleStore(dir)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cfg := DefaultScheduleConfig()
	cfg.RetentionCount = 2
	publish := func(contents string) ScheduleArtifact {
		t.Helper()
		f, err := store.CreateArchive()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(contents); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		a, pruned, err := store.PublishArchive(f.Name(), now, cfg)
		if err != nil || pruned != 0 {
			t.Fatalf("publish: %+v pruned=%d err=%v", a, pruned, err)
		}
		return a
	}
	first := publish("one")
	second := publish("second")
	if first.Name == second.Name || first.Size != 3 || second.Size != 6 {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	for _, a := range []ScheduleArtifact{first, second} {
		if err := os.Chtimes(filepath.Join(dir, a.Name), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Status(now, false)
	if err != nil || len(st.Artifacts) != 2 || st.Artifacts[0].Name < st.Artifacts[1].Name {
		t.Fatalf("artifact ordering: %+v, %v", st.Artifacts, err)
	}
	cfg.RetentionCount = 1
	if count := store.prune(cfg, now, st.Artifacts[0].Name); count != 1 {
		t.Fatalf("removed %d artifacts, want 1", count)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleStoreReportsFilesystemErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewScheduleStore(path)
	if _, err := store.nextArtifactName(time.Now()); err == nil {
		t.Fatal("expected error for non-directory parent")
	}
	err := store.Configure(DefaultScheduleConfig(), time.Now())
	var storage *ScheduleStorageError
	if !errors.As(err, &storage) || storage.Unwrap() == nil || strings.Contains(storage.Error(), path) {
		t.Fatalf("expected safe storage error, got %v", err)
	}
}
