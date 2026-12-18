package backup

import (
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func validScheduleConfig() client.BackupScheduleConfig {
	return DefaultScheduleConfig()
}

func TestValidateScheduleConfig(t *testing.T) {
	if err := ValidateScheduleConfig(validScheduleConfig()); err != nil {
		t.Fatalf("default config rejected: %v", err)
	}
	valid := validScheduleConfig()
	valid.Enabled = true
	valid.Interval = "15m"
	valid.RetentionCount = 1
	valid.RetentionAge = "1h"
	valid.MaxTotalBytes = 0
	valid.Verify = false
	if err := ValidateScheduleConfig(valid); err != nil {
		t.Fatalf("valid custom config rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*client.BackupScheduleConfig)
		want   string
	}{
		{"empty interval", func(c *client.BackupScheduleConfig) { c.Interval = "" }, "interval"},
		{"zero interval", func(c *client.BackupScheduleConfig) { c.Interval = "0s" }, "interval"},
		{"negative interval", func(c *client.BackupScheduleConfig) { c.Interval = "-1h" }, "interval"},
		{"sub-millisecond interval", func(c *client.BackupScheduleConfig) { c.Interval = "1us" }, "interval"},
		{"bad interval syntax", func(c *client.BackupScheduleConfig) { c.Interval = "daily" }, "interval"},
		{"zero retention count", func(c *client.BackupScheduleConfig) { c.RetentionCount = 0 }, "retentionCount"},
		{"negative retention count", func(c *client.BackupScheduleConfig) { c.RetentionCount = -1 }, "retentionCount"},
		{"excessive retention count", func(c *client.BackupScheduleConfig) { c.RetentionCount = MaxScheduleRetentionCount + 1 }, "retentionCount"},
		{"empty retention age", func(c *client.BackupScheduleConfig) { c.RetentionAge = "" }, "retentionAge"},
		{"zero retention age", func(c *client.BackupScheduleConfig) { c.RetentionAge = "0s" }, "retentionAge"},
		{"negative retention age", func(c *client.BackupScheduleConfig) { c.RetentionAge = "-24h" }, "retentionAge"},
		{"bad retention age syntax", func(c *client.BackupScheduleConfig) { c.RetentionAge = "forever" }, "retentionAge"},
		{"negative max bytes", func(c *client.BackupScheduleConfig) { c.MaxTotalBytes = -1 }, "maxTotalBytes"},
		{"excessive max bytes", func(c *client.BackupScheduleConfig) { c.MaxTotalBytes = MaxScheduleTotalBytes + 1 }, "maxTotalBytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validScheduleConfig()
			tc.mutate(&cfg)
			err := ValidateScheduleConfig(cfg)
			if err == nil {
				t.Fatalf("accepted invalid config %+v", cfg)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q missing %q", err, tc.want)
			}
		})
	}
}

func TestIsScheduleArtifactName(t *testing.T) {
	for _, name := range []string{
		"sandman-backup-20260102T030405.000000000Z.tar.gz",
		"sandman-backup-x.tar.gz",
	} {
		if !IsScheduleArtifactName(name) {
			t.Errorf("valid artifact name %q rejected", name)
		}
	}
	for _, name := range []string{
		"", "config.json", "state.json", "sandman-backup-.tar.gz",
		"sandman-backup-a.tmp", "sandman-backup-a.tar.gz.tmp",
		"../sandman-backup-a.tar.gz", "dir/sandman-backup-a.tar.gz",
		" sandman-backup-a.tar.gz", "sandman-backup-a..b.tar.gz",
	} {
		if IsScheduleArtifactName(name) {
			t.Errorf("invalid artifact name %q accepted", name)
		}
	}
}

func artifactSet(a []ScheduleArtifact) map[string]bool {
	out := map[string]bool{}
	for _, x := range a {
		out[x.Name] = true
	}
	return out
}

func TestSelectExpiredScheduleArtifactsCountAgeBytes(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	cfg := validScheduleConfig()
	cfg.RetentionCount = 3
	cfg.RetentionAge = "24h"
	cfg.MaxTotalBytes = 0

	artifacts := []ScheduleArtifact{
		{Name: "sandman-backup-newest.tar.gz", Size: 40, ModTime: now.Add(-time.Minute)},
		{Name: "sandman-backup-old1.tar.gz", Size: 40, ModTime: now.Add(-2 * time.Hour)},
		{Name: "sandman-backup-old2.tar.gz", Size: 40, ModTime: now.Add(-3 * time.Hour)},
		{Name: "sandman-backup-old3.tar.gz", Size: 40, ModTime: now.Add(-4 * time.Hour)},
		{Name: "sandman-backup-ancient.tar.gz", Size: 10, ModTime: now.Add(-72 * time.Hour)},
		{Name: "config.json", Size: 100, ModTime: now.Add(-100 * time.Hour)},
		{Name: "notes.txt", Size: 100, ModTime: now.Add(-100 * time.Hour)},
	}
	removed, err := SelectExpiredScheduleArtifacts(artifacts, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := artifactSet(removed)
	// newest protected; count=3 keeps newest+old1+old2; old3 exceeds count;
	// ancient exceeds age; non-artifacts never selected.
	wantRemove := map[string]bool{
		"sandman-backup-old3.tar.gz":    true,
		"sandman-backup-ancient.tar.gz": true,
	}
	if len(got) != len(wantRemove) {
		t.Fatalf("removed = %v, want %v", got, wantRemove)
	}
	for name := range wantRemove {
		if !got[name] {
			t.Errorf("missing removal %q (removed=%v)", name, got)
		}
	}
	for name := range got {
		if !wantRemove[name] {
			t.Errorf("unexpected removal %q", name)
		}
	}

	// Byte cap removes oldest kept artifacts while always preserving newest.
	cfg.MaxTotalBytes = 50
	removed, err = SelectExpiredScheduleArtifacts(artifacts, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got = artifactSet(removed)
	if got["sandman-backup-newest.tar.gz"] {
		t.Fatal("newest artifact selected for byte-cap removal")
	}
	for _, want := range []string{"sandman-backup-old1.tar.gz", "sandman-backup-old2.tar.gz", "sandman-backup-old3.tar.gz", "sandman-backup-ancient.tar.gz"} {
		if !got[want] {
			t.Errorf("byte cap did not select %q (removed=%v)", want, got)
		}
	}

	// A single oversized newest artifact is still protected.
	only := []ScheduleArtifact{{Name: "sandman-backup-only.tar.gz", Size: 1000, ModTime: now}}
	removed, err = SelectExpiredScheduleArtifacts(only, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 0 {
		t.Fatalf("single newest artifact selected for removal: %v", removed)
	}
}
