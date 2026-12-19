package promotion

import (
	"strings"
	"testing"
)

func TestPromotionIDDeterministic(t *testing.T) {
	if got, want := PromotionID("idem-key-1"), "promo-999a17549fcc83448a3aa9fd116a2583"; got != want {
		t.Fatalf("PromotionID = %q, want %q", got, want)
	}
	if a, b := PromotionID("idem-key-1"), PromotionID("idem-key-1"); a != b {
		t.Fatalf("PromotionID is not deterministic: %q vs %q", a, b)
	}
	if PromotionID("idem-key-1") == PromotionID("idem-key-2") {
		t.Fatal("distinct keys produced the same promotion id")
	}
}

func TestRequestHashNormalization(t *testing.T) {
	base := RequestIdentity{
		Action:                  ActionPromote,
		Source:                  "data@staging",
		Destination:             "data@production",
		ExpectedDestinationHead: "aaaabbbbccccdddd",
		ValidationPolicy:        PolicyRequire,
	}
	hash, err := RequestHash(base)
	if err != nil {
		t.Fatal(err)
	}
	const want = "9f0fb9a17853b5cfade9733c07881aaefd30c1e1e9a95b166bcd9a5398f8f4f2"
	if hash != want {
		t.Fatalf("RequestHash = %q, want %q", hash, want)
	}
	again, err := RequestHash(base)
	if err != nil || again != hash {
		t.Fatalf("RequestHash not deterministic: %q (%v)", again, err)
	}
	mutations := []func(*RequestIdentity){
		func(r *RequestIdentity) { r.AllowEmpty = true },
		func(r *RequestIdentity) { r.ValidationPolicy = PolicyAdvisory },
		func(r *RequestIdentity) { r.ExpectedDestinationHead = "eeeeffff00001111" },
		func(r *RequestIdentity) { r.ExpectedSourceCommit = "1111222233334444" },
		func(r *RequestIdentity) { r.ExpectedPlanHash = strings.Repeat("a", 64) },
		func(r *RequestIdentity) { r.Destination = "data@release" },
		func(r *RequestIdentity) { r.Source = "data@other" },
		func(r *RequestIdentity) { r.PromotionID = "promo-x" },
		func(r *RequestIdentity) { r.Action = ActionRollback },
		func(r *RequestIdentity) { r.DownstreamPolicy = DownstreamRecompute },
		func(r *RequestIdentity) { r.DownstreamPolicy = DownstreamRestore },
	}
	for i, mutate := range mutations {
		changed := base
		mutate(&changed)
		got, err := RequestHash(changed)
		if err != nil {
			t.Fatalf("mutation %d: %v", i, err)
		}
		if got == hash {
			t.Fatalf("mutation %d did not change requestHash", i)
		}
	}
}

func TestValidateIdempotencyKey(t *testing.T) {
	for _, key := range []string{"a", "idem-key-1", strings.Repeat("a", 256), "key/with:chars+ok"} {
		if err := ValidateIdempotencyKey(key); err != nil {
			t.Errorf("ValidateIdempotencyKey(%q) = %v, want nil", key, err)
		}
	}
	for _, key := range []string{
		"",
		strings.Repeat("a", 257),
		" leading",
		"trailing ",
		"a\nb",
		"a\x00b",
		"a\x7fb",
		string([]byte{0xff, 0xfe}),
	} {
		if err := ValidateIdempotencyKey(key); err == nil {
			t.Errorf("ValidateIdempotencyKey(%q) = nil, want error", key)
		}
	}
}
