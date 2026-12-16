package main

import (
	"os"
	"testing"
	"time"

	"sandman/internal/publication"
)

func TestDeliveryCompactionRetentionAndSafety(t *testing.T) {
	d := newHealthTestDaemon(t)
	store := d.runtime().deliveryStore
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-1 * time.Hour).Format(time.RFC3339Nano)

	seed := func(key string, rec publication.Record) {
		t.Helper()
		rec.Key = key
		rec.Repo = "r"
		rec.Branch = "master"
		rec.CommitID = "commit-" + key
		if err := store.Save(rec); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	seed("old-delivered", publication.Record{
		State: publication.StateDelivered, FinishedAt: old,
		Subscribers: map[string]publication.SubscriberOutcome{
			"p": {State: publication.SubscriberStateDelivered},
		},
	})
	seed("old-suppressed", publication.Record{
		State: publication.StateSuppressed, FinishedAt: old,
	})
	seed("old-pending", publication.Record{
		State: publication.StatePending, CreatedAt: old,
	})
	seed("old-delivering", publication.Record{
		State: publication.StateDelivering, CreatedAt: old,
	})
	seed("old-failed-subscriber", publication.Record{
		State: publication.StateDelivered, FinishedAt: old,
		Subscribers: map[string]publication.SubscriberOutcome{
			"p": {State: publication.SubscriberStateFailed, Attempts: 1},
		},
	})
	seed("recent-delivered", publication.Record{
		State: publication.StateDelivered, FinishedAt: recent,
	})

	cutoff := now.Add(-24 * time.Hour)
	rep, err := d.compactTerminalDeliveries(cutoff)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if rep.Compacted != 2 || rep.ReclaimedBytes <= 0 {
		t.Fatalf("compaction report = %+v, want 2 compacted with reclaimed bytes", rep)
	}
	for _, key := range []string{"old-pending", "old-delivering", "old-failed-subscriber", "recent-delivered"} {
		if _, err := os.Stat(store.Path(key)); err != nil {
			t.Fatalf("protected record %s lost live file: %v", key, err)
		}
	}
	for _, key := range []string{"old-delivered", "old-suppressed"} {
		if _, err := os.Stat(store.Path(key)); !os.IsNotExist(err) {
			t.Fatalf("compacted record %s still has live file (err=%v)", key, err)
		}
		rec, ok := store.Load(key)
		if !ok || rec.State != publication.StateDelivered && rec.State != publication.StateSuppressed {
			t.Fatalf("compacted tombstone %s not loadable: %+v ok=%v", key, rec, ok)
		}
	}
	rec, ok := store.Load("old-failed-subscriber")
	if !ok || rec.Subscribers["p"].State != publication.SubscriberStateFailed {
		t.Fatalf("failed subscriber was lost: %+v ok=%v", rec, ok)
	}

	// Repeated sweep is idempotent and pending work remains untouched.
	rep2, err := d.compactTerminalDeliveries(cutoff)
	if err != nil {
		t.Fatalf("second compact: %v", err)
	}
	if rep2.Compacted != 0 {
		t.Fatalf("second compaction = %+v, want no new compaction", rep2)
	}
	if _, ok := store.Load("old-pending"); !ok {
		t.Fatal("pending delivery disappeared after repeated compaction")
	}

	if _, err := d.compactTerminalDeliveries(time.Time{}); err == nil {
		t.Fatal("compaction with zero cutoff returned nil")
	}
	t.Setenv("SANDMAN_DELIVERY_RETENTION", "0")
	if got := deliveryRetentionFromEnv(); got != 0 {
		t.Fatalf("deliveryRetentionFromEnv(0) = %v, want 0", got)
	}
}
