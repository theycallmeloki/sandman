package broker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileBrokerPublishDurableIdempotentAndOrdered(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenFile(dir, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	msgs := []Message{
		{ID: "m1", Partition: 0, Key: "k1", Payload: []byte("one")},
		{ID: "m2", Partition: 1, Key: "k2", Headers: map[string]string{"trace": "t2"}, Payload: []byte("two")},
		{ID: "m1", Partition: 0, Key: "k1", Payload: []byte("one")},
	}
	rs, err := b.Publish(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 3 || rs[0].Offset != 1 || rs[1].Offset != 2 || rs[2].Offset != 1 || !rs[2].Deduplicated || rs[0].Deduplicated {
		t.Fatalf("receipts = %+v", rs)
	}
	// Conflicting content for an existing id fails before appending.
	if _, err := b.Publish(context.Background(), []Message{{ID: "m1", Partition: 0, Key: "k1", Payload: []byte("changed")}}); !errors.Is(err, ErrIDConflict) {
		t.Fatalf("conflict err = %v, want ErrIDConflict", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: messages and offsets are durable, duplicates still deduplicate,
	// and new messages continue the sequence.
	b, err = OpenFile(dir, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	rs, err = b.Publish(context.Background(), []Message{
		{ID: "m2", Partition: 1, Key: "k2", Headers: map[string]string{"trace": "t2"}, Payload: []byte("two")},
		{ID: "m3", Partition: 0, Payload: []byte("three")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Offset != 2 || !rs[0].Deduplicated || rs[1].Offset != 3 || rs[1].Deduplicated {
		t.Fatalf("post-reopen receipts = %+v", rs)
	}
	c, err := b.Subscribe(context.Background(), SubscriptionConfig{Group: "all"})
	if err != nil {
		t.Fatal(err)
	}
	ds, err := c.Poll(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 3 || ds[0].ID != "m1" || ds[1].ID != "m2" || ds[2].ID != "m3" || ds[0].Offset != 1 || ds[2].Offset != 3 {
		t.Fatalf("polled order = %+v", ds)
	}
	if string(ds[1].Payload) != "two" || ds[1].Headers["trace"] != "t2" || ds[1].Partition != 1 {
		t.Fatalf("polled payload/headers = %+v", ds[1])
	}
}

func TestFileBrokerValidationBoundsAndCredentialHeaders(t *testing.T) {
	opts := DefaultOptions()
	opts.MaxMessageBytes = 8
	opts.MaxBatchMessages = 2
	opts.MaxBatchBytes = 12
	dir := t.TempDir()
	b, err := OpenFile(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	for _, tc := range []struct {
		name string
		msg  Message
		want error
	}{
		{"empty id", Message{Payload: []byte("x")}, ErrInvalidMessage},
		{"bad id", Message{ID: "has space", Payload: []byte("x")}, ErrInvalidMessage},
		{"empty payload", Message{ID: "m1"}, ErrInvalidMessage},
		{"negative partition", Message{ID: "m1", Partition: -1, Payload: []byte("x")}, ErrInvalidMessage},
		{"oversized", Message{ID: "m1", Payload: []byte("123456789")}, ErrMessageTooLarge},
		{"authorization header", Message{ID: "m1", Payload: []byte("x"), Headers: map[string]string{"Authorization": "Bearer nope"}}, ErrInvalidMessage},
		{"cookie header", Message{ID: "m1", Payload: []byte("x"), Headers: map[string]string{"Cookie": "a=b"}}, ErrInvalidMessage},
	} {
		if _, err := b.Publish(context.Background(), []Message{tc.msg}); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, err := b.Publish(context.Background(), []Message{
		{ID: "a", Payload: []byte("x")}, {ID: "b", Payload: []byte("x")}, {ID: "c", Payload: []byte("x")},
	}); !errors.Is(err, ErrBatchTooLarge) {
		t.Fatalf("batch messages err = %v, want ErrBatchTooLarge", err)
	}
	if _, err := b.Publish(context.Background(), []Message{
		{ID: "a", Payload: []byte("12345678")}, {ID: "b", Payload: []byte("12345678")},
	}); !errors.Is(err, ErrBatchTooLarge) {
		t.Fatalf("batch bytes err = %v, want ErrBatchTooLarge", err)
	}
	// Validation errors never append partial state.
	if rs, err := b.Publish(context.Background(), []Message{{ID: "ok", Payload: []byte("ok")}}); err != nil || rs[0].Offset != 1 {
		t.Fatalf("first valid offset = %+v, err=%v", rs, err)
	}
	if _, err := b.Subscribe(context.Background(), SubscriptionConfig{Group: "bad/group"}); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("bad group err = %v", err)
	}
	if _, err := b.Subscribe(context.Background(), SubscriptionConfig{Group: "g", Lease: time.Hour}); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("oversized lease err = %v", err)
	}
	if _, err := b.Subscribe(context.Background(), SubscriptionConfig{Group: "g", Partitions: []int{1, 1}}); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("duplicate partitions err = %v", err)
	}
}

func TestFileBrokerLeaseAckNackDeadLetterAndCursor(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b, err := OpenFile(dir, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	nowT := time.Now().UTC()
	b.now = func() time.Time { return nowT }
	defer func() { _ = b.Close() }()
	if _, err := b.Publish(ctx, []Message{
		{ID: "m1", Partition: 0, Payload: []byte("one")},
		{ID: "m2", Partition: 0, Payload: []byte("two")},
		{ID: "m3", Partition: 0, Payload: []byte("three")},
	}); err != nil {
		t.Fatal(err)
	}
	c, err := b.Subscribe(ctx, SubscriptionConfig{Group: "g", Lease: 30 * time.Second, MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	d1, err := c.Poll(ctx, 2)
	if err != nil || len(d1) != 2 || d1[0].ID != "m1" || d1[1].ID != "m2" || d1[0].Attempt != 1 {
		t.Fatalf("first poll = %+v err=%v", d1, err)
	}
	m3Delivery, err := c.Poll(ctx, 2)
	if err != nil || len(m3Delivery) != 1 || m3Delivery[0].ID != "m3" {
		t.Fatalf("poll remaining unleased message = %+v err=%v", m3Delivery, err)
	}
	if again, err := c.Poll(ctx, 2); err != nil || len(again) != 0 {
		t.Fatalf("poll while leased = %+v err=%v", again, err)
	}
	if err := c.Ack(ctx, d1[0]); err != nil {
		t.Fatal(err)
	}
	if err := c.Nack(ctx, d1[1], "retry later"); err != nil {
		t.Fatal(err)
	}
	if cursor, err := c.Commit(ctx); err != nil || cursor != 1 {
		t.Fatalf("cursor after first ack = %d err=%v", cursor, err)
	}
	d2, err := c.Poll(ctx, 2)
	if err != nil || len(d2) != 1 || d2[0].Offset != 2 || d2[0].Attempt != 2 {
		t.Fatalf("redelivery poll = %+v err=%v", d2, err)
	}
	if err := c.Nack(ctx, d2[0], "still failing"); err != nil {
		t.Fatal(err)
	}
	if cursor, err := c.Commit(ctx); err != nil || cursor != 2 {
		t.Fatalf("cursor after dead-letter = %d err=%v", cursor, err)
	}
	dead, err := os.ReadFile(filepath.Join(dir, "dead-letters", "g.jsonl"))
	if err != nil {
		t.Fatalf("read dead letters: %v", err)
	}
	if !strings.Contains(string(dead), `"id":"m2"`) || !strings.Contains(string(dead), `"reason":"still failing"`) || !strings.Contains(string(dead), `"attempt":2`) {
		t.Fatalf("dead-letter record = %s", dead)
	}
	// Delivery 3 (leased above) is acknowledged and committed next.
	if err := c.Ack(ctx, m3Delivery[0]); err != nil {
		t.Fatal(err)
	}
	if cursor, err := c.Commit(ctx); err != nil || cursor != 3 {
		t.Fatalf("cursor after m3 = %d err=%v", cursor, err)
	}
	if _, err := b.Publish(ctx, []Message{{ID: "m4", Partition: 0, Payload: []byte("four")}}); err != nil {
		t.Fatal(err)
	}
	d4, err := c.Poll(ctx, 1)
	if err != nil || len(d4) != 1 || d4[0].ID != "m4" || d4[0].Attempt != 1 {
		t.Fatalf("m4 poll = %+v err=%v", d4, err)
	}
	// Expire the lease without ack: the next poll redelivers with a higher
	// attempt count (at-least-once).
	nowT = nowT.Add(31 * time.Second)
	d4b, err := c.Poll(ctx, 1)
	if err != nil || len(d4b) != 1 || d4b[0].Offset != d4[0].Offset || d4b[0].Attempt != 2 {
		t.Fatalf("expired-lease poll = %+v err=%v", d4b, err)
	}
	if err := c.Ack(ctx, d4b[0]); err != nil {
		t.Fatal(err)
	}
	if cursor, err := c.Commit(ctx); err != nil || cursor != 4 {
		t.Fatalf("cursor after lease expiry = %d err=%v", cursor, err)
	}
	// Acked-but-uncommitted messages are redelivered after restart.
	if _, err := b.Publish(ctx, []Message{{ID: "m5", Partition: 0, Payload: []byte("five")}}); err != nil {
		t.Fatal(err)
	}
	d5, err := c.Poll(ctx, 1)
	if err != nil || len(d5) != 1 || d5[0].ID != "m5" {
		t.Fatalf("m5 poll = %+v err=%v", d5, err)
	}
	if err := c.Ack(ctx, d5[0]); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err = OpenFile(dir, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	c, err = b.Subscribe(ctx, SubscriptionConfig{Group: "g"})
	if err != nil {
		t.Fatal(err)
	}
	redelivered, err := c.Poll(ctx, 10)
	if err != nil || len(redelivered) != 1 || redelivered[0].ID != "m5" || redelivered[0].Offset != 5 {
		t.Fatalf("reopen redelivery = %+v err=%v", redelivered, err)
	}
	if err := c.Ack(ctx, redelivered[0]); err != nil {
		t.Fatal(err)
	}
	if cursor, err := c.Commit(ctx); err != nil || cursor != 5 {
		t.Fatalf("reopen cursor = %d err=%v", cursor, err)
	}
	if empty, err := c.Poll(ctx, 10); err != nil || len(empty) != 0 {
		t.Fatalf("poll after final commit = %+v err=%v", empty, err)
	}
}

func TestFileBrokerPartitionFilterActiveGroupAndContext(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b, err := OpenFile(dir, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if _, err := b.Publish(ctx, []Message{
		{ID: "p0-a", Partition: 0, Payload: []byte("a")},
		{ID: "p1-a", Partition: 1, Payload: []byte("b")},
		{ID: "p0-b", Partition: 0, Payload: []byte("c")},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Subscribe(ctx, SubscriptionConfig{Group: "p1", Partitions: []int{1, 0, 1}}); err == nil {
		t.Fatal("duplicate partition subscription unexpectedly succeeded")
	}
	c, err := b.Subscribe(ctx, SubscriptionConfig{Group: "p1", Partitions: []int{1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Subscribe(ctx, SubscriptionConfig{Group: "p1"}); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("active group subscribe err = %v", err)
	}
	ds, err := c.Poll(ctx, 10)
	if err != nil || len(ds) != 1 || ds[0].ID != "p1-a" {
		t.Fatalf("partition filtered poll = %+v err=%v", ds, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Poll(cancelled, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled poll err = %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFileBrokerTornTailRecoveryAndCorruptionFailClosed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b, err := OpenFile(dir, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Publish(ctx, []Message{{ID: "m1", Payload: []byte("one")}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "log.jsonl")
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"crc":123,"offset":2`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	b, err = OpenFile(dir, DefaultOptions())
	if err != nil {
		t.Fatalf("open with torn tail: %v", err)
	}
	rs, err := b.Publish(ctx, []Message{{ID: "m2", Payload: []byte("two")}})
	if err != nil || rs[0].Offset != 2 {
		t.Fatalf("publish after torn tail = %+v err=%v", rs, err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	// A complete (newline-terminated) corrupt record must fail closed.
	f, err = os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("not-json\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := OpenFile(dir, DefaultOptions()); !errors.Is(err, ErrCorruptLog) {
		t.Fatalf("corrupt log err = %v, want ErrCorruptLog", err)
	}
}
