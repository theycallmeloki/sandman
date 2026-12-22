package federation

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"time"
)

// Lease states shared by origin and provider records.
const (
	LeaseStateIntent       = "intent"
	LeaseStateActive       = "active"
	LeaseStateUnreconciled = "unreconciled"
	LeaseStateCompleted    = "completed"
	LeaseStateFailed       = "failed"
	LeaseStateKilled       = "killed"
	LeaseStateCancelled    = "cancelled"
	LeaseStateExpired      = "expired"
	LeaseStateSuperseded   = "superseded"
)

// LeaseTerminal reports whether a lease state is terminal.
func LeaseTerminal(state string) bool {
	switch state {
	case LeaseStateCompleted, LeaseStateFailed, LeaseStateKilled, LeaseStateCancelled, LeaseStateExpired, LeaseStateSuperseded:
		return true
	}
	return false
}

// LeaseRequest is the origin-signed dispatch envelope. It carries exact
// input digest references (never broad credentials or secret values).
type LeaseRequest struct {
	SchemaVersion          int             `json:"schemaVersion"`
	LeaseID                string          `json:"leaseId"`
	IdempotencyKey         string          `json:"idempotencyKey"`
	JobID                  string          `json:"jobId"`
	Pipeline               string          `json:"pipeline"`
	Attempt                int             `json:"attempt"`
	DatumID                string          `json:"datumId"`
	FencingToken           uint64          `json:"fencingToken"`
	PlanHash               string          `json:"planHash"`
	Inputs                 []InputDigest   `json:"inputs,omitempty"`
	Resource               ResourceRequest `json:"resource"`
	Requirement            Requirement     `json:"requirement"`
	Deadline               time.Time       `json:"deadline"`
	LeaseTTL               time.Duration   `json:"leaseTtl"`
	IssuedAt               time.Time       `json:"issuedAt"`
	ExpiresAt              time.Time       `json:"expiresAt"`
	TrustTier              string          `json:"trustTier"`
	DataClass              string          `json:"dataClass"`
	Residency              string          `json:"residency,omitempty"`
	Tenant                 string          `json:"tenant,omitempty"`
	Workspace              string          `json:"workspace,omitempty"`
	Environment            string          `json:"environment,omitempty"`
	Project                string          `json:"project,omitempty"`
	OriginInstallationID   string          `json:"originInstallationId"`
	ProviderInstallationID string          `json:"providerInstallationId"`
	WorkerID               string          `json:"workerId"`
	OriginFingerprint      string          `json:"originFingerprint"`
	ProviderFingerprint    string          `json:"providerFingerprint"`
	WorkerFingerprint      string          `json:"workerFingerprint"`
	GrantID                string          `json:"grantId"`
	OfferID                string          `json:"offerId"`
	CapabilityConstraints  []string        `json:"capabilityConstraints,omitempty"`
	NegotiatedCapabilities []string        `json:"negotiatedCapabilities,omitempty"`
	SandboxClass           string          `json:"sandboxClass,omitempty"`
	GPUIsolation           string          `json:"gpuIsolation,omitempty"`
	SecretDeliveryMode     string          `json:"secretDeliveryMode"`
	ImageDigest            string          `json:"imageDigest,omitempty"`
}

// SignedLeaseRequest binds a LeaseRequest to the origin installation key.
type SignedLeaseRequest struct {
	Request           LeaseRequest `json:"request"`
	OriginFingerprint string       `json:"originFingerprint"`
	Signature         []byte       `json:"signature"`
}

func signLeaseRequest(k *KeyPair, req LeaseRequest) (SignedLeaseRequest, error) {
	if k == nil {
		return SignedLeaseRequest{}, errCode(CodeIdentityInvalid, "origin signing identity is missing", "origin")
	}
	sig, err := signJSON(k, leaseSignDomain, req)
	if err != nil {
		return SignedLeaseRequest{}, err
	}
	return SignedLeaseRequest{Request: req, OriginFingerprint: k.Fingerprint(), Signature: sig}, nil
}

