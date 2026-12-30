package delivery

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/events"
)

func testDispatcher(t *testing.T, dir string, transport roundTripFunc) (Dispatcher, events.Meta, []events.Envelope) {
	t.Helper()
	s := openTestStore(t, dir)
	meta := events.Meta{LogID: "log", Epoch: 1, HeadSeq: 1}
	sub := &Subscription{ID: "sub", Enabled: true, State: "active", AcknowledgedCursor: events.EncodeCursor(meta, 0, ""),
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: "https://example.invalid/hook"},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "5s"}}
	if err := s.SaveSubscription(sub); err != nil {
		t.Fatal(err)
	}
	return Dispatcher{Store: s, Webhook: Webhook{Transport: transport}}, meta, []events.Envelope{{ID: "a", Seq: 1, Type: "job.failed"}}
}

func TestDispatchRecoversManualRetryBehindCursor(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	calls := 0
	d, meta, all := testDispatcher(t, dir, func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		calls++
		if req.Header.Get("Idempotency-Key") != "sub:a" {
			t.Fatal("retry lost idempotency key")
		}
		if calls == 1 {
			return &http.Response{StatusCode: 400, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	dead := 0
	d.Dead = func(id string, rec *Record) {
		dead++
		if !d.Store.Mu.TryLock() {
			t.Fatal("dead letter callback under store lock")
		}
		defer d.Store.Mu.Unlock()
		if id != "sub" || rec.State != "dead" || d.Store.Subscription(id).position(meta) != 1 {
			t.Fatal("dead letter reported before commit")
		}
	}
	if n := d.Dispatch(meta, all, now); n != 1 || dead != 1 {
		t.Fatalf("attempts=%d dead=%d", n, dead)
	}
	key := Key("sub", "a")
	rec := d.Store.Record(key)
	restore := blockDirectory(t, filepath.Join(dir, recordDir))
	if err := d.Store.Retry(rec, 4, now); err == nil || rec.State != "dead" {
		t.Fatalf("failed retry: %+v err=%v", rec, err)
	}
	restore()
	if err := d.Store.Retry(rec, 4, now); err != nil {
		t.Fatal(err)
	}
	// Stop after persisting a claim, before the HTTP request starts.
	if batch := d.Store.claimRetry(key, meta, map[string]events.Envelope{"a": all[0]}, now); batch == nil {
		t.Fatal("retry not claimed")
	}
	d.Store = openTestStore(t, dir)
	if n := d.Dispatch(meta, all, now.Add(leaseDuration-time.Nanosecond)); n != 0 {
		t.Fatal("unexpired lease reclaimed")
	}
	if n := d.Dispatch(meta, all, now.Add(leaseDuration)); n != 1 || calls != 2 {
		t.Fatalf("recovery attempts=%d calls=%d", n, calls)
	}
	rec = openTestStore(t, dir).Record(key)
	if rec.State != "delivered" || rec.Attempt != 2 || rec.MaxAttempts != 4 || rec.LeaseOwner != "" {
		t.Fatalf("recovered retry: %+v", rec)
	}
}

func TestDispatchFailedOutcomeKeepsCursorAndLease(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	var restore func()
	d, meta, all := testDispatcher(t, dir, func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		if restore == nil {
			restore = blockDirectory(t, filepath.Join(dir, recordDir))
		}
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	if n := d.Dispatch(meta, all, now); n != 1 {
		t.Fatalf("attempts=%d", n)
	}
	restore()
	key := Key("sub", "a")
	for _, s := range []*Store{d.Store, openTestStore(t, dir)} {
		if s.Subscription("sub").position(meta) != 0 || s.Record(key).State != "delivering" {
			t.Fatal("failed write published outcome")
		}
	}
	if n := d.Dispatch(meta, all, now.Add(leaseDuration)); n != 1 || d.Store.Subscription("sub").position(meta) != 1 {
		t.Fatal("failed outcome not recovered")
	}
}

func TestDispatchDoesNotReclaimActiveRequest(t *testing.T) {
	now := time.Now().UTC()
	started, release := make(chan struct{}), make(chan struct{})
	d, meta, all := testDispatcher(t, t.TempDir(), func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		close(started)
		<-release
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	done := make(chan int, 1)
	go func() { done <- d.Dispatch(meta, all, now) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("webhook did not start")
	}
	n := d.Dispatch(meta, all, now.Add(2*leaseDuration))
	close(release)
	if first := <-done; first != 1 || n != 0 {
		t.Fatalf("first=%d concurrent=%d", first, n)
	}
}

func TestDispatchExpiryOnlyAfterSave(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	d, meta, all := testDispatcher(t, dir, func(*http.Request) (*http.Response, error) {
		t.Fatal("expired subscription sent a webhook")
		return nil, nil
	})
	meta.HeadSeq = 3
	all[0].Seq = 3
	expired := 0
	d.Expired = func(sub *Subscription, reason string) {
		if !d.Store.Mu.TryLock() {
			t.Fatal("expiry callback under store lock")
		}
		defer d.Store.Mu.Unlock()
		if sub.State != "expired" || reason != "cursor_expired" {
			t.Fatalf("unexpected expiry: %+v", sub)
		}
		expired++
	}
	restore := blockDirectory(t, filepath.Join(dir, subscriptionDir))
	d.Dispatch(meta, all, now)
	if expired != 0 || d.Store.Subscription("sub").State != "active" {
		t.Fatal("published expiry despite failed write")
	}
	restore()
	d.Dispatch(meta, all, now)
	d.Store = openTestStore(t, dir)
	d.Dispatch(meta, all, now)
	if expired != 1 || d.Store.Subscription("sub").State != "expired" {
		t.Fatalf("expiry notifications=%d", expired)
	}
}
