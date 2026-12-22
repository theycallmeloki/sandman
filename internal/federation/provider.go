package federation

import (
	"crypto/ed25519"
	"sort"
	"strings"
	"sync"
	"time"
)

// RemoteWorker is provider-local worker state. Fingerprint is the enrolled
// worker identity fingerprint; Profile is the provider-asserted declaration.
type RemoteWorker struct {
	WorkerID      string            `json:"workerId"`
	Fingerprint   string            `json:"fingerprint,omitempty"`
	Profile       CapabilityProfile `json:"profile"`
	Labels        []string          `json:"labels,omitempty"`
	Drained       bool              `json:"drained,omitempty"`
	DrainReason   string            `json:"drainReason,omitempty"`
	Disabled      bool              `json:"disabled,omitempty"`
	DisableReason string            `json:"disableReason,omitempty"`
	LastHeartbeat time.Time         `json:"lastHeartbeat"`
}

type providerWorker struct {
	state    RemoteWorker
	busyGPUs map[string]bool
}

type fenceRecord struct {
	Token          uint64
	LeaseID        string
	IdempotencyKey string
}

type providerLeaseRecord struct {
	request    LeaseRequest
	baseAccept LeaseAcceptance
	status     ProviderLeaseStatus
	quotaKey   string
	released   bool
	terminalAt *time.Time
}

// CancelLeaseRequest is the origin-signed cancellation envelope.
type CancelLeaseRequest struct {
	LeaseID                string    `json:"leaseId"`
	FencingToken           uint64    `json:"fencingToken"`
	OriginInstallationID   string    `json:"originInstallationId"`
	ProviderInstallationID string    `json:"providerInstallationId"`
	WorkerID               string    `json:"workerId"`
	Reason                 string    `json:"reason,omitempty"`
	IssuedAt               time.Time `json:"issuedAt"`
}

// SignedCancelLeaseRequest binds cancellation to the origin installation key.
type SignedCancelLeaseRequest struct {
	Request   CancelLeaseRequest `json:"request"`
	Signature []byte             `json:"signature"`
}

func signCancelRequest(k *KeyPair, req CancelLeaseRequest) (SignedCancelLeaseRequest, error) {
	sig, err := signJSON(k, cancelSignDomain, req)
	if err != nil {
		return SignedCancelLeaseRequest{}, err
	}
	return SignedCancelLeaseRequest{Request: req, Signature: sig}, nil
}

func (s SignedCancelLeaseRequest) verify(pub ed25519.PublicKey) bool {
	return verifyJSON(pub, cancelSignDomain, s.Request, s.Signature)
}

// Provider is a deterministic fake provider/executor broker. All state is
// in-memory; it never writes origin data and never exposes endpoints or key
// material through explain/audit.
type Provider struct {
	mu             sync.Mutex
	now            func() time.Time
	keyPair        *KeyPair
	installationID string
	trust          *TrustRegistry
	offer          FederationOffer
	quota          *QuotaLedger
	workers        map[string]*providerWorker
	leases         map[string]*providerLeaseRecord
	byIdem         map[string]string
	highest        map[string]fenceRecord
	maxTerminal    int
	reachable      bool

	// Endpoint is a fake peer address used only by tests to prove explain
	// and audit surfaces never leak private addresses.
	Endpoint string `json:"-"`
}

// NewProvider creates an in-memory provider peer for offer using keyPair.
// Zero now selects time.Now. quotaLimits/quotaMax configure the provider
// pool quota ledger (refuse admission).
func NewProvider(keyPair *KeyPair, offer FederationOffer, now func() time.Time, quotaLimits, quotaMax ResourceRequest) (*Provider, error) {
	if keyPair == nil {
		return nil, errCode(CodeIdentityInvalid, "provider identity key pair is required", "provider")
	}
	if now == nil {
		now = time.Now
	}
	id, err := InstallationIDForPublicKey(keyPair.PublicKey())
	if err != nil {
		return nil, err
	}
	if offer.ProviderInstallationID == "" {
		offer.ProviderInstallationID = id
	} else if offer.ProviderInstallationID != id {
		return nil, errCode(CodeIdentityInvalid, "offer provider installation id does not match key", "offer.providerInstallationId")
	}
	if offer.SchemaVersion == 0 {
		offer.SchemaVersion = SchemaVersion
	}
	if offer.ID == "" {
		return nil, errCode(CodeInvalidRequest, "offer id is required", "offer.id")
	}
	if offer.IssuedAt.IsZero() {
		offer.IssuedAt = now().UTC()
	}
	return &Provider{
		now:            now,
		keyPair:        keyPair,
		installationID: id,
		trust:          NewTrustRegistry(now, nil),
		offer:          cloneOffer(offer),
		quota:          NewQuotaLedger("provider/"+offer.ID, QuotaSideProvider, quotaLimits, quotaMax, AdmissionRefuse, now),
		workers:        map[string]*providerWorker{},
		leases:         map[string]*providerLeaseRecord{},
		byIdem:         map[string]string{},
		highest:        map[string]fenceRecord{},
		maxTerminal:    MaxTerminalLeases,
		reachable:      true,
	}, nil
}

func (p *Provider) clock() time.Time {
	if p.now == nil {
		return time.Now()
	}
	return p.now()
}

// InstallationID returns the provider installation identity.
func (p *Provider) InstallationID() string { return p.installationID }

// Fingerprint returns the provider public-key fingerprint.
func (p *Provider) Fingerprint() string { return p.keyPair.Fingerprint() }

// Trust returns the provider's pinned-origin trust registry.
func (p *Provider) Trust() *TrustRegistry { return p.trust }

// Quota returns the provider's local quota ledger.
func (p *Provider) Quota() *QuotaLedger { return p.quota }

// Offer returns a copy of the provider offer.
func (p *Provider) Offer() FederationOffer {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneOffer(p.offer)
}

// SetReachable toggles simulated network reachability for fault tests.
func (p *Provider) SetReachable(v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reachable = v
}

