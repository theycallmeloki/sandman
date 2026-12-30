package capacity

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
)

func TestFailedConfigWritePreservesSchedule(t *testing.T) {
	for _, blocker := range []string{ConfigFileName, capacityStateFileName} {
		t.Run(blocker, func(t *testing.T) {
			dir := t.TempDir()
			m, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, blocker), 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := DefaultConfig()
			cfg.History.Enabled = true
			if _, err := m.SetConfig(cfg); err == nil {
				t.Fatal("expected a persistence failure")
			}
			if m.Config().History.Enabled || m.History().Configured || !m.nextDue.IsZero() {
				t.Fatal("failed config changed collector state")
			}
			if err := os.Remove(filepath.Join(dir, blocker)); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if reopened.History().Configured {
				t.Fatal("rejected config became visible after restart")
			}
			if _, err := m.SetConfig(cfg); err != nil {
				t.Fatal(err)
			}
			due := m.nextDue
			if due.IsZero() || m.Due(due.Add(-time.Second)) || !m.Due(due) {
				t.Fatal("unexpected schedule after recovery")
			}
		})
	}
}

func TestBasisPointsLargeQuotas(t *testing.T) {
	for _, tc := range []struct{ used, limit, want int64 }{
		{1 << 50, 2 << 50, 5000},
		{math.MaxInt64, math.MaxInt64, 10000},
		{3 << 50, 2 << 50, 15000},
		{1, 32, 313},
		{math.MaxInt64, 1, math.MaxInt64},
		{1, 0, 0},
	} {
		if got := capacityRoundBasisPointsRatio(tc.used, tc.limit); got != tc.want {
			t.Errorf("%d/%d got %d want %d", tc.used, tc.limit, got, tc.want)
		}
	}
}

func TestSamplePreservesConcurrentReschedule(t *testing.T) {
	m, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.History.Enabled = true
	if _, err = m.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	var changed time.Time
	_, err = m.Sample(m.nextDue, "scheduled", func(now time.Time, cfg client.CapacityConfig) (client.CapacitySample, error) {
		cfg.History.SampleInterval = "15m"
		if _, err := m.SetConfig(cfg); err != nil {
			return client.CapacitySample{}, err
		}
		changed = m.nextDue
		return client.CapacitySample{SchemaVersion: client.CapacityHistorySchemaVersion, CollectedAt: now.UTC().Format(time.RFC3339Nano)}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !m.nextDue.Equal(changed) {
		t.Fatalf("sample replaced new deadline %v with %v", changed, m.nextDue)
	}
}
