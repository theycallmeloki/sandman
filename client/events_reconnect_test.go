package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeSSEFrame(w io.Writer, id string, seq int64) {
	fmt.Fprintf(w, "id: %s\nevent: backup.success\ndata: {\"schemaVersion\":1,\"id\":%q,\"seq\":%d,\"type\":\"backup.success\",\"data\":{}}\n\n", id, id, seq)
}

func TestEventStreamReconnectUsesLastEventIDNotStaleCursor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		opts       EventListOptions
		firstQuery string
	}{
		{name: "from-beginning", opts: EventListOptions{From: "beginning"}, firstQuery: "from=beginning"},
		{name: "cursor", opts: EventListOptions{Cursor: "sme1_seed_cursor"}, firstQuery: "cursor=sme1_seed_cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []*http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.Clone(context.Background()))
				n := len(requests)
				mu.Unlock()
				if ct := r.Header.Get("Accept"); !strings.Contains(ct, "text/event-stream") {
					t.Errorf("Accept = %q", ct)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				fl := w.(http.Flusher)
				switch n {
				case 1:
					writeSSEFrame(w, "evt-one", 1)
					writeSSEFrame(w, "evt-two", 2)
					fl.Flush()
					return
				case 2:
					writeSSEFrame(w, "evt-three", 3)
					fl.Flush()
					return
				default:
					t.Errorf("unexpected reconnect request %d", n)
					return
				}
			}))
			defer srv.Close()
			cli := New(strings.TrimPrefix(srv.URL, "http://"))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			stream, err := cli.StreamEvents(ctx, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stream.Close() }()
			stream.EnableReconnect()
			var got []string
			for i := 0; i < 3; i++ {
				ev, err := stream.Next(ctx)
				if err != nil {
					t.Fatalf("Next %d: %v", i, err)
				}
				got = append(got, ev.ID)
			}
			if strings.Join(got, ",") != "evt-one,evt-two,evt-three" {
				t.Fatalf("reconnected events = %v", got)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) != 2 {
				t.Fatalf("stream requests = %d, want 2", len(requests))
			}
			if q := requests[0].URL.RawQuery; q != tc.firstQuery {
				t.Fatalf("first query = %q, want %q", q, tc.firstQuery)
			}
			q := requests[1].URL.Query()
			if q.Get("cursor") != "" || q.Get("from") != "" {
				t.Fatalf("reconnect query retained stale position: %q", requests[1].URL.RawQuery)
			}
			if got := requests[1].Header.Get("Last-Event-ID"); got != "evt-two" {
				t.Fatalf("reconnect Last-Event-ID = %q, want evt-two", got)
			}
		})
	}
}

func TestEventStreamReconnectAfterAbruptClose(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	var secondHeader, secondQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		if n == 1 {
			writeSSEFrame(w, "evt-one", 1)
			fl.Flush()
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("hijack unsupported")
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		mu.Lock()
		secondHeader = r.Header.Get("Last-Event-ID")
		secondQuery = r.URL.RawQuery
		mu.Unlock()
		writeSSEFrame(w, "evt-two", 2)
		fl.Flush()
	}))
	defer srv.Close()
	cli := New(strings.TrimPrefix(srv.URL, "http://"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := cli.StreamEvents(ctx, EventListOptions{From: "beginning"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	stream.EnableReconnect()
	first, err := stream.Next(ctx)
	if err != nil || first.ID != "evt-one" {
		t.Fatalf("first event = %+v err=%v", first, err)
	}
	second, err := stream.Next(ctx)
	if err != nil || second.ID != "evt-two" {
		t.Fatalf("second event after abrupt close = %+v err=%v", second, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if secondHeader != "evt-one" || strings.Contains(secondQuery, "from=") || strings.Contains(secondQuery, "cursor=") {
		t.Fatalf("reconnect used header=%q query=%q", secondHeader, secondQuery)
	}
}
