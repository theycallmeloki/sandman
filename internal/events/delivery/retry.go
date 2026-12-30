package delivery

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

func Backoff(base, limit string, attempt int) time.Duration {
	initial, err := time.ParseDuration(base)
	if err != nil || initial <= 0 {
		initial = time.Second
	}
	maxDelay, err := time.ParseDuration(limit)
	if err != nil || maxDelay < initial {
		maxDelay = 5 * time.Minute
	}
	d := initial
	for i := 1; i < attempt; i++ {
		if d >= maxDelay/2 {
			d = maxDelay
			break
		}
		d *= 2
	}
	if d > maxDelay {
		d = maxDelay
	}
	return d
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs > 0 {
			return time.Duration(secs) * time.Second
		}
		return 0
	}
	if t, err := http.ParseTime(raw); err == nil {
		d := t.Sub(now)
		if d > 0 {
			return d
		}
	}
	return 0
}

func Retryable(status int, retryOn []string) bool {
	if status == 408 || status == 429 || (status >= 500 && status <= 599) {
		return true
	}
	if status == 0 {
		// Network/timeout/secret-resolution error.
		return true
	}
	for _, s := range retryOn {
		if s == strconv.Itoa(status) {
			return true
		}
	}
	return false
}
