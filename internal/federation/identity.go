package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// Stable structured refusal / failure codes. They are persisted in placement
// decisions, lease records, and reconciliation outcomes so operators and
// tests do not depend on free-form error strings.
const (
	CodeOK                     = ""
	CodeInvalidRequest         = "invalid_request"
	CodeIdentityInvalid        = "identity_invalid"
	CodeTrustNotPinned         = "trust_not_pinned"
	CodeSignatureInvalid       = "signature_invalid"
	CodeEnrollmentMissing      = "enrollment_missing"
	CodeEnrollmentRevoked      = "enrollment_revoked"
	CodeEnrollmentExpired      = "enrollment_expired"
	CodeEnrollmentConflict     = "enrollment_conflict"
	CodeEnrollmentTokenInvalid = "enrollment_token_invalid"
	CodeEnrollmentTokenUsed    = "enrollment_token_used"
	CodeEnrollmentTokenExpired = "enrollment_token_expired"
	CodeEnrollmentCapDenied    = "enrollment_capability_denied"
	CodeRevoked                = "revoked"
	CodeProtocolIncompatible   = "protocol_incompatible"
	CodeCapabilityMissing      = "capability_missing"
	CodeCapabilityIncompatible = "capability_incompatible"
	CodeCapabilityStale        = "capability_stale"
	CodeTrustTierNotAllowed    = "trust_tier_not_allowed"
	CodeDataClassUnknown       = "data_class_unknown"
	CodeDataClassNotAllowed    = "data_class_not_allowed"
	CodeResidencyNotAllowed    = "residency_not_allowed"
	CodeGrantMissing           = "grant_missing"
	CodeGrantExpired           = "grant_expired"
	CodeGrantRevoked           = "grant_revoked"
	CodeGrantScopeDenied       = "grant_scope_denied"
	CodeOfferMissing           = "offer_missing"
	CodeOfferExpired           = "offer_expired"
	CodeOfferRevoked           = "offer_revoked"
	CodeOfferScopeDenied       = "offer_scope_denied"
	CodeHeartbeatStale         = "heartbeat_stale"
	CodeDrained                = "drained"
	CodeDisabled               = "disabled"
	CodeSecretDeliveryDenied   = "secret_delivery_denied"
	CodeHostPathDenied         = "host_path_denied"
	CodeResourceLimitExceeded  = "resource_limit_exceeded"
	CodeTransferLimitExceeded  = "transfer_limit_exceeded"
	CodeCapacityUnavailable    = "capacity_unavailable"
	CodeUnplaceable            = "unplaceable"
	CodeOriginQuotaRefused     = "origin_quota_refused"
	CodeOriginQuotaQueued      = "origin_quota_queued"
	CodeProviderQuotaRefused   = "provider_quota_refused"
	CodeProviderQuotaQueued    = "provider_quota_queued"
	CodeQuotaStateFull         = "quota_state_full"
	CodeIdempotencyConflict    = "idempotency_conflict"
	CodeStaleFencingToken      = "stale_fencing_token"
	CodeFencingTokenConflict   = "fencing_token_conflict"
	CodeLeaseExpired           = "lease_expired"
	CodeLeaseNotActive         = "lease_not_active"
	CodeLeaseSuperseded        = "lease_superseded"
	CodeLeaseCancelled         = "lease_cancelled"
	CodeLeaseFailed            = "lease_failed"
	CodeLeaseCompleted         = "lease_completed"
	CodeLeaseTTLExceeded       = "lease_ttl_exceeded"
	CodeDeadlineExceeded       = "deadline_exceeded"
	CodeClockSkewExceeded      = "clock_skew_exceeded"
	CodeUnknownLease           = "unknown_lease"
	CodeUnknownOutcome         = "unknown_outcome"
	CodeProviderUnreachable    = "provider_unreachable"
	CodeWorkerLost             = "worker_lost"
	CodeWorkerHeartbeatStale   = "worker_heartbeat_stale"
	CodeOutputDigestMismatch   = "output_digest_mismatch"
	CodeOutputSizeMismatch     = "output_size_mismatch"
	CodeOutputPathInvalid      = "output_path_invalid"
	CodeOutputUnbounded        = "output_unbounded"
	CodeDuplicateOutputPath    = "duplicate_output_path"
	CodeRetryNotAllowed        = "retry_not_allowed"
	CodeFederationDisabled     = "federation_disabled"
	CodeExitNonZero            = "exit_nonzero"
	CodeFenceStateFull         = "fence_state_full"
)