// UpdateOffer replaces the provider offer (for operator policy changes).
// The offer's provider installation id must match this provider.
func (p *Provider) UpdateOffer(offer FederationOffer) error {
	if offer.ID == "" {
		return errCode(CodeInvalidRequest, "offer id is required", "offer.id")
	}
	if offer.ProviderInstallationID != p.installationID {
		return errCode(CodeIdentityInvalid, "offer provider installation id does not match", "offer.providerInstallationId")
	}
	if offer.SchemaVersion == 0 {
		offer.SchemaVersion = SchemaVersion
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.offer = cloneOffer(offer)
	return nil
}

// RevokeOffer revokes the offer. New leases are refused and renewals stop;
// existing execution expires within its bounded lease TTL.
func (p *Provider) RevokeOffer(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.offer.Revoked {
		return
	}
	now := p.clock().UTC()
	p.offer.Revoked = true
	p.offer.RevokedAt = &now
	p.offer.RevocationReason = reason
}

// AddWorker registers a provider-local worker declaration.
func (p *Provider) AddWorker(w RemoteWorker) error {
	if !strings.HasPrefix(w.WorkerID, p.installationID+"/") {
		return errCode(CodeIdentityInvalid, "worker id is not namespaced under the provider installation", "workerId")
	}
	if w.Fingerprint == "" {
		return errCode(CodeIdentityInvalid, "worker fingerprint is required", "fingerprint")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.workers[w.WorkerID]; exists {
		return errCode(CodeEnrollmentConflict, "worker already registered at provider", "workerId")
	}
	state := cloneRemoteWorker(w)
	if state.Profile.ReportedAt.IsZero() {
		state.Profile.ReportedAt = p.clock().UTC()
	}
	if state.Profile.Epoch <= 0 {
		state.Profile.Epoch = 1
	}
	if state.LastHeartbeat.IsZero() {
		state.LastHeartbeat = p.clock().UTC()
	}
	p.workers[w.WorkerID] = &providerWorker{state: state, busyGPUs: map[string]bool{}}
	return nil
}

// Worker returns a copy of provider-local worker state.
func (p *Provider) Worker(workerID string) (RemoteWorker, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workers[workerID]
	if !ok {
		return RemoteWorker{}, false
	}
	return cloneRemoteWorker(w.state), true
}

// HeartbeatWorker refreshes the liveness timestamp for new placements.
func (p *Provider) HeartbeatWorker(workerID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workers[workerID]
	if !ok {
		return errCode(CodeWorkerLost, "worker is not registered at provider", "workerId")
	}
	if w.state.Disabled {
		return errCode(CodeWorkerLost, "worker is disabled", "workerId")
	}
	w.state.LastHeartbeat = p.clock().UTC()
	return nil
}

// UpdateWorkerProfile replaces a worker capability profile. Epoch must
// increase monotonically; shrinking a capability blocks new placements and
// does not retroactively change active lease terms.
func (p *Provider) UpdateWorkerProfile(workerID string, profile CapabilityProfile) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workers[workerID]
	if !ok {
		return errCode(CodeWorkerLost, "worker is not registered at provider", "workerId")
	}
	if profile.Epoch <= w.state.Profile.Epoch {
		return errCode(CodeCapabilityIncompatible, "capability profile epoch must increase monotonically", "profile.epoch")
	}
	if profile.ReportedAt.IsZero() {
		profile.ReportedAt = p.clock().UTC()
	}
	w.state.Profile = cloneProfile(profile)
	return nil
}

// DrainWorker blocks new placements while letting in-flight leases finish or
// be cancelled by policy.
func (p *Provider) DrainWorker(workerID, reason string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workers[workerID]
	if !ok {
		return errCode(CodeWorkerLost, "worker is not registered at provider", "workerId")
	}
	w.state.Drained = true
	w.state.DrainReason = reason
	return nil
}

// UndrainWorker restores new placement eligibility.
func (p *Provider) UndrainWorker(workerID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workers[workerID]
	if !ok {
		return errCode(CodeWorkerLost, "worker is not registered at provider", "workerId")
	}
	w.state.Drained = false
	w.state.DrainReason = ""
	return nil
}

// FailWorker simulates a worker crash/removal: active leases fail with
// worker_lost and provider resources are released. No result is synthesized.
func (p *Provider) FailWorker(workerID, reason string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock().UTC()
	w, ok := p.workers[workerID]
	if !ok {
		return 0
	}
	w.state.Disabled = true
	w.state.DisableReason = reason
	failed := 0
	for _, rec := range p.leases {
		if rec.status.WorkerID != workerID || LeaseTerminal(rec.status.State) {
			continue
		}
		p.failLeaseLocked(rec, LeaseStateFailed, CodeWorkerLost, reason, now)
		failed++
	}
	return failed
}

func (p *Provider) fenceKey(jobID, datumID string) string {
	return jobID + "\x00" + datumID
}

func (p *Provider) expireAndPruneLocked(now time.Time) {
	for _, rec := range p.leases {
		if LeaseTerminal(rec.status.State) {
			continue
		}
		if !rec.status.Deadline.IsZero() && !now.Before(rec.status.Deadline) {
			p.failLeaseLocked(rec, LeaseStateKilled, CodeDeadlineExceeded, "absolute deadline reached", now)
			continue
		}
		if !now.Before(rec.status.ExpiresAt) {
			p.expireLeaseLocked(rec, now)
		}
	}
	type terminalRef struct {
		id string
		at time.Time
	}
	terminal := make([]terminalRef, 0)
	for id, rec := range p.leases {
		if !LeaseTerminal(rec.status.State) {
			continue
		}
		at := now
		if rec.terminalAt != nil {
			at = *rec.terminalAt
		}
		if now.Sub(at) > ReconciliationWindow {
			delete(p.leases, id)
			continue
		}
		terminal = append(terminal, terminalRef{id: id, at: at})
	}
	if len(terminal) > p.maxTerminal {
		sort.Slice(terminal, func(i, j int) bool {
			if !terminal[i].at.Equal(terminal[j].at) {
				return terminal[i].at.Before(terminal[j].at)
			}
			return terminal[i].id < terminal[j].id
		})
		deleteCount := len(terminal) - p.maxTerminal
		for i := range deleteCount {
			delete(p.leases, terminal[i].id)
		}
	}
}

func (p *Provider) releaseResourcesLocked(rec *providerLeaseRecord) {
	if rec.released {
		return
	}
	rec.released = true
	if rec.quotaKey != "" {
		p.quota.Release(rec.quotaKey)
	}
	if w, ok := p.workers[rec.status.WorkerID]; ok {
		for _, id := range rec.status.AllocatedGPUs {
			delete(w.busyGPUs, id)
		}
	}
}

func (p *Provider) failLeaseLocked(rec *providerLeaseRecord, state, code, reason string, now time.Time) {
	if LeaseTerminal(rec.status.State) {
		return
	}
	rec.status.State = state
	rec.status.Code = code
	rec.status.Reason = reason
	t := now
	rec.terminalAt = &t
	p.releaseResourcesLocked(rec)
}

func (p *Provider) expireLeaseLocked(rec *providerLeaseRecord, now time.Time) {
	p.failLeaseLocked(rec, LeaseStateExpired, CodeLeaseExpired, "lease expired", now)
}

func (p *Provider) acceptanceFromRecord(rec *providerLeaseRecord) LeaseAcceptance {
	acc := cloneAcceptance(rec.baseAccept)
	acc.State = rec.status.State
	acc.ExpiresAt = rec.status.ExpiresAt
	acc.RenewBy = rec.status.ExpiresAt
	if acc.RenewBy.After(rec.status.ExpiresAt) {
		acc.RenewBy = rec.status.ExpiresAt
	}
	acc.Reason = rec.status.Reason
	acc.Code = rec.status.Code
	acc.AllocatedGPUs = append([]string(nil), rec.status.AllocatedGPUs...)
	return acc
}

// AcceptLease authenticates an origin, validates offer/capability/resource
// gates, enforces monotonic fencing and idempotency, reserves provider quota
// and concrete GPU devices, and returns a signed acceptance.
func (p *Provider) AcceptLease(signed SignedLeaseRequest) (SignedLeaseAcceptance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reachable {
		return SignedLeaseAcceptance{}, errCode(CodeProviderUnreachable, "provider is unreachable", "provider")
	}
	now := p.clock().UTC()
	p.expireAndPruneLocked(now)
	req := signed.Request

	if req.SchemaVersion != 0 && req.SchemaVersion != SchemaVersion {
		return SignedLeaseAcceptance{}, errCode(CodeInvalidRequest, "unsupported lease schema version", "schemaVersion")
	}
	if req.LeaseID == "" || req.IdempotencyKey == "" || req.JobID == "" || req.DatumID == "" ||
		req.OriginInstallationID == "" || req.ProviderInstallationID == "" || req.WorkerID == "" {
		return SignedLeaseAcceptance{}, errCode(CodeInvalidRequest, "lease request is missing required identity fields", "lease")
	}
	if req.ProviderInstallationID != p.installationID {
		return SignedLeaseAcceptance{}, errCode(CodeIdentityInvalid, "lease provider id does not match this provider", "providerInstallationId")
	}
	pinned, ok := p.trust.Installation(req.OriginInstallationID)
	if !ok {
		return SignedLeaseAcceptance{}, errCode(CodeTrustNotPinned, "origin installation is not pinned at provider", "originInstallationId")
	}
	if pinned.Status != enrollmentStatusActive {
		return SignedLeaseAcceptance{}, errCode(CodeRevoked, "origin installation is revoked", "originInstallationId")
	}
	if req.OriginFingerprint != pinned.Fingerprint || !signed.verify(pinned.PublicKey) {
		return SignedLeaseAcceptance{}, errCode(CodeSignatureInvalid, "lease request signature is invalid", "signature")
	}
	if req.ProviderFingerprint != p.keyPair.Fingerprint() {
		return SignedLeaseAcceptance{}, errCode(CodeIdentityInvalid, "lease provider fingerprint mismatch", "providerFingerprint")
	}
	// Idempotent duplicate dispatch: the same lease/idempotency/fence and
	// identity returns the recorded acceptance/status without re-execution or
	// a new reservation, even after the attempt became terminal.
	if existing, ok := p.leases[req.LeaseID]; ok {
		if existing.request.IdempotencyKey == req.IdempotencyKey &&
			existing.request.FencingToken == req.FencingToken &&
			existing.request.JobID == req.JobID && existing.request.DatumID == req.DatumID &&
			existing.request.OriginInstallationID == req.OriginInstallationID &&
			existing.request.ProviderInstallationID == req.ProviderInstallationID &&
			existing.request.WorkerID == req.WorkerID {
			acc := p.acceptanceFromRecord(existing)
			signedAcc, err := signLeaseAcceptance(p.keyPair, acc)
			return signedAcc, err
		}
		return SignedLeaseAcceptance{}, errCode(CodeIdempotencyConflict, "lease id was reused with different request fields", "leaseId")
	}
	if err := p.offer.active(now); err != nil {
		return SignedLeaseAcceptance{}, err
	}
	if p.offer.ProviderInstallationID != req.ProviderInstallationID {
		return SignedLeaseAcceptance{}, errCode(CodeOfferScopeDenied, "offer does not match provider", "offer")
	}
	if !containsString(p.offer.AcceptedOriginInstallationIDs, req.OriginInstallationID) {
		return SignedLeaseAcceptance{}, errCode(CodeOfferScopeDenied, "offer does not accept origin", "offer.acceptedOriginInstallationIds")
	}
	if !containsString(p.offer.AcceptedTrustTiers, req.TrustTier) {
		return SignedLeaseAcceptance{}, errCode(CodeTrustTierNotAllowed, "offer does not accept trust tier", "trustTier")
	}
	if req.TrustTier != TrustTierManaged && req.TrustTier != TrustTierUntrusted {
		return SignedLeaseAcceptance{}, errCode(CodeTrustTierNotAllowed, "lease trust tier is not federated", "trustTier")
	}

	worker, ok := p.workers[req.WorkerID]
	if !ok {
		return SignedLeaseAcceptance{}, errCode(CodeWorkerLost, "worker is not registered at provider", "workerId")
	}
	if worker.state.Disabled {
		return SignedLeaseAcceptance{}, errCode(CodeWorkerLost, "worker is disabled", "workerId")
	}
	if worker.state.Drained {
		return SignedLeaseAcceptance{}, errCode(CodeDrained, "worker is drained", "workerId")
	}
	if worker.state.Fingerprint != req.WorkerFingerprint {
		return SignedLeaseAcceptance{}, errCode(CodeIdentityInvalid, "lease worker fingerprint mismatch", "workerFingerprint")
	}

	// Clock skew and bounded lease time.
	if req.IssuedAt.IsZero() {
		return SignedLeaseAcceptance{}, errCode(CodeClockSkewExceeded, "lease request issue time is missing", "issuedAt")
	}
	if d := now.Sub(req.IssuedAt); d > MaxClockSkew || d < -MaxClockSkew {
		return SignedLeaseAcceptance{}, errCode(CodeClockSkewExceeded, "lease request timestamp is outside the clock-skew allowance", "issuedAt")
	}
	if req.Deadline.IsZero() || !req.Deadline.After(now) {
		return SignedLeaseAcceptance{}, errCode(CodeDeadlineExceeded, "lease deadline is missing or expired", "deadline")
	}
	if req.LeaseTTL <= 0 || req.LeaseTTL > MaxReservationTTL {
		return SignedLeaseAcceptance{}, errCode(CodeLeaseTTLExceeded, "lease ttl is outside supported bounds", "leaseTtl")
	}
	if p.offer.MaxLeaseDuration <= 0 || worker.state.Profile.MaxLeaseDuration <= 0 {
		return SignedLeaseAcceptance{}, errCode(CodeLeaseTTLExceeded, "offer and profile must both declare a bounded max lease duration", "maxLeaseDuration")
	}
	maxLease := positiveMin(p.offer.MaxLeaseDuration, worker.state.Profile.MaxLeaseDuration)
	if req.LeaseTTL > maxLease {
		return SignedLeaseAcceptance{}, errCode(CodeLeaseTTLExceeded, "lease ttl exceeds declared offer/profile maximum", "leaseTtl")
	}
	if !req.ExpiresAt.After(now) {
		return SignedLeaseAcceptance{}, errCode(CodeLeaseExpired, "requested lease expiry is already in the past", "expiresAt")
	}
	if req.ExpiresAt.After(req.Deadline) {
		return SignedLeaseAcceptance{}, errCode(CodeDeadlineExceeded, "lease expiry exceeds the absolute deadline", "expiresAt")
	}
	if req.ExpiresAt.Sub(now) > maxLease+MaxClockSkew {
		return SignedLeaseAcceptance{}, errCode(CodeLeaseTTLExceeded, "requested lease expiry exceeds declared maximum", "expiresAt")
	}

	// Offer/scope/data/secret/transfer/resource gates repeated on the
	// provider side so a compromised origin cannot bypass provider policy.
	if req.DataClass == DataClassUnknown || !knownDataClass(req.DataClass) {
		return SignedLeaseAcceptance{}, errCode(CodeDataClassUnknown, "data class is unknown", "dataClass")
	}
	if !containsString(p.offer.AcceptedDataClasses, req.DataClass) {
		return SignedLeaseAcceptance{}, errCode(CodeDataClassNotAllowed, "offer does not accept data class", "dataClass")
	}
	if req.Residency != "" && !containsString(p.offer.AcceptedResidencies, req.Residency) {
		return SignedLeaseAcceptance{}, errCode(CodeResidencyNotAllowed, "offer does not accept residency", "residency")
	}
	if !scopeAllowed(req.Tenant, p.offer.AcceptedTenants) || !scopeAllowed(req.Workspace, p.offer.AcceptedWorkspaces) ||
		!scopeAllowed(req.Environment, p.offer.AcceptedEnvironments) || !scopeAllowed(req.Project, p.offer.AcceptedProjects) {
		return SignedLeaseAcceptance{}, errCode(CodeOfferScopeDenied, "scope is not accepted by offer", "scope")
	}
	if len(req.Requirement.HostPaths) > 0 {
		return SignedLeaseAcceptance{}, errCode(CodeHostPathDenied, "host paths are rejected by federation", "hostPaths")
	}
	if !p.offer.NoHostPath {
		return SignedLeaseAcceptance{}, errCode(CodeOfferScopeDenied, "offer does not enforce federation.noHostPath", "offer.noHostPath")
	}
	mode := req.SecretDeliveryMode
	if mode == "" {
		mode = req.Requirement.SecretDeliveryMode
	}
	if mode == "" {
		mode = SecretModeNone
	}
	if req.Requirement.SecretsRequired && mode == SecretModeNone {
		return SignedLeaseAcceptance{}, errCode(CodeSecretDeliveryDenied, "job requires secrets but mode is none", "secretDeliveryMode")
	}
	if mode != SecretModeNone {
		if mode != SecretModeEnv {
			return SignedLeaseAcceptance{}, errCode(CodeSecretDeliveryDenied, "unsupported secret delivery mode", "secretDeliveryMode")
		}
		if req.TrustTier == TrustTierUntrusted {
			return SignedLeaseAcceptance{}, errCode(CodeSecretDeliveryDenied, "untrusted workers never receive secrets", "secretDeliveryMode")
		}
		if !secretModesAllow(p.offer.AllowedSecretDeliveryModes, mode) {
			return SignedLeaseAcceptance{}, errCode(CodeSecretDeliveryDenied, "offer does not allow secret delivery mode", "secretDeliveryMode")
		}
		if len(worker.state.Profile.SecretDeliveryModes) > 0 && !containsString(worker.state.Profile.SecretDeliveryModes, mode) {
			return SignedLeaseAcceptance{}, errCode(CodeSecretDeliveryDenied, "worker profile does not allow secret delivery mode", "secretDeliveryMode")
		}
	}

	effReq := req.Requirement
	effReq.MinSandbox = maxSandboxClass(effReq.MinSandbox, p.offer.MinSandbox)
	effReq.RequireEncryptedScratch = effReq.RequireEncryptedScratch || p.offer.RequireEncryptedScratch
	if req.TrustTier == TrustTierUntrusted || sensitiveDataClass(req.DataClass) {
		effReq.RequireEncryptedScratch = true
	}
	neg := Negotiate(worker.state.Profile, effReq, req.Resource, req.TrustTier, now)
	if !neg.Compatible {
		return SignedLeaseAcceptance{}, &Error{Code: neg.Code, Message: neg.Message, Field: neg.Field}
	}
	if effReq.RequireEncryptedScratch && !p.offer.EncryptedScratch {
		return SignedLeaseAcceptance{}, errCode(CodeOfferScopeDenied, "offer does not declare encrypted scratch enforcement", "offer.encryptedScratch")
	}
	if field, ok := resourceWithin(p.offer.MaxResources, req.Resource); !ok {
		return SignedLeaseAcceptance{}, errCode(CodeResourceLimitExceeded, "request exceeds offer resource maximum", "offer.maxResources."+field)
	}
	profileMax := ResourceRequest{
		CPUMillis: worker.state.Profile.MaxCPUMillis, MemoryBytes: worker.state.Profile.MaxMemoryBytes,
		DiskBytes: worker.state.Profile.MaxDiskBytes, Concurrency: worker.state.Profile.MaxInFlight,
	}
	if field, ok := resourceWithin(profileMax, req.Resource); !ok {
		return SignedLeaseAcceptance{}, errCode(CodeResourceLimitExceeded, "request exceeds worker profile maximum", "profile.maxResources."+field)
	}
	if !transferWithin(p.offer.MaxInputBytes, req.Requirement.InputBytes) {
		return SignedLeaseAcceptance{}, errCode(CodeTransferLimitExceeded, "input exceeds offer maximum", "offer.maxInputBytes")
	}
	if !transferWithin(p.offer.MaxOutputBytes, req.Requirement.OutputBytes) {
		return SignedLeaseAcceptance{}, errCode(CodeTransferLimitExceeded, "output exceeds offer maximum", "offer.maxOutputBytes")
	}
	if !filesWithin(p.offer.MaxFiles, req.Requirement.Files) {
		return SignedLeaseAcceptance{}, errCode(CodeTransferLimitExceeded, "files exceed offer maximum", "offer.maxFiles")
	}
	if !transferWithin(worker.state.Profile.MaxInputBytes, req.Requirement.InputBytes) {
		return SignedLeaseAcceptance{}, errCode(CodeTransferLimitExceeded, "input exceeds worker profile maximum", "profile.maxInputBytes")
	}
	if !transferWithin(worker.state.Profile.MaxOutputBytes, req.Requirement.OutputBytes) {
		return SignedLeaseAcceptance{}, errCode(CodeTransferLimitExceeded, "output exceeds worker profile maximum", "profile.maxOutputBytes")
	}
	if !filesWithin(worker.state.Profile.MaxFiles, req.Requirement.Files) {
		return SignedLeaseAcceptance{}, errCode(CodeTransferLimitExceeded, "files exceed worker profile maximum", "profile.maxFiles")
	}

	// Idempotency / monotonic fencing.
	if idemLease, ok := p.byIdem[req.IdempotencyKey]; ok && idemLease != req.LeaseID {
		return SignedLeaseAcceptance{}, errCode(CodeIdempotencyConflict, "idempotency key already maps to a different lease", "idempotencyKey")
	}
	fkey := p.fenceKey(req.JobID, req.DatumID)
	if prev, ok := p.highest[fkey]; ok {
		if req.FencingToken < prev.Token {
			return SignedLeaseAcceptance{}, errCode(CodeStaleFencingToken, "fencing token is lower than the highest accepted token", "fencingToken")
		}
		if req.FencingToken == prev.Token {
			if prev.LeaseID == req.LeaseID {
				return SignedLeaseAcceptance{}, errCode(CodeUnknownLease, "lease record is no longer retained for this fence", "leaseId")
			}
			return SignedLeaseAcceptance{}, errCode(CodeFencingTokenConflict, "fencing token already belongs to another lease", "fencingToken")
		}
		// Higher token supersedes/kills an older active attempt.
		if old, ok := p.leases[prev.LeaseID]; ok && !LeaseTerminal(old.status.State) {
			p.failLeaseLocked(old, LeaseStateSuperseded, CodeLeaseSuperseded, "higher fencing token superseded lease", now)
		}
	} else if len(p.highest) >= 4096 {
		return SignedLeaseAcceptance{}, errCode(CodeFenceStateFull, "provider fencing table limit reached", "fencingToken")
	}

	// Allocate concrete provider GPU device IDs after quota check.
	alloc := p.allocateGPUsLocked(worker, req.Resource, now)
	if req.Resource.GPUs > 0 && len(alloc) != req.Resource.GPUs {
		return SignedLeaseAcceptance{}, errCode(CodeCapacityUnavailable, "provider has no free matching GPU devices", "resource.gpus")
	}
	quotaTTL := req.LeaseTTL + MaxClockSkew
	qd := p.quota.Reserve(req.LeaseID, req.Resource, quotaTTL)
	if !qd.Allowed {
		// Roll back GPU allocation on quota refusal.
		for _, id := range alloc {
			delete(worker.busyGPUs, id)
		}
		return SignedLeaseAcceptance{}, &Error{Code: qd.Code, Message: qd.Message, Field: "quota", Quota: &qd}
	}

	renewBy := now.Add(DefaultRenewInterval)
	if renewBy.After(req.ExpiresAt) {
		renewBy = req.ExpiresAt
	}
	acc := LeaseAcceptance{
		SchemaVersion: SchemaVersion, LeaseID: req.LeaseID, IdempotencyKey: req.IdempotencyKey,
		FencingToken: req.FencingToken, OriginInstallationID: req.OriginInstallationID,
		ProviderInstallationID: p.installationID, WorkerID: req.WorkerID,
		State: LeaseStateActive, AcceptedAt: now, ExpiresAt: req.ExpiresAt, RenewBy: renewBy,
		Deadline: req.Deadline, AllocatedGPUs: sortedGPUAllocations(alloc), QuotaDecision: &qd,
		CapabilityConstraints: append([]string(nil), req.CapabilityConstraints...),
		SandboxClass:          req.SandboxClass, GPUIsolation: req.GPUIsolation,
	}
	status := ProviderLeaseStatus{
		SchemaVersion: SchemaVersion, LeaseID: req.LeaseID, IdempotencyKey: req.IdempotencyKey,
		JobID: req.JobID, Attempt: req.Attempt, DatumID: req.DatumID, FencingToken: req.FencingToken,
		OriginInstallationID: req.OriginInstallationID, ProviderInstallationID: p.installationID,
		WorkerID: req.WorkerID, State: LeaseStateActive, AcceptedAt: now, ExpiresAt: req.ExpiresAt,
		Deadline: req.Deadline, AllocatedGPUs: sortedGPUAllocations(alloc),
	}
	rec := &providerLeaseRecord{
		request: req, baseAccept: cloneAcceptance(acc), status: status,
		quotaKey: req.LeaseID,
	}
	p.leases[req.LeaseID] = rec
	p.byIdem[req.IdempotencyKey] = req.LeaseID
	p.highest[fkey] = fenceRecord{Token: req.FencingToken, LeaseID: req.LeaseID, IdempotencyKey: req.IdempotencyKey}
	signedAcc, err := signLeaseAcceptance(p.keyPair, acc)
	if err != nil {
		p.failLeaseLocked(rec, LeaseStateFailed, CodeInvalidRequest, "acceptance signing failed", now)
		return SignedLeaseAcceptance{}, err
	}
	return signedAcc, nil
}

func (p *Provider) allocateGPUsLocked(worker *providerWorker, req ResourceRequest, now time.Time) []string {
	if req.GPUs <= 0 {
		return nil
	}
	mode := req.GPUIsolation
	if mode == "" {
		mode = GPUIsolationDedicated
	}
	candidates := make([]GPUDevice, 0, len(worker.state.Profile.GPUs))
	for _, gpu := range worker.state.Profile.GPUs {
		if worker.busyGPUs[gpu.ID] {
			continue
		}
		if req.GPUModel != "" && gpu.Model != req.GPUModel {
			continue
		}
		if req.GPUMinMemoryMiB > 0 && gpu.MemoryMiB < req.GPUMinMemoryMiB {
			continue
		}
		if gpu.Isolation != "" && gpu.Isolation != mode {
			continue
		}
		candidates = append(candidates, gpu)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	if len(candidates) < req.GPUs {
		return nil
	}
	out := make([]string, 0, req.GPUs)
	for _, gpu := range candidates[:req.GPUs] {
		worker.busyGPUs[gpu.ID] = true
		out = append(out, gpu.ID)
	}
	return out
}

// RenewLease authenticates and extends an active lease, enforcing monotonic
// fencing, offer/identity revocation, worker liveness, and the absolute
// deadline. Lease expiry is separate from the placement heartbeat TTL.
func (p *Provider) RenewLease(signed SignedRenewLeaseRequest) (SignedLeaseRenewal, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reachable {
		return SignedLeaseRenewal{}, errCode(CodeProviderUnreachable, "provider is unreachable", "provider")
	}
	now := p.clock().UTC()
	p.expireAndPruneLocked(now)
	req := signed.Request
	rec, ok := p.leases[req.LeaseID]
	if !ok {
		return SignedLeaseRenewal{}, errCode(CodeUnknownLease, "lease is unknown or past retention", "leaseId")
	}
	pinned, ok := p.trust.Installation(req.OriginInstallationID)
	if !ok {
		return SignedLeaseRenewal{}, errCode(CodeTrustNotPinned, "origin installation is not pinned", "originInstallationId")
	}
	if pinned.Status != enrollmentStatusActive {
		return SignedLeaseRenewal{}, errCode(CodeRevoked, "origin installation is revoked", "originInstallationId")
	}
	if !signed.verify(pinned.PublicKey) {
		return SignedLeaseRenewal{}, errCode(CodeSignatureInvalid, "renew request signature is invalid", "signature")
	}
	if req.OriginInstallationID != rec.status.OriginInstallationID ||
		req.ProviderInstallationID != p.installationID || req.WorkerID != rec.status.WorkerID {
		return SignedLeaseRenewal{}, errCode(CodeIdentityInvalid, "renew request identity does not match lease", "leaseId")
	}
	if req.FencingToken != rec.status.FencingToken {
		if req.FencingToken < rec.status.FencingToken {
			return SignedLeaseRenewal{}, errCode(CodeStaleFencingToken, "renewal fencing token is stale", "fencingToken")
		}
		return SignedLeaseRenewal{}, errCode(CodeFencingTokenConflict, "renewal fencing token conflicts with lease", "fencingToken")
	}
	if LeaseTerminal(rec.status.State) {
		return SignedLeaseRenewal{}, terminalLeaseError(rec.status)
	}
	if err := p.offer.active(now); err != nil {
		return SignedLeaseRenewal{}, err
	}
	worker, ok := p.workers[rec.status.WorkerID]
	if !ok || worker.state.Disabled {
		p.failLeaseLocked(rec, LeaseStateFailed, CodeWorkerLost, "worker is unavailable", now)
		return SignedLeaseRenewal{}, errCode(CodeWorkerLost, "worker is unavailable", "workerId")
	}
	if worker.state.LastHeartbeat.IsZero() || now.Sub(worker.state.LastHeartbeat) > HeartbeatTTL || now.Sub(worker.state.LastHeartbeat) < -MaxClockSkew {
		p.failLeaseLocked(rec, LeaseStateFailed, CodeWorkerHeartbeatStale, "worker heartbeat is stale", now)
		return SignedLeaseRenewal{}, errCode(CodeWorkerHeartbeatStale, "worker heartbeat is stale", "workerId")
	}
	if !rec.status.Deadline.IsZero() && !now.Before(rec.status.Deadline) {
		p.failLeaseLocked(rec, LeaseStateKilled, CodeDeadlineExceeded, "absolute deadline reached", now)
		return SignedLeaseRenewal{}, errCode(CodeDeadlineExceeded, "lease deadline has passed", "deadline")
	}
	newExpiry := now.Add(rec.request.LeaseTTL)
	if !rec.status.Deadline.IsZero() && newExpiry.After(rec.status.Deadline) {
		newExpiry = rec.status.Deadline
	}
	if !newExpiry.After(now) {
		p.failLeaseLocked(rec, LeaseStateKilled, CodeDeadlineExceeded, "lease cannot extend past deadline", now)
		return SignedLeaseRenewal{}, errCode(CodeDeadlineExceeded, "lease cannot extend past deadline", "deadline")
	}
	rec.status.ExpiresAt = newExpiry
	rec.status.RenewedAt = &now
	p.quota.Extend(rec.quotaKey, newExpiry.Add(MaxClockSkew))
	renewBy := now.Add(DefaultRenewInterval)
	if renewBy.After(newExpiry) {
		renewBy = newExpiry
	}
	renewal := LeaseRenewal{
		LeaseID: rec.status.LeaseID, FencingToken: rec.status.FencingToken,
		State: LeaseStateActive, ExpiresAt: newExpiry, RenewBy: renewBy,
		Draining: worker.state.Drained,
	}
	signedRenewal, err := signLeaseRenewal(p.keyPair, renewal)
	if err != nil {
		return SignedLeaseRenewal{}, err
	}
	return signedRenewal, nil
}

func terminalLeaseError(st ProviderLeaseStatus) error {
	code := CodeLeaseNotActive
	switch st.State {
	case LeaseStateExpired:
		code = CodeLeaseExpired
	case LeaseStateCancelled:
		code = CodeLeaseCancelled
	case LeaseStateCompleted:
		code = CodeLeaseCompleted
	case LeaseStateFailed:
		code = CodeLeaseFailed
	case LeaseStateSuperseded:
		code = CodeLeaseSuperseded
	case LeaseStateKilled:
		code = CodeDeadlineExceeded
	}
	msg := "lease is not active"
	if st.Reason != "" {
		msg = st.Reason
	}
	return errCode(code, msg, "leaseId")
}

// CompleteLease records a bounded execution result, releases provider
// resources, and returns the signed status. Oversized outputs fail the lease
// rather than allowing unbounded consumption.
func (p *Provider) CompleteLease(leaseID string, fence uint64, result ResultPayload) (SignedLeaseStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reachable {
		return SignedLeaseStatus{}, errCode(CodeProviderUnreachable, "provider is unreachable", "provider")
	}
	now := p.clock().UTC()
	p.expireAndPruneLocked(now)
	rec, ok := p.leases[leaseID]
	if !ok {
		return SignedLeaseStatus{}, errCode(CodeUnknownLease, "lease is unknown or past retention", "leaseId")
	}
	if fence != rec.status.FencingToken {
		if fence < rec.status.FencingToken {
			return SignedLeaseStatus{}, errCode(CodeStaleFencingToken, "result fencing token is stale", "fencingToken")
		}
		return SignedLeaseStatus{}, errCode(CodeFencingTokenConflict, "result fencing token conflicts", "fencingToken")
	}
	if LeaseTerminal(rec.status.State) {
		if rec.status.State == LeaseStateCompleted {
			// Idempotent duplicate completion returns the recorded result.
			signed, err := signLeaseStatus(p.keyPair, cloneStatus(rec.status))
			return signed, err
		}
		return SignedLeaseStatus{}, terminalLeaseError(rec.status)
	}
	var totalBytes int64
	for _, out := range result.Outputs {
		totalBytes += int64(len(out.Content))
	}
	maxOut := positiveMinInt64(p.offer.MaxOutputBytes, p.workers[rec.status.WorkerID].state.Profile.MaxOutputBytes)
	if rec.request.Requirement.OutputBytes > 0 {
		maxOut = positiveMinInt64(maxOut, rec.request.Requirement.OutputBytes)
	}
	if len(result.Outputs) > 0 && (maxOut <= 0 || totalBytes > maxOut) {
		p.failLeaseLocked(rec, LeaseStateFailed, CodeTransferLimitExceeded, "result outputs exceed provider bound", now)
		return SignedLeaseStatus{}, errCode(CodeTransferLimitExceeded, "result outputs exceed provider bound", "outputs")
	}
	maxFiles := positiveMinInt(p.offer.MaxFiles, p.workers[rec.status.WorkerID].state.Profile.MaxFiles)
	if rec.request.Requirement.Files > 0 {
		maxFiles = positiveMinInt(maxFiles, rec.request.Requirement.Files)
	}
	if len(result.Outputs) > 0 && (maxFiles <= 0 || len(result.Outputs) > maxFiles) {
		p.failLeaseLocked(rec, LeaseStateFailed, CodeTransferLimitExceeded, "result file count exceeds provider bound", now)
		return SignedLeaseStatus{}, errCode(CodeTransferLimitExceeded, "result file count exceeds provider bound", "outputs")
	}
	logCap := positiveMinInt64(p.workers[rec.status.WorkerID].state.Profile.MaxLogBytes, MaxShippedLogBytes)
	if logCap <= 0 {
		logCap = MaxShippedLogBytes
	}
	if int64(len(result.LogTail)) > logCap {
		result.LogTail = result.LogTail[:logCap]
		result.LogTruncated = true
	}
	if result.StartedAt.IsZero() {
		result.StartedAt = rec.status.AcceptedAt
	}
	if result.FinishedAt.IsZero() {
		result.FinishedAt = now
	}
	rec.status.Result = cloneResult(&result)
	rec.status.State = LeaseStateCompleted
	rec.status.Code = CodeOK
	rec.status.Reason = ""
	t := now
	rec.terminalAt = &t
	p.releaseResourcesLocked(rec)
	signed, err := signLeaseStatus(p.keyPair, cloneStatus(rec.status))
	return signed, err
}

// CancelLease authenticates an origin cancel request, kills the attempt
// within bounded state transitions, and releases provider resources.
func (p *Provider) CancelLease(signed SignedCancelLeaseRequest) (SignedLeaseStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reachable {
		return SignedLeaseStatus{}, errCode(CodeProviderUnreachable, "provider is unreachable", "provider")
	}
	now := p.clock().UTC()
	p.expireAndPruneLocked(now)
	req := signed.Request
	rec, ok := p.leases[req.LeaseID]
	if !ok {
		return SignedLeaseStatus{}, errCode(CodeUnknownLease, "lease is unknown or past retention", "leaseId")
	}
	pinned, ok := p.trust.Installation(req.OriginInstallationID)
	if !ok {
		return SignedLeaseStatus{}, errCode(CodeTrustNotPinned, "origin installation is not pinned", "originInstallationId")
	}
	if pinned.Status != enrollmentStatusActive {
		return SignedLeaseStatus{}, errCode(CodeRevoked, "origin installation is revoked", "originInstallationId")
	}
	if !signed.verify(pinned.PublicKey) {
		return SignedLeaseStatus{}, errCode(CodeSignatureInvalid, "cancel request signature is invalid", "signature")
	}
	if req.OriginInstallationID != rec.status.OriginInstallationID || req.ProviderInstallationID != p.installationID || req.WorkerID != rec.status.WorkerID {
		return SignedLeaseStatus{}, errCode(CodeIdentityInvalid, "cancel identity does not match lease", "leaseId")
	}
	if req.FencingToken != rec.status.FencingToken {
		if req.FencingToken < rec.status.FencingToken {
			return SignedLeaseStatus{}, errCode(CodeStaleFencingToken, "cancel fencing token is stale", "fencingToken")
		}
		return SignedLeaseStatus{}, errCode(CodeFencingTokenConflict, "cancel fencing token conflicts", "fencingToken")
	}
	if LeaseTerminal(rec.status.State) {
		signedStatus, err := signLeaseStatus(p.keyPair, cloneStatus(rec.status))
		return signedStatus, err
	}
	p.failLeaseLocked(rec, LeaseStateCancelled, CodeLeaseCancelled, req.Reason, now)
	signedStatus, err := signLeaseStatus(p.keyPair, cloneStatus(rec.status))
	return signedStatus, err
}

// LeaseStatus returns a signed status/result record for reconciliation and
// duplicate queries. Expired leases are settled and terminal records are
// compacted per the reconciliation window.
func (p *Provider) LeaseStatus(leaseID string) (SignedLeaseStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reachable {
		return SignedLeaseStatus{}, errCode(CodeProviderUnreachable, "provider is unreachable", "provider")
	}
	now := p.clock().UTC()
	p.expireAndPruneLocked(now)
	rec, ok := p.leases[leaseID]
	if !ok {
		return SignedLeaseStatus{}, errCode(CodeUnknownLease, "lease is unknown or past retention", "leaseId")
	}
	signed, err := signLeaseStatus(p.keyPair, cloneStatus(rec.status))
	return signed, err
}

// ActiveLeaseCount reports non-terminal leases for status surfaces.
func (p *Provider) ActiveLeaseCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.expireAndPruneLocked(p.clock().UTC())
	n := 0
	for _, rec := range p.leases {
		if !LeaseTerminal(rec.status.State) {
			n++
		}
	}
	return n
}

func (p *Provider) placementView() (FederationOffer, []RemoteWorker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	offer := cloneOffer(p.offer)
	ids := make([]string, 0, len(p.workers))
	for id := range p.workers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	workers := make([]RemoteWorker, 0, len(ids))
	for _, id := range ids {
		workers = append(workers, cloneRemoteWorker(p.workers[id].state))
	}
	return offer, workers
}

func cloneOffer(o FederationOffer) FederationOffer {
	o.AcceptedOriginInstallationIDs = append([]string(nil), o.AcceptedOriginInstallationIDs...)
	o.AcceptedTrustTiers = append([]string(nil), o.AcceptedTrustTiers...)
	o.AcceptedTenants = append([]string(nil), o.AcceptedTenants...)
	o.AcceptedWorkspaces = append([]string(nil), o.AcceptedWorkspaces...)
	o.AcceptedEnvironments = append([]string(nil), o.AcceptedEnvironments...)
	o.AcceptedProjects = append([]string(nil), o.AcceptedProjects...)
	o.AcceptedDataClasses = append([]string(nil), o.AcceptedDataClasses...)
	o.AcceptedResidencies = append([]string(nil), o.AcceptedResidencies...)
	o.AllowedGPUIsolation = append([]string(nil), o.AllowedGPUIsolation...)
	o.AllowedSecretDeliveryModes = append([]string(nil), o.AllowedSecretDeliveryModes...)
	if o.RevokedAt != nil {
		v := *o.RevokedAt
		o.RevokedAt = &v
	}
	return o
}

func cloneProfile(p CapabilityProfile) CapabilityProfile {
	p.Capabilities = append([]string(nil), p.Capabilities...)
	if len(p.GPUs) > 0 {
		p.GPUs = append([]GPUDevice(nil), p.GPUs...)
	}
	p.AcceptedDataClasses = append([]string(nil), p.AcceptedDataClasses...)
	p.AcceptedResidencies = append([]string(nil), p.AcceptedResidencies...)
	p.SecretDeliveryModes = append([]string(nil), p.SecretDeliveryModes...)
	return p
}

func cloneRemoteWorker(w RemoteWorker) RemoteWorker {
	w.Profile = cloneProfile(w.Profile)
	w.Labels = append([]string(nil), w.Labels...)
	return w
}

func positiveMin(a, b time.Duration) time.Duration {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}

func positiveMinInt(a, b int) int {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}

func positiveMinInt64(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}
