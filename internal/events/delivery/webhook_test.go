package delivery

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebhookSignsBatchAndRedactsFailure(t *testing.T) {
	const token = "test-credential"
	sub := &Subscription{ID: "sub", Delivery: client.EventDeliveryConfig{URL: "https://example.invalid/hook", SecretRef: "hook-key"}}
	batch := Batch{SchemaVersion: 1, SubscriptionID: sub.ID, IdempotencyKey: "sub:1"}
	sender := Webhook{
		Resolve: func(ref string) (string, error) {
			if ref != "hook-key" {
				t.Fatalf("unexpected secret reference %q", ref)
			}
			return token, nil
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			var got Batch
			if err = json.Unmarshal(body, &got); err != nil || got.IdempotencyKey != batch.IdempotencyKey {
				t.Fatalf("unexpected batch %s: %v", body, err)
			}
			mac := hmac.New(sha256.New, []byte(token))
			mac.Write(body)
			for key, want := range map[string]string{
				"Authorization":             "Bearer " + token,
				"X-Sandman-Signature":       "sha256=" + hex.EncodeToString(mac.Sum(nil)),
				"Idempotency-Key":           batch.IdempotencyKey,
				"X-Sandman-Subscription-Id": sub.ID,
				"X-Sandman-Event-Id":        "evt",
			} {
				if got := r.Header.Get(key); got != want {
					t.Errorf("header %s = %q, want %q", key, got, want)
				}
			}
			return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"3"}}, Body: io.NopCloser(strings.NewReader("slow down " + token + " " + sub.Delivery.URL))}, nil
		}),
	}
	status, delay, err := sender.Send(sub, batch, "evt", time.Now())
	if status != 429 || delay != 3*time.Second || err == nil {
		t.Fatalf("status=%d delay=%v err=%v", status, delay, err)
	}
	if msg := err.Error(); strings.Contains(msg, token) || strings.Contains(msg, sub.Delivery.URL) || !strings.Contains(msg, "slow down") {
		t.Fatalf("unexpected error detail %q", msg)
	}
}
