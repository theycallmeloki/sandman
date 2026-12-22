package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxEnrollmentTTL bounds a one-time enrollment token.
	MaxEnrollmentTTL = 15 * time.Minute

	enrollmentStatusActive  = "active"
	enrollmentStatusRevoked = "revoked"
)

// PinnedInstallation is an explicitly pinned peer installation public key.
// PublicKey is excluded from JSON; explain/audit surfaces use Fingerprint.
type PinnedInstallation struct {
	InstallationID string            `json:"installationId"`
	Fingerprint    string            `json:"fingerprint"`
	PublicKey      ed25519.PublicKey `json:"-"`
	Status         string            `json:"status"`
	PinnedAt       time.Time         `json:"pinnedAt"`
	RevokedAt      *time.Time        `json:"revokedAt,omitempty"`
	RevokedReason  string            `json:"revokedReason,omitempty"`
}

// Enrollment is an origin-side record binding a worker public key to its
// owning installation, worker ID, trust tier, labels, and capability scope.
type Enrollment struct {
	WorkerID             string            `json:"workerId"`
	InstallationID       string            `json:"installationId"`
	WorkerName           string            `json:"workerName"`
	Fingerprint          string            `json:"fingerprint"`
	PublicKey            ed25519.PublicKey `json:"-"`
	TrustTier            string            `json:"trustTier"`
	Labels               []string          `json:"labels,omitempty"`
	DeclaredCapabilities []string          `json:"declaredCapabilities,omitempty"`
	AllowedCapabilities  []string          `json:"allowedCapabilities,omitempty"`
	Status               string            `json:"status"`
	EnrolledAt           time.Time         `json:"enrolledAt"`
	TokenID              string            `json:"tokenId"`
	RevokedAt            *time.Time        `json:"revokedAt,omitempty"`
	RevokedReason        string            `json:"revokedReason,omitempty"`
}

// EnrollmentTokenRequest creates a one-time token scoped to the intended
// peer installation, worker, trust tier, labels, and allowed capabilities.
type EnrollmentTokenRequest struct {
	IssuerInstallationID  string
	SubjectInstallationID string
	WorkerName            string
	TrustTier             string
	AllowedCapabilities   []string
	Labels                []string
	TTL                   time.Duration
}

// EnrollmentToken is returned once at issue time. Secret must not be logged
// or persisted; the registry stores only its SHA-256 hash.
type EnrollmentToken struct {
	TokenID               string    `json:"tokenId"`
	Secret                string    `json:"-"`
	IssuerInstallationID  string    `json:"issuerInstallationId"`
	SubjectInstallationID string    `json:"subjectInstallationId"`
	WorkerID              string    `json:"workerId"`
	WorkerName            string    `json:"workerName"`
	TrustTier             string    `json:"trustTier"`
	AllowedCapabilities   []string  `json:"allowedCapabilities,omitempty"`
	Labels                []string  `json:"labels,omitempty"`
	IssuedAt              time.Time `json:"issuedAt"`
	ExpiresAt             time.Time `json:"expiresAt"`
}

type enrollmentTokenRecord struct {
	token        EnrollmentToken
	secretSHA256 [32]byte
	usedAt       *time.Time
}

// EnrollmentRedemption is presented by a worker proving possession of the
// token secret and its private key.
type EnrollmentRedemption struct {
	TokenID      string
	TokenSecret  string
	WorkerID     string
	PublicKey    ed25519.PublicKey
	Capabilities []string
	Signature    []byte
}

// TrustRegistry holds explicitly pinned peer installations, one-time
// enrollment tokens, and enrolled federated workers. It is in-memory only.
type TrustRegistry struct {
	mu            sync.Mutex
	now           func() time.Time
	entropy       io.Reader
	tokenSeq      int
	installations map[string]*PinnedInstallation
	tokens        map[string]*enrollmentTokenRecord
	enrollments   map[string]*Enrollment
	revocations   []RevocationRecord
}

// RevocationRecord is a value-free revocation audit entry.
type RevocationRecord struct {
	Kind      string    `json:"kind"`
	SubjectID string    `json:"subjectId"`
	Reason    string    `json:"reason,omitempty"`
	At        time.Time `json:"at"`
}