func (s SignedLeaseRequest) verify(pub ed25519.PublicKey) bool {
	if KeyFingerprint(pub) != s.OriginFingerprint {
		return false
	}
	return verifyJSON(pub, leaseSignDomain, s.Request, s.Signature)
}

// LeaseAcceptance is the provider-signed acceptance returned for an
// idempotency-compatible duplicate or a new lease.
type LeaseAcceptance struct {
	SchemaVersion          int            `json:"schemaVersion"`
	LeaseID                string         `json:"leaseId"`
	IdempotencyKey         string         `json:"idempotencyKey"`
	FencingToken           uint64         `json:"fencingToken"`
	OriginInstallationID   string         `json:"originInstallationId"`
	ProviderInstallationID string         `json:"providerInstallationId"`
	WorkerID               string         `json:"workerId"`
	State                  string         `json:"state"`
	AcceptedAt             time.Time      `json:"acceptedAt"`
	ExpiresAt              time.Time      `json:"expiresAt"`
	RenewBy                time.Time      `json:"renewBy"`
	Deadline               time.Time      `json:"deadline"`
	AllocatedGPUs          []string       `json:"allocatedGpus,omitempty"`
	QuotaDecision          *QuotaDecision `json:"quotaDecision,omitempty"`
	CapabilityConstraints  []string       `json:"capabilityConstraints,omitempty"`
	SandboxClass           string         `json:"sandboxClass,omitempty"`
	GPUIsolation           string         `json:"gpuIsolation,omitempty"`
	Reason                 string         `json:"reason,omitempty"`
	Code                   string         `json:"code,omitempty"`
}

// SignedLeaseAcceptance binds acceptance to the provider installation key.
type SignedLeaseAcceptance struct {
	Acceptance          LeaseAcceptance `json:"acceptance"`
	ProviderFingerprint string          `json:"providerFingerprint"`
	Signature           []byte          `json:"signature"`
}

func signLeaseAcceptance(k *KeyPair, acc LeaseAcceptance) (SignedLeaseAcceptance, error) {
	sig, err := signJSON(k, acceptSignDomain, acc)
	if err != nil {
		return SignedLeaseAcceptance{}, err
	}
	return SignedLeaseAcceptance{Acceptance: acc, ProviderFingerprint: k.Fingerprint(), Signature: sig}, nil
}

func (s SignedLeaseAcceptance) verify(pub ed25519.PublicKey) bool {
	if KeyFingerprint(pub) != s.ProviderFingerprint {
		return false
	}
	return verifyJSON(pub, acceptSignDomain, s.Acceptance, s.Signature)
}

// RenewLeaseRequest is the origin-signed lease renewal/heartbeat request.
type RenewLeaseRequest struct {
	LeaseID                string    `json:"leaseId"`
	FencingToken           uint64    `json:"fencingToken"`
	OriginInstallationID   string    `json:"originInstallationId"`
	ProviderInstallationID string    `json:"providerInstallationId"`
	WorkerID               string    `json:"workerId"`
	RequestedAt            time.Time `json:"requestedAt"`
}

// SignedRenewLeaseRequest binds renewal to the origin installation key.
type SignedRenewLeaseRequest struct {
	Request   RenewLeaseRequest `json:"request"`
	Signature []byte            `json:"signature"`
}

func signRenewRequest(k *KeyPair, req RenewLeaseRequest) (SignedRenewLeaseRequest, error) {
	sig, err := signJSON(k, renewSignDomain, req)
	if err != nil {
		return SignedRenewLeaseRequest{}, err
	}
	return SignedRenewLeaseRequest{Request: req, Signature: sig}, nil
}

func (s SignedRenewLeaseRequest) verify(pub ed25519.PublicKey) bool {
	return verifyJSON(pub, renewSignDomain, s.Request, s.Signature)
}

