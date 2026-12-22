package federation

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"
)

// OperationExecute is the only federated operation required for placement.
const OperationExecute = "execute"

// InputDigest identifies one exact datum input by content digest and size.
type InputDigest struct {
	Digest    string `json:"digest"`
	SizeBytes int64  `json:"sizeBytes"`
}

// DigestBytes returns the lowercase hex SHA-256 digest used by the prototype.
func DigestBytes(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// JobRequirement is the origin's explicit federated execution request. It
// never contains secret values; SecretNames are names only and are never
// copied into decisions, leases, results, or audit records.
type JobRequirement struct {
	JobID             string          `json:"jobId"`
	Pipeline          string          `json:"pipeline"`
	Attempt           int             `json:"attempt,omitempty"`
	DatumID           string          `json:"datumId,omitempty"`
	Tenant            string          `json:"tenant,omitempty"`
	Workspace         string          `json:"workspace,omitempty"`
	Environment       string          `json:"environment,omitempty"`
	Project           string          `json:"project,omitempty"`
	AllowedTrustTiers []string        `json:"allowedTrustTiers,omitempty"`
	DataClass         string          `json:"dataClass"`
	Residency         string          `json:"residency,omitempty"`
	Resource          ResourceRequest `json:"resource"`
	Requirement       Requirement     `json:"requirement"`
	Deadline          time.Time       `json:"deadline"`
	LeaseTTL          time.Duration   `json:"leaseTtl,omitempty"`
	ImageDigest       string          `json:"imageDigest,omitempty"`
	PlanHash          string          `json:"planHash,omitempty"`
	Inputs            []InputDigest   `json:"inputs,omitempty"`
	GrantID           string          `json:"grantId,omitempty"`
	HostPin           string          `json:"hostPin,omitempty"`
	IdempotencyKey    string          `json:"idempotencyKey,omitempty"`
	SecretNames       []string        `json:"-"` // names only; never serialized/explained
}

func (j JobRequirement) normalized(originID string, now time.Time) (JobRequirement, error) {
	if strings.TrimSpace(j.JobID) == "" {
		return j, errCode(CodeInvalidRequest, "jobId is required", "jobId")
	}
	if strings.TrimSpace(j.Pipeline) == "" {
		j.Pipeline = j.JobID
	}
	if j.Attempt <= 0 {
		j.Attempt = 1
	}
	if strings.TrimSpace(j.DatumID) == "" {
		j.DatumID = "datum-0"
	}
	j.DataClass = normalizeDataClass(j.DataClass)
	j.Resource = j.Resource.normalizeJob()
	if err := j.Resource.validateNonNegative(); err != nil {
		return j, err
	}
	if j.Requirement.InputBytes < 0 || j.Requirement.OutputBytes < 0 || j.Requirement.Files < 0 {
		return j, errCode(CodeInvalidRequest, "transfer sizes and file counts must not be negative", "requirement")
	}
	if j.Requirement.SecretDeliveryMode == "" {
		j.Requirement.SecretDeliveryMode = SecretModeNone
	}
	if j.LeaseTTL == 0 {
		j.LeaseTTL = DefaultLeaseTTL
	}
	if j.LeaseTTL < 0 {
		return j, errCode(CodeInvalidRequest, "lease ttl must be positive", "leaseTtl")
	}
	if j.Deadline.IsZero() {
		return j, errCode(CodeDeadlineExceeded, "absolute job deadline is required", "deadline")
	}
	if !j.Deadline.After(now) {
		return j, errCode(CodeDeadlineExceeded, "job deadline is not in the future", "deadline")
	}
	for i, in := range j.Inputs {
		if !validDigestHex(in.Digest) || in.SizeBytes < 0 {
			return j, errCode(CodeInvalidRequest, "input digest must be 64 lowercase hex characters and size non-negative", "inputs")
		}
		_ = i
	}
	j.Inputs = append([]InputDigest(nil), j.Inputs...)
	sort.Slice(j.Inputs, func(a, b int) bool {
		if j.Inputs[a].Digest != j.Inputs[b].Digest {
			return j.Inputs[a].Digest < j.Inputs[b].Digest
		}
		return j.Inputs[a].SizeBytes < j.Inputs[b].SizeBytes
	})
	if j.PlanHash == "" {
		j.PlanHash = computePlanHash(j)
	}
	if j.IdempotencyKey == "" {
		h := sha256.Sum256([]byte(originID + "\x00" + j.JobID + "\x00" + itoa(j.Attempt) + "\x00" + j.DatumID))
		j.IdempotencyKey = "fidem_" + hex.EncodeToString(h[:12])
	}
	return j, nil
}

func computePlanHash(j JobRequirement) string {
	var b strings.Builder
	b.WriteString("sandman-federation-plan-v1\x00")
	b.WriteString(j.JobID)
	b.WriteByte(0)
	b.WriteString(j.Pipeline)
	b.WriteByte(0)
	b.WriteString(j.DatumID)
	b.WriteByte(0)
	b.WriteString(j.ImageDigest)
	b.WriteByte(0)
	b.WriteString(j.DataClass)
	b.WriteByte(0)
	b.WriteString(itoa(j.Attempt))
	b.WriteByte(0)
	for _, in := range j.Inputs {
		b.WriteString(in.Digest)
		b.WriteByte(':')
		b.WriteString(itoa64(in.SizeBytes))
		b.WriteByte(0)
	}
	h := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(h[:])
}

func validDigestHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func itoa(n int) string {
	return itoa64(int64(n))
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [32]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// FederationGrant is origin-held authorization. Missing, expired, revoked,
// or non-matching grants fail closed.
type FederationGrant struct {
	SchemaVersion              int             `json:"schemaVersion"`
	ID                         string          `json:"id"`
	IssuerInstallationID       string          `json:"issuerInstallationId"`
	SubjectInstallationID      string          `json:"subjectInstallationId"`
	AllowedWorkerIDs           []string        `json:"allowedWorkerIds,omitempty"`
	AllowedOperations          []string        `json:"allowedOperations"`
	AllowedTrustTiers          []string        `json:"allowedTrustTiers"`
	AllowedTenants             []string        `json:"allowedTenants,omitempty"`
	AllowedWorkspaces          []string        `json:"allowedWorkspaces,omitempty"`
	AllowedEnvironments        []string        `json:"allowedEnvironments,omitempty"`
	AllowedProjects            []string        `json:"allowedProjects,omitempty"`
	AllowedDataClasses         []string        `json:"allowedDataClasses"`
	AllowedResidencies         []string        `json:"allowedResidencies,omitempty"`
	MinSandbox                 string          `json:"minSandbox,omitempty"`
	RequireEncryptedScratch    bool            `json:"requireEncryptedScratch,omitempty"`
	AllowedGPUIsolation        []string        `json:"allowedGpuIsolation,omitempty"`
	MaxResources               ResourceRequest `json:"maxResources"`
	MaxInputBytes              int64           `json:"maxInputBytes,omitempty"`
	MaxOutputBytes             int64           `json:"maxOutputBytes,omitempty"`
	MaxFiles                   int             `json:"maxFiles,omitempty"`
	AllowedSecretDeliveryModes []string        `json:"allowedSecretDeliveryModes,omitempty"`
	IssuedAt                   time.Time       `json:"issuedAt"`
	ExpiresAt                  time.Time       `json:"expiresAt"`
	Revoked                    bool            `json:"revoked,omitempty"`
	RevokedAt                  *time.Time      `json:"revokedAt,omitempty"`
	RevocationReason           string          `json:"revocationReason,omitempty"`
}

func (g *FederationGrant) validate() error {
	if g == nil {
		return errCode(CodeGrantMissing, "federation grant is missing", "grant")
	}
	if strings.TrimSpace(g.ID) == "" || strings.TrimSpace(g.SubjectInstallationID) == "" {
		return errCode(CodeInvalidRequest, "grant id and subject installation id are required", "grant")
	}
	if g.ExpiresAt.IsZero() {
		return errCode(CodeGrantExpired, "grant has no expiry; bounded expiry is required", "grant.expiresAt")
	}
	if !containsString(g.AllowedOperations, OperationExecute) {
		return errCode(CodeGrantScopeDenied, "grant does not allow execute", "grant.allowedOperations")
	}
	if len(g.AllowedTrustTiers) == 0 {
		return errCode(CodeTrustTierNotAllowed, "grant allows no federated trust tier", "grant.allowedTrustTiers")
	}
	return nil
}

// FederationOffer is provider-held acceptance. Missing, expired, revoked, or
// non-matching offers fail closed.
type FederationOffer struct {
	SchemaVersion                 int             `json:"schemaVersion"`
	ID                            string          `json:"id"`
	ProviderInstallationID        string          `json:"providerInstallationId"`
	AcceptedOriginInstallationIDs []string        `json:"acceptedOriginInstallationIds"`
	AcceptedTrustTiers            []string        `json:"acceptedTrustTiers"`
	SupportedProtocolMin          int             `json:"supportedProtocolMin,omitempty"`
	SupportedProtocolMax          int             `json:"supportedProtocolMax,omitempty"`
	AcceptedTenants               []string        `json:"acceptedTenants,omitempty"`
	AcceptedWorkspaces            []string        `json:"acceptedWorkspaces,omitempty"`
	AcceptedEnvironments          []string        `json:"acceptedEnvironments,omitempty"`
	AcceptedProjects              []string        `json:"acceptedProjects,omitempty"`
	AcceptedDataClasses           []string        `json:"acceptedDataClasses"`
	AcceptedResidencies           []string        `json:"acceptedResidencies,omitempty"`
	MinSandbox                    string          `json:"minSandbox,omitempty"`
	RequireEncryptedScratch       bool            `json:"requireEncryptedScratch,omitempty"`
	EncryptedScratch              bool            `json:"encryptedScratch,omitempty"`
	NoHostPath                    bool            `json:"noHostPath,omitempty"`
	AllowedGPUIsolation           []string        `json:"allowedGpuIsolation,omitempty"`
	MaxResources                  ResourceRequest `json:"maxResources"`
	MaxLeaseDuration              time.Duration   `json:"maxLeaseDuration,omitempty"`
	MaxInputBytes                 int64           `json:"maxInputBytes,omitempty"`
	MaxOutputBytes                int64           `json:"maxOutputBytes,omitempty"`
	MaxFiles                      int             `json:"maxFiles,omitempty"`
	AllowedSecretDeliveryModes    []string        `json:"allowedSecretDeliveryModes,omitempty"`
	IssuedAt                      time.Time       `json:"issuedAt"`
	ExpiresAt                     time.Time       `json:"expiresAt"`
	Revoked                       bool            `json:"revoked,omitempty"`
	RevokedAt                     *time.Time      `json:"revokedAt,omitempty"`
	RevocationReason              string          `json:"revocationReason,omitempty"`
}

func (o *FederationOffer) validate() error {
	if o == nil {
		return errCode(CodeOfferMissing, "federation offer is missing", "offer")
	}
	if strings.TrimSpace(o.ID) == "" || strings.TrimSpace(o.ProviderInstallationID) == "" {
		return errCode(CodeInvalidRequest, "offer id and provider installation id are required", "offer")
	}
	if o.ExpiresAt.IsZero() {
		return errCode(CodeOfferExpired, "offer has no expiry; bounded expiry is required", "offer.expiresAt")
	}
	if len(o.AcceptedOriginInstallationIDs) == 0 {
		return errCode(CodeOfferScopeDenied, "offer accepts no origins", "offer.acceptedOriginInstallationIds")
	}
	if len(o.AcceptedTrustTiers) == 0 {
		return errCode(CodeTrustTierNotAllowed, "offer accepts no federated trust tier", "offer.acceptedTrustTiers")
	}
	return nil
}

func (g *FederationGrant) active(now time.Time) error {
	if err := g.validate(); err != nil {
		return err
	}
	if g.Revoked || g.RevokedAt != nil {
		return errCode(CodeGrantRevoked, "federation grant is revoked", "grant")
	}
	if !now.Before(g.ExpiresAt) {
		return errCode(CodeGrantExpired, "federation grant has expired", "grant")
	}
	return nil
}

func (o *FederationOffer) active(now time.Time) error {
	if err := o.validate(); err != nil {
		return err
	}
	if o.Revoked || o.RevokedAt != nil {
		return errCode(CodeOfferRevoked, "federation offer is revoked", "offer")
	}
	if !now.Before(o.ExpiresAt) {
		return errCode(CodeOfferExpired, "federation offer has expired", "offer")
	}
	return nil
}

func secretModesAllow(modes []string, mode string) bool {
	if len(modes) == 0 {
		return mode == SecretModeNone
	}
	return containsString(modes, mode)
}

func scopeAllowed(value string, allowed []string) bool {
	if value == "" {
		return true
	}
	return containsString(allowed, value)
}

func resourceWithin(limit, req ResourceRequest) (string, bool) {
	if limit.CPUMillis > 0 && req.CPUMillis > limit.CPUMillis {
		return "cpuMillis", false
	}
	if limit.MemoryBytes > 0 && req.MemoryBytes > limit.MemoryBytes {
		return "memoryBytes", false
	}
	if limit.DiskBytes > 0 && req.DiskBytes > limit.DiskBytes {
		return "diskBytes", false
	}
	if limit.GPUs > 0 && req.GPUs > limit.GPUs {
		return "gpus", false
	}
	if limit.Concurrency > 0 && req.Concurrency > limit.Concurrency {
		return "concurrency", false
	}
	return "", true
}

func transferWithin(maxBytes int64, actual int64) bool {
	if actual <= 0 {
		return true
	}
	return maxBytes > 0 && actual <= maxBytes
}

func filesWithin(maxFiles, actual int) bool {
	if actual <= 0 {
		return true
	}
	return maxFiles > 0 && actual <= maxFiles
}
