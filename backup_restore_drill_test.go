package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/backup"
)

func TestScheduledBackupArtifactPassesRestoreDrillAndVerify(t *testing.T) {
	d, state, h := newBackupScheduleTestDaemon(t)
	cfg := scheduleCfg(true, "1h", "24h", 3, 64<<20, true)
	if code, _, body := putSchedule(t, h, cfg); code != 200 {
		t.Fatalf("PUT schedule: %d %s", code, body)
	}
	code, run, body := runScheduleNow(t, h)
	if code != 200 || run.Status != "success" || run.Verification != "passed" || run.Artifact == "" {
		t.Fatalf("run-now = %d %+v %s", code, run, body)
	}
	archive := filepath.Join(state, "backups", run.Artifact)
	res, err := backup.RunDrill(backup.DrillOptions{ArchivePath: archive})
	if err != nil {
		t.Fatalf("restore drill on scheduled archive: %v", err)
	}
	if res.Status != "success" || res.FileCount == 0 || !res.StateInventoryOK || res.RestoredFiles != res.FileCount {
		t.Fatalf("drill result = %+v", res)
	}
	// Corrupting the scheduled artifact must fail verification and not leave
	// an extraction target behind.
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(t.TempDir(), "corrupt.tar.gz")
	if err := os.WriteFile(corrupt, raw[:len(raw)-32], 0o600); err != nil {
		t.Fatal(err)
	}
	bad, err := backup.RunDrill(backup.DrillOptions{ArchivePath: corrupt})
	if err == nil || bad.ErrorCode != "verification_failed" {
		t.Fatalf("corrupt scheduled artifact drill = %+v, %v", bad, err)
	}
	if bad.Target != "" {
		if _, statErr := os.Stat(bad.Target); !os.IsNotExist(statErr) {
			t.Fatalf("corrupt drill left target %q", bad.Target)
		}
	}
	_ = d
	if !strings.Contains(res.Archive, run.Artifact) {
		t.Fatalf("drill archive = %q, want %q", res.Archive, run.Artifact)
	}
}