// LeaseRenewal is the provider's signed renewal outcome. Draining reports
// administrative drain state without extending beyond the absolute deadline.
type LeaseRenewal struct {
	LeaseID      string    `json:"leaseId"`
	FencingToken uint64    `json:"fencingToken"`
	State        string    `json:"state"`
	ExpiresAt    time.Time `json:"expiresAt"`
	RenewBy      time.Time `json:"renewBy"`
	Draining     bool      `json:"draining,omitempty"`
	OfferRevoked bool      `json:"offerRevoked,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Code         string    `json:"code,omitempty"`
}

// SignedLeaseRenewal binds renewal to the provider installation key.
type SignedLeaseRenewal struct {
	Renewal             LeaseRenewal `json:"renewal"`
	ProviderFingerprint string       `json:"providerFingerprint"`
	Signature           []byte       `json:"signature"`
}

func signLeaseRenewal(k *KeyPair, r LeaseRenewal) (SignedLeaseRenewal, error) {
	sig, err := signJSON(k, renewRespSignDomain, r)
	if err != nil {
		return SignedLeaseRenewal{}, err
	}
	return SignedLeaseRenewal{Renewal: r, ProviderFingerprint: k.Fingerprint(), Signature: sig}, nil
}

func (s SignedLeaseRenewal) verify(pub ed25519.PublicKey) bool {
	if KeyFingerprint(pub) != s.ProviderFingerprint {
		return false
	}
	return verifyJSON(pub, renewRespSignDomain, s.Renewal, s.Signature)
}

// OutputFile is one returned output. Content is bounded by the offer/profile
// transfer limits and verified by the origin against Digest and SizeBytes.
type OutputFile struct {
	Path      string `json:"path"`
	Digest    string `json:"digest"`
	SizeBytes int64  `json:"sizeBytes"`
	Content   []byte `json:"content,omitempty"`
}

// ProviderUsage is provider-reported resource observation; the origin never
// treats it as independent proof.
type ProviderUsage struct {
	CPUMillis      int64 `json:"cpuMillis,omitempty"`
	MemoryBytes    int64 `json:"memoryBytes,omitempty"`
	DiskBytes      int64 `json:"diskBytes,omitempty"`
	GPUs           int   `json:"gpus,omitempty"`
	DurationMillis int64 `json:"durationMillis,omitempty"`
}

// ResultPayload is the bounded execution result returned by a provider.
type ResultPayload struct {
	ExitCode     int           `json:"exitCode"`
	Reason       string        `json:"reason,omitempty"`
	Outputs      []OutputFile  `json:"outputs,omitempty"`
	LogTail      string        `json:"logTail,omitempty"`
	LogTruncated bool          `json:"logTruncated,omitempty"`
	ImageDigest  string        `json:"imageDigest,omitempty"`
	Usage        ProviderUsage `json:"usage,omitempty"`
	StartedAt    time.Time     `json:"startedAt,omitempty"`
	FinishedAt   time.Time     `json:"finishedAt,omitempty"`
}

// VerifiedResult is the origin-side verification outcome. Outputs are cleared
// when verification fails so partial or unverified bytes are never published.
type VerifiedResult struct {
	Accepted      bool          `json:"accepted"`
	Code          string        `json:"code,omitempty"`
	Message       string        `json:"message,omitempty"`
	Outputs       []OutputFile  `json:"outputs,omitempty"`
	OutputDigests []string      `json:"outputDigests,omitempty"`
	TotalBytes    int64         `json:"totalBytes,omitempty"`
	LogTail       string        `json:"logTail,omitempty"`
	LogTruncated  bool          `json:"logTruncated,omitempty"`
	ImageDigest   string        `json:"imageDigest,omitempty"` // observation only
	Usage         ProviderUsage `json:"usage,omitempty"`
	ExitCode      int           `json:"exitCode"`
	VerifiedAt    time.Time     `json:"verifiedAt"`
}

// ProviderLeaseStatus is the signed provider record answering status,
// reconciliation, and duplicate-dispatch queries.
type ProviderLeaseStatus struct {
	SchemaVersion          int            `json:"schemaVersion"`
	LeaseID                string         `json:"leaseId"`
	IdempotencyKey         string         `json:"idempotencyKey"`
	JobID                  string         `json:"jobId"`
	Attempt                int            `json:"attempt"`
	DatumID                string         `json:"datumId"`
	FencingToken           uint64         `json:"fencingToken"`
	OriginInstallationID   string         `json:"originInstallationId"`
	ProviderInstallationID string         `json:"providerInstallationId"`
	WorkerID               string         `json:"workerId"`
	State                  string         `json:"state"`
	Reason                 string         `json:"reason,omitempty"`
	Code                   string         `json:"code,omitempty"`
	AcceptedAt             time.Time      `json:"acceptedAt"`
	ExpiresAt              time.Time      `json:"expiresAt"`
	RenewedAt              *time.Time     `json:"renewedAt,omitempty"`
	Deadline               time.Time      `json:"deadline"`
	AllocatedGPUs          []string       `json:"allocatedGpus,omitempty"`
	Result                 *ResultPayload `json:"result,omitempty"`
}

// SignedLeaseStatus binds provider status/result to the provider key.
type SignedLeaseStatus struct {
	Status              ProviderLeaseStatus `json:"status"`
	ProviderFingerprint string              `json:"providerFingerprint"`
	Signature           []byte              `json:"signature"`
}

func signLeaseStatus(k *KeyPair, st ProviderLeaseStatus) (SignedLeaseStatus, error) {
	sig, err := signJSON(k, statusSignDomain, st)
	if err != nil {
		return SignedLeaseStatus{}, err
	}
	return SignedLeaseStatus{Status: st, ProviderFingerprint: k.Fingerprint(), Signature: sig}, nil
}

func (s SignedLeaseStatus) verify(pub ed25519.PublicKey) bool {
	if KeyFingerprint(pub) != s.ProviderFingerprint {
		return false
	}
	return verifyJSON(pub, statusSignDomain, s.Status, s.Signature)
}

// LeaseID is deterministic from the origin, job/attempt/datum, fence, and
// idempotency key so duplicate dispatches address the same lease.
func deterministicLeaseID(originID, jobID, datumID, idempotencyKey string, fence uint64) string {
	h := sha256.New()
	h.Write([]byte("sandman-federation-lease-v1"))
	h.Write([]byte{0})
	h.Write([]byte(originID))
	h.Write([]byte{0})
	h.Write([]byte(jobID))
	h.Write([]byte{0})
	h.Write([]byte(datumID))
	h.Write([]byte{0})
	h.Write([]byte(idempotencyKey))
	h.Write([]byte{0})
	h.Write([]byte(itoa64(int64(fence)))) // fence is bounded; prototype tokens are small
	return "lease_" + hex.EncodeToString(h.Sum(nil)[:12])
}

func cloneResult(r *ResultPayload) *ResultPayload {
	if r == nil {
		return nil
	}
	out := *r
	if len(r.Outputs) > 0 {
		out.Outputs = make([]OutputFile, len(r.Outputs))
		for i, f := range r.Outputs {
			out.Outputs[i] = OutputFile{
				Path: f.Path, Digest: f.Digest, SizeBytes: f.SizeBytes,
				Content: append([]byte(nil), f.Content...),
			}
		}
	}
	return &out
}

func cloneStatus(st ProviderLeaseStatus) ProviderLeaseStatus {
	st.AllocatedGPUs = append([]string(nil), st.AllocatedGPUs...)
	if st.RenewedAt != nil {
		v := *st.RenewedAt
		st.RenewedAt = &v
	}
	st.Result = cloneResult(st.Result)
	return st
}

func cloneAcceptance(a LeaseAcceptance) LeaseAcceptance {
	a.AllocatedGPUs = append([]string(nil), a.AllocatedGPUs...)
	a.CapabilityConstraints = append([]string(nil), a.CapabilityConstraints...)
	if a.QuotaDecision != nil {
		q := *a.QuotaDecision
		q.Diagnostics = append([]QuotaDiagnostic(nil), a.QuotaDecision.Diagnostics...)
		if q.ExpiresAt != nil {
			v := *q.ExpiresAt
			q.ExpiresAt = &v
		}
		a.QuotaDecision = &q
	}
	return a
}

func sortedGPUAllocations(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