// NewTrustRegistry builds a registry with an injectable clock and entropy
// source. Nil selects time.Now and crypto/rand.
func NewTrustRegistry(now func() time.Time, entropy io.Reader) *TrustRegistry {
	if now == nil {
		now = time.Now
	}
	if entropy == nil {
		entropy = rand.Reader
	}
	return &TrustRegistry{
		now:           now,
		entropy:       entropy,
		installations: map[string]*PinnedInstallation{},
		tokens:        map[string]*enrollmentTokenRecord{},
		enrollments:   map[string]*Enrollment{},
	}
}

func (t *TrustRegistry) clock() time.Time {
	if t.now == nil {
		return time.Now()
	}
	return t.now()
}

// PinInstallation explicitly pins a peer installation key. The installation
// ID must match the key; re-pinning a different key requires revoking the old
// record first.
func (t *TrustRegistry) PinInstallation(installationID string, pub ed25519.PublicKey) (PinnedInstallation, error) {
	derived, err := InstallationIDForPublicKey(pub)
	if err != nil {
		return PinnedInstallation{}, err
	}
	if installationID == "" {
		installationID = derived
	}
	if installationID != derived {
		return PinnedInstallation{}, errCode(CodeIdentityInvalid, "installation id does not match public key", "installationId")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if prev, ok := t.installations[installationID]; ok {
		if prev.Fingerprint == KeyFingerprint(pub) {
			return *prev, nil
		}
		return PinnedInstallation{}, errCode(CodeEnrollmentConflict, "installation id already pinned to a different key; revoke before re-enrollment", "installationId")
	}
	rec := &PinnedInstallation{
		InstallationID: installationID,
		Fingerprint:    KeyFingerprint(pub),
		PublicKey:      append(ed25519.PublicKey(nil), pub...),
		Status:         enrollmentStatusActive,
		PinnedAt:       t.clock().UTC(),
	}
	t.installations[installationID] = rec
	return *rec, nil
}

// RevokeInstallation marks a pinned peer revoked. New handshakes, leases,
// and renewals fail closed against it.
func (t *TrustRegistry) RevokeInstallation(installationID, reason string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	rec, ok := t.installations[installationID]
	if !ok {
		return errCode(CodeTrustNotPinned, "installation is not pinned", "installationId")
	}
	if rec.Status == enrollmentStatusRevoked {
		return nil
	}
	now := t.clock().UTC()
	rec.Status = enrollmentStatusRevoked
	rec.RevokedAt = &now
	rec.RevokedReason = reason
	t.revocations = append(t.revocations, RevocationRecord{Kind: "installation", SubjectID: installationID, Reason: reason, At: now})
	return nil
}

// Installation returns a safe copy of a pinned installation record.
func (t *TrustRegistry) Installation(installationID string) (PinnedInstallation, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rec, ok := t.installations[installationID]
	if !ok {
		return PinnedInstallation{}, false
	}
	return clonePinned(*rec), true
}

func clonePinned(p PinnedInstallation) PinnedInstallation {
	p.PublicKey = append(ed25519.PublicKey(nil), p.PublicKey...)
	if p.RevokedAt != nil {
		v := *p.RevokedAt
		p.RevokedAt = &v
	}
	return p
}

// IssueEnrollmentToken creates a one-time, short-lived enrollment token. The
// subject installation must already be pinned and active.
func (t *TrustRegistry) IssueEnrollmentToken(req EnrollmentTokenRequest) (EnrollmentToken, error) {
	if strings.TrimSpace(req.IssuerInstallationID) == "" {
		return EnrollmentToken{}, errCode(CodeInvalidRequest, "issuer installation id is required", "issuerInstallationId")
	}
	if strings.TrimSpace(req.SubjectInstallationID) == "" {
		return EnrollmentToken{}, errCode(CodeInvalidRequest, "subject installation id is required", "subjectInstallationId")
	}
	if err := ValidateWorkerName(req.WorkerName); err != nil {
		return EnrollmentToken{}, err
	}
	if err := validateFederatedTrustTier(req.TrustTier); err != nil {
		return EnrollmentToken{}, err
	}
	if req.TTL <= 0 || req.TTL > MaxEnrollmentTTL {
		return EnrollmentToken{}, errCode(CodeInvalidRequest, fmt.Sprintf("enrollment ttl must be > 0 and <= %s", MaxEnrollmentTTL), "ttl")
	}
	workerID, err := MakeWorkerID(req.SubjectInstallationID, req.WorkerName)
	if err != nil {
		return EnrollmentToken{}, err
	}
	for i, c := range req.AllowedCapabilities {
		if strings.TrimSpace(c) == "" {
			return EnrollmentToken{}, errCode(CodeInvalidRequest, "allowed capability must be non-empty", fmt.Sprintf("allowedCapabilities[%d]", i))
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	pinned, ok := t.installations[req.SubjectInstallationID]
	if !ok {
		return EnrollmentToken{}, errCode(CodeTrustNotPinned, "subject installation is not pinned", "subjectInstallationId")
	}
	if pinned.Status != enrollmentStatusActive {
		return EnrollmentToken{}, errCode(CodeRevoked, "subject installation is revoked", "subjectInstallationId")
	}
	secretRaw := make([]byte, 32)
	if _, err := io.ReadFull(t.entropy, secretRaw); err != nil {
		return EnrollmentToken{}, fmt.Errorf("federation: generate enrollment secret: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(secretRaw)
	now := t.clock().UTC()
	t.tokenSeq++
	tok := EnrollmentToken{
		TokenID:               fmt.Sprintf("fenroll-%06d", t.tokenSeq),
		Secret:                secret,
		IssuerInstallationID:  req.IssuerInstallationID,
		SubjectInstallationID: req.SubjectInstallationID,
		WorkerID:              workerID,
		WorkerName:            req.WorkerName,
		TrustTier:             req.TrustTier,
		AllowedCapabilities:   sortedUnique(req.AllowedCapabilities),
		Labels:                sortedUnique(req.Labels),
		IssuedAt:              now,
		ExpiresAt:             now.Add(req.TTL),
	}
	t.tokens[tok.TokenID] = &enrollmentTokenRecord{
		token:        tok,
		secretSHA256: sha256.Sum256([]byte(secret)),
	}
	tok.Secret = secret
	return tok, nil
}

// RedeemEnrollment verifies a one-time token and the worker's proof of
// possession, then records the worker enrollment. Tokens are single-use and
// expire if unused.
func (t *TrustRegistry) RedeemEnrollment(req EnrollmentRedemption) (Enrollment, error) {
	if req.TokenID == "" || req.TokenSecret == "" || req.WorkerID == "" {
		return Enrollment{}, errCode(CodeEnrollmentTokenInvalid, "token id, secret, and worker id are required", "enrollment")
	}
	if len(req.PublicKey) != ed25519.PublicKeySize {
		return Enrollment{}, errCode(CodeIdentityInvalid, "worker public key is invalid", "publicKey")
	}
	if !VerifySignature(req.PublicKey, enrollmentSignMessage(req.TokenID, req.WorkerID, req.PublicKey), req.Signature) {
		return Enrollment{}, errCode(CodeSignatureInvalid, "worker enrollment proof signature is invalid", "signature")
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	rec, ok := t.tokens[req.TokenID]
	if !ok {
		return Enrollment{}, errCode(CodeEnrollmentTokenInvalid, "enrollment token is unknown", "tokenId")
	}
	now := t.clock().UTC()
	gotHash := sha256.Sum256([]byte(req.TokenSecret))
	if subtle.ConstantTimeCompare(gotHash[:], rec.secretSHA256[:]) != 1 {
		return Enrollment{}, errCode(CodeEnrollmentTokenInvalid, "enrollment token does not match", "tokenSecret")
	}
	if rec.usedAt != nil {
		return Enrollment{}, errCode(CodeEnrollmentTokenUsed, "enrollment token was already used", "tokenId")
	}
	if !now.Before(rec.token.ExpiresAt) {
		return Enrollment{}, errCode(CodeEnrollmentTokenExpired, "enrollment token has expired", "tokenId")
	}
	if req.WorkerID != rec.token.WorkerID {
		return Enrollment{}, errCode(CodeEnrollmentTokenInvalid, "enrollment token is scoped to a different worker", "workerId")
	}
	pinned, ok := t.installations[rec.token.SubjectInstallationID]
	if !ok {
		return Enrollment{}, errCode(CodeTrustNotPinned, "subject installation is not pinned", "subjectInstallationId")
	}
	if pinned.Status != enrollmentStatusActive {
		return Enrollment{}, errCode(CodeRevoked, "subject installation is revoked", "subjectInstallationId")
	}
	allowed := make(map[string]bool, len(rec.token.AllowedCapabilities))
	for _, c := range rec.token.AllowedCapabilities {
		allowed[c] = true
	}
	for _, c := range req.Capabilities {
		if !allowed[c] {
			return Enrollment{}, errCode(CodeEnrollmentCapDenied, fmt.Sprintf("capability %q is outside the enrollment token scope", c), "capabilities")
		}
	}
	if prev, exists := t.enrollments[req.WorkerID]; exists && prev.Status == enrollmentStatusActive {
		return Enrollment{}, errCode(CodeEnrollmentConflict, "worker already has an active enrollment; revoke it before re-enrollment", "workerId")
	}
	tok := rec.token
	used := now
	rec.usedAt = &used
	enr := &Enrollment{
		WorkerID:             req.WorkerID,
		InstallationID:       rec.token.SubjectInstallationID,
		WorkerName:           rec.token.WorkerName,
		Fingerprint:          WorkerFingerprint(req.PublicKey),
		PublicKey:            append(ed25519.PublicKey(nil), req.PublicKey...),
		TrustTier:            rec.token.TrustTier,
		Labels:               append([]string(nil), rec.token.Labels...),
		DeclaredCapabilities: sortedUnique(req.Capabilities),
		AllowedCapabilities:  append([]string(nil), rec.token.AllowedCapabilities...),
		Status:               enrollmentStatusActive,
		EnrolledAt:           now,
		TokenID:              tok.TokenID,
	}
	t.enrollments[req.WorkerID] = enr
	return cloneEnrollment(*enr), nil
}

// RevokeWorker revokes an enrollment. Revocation blocks new placement and
// lease renewal; lease expiry bounds in-flight work.
func (t *TrustRegistry) RevokeWorker(workerID, reason string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	enr, ok := t.enrollments[workerID]
	if !ok {
		return errCode(CodeEnrollmentMissing, "worker enrollment is missing", "workerId")
	}
	if enr.Status == enrollmentStatusRevoked {
		return nil
	}
	now := t.clock().UTC()
	enr.Status = enrollmentStatusRevoked
	enr.RevokedAt = &now
	enr.RevokedReason = reason
	t.revocations = append(t.revocations, RevocationRecord{Kind: "worker", SubjectID: workerID, Reason: reason, At: now})
	return nil
}

// Enrollment returns a safe copy of an enrollment.
func (t *TrustRegistry) Enrollment(workerID string) (Enrollment, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	enr, ok := t.enrollments[workerID]
	if !ok {
		return Enrollment{}, false
	}
	return cloneEnrollment(*enr), true
}

func cloneEnrollment(e Enrollment) Enrollment {
	e.PublicKey = append(ed25519.PublicKey(nil), e.PublicKey...)
	e.Labels = append([]string(nil), e.Labels...)
	e.DeclaredCapabilities = append([]string(nil), e.DeclaredCapabilities...)
	e.AllowedCapabilities = append([]string(nil), e.AllowedCapabilities...)
	if e.RevokedAt != nil {
		v := *e.RevokedAt
		e.RevokedAt = &v
	}
	return e
}

// Revocations returns value-free revocation records in append order.
func (t *TrustRegistry) Revocations() []RevocationRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]RevocationRecord(nil), t.revocations...)
}

// ListEnrollments returns enrollments sorted by worker ID.
func (t *TrustRegistry) ListEnrollments() []Enrollment {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Enrollment, 0, len(t.enrollments))
	for _, e := range t.enrollments {
		out = append(out, cloneEnrollment(*e))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WorkerID < out[j].WorkerID })
	return out
}

func validateFederatedTrustTier(tier string) error {
	switch tier {
	case TrustTierManaged, TrustTierUntrusted:
		return nil
	case TrustTierLocal:
		return errCode(CodeTrustTierNotAllowed, "local trust tier is not federated and cannot be enrolled", "trustTier")
	default:
		return errCode(CodeTrustTierNotAllowed, "unknown trust tier", "trustTier")
	}
}

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		c := strings.TrimSpace(raw)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}
