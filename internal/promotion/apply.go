package promotion

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Promotion record states (ADR 0004 §4.3).
const (
	StatusOpen      = "open"
	StatusApplied   = "applied"
	StatusCompleted = "completed"
	StatusNoop      = "noop"
	StatusRejected  = "rejected"
	StatusConflict  = "conflict"
	StatusAborted   = "aborted"
)

// MaxIdempotencyKeyBytes bounds an apply request's idempotency key.
const MaxIdempotencyKeyBytes = 256

// ValidateIdempotencyKey enforces the apply key contract: non-empty, at most
// 256 bytes, valid UTF-8, no control characters, and no leading/trailing
// whitespace. The key is an opaque durable identity, never a secret.
func ValidateIdempotencyKey(key string) error {
	if key == "" {
		return fmt.Errorf("idempotencyKey is required")
	}
	if len(key) > MaxIdempotencyKeyBytes {
		return fmt.Errorf("idempotencyKey exceeds %d bytes", MaxIdempotencyKeyBytes)
	}
	if !utf8.ValidString(key) {
		return fmt.Errorf("idempotencyKey must be valid UTF-8")
	}
	if key != strings.TrimSpace(key) {
		return fmt.Errorf("idempotencyKey must not have leading or trailing whitespace")
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("idempotencyKey must not contain control characters")
		}
	}
	return nil
}

// PromotionID derives the deterministic promotion record id from an
// idempotency key: promo- + first 32 lowercase hex chars of
// sha256("sandman-promotion" || NUL || idempotencyKey). Key lookup therefore
// needs no separate index; a hash collision or reused key for another request
// is caught by RequestHash.
func PromotionID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("sandman-promotion\x00" + idempotencyKey))
	return "promo-" + hex.EncodeToString(sum[:])[:32]
}

// RequestIdentity is the normalized request identity hashed into requestHash.
// It excludes idempotencyKey, wall-clock time, and live-resolved source
// heads, so retrying the same command with the same key after a source branch
// moves still discovers the original outcome.
type RequestIdentity struct {
	Action                  string `json:"action"`
	Source                  string `json:"source"`
	Destination             string `json:"destination"`
	PromotionID             string `json:"promotionId"`
	ExpectedDestinationHead string `json:"expectedDestinationHead"`
	ExpectedSourceCommit    string `json:"expectedSourceCommit"`
	ExpectedPlanHash        string `json:"expectedPlanHash"`
	ValidationPolicy        string `json:"validationPolicy"`
	DownstreamPolicy        string `json:"downstreamPolicy,omitempty"`
	AllowEmpty              bool   `json:"allowEmpty"`
	OverrideActor           string `json:"overrideActor,omitempty"`
	OverrideReason          string `json:"overrideReason,omitempty"`
	ApprovalID              string `json:"approvalId,omitempty"`
	ExpectedApprovalHash    string `json:"expectedApprovalHash,omitempty"`
}

// RequestHash is the lower-case hex SHA-256 of the canonical compact JSON of
// the normalized request identity.
func RequestHash(identity RequestIdentity) (string, error) {
	b, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
