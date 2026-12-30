package delivery

import (
	"net/http"
	"testing"
	"time"

	"sandman/client"
)

func TestEventRetryBackoffParsingAndStatusClassification(t *testing.T) {
	sub := &Subscription{Retry: client.EventRetryPolicy{InitialBackoff: "1s", MaxBackoff: "5s"}}
	cases := map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 5 * time.Second, 8: 5 * time.Second}
	for attempt, want := range cases {
		if got := Backoff(sub.Retry.InitialBackoff, sub.Retry.MaxBackoff, attempt); got != want {
			t.Fatalf("backoff attempt %d = %v, want %v", attempt, got, want)
		}
	}
	if got := Backoff("", "", 2); got != 2*time.Second {
		t.Fatalf("default backoff = %v", got)
	}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if got := parseRetryAfter("3", now); got != 3*time.Second {
		t.Fatalf("retry-after seconds = %v", got)
	}
	if got := parseRetryAfter(now.Add(4*time.Second).Format(http.TimeFormat), now); got != 4*time.Second {
		t.Fatalf("retry-after date = %v", got)
	}
	for _, raw := range []string{"", "0", "-4", "nonsense", now.Add(-time.Second).Format(http.TimeFormat)} {
		if got := parseRetryAfter(raw, now); got != 0 {
			t.Fatalf("retry-after %q = %v, want 0", raw, got)
		}
	}
	for _, status := range []int{0, 408, 429, 500, 503, 599} {
		if !Retryable(status, nil) {
			t.Fatalf("status %d should be retryable", status)
		}
	}
	for _, status := range []int{301, 400, 401, 403, 404, 409, 422} {
		if Retryable(status, nil) {
			t.Fatalf("status %d should not be retryable", status)
		}
	}
}
