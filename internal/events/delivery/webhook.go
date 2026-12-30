package delivery

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"sandman/internal/events"
)

type Batch struct {
	SchemaVersion  int               `json:"schemaVersion"`
	SubscriptionID string            `json:"subscriptionId"`
	IdempotencyKey string            `json:"idempotencyKey"`
	Events         []events.Envelope `json:"events"`
}

// Webhook resolves credentials at send time and redacts transport errors.
type Webhook struct {
	Transport http.RoundTripper
	Resolve   func(string) (string, error)
	Secrets   func() []string
}

func (w Webhook) Redactions(resolved string, rawURL string) []string {
	var secrets []string
	if w.Secrets != nil {
		secrets = append(secrets, w.Secrets()...)
	}
	if resolved != "" {
		secrets = append(secrets, resolved)
	}
	if rawURL != "" {
		secrets = append(secrets, rawURL)
	}
	sort.Slice(secrets, func(i, j int) bool {
		if len(secrets[i]) != len(secrets[j]) {
			return len(secrets[i]) > len(secrets[j])
		}
		return secrets[i] < secrets[j]
	})
	return secrets
}

func (w Webhook) Send(sub *Subscription, batch Batch, singleEventID string, now time.Time) (int, time.Duration, error) {
	body, err := json.Marshal(batch)
	if err != nil {
		return 0, 0, err
	}
	secret := ""

	if sub.Delivery.SecretRef != "" {
		v, serr := w.Resolve(sub.Delivery.SecretRef)
		if serr != nil {
			return 0, 0, serr
		}

		secret = v
	}
	req, err := http.NewRequest(http.MethodPost, sub.Delivery.URL, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "sandman-events/1")
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req.Header.Set("X-Sandman-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	req.Header.Set("Idempotency-Key", batch.IdempotencyKey)
	req.Header.Set("X-Sandman-Subscription-Id", sub.ID)
	if singleEventID != "" {
		req.Header.Set("X-Sandman-Event-Id", singleEventID)
	}
	timeout, perr := time.ParseDuration(sub.Delivery.Timeout)
	if perr != nil || timeout <= 0 {
		timeout = 10 * time.Second
	}
	hc := &http.Client{
		Timeout:   timeout,
		Transport: w.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// Webhook redirects are never followed.
			return http.ErrUseLastResponse
		},
	}
	resp, rerr := hc.Do(req)
	if rerr != nil {
		secrets := w.Redactions(secret, sub.Delivery.URL)
		return 0, 0, fmt.Errorf("%s", events.RedactText(rerr.Error(), secrets))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var retryAfter time.Duration
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		retryAfter = parseRetryAfter(ra, now)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		secrets := w.Redactions(secret, sub.Delivery.URL)
		detail := strings.TrimSpace(events.RedactText(string(respBody), secrets))
		if len(detail) > 300 {
			detail = detail[:300] + "..."
		}
		msg := fmt.Sprintf("http status %d", resp.StatusCode)
		if detail != "" {
			msg += ": " + detail
		}
		return resp.StatusCode, retryAfter, fmt.Errorf("%s", msg)
	}
	return resp.StatusCode, retryAfter, nil
}
