package events

import (
	"strings"
	"testing"
)

func TestRedactionSensitiveKeysAndPrefixedParams(t *testing.T) {
	in := "client_secret=client-secret-1 privateKey: pk-2 passphrase=hunter2 signing_key=sig-3 my_token=tok-4 " +
		"Authorization: Bearer bearer-5 https://user:pass@example.test/hook tokenizer=keep"
	out := RedactText(in, nil)
	for _, leak := range []string{"client-secret-1", "pk-2", "hunter2", "sig-3", "tok-4", "bearer-5", "user:pass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("redacted text leaked %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") || !strings.Contains(out, "tokenizer=keep") {
		t.Fatalf("redacted text = %s", out)
	}
	val := RedactValue(map[string]any{
		"privateKey":    "pk-raw",
		"signingKey":    "sig-raw",
		"passphrase":    "pass-raw",
		"clientSecret":  "client-raw",
		"safe":          "ok",
		"nested":        []any{map[string]any{"accessToken": "tok-raw", "value": "keep-me"}},
		"authorization": "Bearer raw",
	}, nil)
	m := val.(map[string]any)
	for _, key := range []string{"privateKey", "signingKey", "passphrase", "clientSecret", "authorization"} {
		if m[key] != Redacted {
			t.Fatalf("sensitive key %s = %#v, want redacted", key, m[key])
		}
	}
	if m["safe"] != "ok" {
		t.Fatalf("safe value changed: %#v", m["safe"])
	}
	nested := m["nested"].([]any)[0].(map[string]any)
	if nested["accessToken"] != Redacted {
		t.Fatalf("nested accessToken = %#v", nested["accessToken"])
	}
	if nested["value"] != "keep-me" {
		t.Fatalf("nested value = %#v", nested["value"])
	}
}
