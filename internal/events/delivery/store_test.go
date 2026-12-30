package delivery

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/events"
)

func openTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Temporarily replace a state directory with a file to force write failures.
func blockDirectory(t *testing.T, dir string) func() {
	t.Helper()
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dir+".saved", dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAcknowledgementPersistsBeforeAdvancing(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	meta := events.Meta{LogID: "log", Epoch: 1, HeadSeq: 5}
	sub := &Subscription{ID: "sub", State: "expired", AcknowledgedCursor: events.EncodeCursor(meta, 1, "")}
	if err := s.SaveSubscription(sub); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	claims := events.CursorClaims{Seq: 4}
	restore := blockDirectory(t, filepath.Join(dir, subscriptionDir))
	if err := s.Acknowledge(sub, meta, claims, at); err == nil || sub.position(meta) != 1 || sub.State != "expired" {
		t.Fatalf("failed ack changed state: %+v, %v", sub, err)
	}
	restore()
	if err := s.Acknowledge(sub, meta, claims, at); err != nil {
		t.Fatal(err)
	}
	if err := s.Acknowledge(sub, meta, events.CursorClaims{Seq: 3}, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Acknowledge(sub, meta, events.CursorClaims{Seq: 5, FilterHash: "different"}, at); !errors.Is(err, events.ErrInvalidCursor) {
		t.Fatalf("wrong filter: %v", err)
	}
	got := openTestStore(t, dir).Subscription("sub")
	if got == nil || got.position(meta) != 4 || got.State != "active" || got.UpdatedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("restored subscription: %+v", got)
	}
}

func TestReplayFailureRetryAndRetainedHistory(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	meta := events.Meta{LogID: "log", Epoch: 1, HeadSeq: 3}
	sub := &Subscription{ID: "sub", Filter: client.EventFilter{Types: []string{"job.failed"}}, AcknowledgedCursor: events.EncodeCursor(meta, 3, "")}
	if err := s.SaveSubscription(sub); err != nil {
		t.Fatal(err)
	}
	all := []events.Envelope{{ID: "a", Seq: 1, Type: "job.failed"}, {ID: "b", Seq: 2, Type: "job.failed"}, {ID: "c", Seq: 3, Type: "job.started"}}
	for _, ev := range all {
		rec := &Record{EventDelivery: client.EventDelivery{SubscriptionID: sub.ID, EventID: ev.ID, Seq: ev.Seq, State: "dead", Attempt: 3, LastError: "failed", IdempotencyKey: "sub:" + ev.ID}}
		if err := s.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	req := client.EventReplayRequest{From: "seq:1"}
	at := time.Now().UTC()
	if err := s.Replay(sub, meta, all, 1, req, at); err == nil {
		t.Fatal("unaudited rewind accepted")
	}
	req.Actor, req.Reason = "ops", "retry"
	for _, blocked := range []string{recordDir, subscriptionDir} {
		restore := blockDirectory(t, filepath.Join(dir, blocked))
		if err := s.Replay(sub, meta, all, 1, req, at); err == nil || sub.LastReplay != nil || sub.position(meta) != 3 {
			t.Fatalf("failed replay changed subscription: %+v, %v", sub, err)
		}
		restore()
		if blocked == recordDir && s.Record(Key("sub", "b")).State != "dead" {
			t.Fatal("failed reset changed record")
		}
	}
	if err := s.Replay(sub, meta, all, 1, req, at); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, dir)
	got := s.Subscription("sub")
	if got == nil || got.position(meta) != 1 || got.LastReplay == nil || got.LastReplay.FromSeq != 3 || got.LastReplay.Actor != "ops" {
		t.Fatalf("replay audit: %+v", got)
	}
	if err := s.RemoveSubscription("sub"); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, dir)
	if s.Subscription("sub") != nil || s.UniqueID("sub") != "sub-2" {
		t.Fatal("deleted subscription ID reused")
	}
	history, ok := s.History("sub", 2)
	if !ok || !history.Truncated || len(history.Deliveries) != 2 || history.Counts.Dead != 2 || history.Counts.Pending != 1 {
		t.Fatalf("retained history: %+v", history)
	}
	reset := history.Deliveries[0]
	if reset.EventID != "b" || reset.State != "pending" || reset.Attempt != 0 || reset.LastError != "" || reset.IdempotencyKey != "sub:b" {
		t.Fatalf("reset: %+v", reset)
	}
}
