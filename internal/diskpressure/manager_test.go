package diskpressure

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
)

func enabledManager(t *testing.T, dir string) *Manager {
	t.Helper()
	m, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetConfig(client.DiskPressureConfig{Enabled: true, ReclaimInterval: "1m"}); err != nil {
		t.Fatal(err)
	}
	return m
}

// Obstruct the final rename without changing directory permissions. This
// also works for callers running the tests as root.
func blockSave(t *testing.T, path string) func() {
	t.Helper()
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFailedDisablePreservesCriticalHysteresis(t *testing.T) {
	dir := t.TempDir()
	m := enabledManager(t, dir)
	now := time.Now()
	hot := client.StorageHealth{Known: true, UsedPercent: 95}
	if st, err := m.Evaluate(now, hot, nil, false); err != nil || !st.PausedAdmissions {
		t.Fatalf("critical: %+v, %v", st, err)
	}
	restore := blockSave(t, filepath.Join(dir, configName))
	if err := m.SetConfig(client.DiskPressureConfig{}); err == nil {
		t.Fatal("disable succeeded despite blocked config write")
	}
	restore()
	// Between resume and warning, the previous critical state is decisive.
	st, err := m.Evaluate(now.Add(time.Second), client.StorageHealth{Known: true, UsedPercent: 82}, nil, false)
	if err != nil || !st.Enabled || !st.PausedAdmissions {
		t.Fatalf("failed disable released admissions: %+v, %v", st, err)
	}
}

func TestFailedStatusSaveDoesNotReleaseReclaimGuard(t *testing.T) {
	dir := t.TempDir()
	m := enabledManager(t, dir)
	now := time.Now()
	hot := client.StorageHealth{Known: true, UsedPercent: 95}
	reclaim := func(at time.Time) (client.RetentionApplyResult, error) {
		// Status checks can run while the retention engine is active.
		restore := blockSave(t, filepath.Join(dir, stateName))
		if _, err := m.Evaluate(at, client.StorageHealth{Known: true}, nil, false); err == nil {
			t.Fatal("expected failed state write")
		}
		restore()
		st, err := m.Evaluate(at, client.StorageHealth{Known: true, UsedPercent: 82}, func(time.Time) (client.RetentionApplyResult, error) {
			t.Fatal("started a second reclaim")
			return client.RetentionApplyResult{}, nil
		}, true)
		if err != nil || !st.PausedAdmissions {
			t.Fatalf("failed sample leaked into admission state: %+v, %v", st, err)
		}
		return client.RetentionApplyResult{Skipped: []string{"protected"}}, nil
	}
	st, err := m.Evaluate(now, hot, reclaim, false)
	if err != nil || st.ReclaimCount != 1 || st.LastReclaim == nil {
		t.Fatalf("reclaim: %+v, %v", st, err)
	}
	st.LastReclaim.Skipped[0] = "mutated"
	st, err = m.Evaluate(now, hot, nil, false)
	if err != nil || st.LastReclaim.Skipped[0] != "protected" {
		t.Fatalf("status leaked manager state: %+v, %v", st, err)
	}
}

func TestReclaimCooldownSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	m := enabledManager(t, dir)
	now := time.Now()
	warm := client.StorageHealth{Known: true, UsedPercent: 88}
	calls := 0
	reclaim := func(time.Time) (client.RetentionApplyResult, error) {
		calls++
		return client.RetentionApplyResult{}, errors.New("injected failure")
	}
	if _, err := m.Evaluate(now, warm, reclaim, false); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	before, err := restarted.Evaluate(now.Add(time.Minute-time.Nanosecond), warm, reclaim, false)
	if err != nil || calls != 1 || before.ReclaimFailures != 1 {
		t.Fatalf("early retry: %+v, %v", before, err)
	}
	due, err := restarted.Evaluate(now.Add(time.Minute), warm, reclaim, false)
	if err != nil || calls != 2 || due.ReclaimFailures != 2 {
		t.Fatalf("due retry: %+v, %v", due, err)
	}
}

func TestThresholdsUnknownAndManualReclaim(t *testing.T) {
	m, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := client.DiskPressureConfig{Enabled: true, MinFreeBytes: 50, ReclaimMode: "none"}
	if err := m.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	calls := 0
	reclaim := func(time.Time) (client.RetentionApplyResult, error) {
		calls++
		return client.RetentionApplyResult{Applied: true}, nil
	}
	for _, tc := range []struct {
		storage client.StorageHealth
		want    string
	}{
		{client.StorageHealth{}, client.DiskPressureStateUnknown},
		{client.StorageHealth{Known: true, UsedPercent: 75, FreeBytes: 50}, client.DiskPressureStateCritical},
		{client.StorageHealth{Known: true, UsedPercent: 80, FreeBytes: 51}, client.DiskPressureStateNormal},
		{client.StorageHealth{Known: true, UsedPercent: 85, FreeBytes: 51}, client.DiskPressureStateWarning},
		{client.StorageHealth{Known: true, UsedPercent: 92, FreeBytes: 51}, client.DiskPressureStateCritical},
	} {
		st, err := m.Evaluate(now, tc.storage, reclaim, false)
		if err != nil || st.State != tc.want || calls != 0 {
			t.Fatalf("sample %+v: %+v, %v", tc.storage, st, err)
		}
		if paused := AdmissionDecision(st) != nil; paused != (tc.want == client.DiskPressureStateCritical) {
			t.Fatalf("pause=%v for %s", paused, st.State)
		}
	}
	st, err := m.Evaluate(now, client.StorageHealth{}, reclaim, true)
	if err != nil || calls != 1 || st.LastReclaim == nil || st.LastReclaim.Trigger != "manual" {
		t.Fatalf("manual reclaim: %+v, %v", st, err)
	}
}
