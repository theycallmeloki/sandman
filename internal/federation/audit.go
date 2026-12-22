package federation

import (
	"sync"
	"time"
)

// MaxAuditRecords bounds the in-memory prototype audit ring.
const MaxAuditRecords = 1024

// AuditRecord is a value-free federation mutation/dispatch observation.
// It never stores secret values, secret names, bodies, output content,
// endpoints, private addresses, or key material.
type AuditRecord struct {
	SchemaVersion          int       `json:"schemaVersion"`
	Seq                    int64     `json:"seq"`
	At                     time.Time `json:"at"`
	Action                 string    `json:"action"`
	JobID                  string    `json:"jobId,omitempty"`
	Pipeline               string    `json:"pipeline,omitempty"`
	Attempt                int       `json:"attempt,omitempty"`
	DatumID                string    `json:"datumId,omitempty"`
	OriginInstallationID   string    `json:"originInstallationId,omitempty"`
	ProviderInstallationID string    `json:"providerInstallationId,omitempty"`
	WorkerID               string    `json:"workerId,omitempty"`
	ProviderFingerprint    string    `json:"providerFingerprint,omitempty"`
	WorkerFingerprint      string    `json:"workerFingerprint,omitempty"`
	GrantID                string    `json:"grantId,omitempty"`
	OfferID                string    `json:"offerId,omitempty"`
	TrustTier              string    `json:"trustTier,omitempty"`
	DataClass              string    `json:"dataClass,omitempty"`
	Residency              string    `json:"residency,omitempty"`
	LeaseID                string    `json:"leaseId,omitempty"`
	FencingToken           uint64    `json:"fencingToken,omitempty"`
	InputDigests           []string  `json:"inputDigests,omitempty"`
	Capabilities           []string  `json:"capabilities,omitempty"`
	SandboxClass           string    `json:"sandboxClass,omitempty"`
	GPUIsolation           string    `json:"gpuIsolation,omitempty"`
	SecretDeliveryMode     string    `json:"secretDeliveryMode,omitempty"`
	Outcome                string    `json:"outcome,omitempty"`
	Code                   string    `json:"code,omitempty"`
	Reason                 string    `json:"reason,omitempty"`
}

type auditLog struct {
	mu      sync.Mutex
	seq     int64
	records []AuditRecord
}

func (a *auditLog) append(rec AuditRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	rec.SchemaVersion = SchemaVersion
	rec.Seq = a.seq
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	rec.InputDigests = append([]string(nil), rec.InputDigests...)
	rec.Capabilities = append([]string(nil), rec.Capabilities...)
	a.records = append(a.records, rec)
	if len(a.records) > MaxAuditRecords {
		copy(a.records, a.records[len(a.records)-MaxAuditRecords:])
		a.records = a.records[:MaxAuditRecords]
	}
}

func (a *auditLog) list() []AuditRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]AuditRecord, len(a.records))
	for i, r := range a.records {
		r.InputDigests = append([]string(nil), r.InputDigests...)
		r.Capabilities = append([]string(nil), r.Capabilities...)
		out[i] = r
	}
	return out
}
