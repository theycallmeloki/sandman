package connectors

import (
	"encoding/json"
	"testing"
)

// TestSchemaHelperParity pins the declaration schema helper behavior after
// the size/schema-walk/validation split.
func TestSchemaHelperParity(t *testing.T) {
	sizes := map[string]int64{
		"0":      0,
		"1024":   1024,
		"1KiB":   1 << 10,
		"1MiB":   1 << 20,
		"10GiB":  10 << 30,
		"2MB":    2 * 1000 * 1000,
		"3K":     3 << 10,
		" 4 KiB": 4 << 10,
		"5B":     5,
		"-1":     -1,
	}
	for in, want := range sizes {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "lots", "1XB"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) unexpectedly succeeded", bad)
		}
	}

	raw := map[string]any{
		"limits": map[string]any{"maxBytes": "1MiB"},
		"source": map[string]any{
			"maxObjectBytes": "2KiB",
			"extraction":     map[string]any{"maxBytesPerCommit": "3MiB"},
		},
	}
	if err := convertSizeFields(raw); err != nil {
		t.Fatalf("convertSizeFields: %v", err)
	}
	cases := []struct {
		path string
		got  any
		want string
	}{
		{"limits.maxBytes", raw["limits"].(map[string]any)["maxBytes"], "1048576"},
		{"source.maxObjectBytes", raw["source"].(map[string]any)["maxObjectBytes"], "2048"},
		{"source.extraction.maxBytesPerCommit", raw["source"].(map[string]any)["extraction"].(map[string]any)["maxBytesPerCommit"], "3145728"},
	}
	for _, tc := range cases {
		n, ok := tc.got.(json.Number)
		if !ok || string(n) != tc.want {
			t.Errorf("%s = %#v, want json.Number(%s)", tc.path, tc.got, tc.want)
		}
	}
	if err := convertSizeFields(map[string]any{"limits": map[string]any{"maxBytes": "lots"}}); err == nil || err.path != "limits.maxBytes" {
		t.Fatalf("convertSizeFields invalid error = %+v", err)
	}

	if !isSupportedSourceType("postgres") || isSupportedSourceType("sftp") {
		t.Fatal("isSupportedSourceType parity changed")
	}
	if !isLoopbackHost("127.0.0.1") || !isLoopbackHost("localhost") || isLoopbackHost("10.0.0.1") {
		t.Fatal("isLoopbackHost parity changed")
	}
	if !isForbiddenHost("169.254.169.254") || isForbiddenHost("192.0.2.1") {
		t.Fatal("isForbiddenHost parity changed")
	}
	if !isSecretValueField("password") || isSecretValueField("host") {
		t.Fatal("isSecretValueField parity changed")
	}
}