// Error is a structured federation refusal/failure. Code is stable; Message
// is operator-facing and must never contain secret values or private
// addresses.
type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Field   string         `json:"field,omitempty"`
	Quota   *QuotaDecision `json:"quota,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Field != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Message, e.Field)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func errCode(code, msg, field string) *Error {
	return &Error{Code: code, Message: msg, Field: field}
}

// CodeOf returns the stable refusal code of err, or CodeInvalidRequest for
// an unstructured error.
func CodeOf(err error) string {
	if err == nil {
		return CodeOK
	}
	if fe, ok := err.(*Error); ok {
		return fe.Code
	}
	return CodeInvalidRequest
}

const (
	enrollSignDomain     = "sandman-federation-enrollment-v1"
	leaseSignDomain      = "sandman-federation-lease-v1"
	acceptSignDomain     = "sandman-federation-lease-accept-v1"
	renewSignDomain      = "sandman-federation-renew-v1"
	renewRespSignDomain  = "sandman-federation-renew-response-v1"
	statusSignDomain     = "sandman-federation-status-v1"
	cancelSignDomain     = "sandman-federation-cancel-v1"
	installationIDTag    = "finst_"
	workerFingerprintTag = "wfp_"
)

// KeyPair is an in-memory Ed25519 installation or worker identity. NewKeyPair
// uses the OS CSPRNG. Private key bytes are never serialized by this package
// and are excluded from all explain/audit/decision structures.
type KeyPair struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

// NewKeyPair generates a fresh Ed25519 key pair.
func NewKeyPair() (*KeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("federation: generate identity key: %w", err)
	}
	return &KeyPair{pub: append(ed25519.PublicKey(nil), pub...), priv: append(ed25519.PrivateKey(nil), priv...)}, nil
}

// NewKeyPairFromSeed derives a deterministic Ed25519 key pair from a 32-byte
// seed. It exists for deterministic test fixtures and fake peers; production
// identities must use NewKeyPair and an operator-managed key store.
func NewKeyPairFromSeed(seed []byte) (*KeyPair, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("federation: seed must be %d bytes, got %d", ed25519.SeedSize, len(seed))
	}
	priv := ed25519.NewKeyFromSeed(append([]byte(nil), seed...))
	pub := priv.Public().(ed25519.PublicKey)
	return &KeyPair{pub: append(ed25519.PublicKey(nil), pub...), priv: append(ed25519.PrivateKey(nil), priv...)}, nil
}

// PublicKey returns a copy of the public key.
func (k *KeyPair) PublicKey() ed25519.PublicKey {
	if k == nil {
		return nil
	}
	return append(ed25519.PublicKey(nil), k.pub...)
}

// Fingerprint returns the canonical SHA-256 fingerprint of the public key.
func (k *KeyPair) Fingerprint() string {
	if k == nil {
		return ""
	}
	return KeyFingerprint(k.pub)
}

// Sign signs msg with the private key.
func (k *KeyPair) Sign(msg []byte) []byte {
	if k == nil || len(k.priv) != ed25519.PrivateKeySize {
		return nil
	}
	return ed25519.Sign(k.priv, msg)
}

// VerifySignature verifies a signature under pub.
func VerifySignature(pub ed25519.PublicKey, msg, sig []byte) bool {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, msg, sig)
}

// KeyFingerprint returns a stable, value-free fingerprint for logging,
// explain, and audit. It never exposes raw key bytes.
func KeyFingerprint(pub ed25519.PublicKey) string {
	if len(pub) != ed25519.PublicKeySize {
		return ""
	}
	h := sha256.Sum256(pub)
	return "sha256:" + hex.EncodeToString(h[:])
}

// WorkerFingerprint returns the fingerprint label used for enrolled worker
// identity records.
func WorkerFingerprint(pub ed25519.PublicKey) string {
	if len(pub) != ed25519.PublicKeySize {
		return ""
	}
	h := sha256.Sum256(pub)
	return workerFingerprintTag + hex.EncodeToString(h[:16])
}

// InstallationIDForPublicKey derives the stable installation identity from a
// public key. Hostnames and registration names are never identities.
func InstallationIDForPublicKey(pub ed25519.PublicKey) (string, error) {
	if len(pub) != ed25519.PublicKeySize {
		return "", errCode(CodeIdentityInvalid, "installation public key is invalid", "publicKey")
	}
	h := sha256.Sum256(append([]byte("sandman-installation-v1\x00"), pub...))
	return installationIDTag + hex.EncodeToString(h[:16]), nil
}

// ValidateWorkerName checks a worker name within an owning installation.
func ValidateWorkerName(name string) error {
	if name == "" || len(name) > 128 || strings.ContainsAny(name, "/\\\x00\r\n\t ") {
		return errCode(CodeInvalidRequest, "worker name is empty or contains unsafe characters", "workerName")
	}
	return nil
}

// MakeWorkerID builds the namespaced worker identity <installationID>/<name>.
func MakeWorkerID(installationID, name string) (string, error) {
	if !strings.HasPrefix(installationID, installationIDTag) || len(installationID) <= len(installationIDTag) {
		return "", errCode(CodeIdentityInvalid, "installation id is invalid", "installationId")
	}
	if err := ValidateWorkerName(name); err != nil {
		return "", err
	}
	return installationID + "/" + name, nil
}

func encodeKey(pub ed25519.PublicKey) string {
	return base64.RawURLEncoding.EncodeToString(pub)
}

func enrollmentSignMessage(tokenID, workerID string, pub ed25519.PublicKey) []byte {
	return []byte(enrollSignDomain + "\x00" + tokenID + "\x00" + workerID + "\x00" + encodeKey(pub))
}

// signJSON signs a domain-separated JSON-encoded value. Callers pass values
// with deterministic field ordering (structs) and no map fields whose
// ordering could vary.
func signJSON(k *KeyPair, domain string, v any) ([]byte, error) {
	raw, err := jsonMarshalCanonical(v)
	if err != nil {
		return nil, err
	}
	msg := append([]byte(domain+"\x00"), raw...)
	return k.Sign(msg), nil
}

func verifyJSON(pub ed25519.PublicKey, domain string, v any, sig []byte) bool {
	raw, err := jsonMarshalCanonical(v)
	if err != nil {
		return false
	}
	msg := append([]byte(domain+"\x00"), raw...)
	return VerifySignature(pub, msg, sig)
}
