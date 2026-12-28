package federation

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"time"
)

// OriginLease is the origin-authoritative lease/attempt record. The provider
// is only a leased executor; all settlement and publication authority stays
// here.
type OriginLease struct {
	SchemaVersion          int             `json:"schemaVersion"`
	LeaseID                string          `json:"leaseId"`
	IdempotencyKey         string          `json:"idempotencyKey"`
	JobID                  string          `json:"jobId"`
	Pipeline               string          `json:"pipeline"`
	Attempt                int             `json:"attempt"`
	DatumID                string          `json:"datumId"`
	FencingToken           uint64          `json:"fencingToken"`
	PlanHash               string          `json:"planHash,omitempty"`
	Inputs                 []InputDigest   `json:"inputs,omitempty"`
	Resource               ResourceRequest `json:"resource"`
	Requirement            Requirement     `json:"requirement"`
	Deadline               time.Time       `json:"deadline"`
	LeaseTTL               time.Duration   `json:"leaseTtl"`
	IssuedAt               time.Time       `json:"issuedAt"`
	AcceptedAt             *time.Time      `json:"acceptedAt,omitempty"`
	ExpiresAt              time.Time       `json:"expiresAt"`
	RenewBy                time.Time       `json:"renewBy"`
	RenewedAt              *time.Time      `json:"renewedAt,omitempty"`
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
	GrantID                string          `json:"grantId,omitempty"`
	OfferID                string          `json:"offerId,omitempty"`
	CapabilityConstraints  []string        `json:"capabilityConstraints,omitempty"`
	NegotiatedCapabilities []string        `json:"negotiatedCapabilities,omitempty"`
	SandboxClass           string          `json:"sandboxClass,omitempty"`
	GPUIsolation           string          `json:"gpuIsolation,omitempty"`
	SecretDeliveryMode     string          `json:"secretDeliveryMode"`
	ImageDigest            string          `json:"imageDigest,omitempty"`
	State                  string          `json:"state"`
	Outcome                string          `json:"outcome,omitempty"`
	Code                   string          `json:"code,omitempty"`
	Reason                 string          `json:"reason,omitempty"`
	Draining               bool            `json:"draining,omitempty"`
	TerminalAt             *time.Time      `json:"terminalAt,omitempty"`
	AllocatedGPUs          []string        `json:"allocatedGpus,omitempty"`
	OriginReservationKey   string          `json:"originReservationKey,omitempty"`
	ProviderReservationKey string          `json:"providerReservationKey,omitempty"`
	OriginQuotaDecision    *QuotaDecision  `json:"originQuotaDecision,omitempty"`
	ProviderQuotaDecision  *QuotaDecision  `json:"providerQuotaDecision,omitempty"`
	Result                 *VerifiedResult `json:"result,omitempty"`
	MaxOutputBytes         int64           `json:"maxOutputBytes,omitempty"`
	MaxFiles               int             `json:"maxFiles,omitempty"`
	MaxLogBytes            int64           `json:"maxLogBytes,omitempty"`

	job JobRequirement
}

// DispatchRecord is the stable origin view of one dispatch/placement.
type DispatchRecord struct {
	SchemaVersion int               `json:"schemaVersion"`
	Decision      PlacementDecision `json:"decision"`
	Lease         *OriginLease      `json:"lease,omitempty"`
	Result        *VerifiedResult   `json:"result,omitempty"`
	State         string            `json:"state"`
	Outcome       string            `json:"outcome,omitempty"`
	Code          string            `json:"code,omitempty"`
	Reason        string            `json:"reason,omitempty"`
}

type storedDispatch struct {
	decision    PlacementDecision
	leaseID     string
	state       string
	outcome     string
	code        string
	reason      string
	result      *VerifiedResult
	requestHash string
	job         JobRequirement
}

// Origin holds origin-authoritative federation state: pinned peers,
// enrollments, grants, quota ledger, leases, dispatch records, and audit.
type Origin struct {
	mu             sync.Mutex
	now            func() time.Time
	keyPair        *KeyPair
	installationID string
	trust          *TrustRegistry
	grants         map[string]*FederationGrant
	providers      map[string]*Provider
	quota          *QuotaLedger
	leases         map[string]*OriginLease
	dispatches     map[string]*storedDispatch
	highestFence   map[string]uint64
	audit          auditLog
}

// NewOrigin creates an in-memory origin peer. quotaLimits/quotaMax configure
// the additive origin federated-pool quota ledger; admission empty defaults
// to refuse.
func NewOrigin(keyPair *KeyPair, now func() time.Time, quotaLimits, quotaMax ResourceRequest, admission string) (*Origin, error) {
	if keyPair == nil {
		return nil, errCode(CodeIdentityInvalid, "origin identity key pair is required", "origin")
	}
	if now == nil {
		now = time.Now
	}
	if admission == "" {
		admission = AdmissionRefuse
	}
	id, err := InstallationIDForPublicKey(keyPair.PublicKey())
	if err != nil {
		return nil, err
	}
	return &Origin{
		now:            now,
		keyPair:        keyPair,
		installationID: id,
		trust:          NewTrustRegistry(now, nil),
		grants:         map[string]*FederationGrant{},
		providers:      map[string]*Provider{},
		quota:          NewQuotaLedger("origin/"+id, QuotaSideOrigin, quotaLimits, quotaMax, admission, now),
		leases:         map[string]*OriginLease{},
		dispatches:     map[string]*storedDispatch{},
		highestFence:   map[string]uint64{},
	}, nil
}

func (o *Origin) clock() time.Time {
	if o.now == nil {
		return time.Now()
	}
	return o.now()
}

// InstallationID returns the origin installation identity.
func (o *Origin) InstallationID() string { return o.installationID }

// Fingerprint returns the origin public-key fingerprint.
func (o *Origin) Fingerprint() string { return o.keyPair.Fingerprint() }

// Trust returns the origin trust/enrollment registry.
func (o *Origin) Trust() *TrustRegistry { return o.trust }

// Quota returns the origin federated-pool quota ledger.
func (o *Origin) Quota() *QuotaLedger { return o.quota }

// PinInstallation explicitly pins a peer installation key.
func (o *Origin) PinInstallation(installationID string, pub ed25519.PublicKey) error {
	_, err := o.trust.PinInstallation(installationID, pub)
	return err
}

// IssueEnrollmentToken creates a one-time token issued by this origin.
func (o *Origin) IssueEnrollmentToken(req EnrollmentTokenRequest) (EnrollmentToken, error) {
	if req.IssuerInstallationID == "" {
		req.IssuerInstallationID = o.installationID
	}
	if req.IssuerInstallationID != o.installationID {
		return EnrollmentToken{}, errCode(CodeIdentityInvalid, "enrollment token issuer must be this origin", "issuerInstallationId")
	}
	return o.trust.IssueEnrollmentToken(req)
}

// RedeemEnrollment verifies and records an enrollment at this origin.
func (o *Origin) RedeemEnrollment(req EnrollmentRedemption) (Enrollment, error) {
	return o.trust.RedeemEnrollment(req)
}

// RevokeWorker revokes an enrollment. New placement and origin-side renewal
// stop immediately; bounded lease expiry terminates in-flight work.
func (o *Origin) RevokeWorker(workerID, reason string) error {
	return o.trust.RevokeWorker(workerID, reason)
}

// AddGrant adds or replaces an origin-side grant.
func (o *Origin) AddGrant(g FederationGrant) error {
	if err := g.validate(); err != nil {
		return err
	}
	g.SchemaVersion = SchemaVersion
	if g.IssuerInstallationID == "" {
		g.IssuerInstallationID = o.installationID
	}
	cp := cloneGrant(g)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.grants[g.ID] = &cp
	return nil
}

// RevokeGrant revokes a grant. Existing leases stop renewing and expire
// within their bounded TTL.
func (o *Origin) RevokeGrant(id, reason string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	g, ok := o.grants[id]
	if !ok {
		return errCode(CodeGrantMissing, "grant is unknown", "grantId")
	}
	if g.Revoked {
		return nil
	}
	now := o.clock().UTC()
	g.Revoked = true
	g.RevokedAt = &now
	g.RevocationReason = reason
	return nil
}

// Grant returns a copy of a grant.
func (o *Origin) Grant(id string) (FederationGrant, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	g, ok := o.grants[id]
	if !ok {
		return FederationGrant{}, false
	}
	return cloneGrant(*g), true
}

// RegisterProvider registers a fake provider peer with this origin.
func (o *Origin) RegisterProvider(p *Provider) error {
	if p == nil {
		return errCode(CodeInvalidRequest, "provider is nil", "provider")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.providers[p.InstallationID()] = p
	return nil
}

func cloneGrant(g FederationGrant) FederationGrant {
	g.AllowedWorkerIDs = append([]string(nil), g.AllowedWorkerIDs...)
	g.AllowedOperations = append([]string(nil), g.AllowedOperations...)
	g.AllowedTrustTiers = append([]string(nil), g.AllowedTrustTiers...)
	g.AllowedTenants = append([]string(nil), g.AllowedTenants...)
	g.AllowedWorkspaces = append([]string(nil), g.AllowedWorkspaces...)
	g.AllowedEnvironments = append([]string(nil), g.AllowedEnvironments...)
	g.AllowedProjects = append([]string(nil), g.AllowedProjects...)
	g.AllowedDataClasses = append([]string(nil), g.AllowedDataClasses...)
	g.AllowedResidencies = append([]string(nil), g.AllowedResidencies...)
	g.AllowedGPUIsolation = append([]string(nil), g.AllowedGPUIsolation...)
	g.AllowedSecretDeliveryModes = append([]string(nil), g.AllowedSecretDeliveryModes...)
	if g.RevokedAt != nil {
		v := *g.RevokedAt
		g.RevokedAt = &v
	}
	return g
}

func (o *Origin) buildCandidatesLocked(job JobRequirement) []PlacementCandidate {
	providerIDs := make([]string, 0, len(o.providers))
	for id := range o.providers {
		providerIDs = append(providerIDs, id)
	}
	sort.Strings(providerIDs)
	grantIDs := make([]string, 0, len(o.grants))
	for id := range o.grants {
		grantIDs = append(grantIDs, id)
	}
	sort.Strings(grantIDs)

	candidates := make([]PlacementCandidate, 0)
	for _, pid := range providerIDs {
		provider := o.providers[pid]
		offer, workers := provider.placementView()
		pinned, pinnedOK := o.trust.Installation(pid)
		providerPinned := pinnedOK && pinned.Status == enrollmentStatusActive && pinned.Fingerprint == provider.Fingerprint()

		matchingGrants := make([]*FederationGrant, 0)
		for _, gid := range grantIDs {
			g := o.grants[gid]
			if g.SubjectInstallationID != pid {
				continue
			}
			if job.GrantID != "" && g.ID != job.GrantID {
				continue
			}
			cp := cloneGrant(*g)
			matchingGrants = append(matchingGrants, &cp)
		}
		if len(matchingGrants) == 0 {
			matchingGrants = append(matchingGrants, nil)
		}
		for _, worker := range workers {
			enr, ok := o.trust.Enrollment(worker.WorkerID)
			var enrPtr *Enrollment
			tier := ""
			if ok {
				e := cloneEnrollment(enr)
				enrPtr = &e
				tier = e.TrustTier
			}
			for _, grant := range matchingGrants {
				grantID := "none"
				if grant != nil {
					grantID = grant.ID
				}
				offerCopy := cloneOffer(offer)
				cand := PlacementCandidate{
					CandidateID:            worker.WorkerID + "@" + grantID,
					ProviderInstallationID: pid,
					ProviderPinned:         providerPinned,
					ProviderFingerprint:    provider.Fingerprint(),
					WorkerID:               worker.WorkerID,
					WorkerFingerprint:      worker.Fingerprint,
					TrustTier:              tier,
					Enrollment:             enrPtr,
					Offer:                  &offerCopy,
					Grant:                  grant,
					Profile:                cloneProfile(worker.Profile),
					Labels:                 append([]string(nil), worker.Labels...),
					Drained:                worker.Drained,
					Disabled:               worker.Disabled,
					LastHeartbeat:          worker.LastHeartbeat,
					Endpoint:               provider.Endpoint,
				}
				candidates = append(candidates, cand)
			}
		}
	}
	return candidates
}

// Dispatch runs placement, origin quota reservation, provider admission, and
// signed lease acceptance. Refusals are returned in the decision with explicit
// explain fields; accepted leases are returned in DispatchRecord.
func (o *Origin) Dispatch(job JobRequirement) DispatchRecord {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, snap := o.dispatchLocked(job)
	return snap
}

func (o *Origin) dispatchLocked(job JobRequirement) (*storedDispatch, DispatchRecord) {
	now := o.clock().UTC()
	o.pruneOriginLocked(now)
	normalized, err := job.normalized(o.installationID, now)
	if err != nil {
		dec := o.invalidDecision(job, now, err)
		return nil, DispatchRecord{SchemaVersion: SchemaVersion, Decision: dec, State: "refused", Code: CodeOf(err), Reason: err.Error()}
	}
	job = normalized
	raw, _ := jsonMarshalCanonical(job)
	hashRaw := sha256.Sum256(raw)
	requestHash := "sha256:" + hex.EncodeToString(hashRaw[:])
	if prev, ok := o.dispatches[job.IdempotencyKey]; ok {
		if prev.requestHash == requestHash {
			return prev, o.snapshotLocked(prev)
		}
		dec := PlacementDecision{
			SchemaVersion: SchemaVersion, PolicyVersion: PlacementPolicyVersion, EvaluatedAt: now,
			Mode: "refused", JobID: job.JobID, Pipeline: job.Pipeline, Attempt: job.Attempt, DatumID: job.DatumID,
			OriginInstallationID: o.installationID, DataClass: job.DataClass, Residency: job.Residency,
			Federated: true, Fallback: "none", RefusalCode: CodeIdempotencyConflict,
			RefusalMessage: "idempotency key was already used with different request fields",
		}
		return nil, DispatchRecord{SchemaVersion: SchemaVersion, Decision: dec, State: "refused", Code: CodeIdempotencyConflict, Reason: dec.RefusalMessage}
	}

	candidates := o.buildCandidatesLocked(job)
	dec := EvaluatePlacement(PlacementInput{
		Now: now, OriginInstallationID: o.installationID, Job: job,
		Candidates: candidates, OriginQuota: o.quota, OriginQuotaKey: job.IdempotencyKey,
	})
	if dec.Mode != "federated" || dec.Chosen == nil {
		o.auditRefusalLocked("placement.refused", job, nil, dec.RefusalCode, dec.RefusalMessage, now)
		return nil, DispatchRecord{SchemaVersion: SchemaVersion, Decision: dec, State: "refused", Code: dec.RefusalCode, Reason: dec.RefusalMessage}
	}

	var chosenCand *PlacementCandidate
	for i := range candidates {
		if candidates[i].CandidateID == dec.Chosen.CandidateID {
			chosenCand = &candidates[i]
			break
		}
	}
	if chosenCand == nil || chosenCand.Grant == nil || chosenCand.Offer == nil {
		dec.Mode = "refused"
		dec.RefusalCode = CodeUnplaceable
		dec.RefusalMessage = "chosen candidate is incomplete"
		dec.Chosen = nil
		o.auditRefusalLocked("placement.refused", job, nil, dec.RefusalCode, dec.RefusalMessage, now)
		return nil, DispatchRecord{SchemaVersion: SchemaVersion, Decision: dec, State: "refused", Code: dec.RefusalCode, Reason: dec.RefusalMessage}
	}

	// Bound origin reservation by the absolute deadline plus the bounded
	// reconciliation window.
	hold := job.Deadline.Sub(now) + ReconciliationWindow + MaxClockSkew
	if hold > MaxReservationTTL {
		hold = MaxReservationTTL
	}
	if hold <= 0 {
		hold = time.Second
	}
	originQuota := o.quota.Reserve(job.IdempotencyKey, job.Resource, hold)
	if !originQuota.Allowed {
		dec.Mode = "refused"
		dec.RefusalCode = originQuota.Code
		dec.RefusalMessage = originQuota.Message
		dec.QuotaDecision = &originQuota
		dec.WaitingReason = "origin quota admission refused"
		dec.Chosen = nil
		o.auditRefusalLocked("dispatch.refused", job, nil, originQuota.Code, originQuota.Message, now)
		return nil, DispatchRecord{SchemaVersion: SchemaVersion, Decision: dec, State: "refused", Code: originQuota.Code, Reason: originQuota.Message}
	}
	releaseOrigin := func() { o.quota.Release(job.IdempotencyKey) }

	// Effective bounded lease TTL.
	maxLease := positiveMin(chosenCand.Offer.MaxLeaseDuration, chosenCand.Profile.MaxLeaseDuration)
	ttl := job.LeaseTTL
	if maxLease > 0 && ttl > maxLease {
		ttl = maxLease
	}
	if ttl > MaxReservationTTL {
		ttl = MaxReservationTTL
	}
	if remaining := job.Deadline.Sub(now); remaining < ttl {
		ttl = remaining
	}
	if ttl <= 0 {
		releaseOrigin()
		dec.Mode = "refused"
		dec.RefusalCode = CodeDeadlineExceeded
		dec.RefusalMessage = "no bounded lease time remains before the deadline"
		dec.Chosen = nil
		o.auditRefusalLocked("dispatch.refused", job, nil, dec.RefusalCode, dec.RefusalMessage, now)
		return nil, DispatchRecord{SchemaVersion: SchemaVersion, Decision: dec, State: "refused", Code: dec.RefusalCode, Reason: dec.RefusalMessage}
	}

	fenceKey := job.JobID + "\x00" + job.DatumID
	fence := o.highestFence[fenceKey] + 1
	o.highestFence[fenceKey] = fence
	leaseID := deterministicLeaseID(o.installationID, job.JobID, job.DatumID, job.IdempotencyKey, fence)
	expiresAt := now.Add(ttl)
	if expiresAt.After(job.Deadline) {
		expiresAt = job.Deadline
	}
	mode := job.Requirement.SecretDeliveryMode
	if mode == "" {
		mode = SecretModeNone
	}
	req := LeaseRequest{
		SchemaVersion: SchemaVersion, LeaseID: leaseID, IdempotencyKey: job.IdempotencyKey,
		JobID: job.JobID, Pipeline: job.Pipeline, Attempt: job.Attempt, DatumID: job.DatumID,
		FencingToken: fence, PlanHash: job.PlanHash, Inputs: append([]InputDigest(nil), job.Inputs...),
		Resource: job.Resource, Requirement: job.Requirement, Deadline: job.Deadline, LeaseTTL: ttl,
		IssuedAt: now, ExpiresAt: expiresAt, TrustTier: chosenCand.TrustTier, DataClass: job.DataClass,
		Residency: job.Residency, Tenant: job.Tenant, Workspace: job.Workspace,
		Environment: job.Environment, Project: job.Project,
		OriginInstallationID: o.installationID, ProviderInstallationID: chosenCand.ProviderInstallationID,
		WorkerID: chosenCand.WorkerID, OriginFingerprint: o.keyPair.Fingerprint(),
		ProviderFingerprint: chosenCand.ProviderFingerprint, WorkerFingerprint: chosenCand.WorkerFingerprint,
		GrantID: chosenCand.Grant.ID, OfferID: chosenCand.Offer.ID,
		CapabilityConstraints:  append([]string(nil), dec.Chosen.CapabilityConstraints...),
		NegotiatedCapabilities: append([]string(nil), dec.Chosen.NegotiatedCapabilities...),
		SandboxClass:           dec.Chosen.SandboxClass, GPUIsolation: dec.Chosen.GPUIsolation,
		SecretDeliveryMode: mode, ImageDigest: job.ImageDigest,
	}
	signedReq, err := signLeaseRequest(o.keyPair, req)
	if err != nil {
		releaseOrigin()
		return nil, o.refuseLocked(&dec, job, chosenCand, CodeSignatureInvalid, err.Error(), "origin", now)
	}
	provider := o.providers[chosenCand.ProviderInstallationID]
	if provider == nil {
		releaseOrigin()
		return nil, o.refuseLocked(&dec, job, chosenCand, CodeProviderUnreachable, "provider peer is not registered", "", now)
	}
	signedAcc, acceptErr := provider.AcceptLease(signedReq)
	if acceptErr != nil {
		releaseOrigin()
		code := CodeOf(acceptErr)
		msg := acceptErr.Error()
		var qd *QuotaDecision
		if fe, ok := acceptErr.(*Error); ok && fe.Quota != nil {
			q := *fe.Quota
			qd = &q
		}
		return nil, o.refuseLocked(&dec, job, chosenCand, code, msg, "provider", now, qd)
	}

	// Verify the provider-signed acceptance against the pinned provider key.
	pinned, ok := o.trust.Installation(chosenCand.ProviderInstallationID)
	if !ok || pinned.Status != enrollmentStatusActive {
		releaseOrigin()
		return nil, o.refuseLocked(&dec, job, chosenCand, CodeTrustNotPinned, "provider installation is not pinned and active at acceptance", "provider", now)
	}
	if !signedAcc.verify(pinned.PublicKey) || signedAcc.ProviderFingerprint != pinned.Fingerprint {
		releaseOrigin()
		return nil, o.refuseLocked(&dec, job, chosenCand, CodeSignatureInvalid, "provider lease acceptance signature is invalid", "provider", now)
	}
	acc := signedAcc.Acceptance
	if acc.LeaseID != leaseID || acc.IdempotencyKey != job.IdempotencyKey || acc.FencingToken != fence ||
		acc.OriginInstallationID != o.installationID || acc.ProviderInstallationID != chosenCand.ProviderInstallationID ||
		acc.WorkerID != chosenCand.WorkerID || acc.State != LeaseStateActive ||
		!acc.ExpiresAt.Equal(req.ExpiresAt) || acc.Deadline.After(job.Deadline) ||
		acc.AcceptedAt.Before(now.Add(-MaxClockSkew)) || acc.AcceptedAt.After(now.Add(MaxClockSkew)) {
		releaseOrigin()
		return nil, o.refuseLocked(&dec, job, chosenCand, CodeIdentityInvalid, "provider acceptance does not match the lease intent", "provider", now)
	}
	if req.Resource.GPUs > 0 && len(acc.AllocatedGPUs) != req.Resource.GPUs {
		releaseOrigin()
		return nil, o.refuseLocked(&dec, job, chosenCand, CodeCapacityUnavailable, "provider acceptance allocated an unexpected GPU count", "provider", now)
	}
	if req.Resource.GPUs == 0 && len(acc.AllocatedGPUs) != 0 {
		releaseOrigin()
		return nil, o.refuseLocked(&dec, job, chosenCand, CodeIdentityInvalid, "provider allocated GPUs not requested by the lease", "provider", now)
	}
	if acc.QuotaDecision != nil && !acc.QuotaDecision.Allowed {
		releaseOrigin()
		q := *acc.QuotaDecision
		return nil, o.refuseLocked(&dec, job, chosenCand, acc.QuotaDecision.Code, acc.QuotaDecision.Message, "provider", now, &q)
	}

	acceptedAt := now
	lease := &OriginLease{
		SchemaVersion: SchemaVersion, LeaseID: leaseID, IdempotencyKey: job.IdempotencyKey,
		JobID: job.JobID, Pipeline: job.Pipeline, Attempt: job.Attempt, DatumID: job.DatumID,
		FencingToken: fence, PlanHash: job.PlanHash, Inputs: append([]InputDigest(nil), job.Inputs...),
		Resource: job.Resource, Requirement: job.Requirement, Deadline: job.Deadline, LeaseTTL: ttl,
		IssuedAt: now, AcceptedAt: &acceptedAt, ExpiresAt: acc.ExpiresAt, RenewBy: acc.RenewBy,
		TrustTier: chosenCand.TrustTier, DataClass: job.DataClass, Residency: job.Residency,
		Tenant: job.Tenant, Workspace: job.Workspace, Environment: job.Environment, Project: job.Project,
		OriginInstallationID: o.installationID, ProviderInstallationID: chosenCand.ProviderInstallationID,
		WorkerID: chosenCand.WorkerID, OriginFingerprint: o.keyPair.Fingerprint(),
		ProviderFingerprint: chosenCand.ProviderFingerprint, WorkerFingerprint: chosenCand.WorkerFingerprint,
		GrantID: chosenCand.Grant.ID, OfferID: chosenCand.Offer.ID,
		CapabilityConstraints:  append([]string(nil), dec.Chosen.CapabilityConstraints...),
		NegotiatedCapabilities: append([]string(nil), dec.Chosen.NegotiatedCapabilities...),
		SandboxClass:           dec.Chosen.SandboxClass, GPUIsolation: dec.Chosen.GPUIsolation,
		SecretDeliveryMode: mode, ImageDigest: job.ImageDigest,
		State: LeaseStateActive, Outcome: "active",
		AllocatedGPUs:        append([]string(nil), acc.AllocatedGPUs...),
		OriginReservationKey: job.IdempotencyKey, ProviderReservationKey: leaseID,
		OriginQuotaDecision: cloneQuotaDecisionPtr(&originQuota), ProviderQuotaDecision: cloneQuotaDecisionPtr(acc.QuotaDecision),
		MaxOutputBytes: effectiveMaxOutputBytes(job, chosenCand),
		MaxFiles:       effectiveMaxFiles(job, chosenCand),
		MaxLogBytes:    positiveMinInt64(chosenCand.Profile.MaxLogBytes, MaxShippedLogBytes),
		job:            job,
	}
	dec.Chosen.LeaseID = leaseID
	dec.Chosen.FencingToken = fence
	exp := lease.ExpiresAt
	dec.Chosen.LeaseExpiresAt = &exp
	dec.Chosen.AllocatedGPUs = append([]string(nil), acc.AllocatedGPUs...)
	dec.Chosen.QuotaDecisions = []QuotaDecision{}
	if lease.OriginQuotaDecision != nil {
		dec.Chosen.QuotaDecisions = append(dec.Chosen.QuotaDecisions, *lease.OriginQuotaDecision)
	}
	if lease.ProviderQuotaDecision != nil {
		dec.Chosen.QuotaDecisions = append(dec.Chosen.QuotaDecisions, *lease.ProviderQuotaDecision)
	}

	o.leases[leaseID] = lease
	stored := &storedDispatch{
		decision: dec, leaseID: leaseID, state: LeaseStateActive, outcome: "active",
		requestHash: requestHash, job: job,
	}
	o.dispatches[job.IdempotencyKey] = stored
	o.audit.append(AuditRecord{
		At: now, Action: "dispatch.accepted", JobID: job.JobID, Pipeline: job.Pipeline,
		Attempt: job.Attempt, DatumID: job.DatumID, OriginInstallationID: o.installationID,
		ProviderInstallationID: chosenCand.ProviderInstallationID, WorkerID: chosenCand.WorkerID,
		ProviderFingerprint: chosenCand.ProviderFingerprint, WorkerFingerprint: chosenCand.WorkerFingerprint,
		GrantID: chosenCand.Grant.ID, OfferID: chosenCand.Offer.ID, TrustTier: chosenCand.TrustTier,
		DataClass: job.DataClass, Residency: job.Residency, LeaseID: leaseID, FencingToken: fence,
		InputDigests: inputDigestList(job.Inputs), Capabilities: append([]string(nil), lease.CapabilityConstraints...),
		SandboxClass: lease.SandboxClass, GPUIsolation: lease.GPUIsolation, SecretDeliveryMode: mode,
		Outcome: "active",
	})
	return stored, o.snapshotLocked(stored)
}

func (o *Origin) refuseLocked(dec *PlacementDecision, job JobRequirement, cand *PlacementCandidate, code, msg, side string, now time.Time, qd ...*QuotaDecision) DispatchRecord {
	dec.Mode = "refused"
	dec.RefusalCode = code
	dec.RefusalMessage = msg
	dec.WaitingReason = "no placement occurred; origin reservation released"
	if cand != nil {
		dec.markCandidateRejected(cand.CandidateID, code, msg, side)
	}
	if len(qd) > 0 && qd[0] != nil {
		dec.QuotaDecision = qd[0]
	}
	dec.Chosen = nil
	o.auditRefusalLocked("dispatch.refused", job, cand, code, msg, now)
	return DispatchRecord{SchemaVersion: SchemaVersion, Decision: *dec, State: "refused", Code: code, Reason: msg}
}

func (d *PlacementDecision) markCandidateRejected(candidateID, code, msg, field string) {
	for i := range d.Candidates {
		if d.Candidates[i].CandidateID != candidateID {
			continue
		}
		d.Candidates[i].Eligible = false
		d.Candidates[i].Reasons = append(d.Candidates[i].Reasons, Rejection{Code: code, Message: msg, Field: field})
		rej := RejectedCandidate{
			CandidateID: d.Candidates[i].CandidateID, ProviderInstallationID: d.Candidates[i].ProviderInstallationID,
			WorkerID: d.Candidates[i].WorkerID, Reasons: append([]Rejection(nil), d.Candidates[i].Reasons...),
		}
		d.RejectedCandidates = append(d.RejectedCandidates, rej)
	}
}

func (o *Origin) invalidDecision(job JobRequirement, now time.Time, err error) PlacementDecision {
	return PlacementDecision{
		SchemaVersion: SchemaVersion, PolicyVersion: PlacementPolicyVersion, EvaluatedAt: now,
		Mode: "refused", JobID: job.JobID, Pipeline: job.Pipeline, Attempt: job.Attempt, DatumID: job.DatumID,
		OriginInstallationID: o.installationID, DataClass: normalizeDataClass(job.DataClass),
		Federated: true, Fallback: "none", RefusalCode: CodeInvalidRequest, RefusalMessage: err.Error(),
	}
}

func inputDigestList(inputs []InputDigest) []string {
	if len(inputs) == 0 {
		return nil
	}
	out := make([]string, 0, len(inputs))
	for _, in := range inputs {
		out = append(out, in.Digest)
	}
	sort.Strings(out)
	return out
}

func (o *Origin) auditRefusalLocked(action string, job JobRequirement, chosen *PlacementCandidate, code, reason string, now time.Time) {
	rec := AuditRecord{
		At: now, Action: action, JobID: job.JobID, Pipeline: job.Pipeline, Attempt: job.Attempt,
		DatumID: job.DatumID, OriginInstallationID: o.installationID, DataClass: normalizeDataClass(job.DataClass),
		Residency: job.Residency, InputDigests: inputDigestList(job.Inputs),
		SecretDeliveryMode: job.Requirement.SecretDeliveryMode, Outcome: "refused", Code: code, Reason: reason,
	}
	if chosen != nil {
		rec.ProviderInstallationID = chosen.ProviderInstallationID
		rec.WorkerID = chosen.WorkerID
		rec.ProviderFingerprint = chosen.ProviderFingerprint
		rec.WorkerFingerprint = chosen.WorkerFingerprint
		if chosen.Grant != nil {
			rec.GrantID = chosen.Grant.ID
		}
		if chosen.Offer != nil {
			rec.OfferID = chosen.Offer.ID
		}
		rec.TrustTier = chosen.TrustTier
	}
	o.audit.append(rec)
}

// DispatchRecord returns the current stored snapshot for an idempotency key.
func (o *Origin) DispatchRecord(idempotencyKey string) (DispatchRecord, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	stored, ok := o.dispatches[idempotencyKey]
	if !ok {
		return DispatchRecord{}, false
	}
	return o.snapshotLocked(stored), true
}

// Lease returns a safe copy of an origin lease record.
func (o *Origin) Lease(leaseID string) (OriginLease, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	lease, ok := o.leases[leaseID]
	if !ok {
		return OriginLease{}, false
	}
	return cloneOriginLease(*lease), true
}

// Leases returns all retained leases sorted by lease ID.
func (o *Origin) Leases() []OriginLease {
	o.mu.Lock()
	defer o.mu.Unlock()
	ids := make([]string, 0, len(o.leases))
	for id := range o.leases {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]OriginLease, 0, len(ids))
	for _, id := range ids {
		out = append(out, cloneOriginLease(*o.leases[id]))
	}
	return out
}

// RenewLease performs an origin-signed lease renewal. It stops renewing on
// revocation/deadline/expiry and never infers success from a missed renewal.
func (o *Origin) RenewLease(leaseID string) (SignedLeaseRenewal, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock().UTC()
	lease, stored, err := o.findLeaseLocked(leaseID)
	if err != nil {
		return SignedLeaseRenewal{}, err
	}
	if LeaseTerminal(lease.State) {
		return SignedLeaseRenewal{}, terminalOriginLeaseError(lease)
	}
	if !now.Before(lease.ExpiresAt) {
		o.failLeaseLocked(lease, stored, LeaseStateExpired, CodeLeaseExpired, "lease expired before renewal", "failure", now)
		return SignedLeaseRenewal{}, errCode(CodeLeaseExpired, "lease expired before renewal", "leaseId")
	}
	// Revocation of the source enrollment or grant blocks renewal immediately;
	// the lease is left to bounded expiry rather than extended.
	if enr, ok := o.trust.Enrollment(lease.WorkerID); !ok {
		return SignedLeaseRenewal{}, errCode(CodeEnrollmentMissing, "worker enrollment is missing", "workerId")
	} else if enr.Status != enrollmentStatusActive {
		return SignedLeaseRenewal{}, errCode(CodeEnrollmentRevoked, "worker enrollment is revoked; renewal stopped", "workerId")
	}
	if g, ok := o.grants[lease.GrantID]; !ok {
		return SignedLeaseRenewal{}, errCode(CodeGrantMissing, "grant is missing", "grantId")
	} else if err := g.active(now); err != nil {
		return SignedLeaseRenewal{}, err
	}
	if pinned, ok := o.trust.Installation(lease.ProviderInstallationID); !ok || pinned.Status != enrollmentStatusActive {
		return SignedLeaseRenewal{}, errCode(CodeTrustNotPinned, "provider installation is not pinned and active", "providerInstallationId")
	}
	provider := o.providers[lease.ProviderInstallationID]
	if provider == nil {
		lease.State = LeaseStateUnreconciled
		lease.Code = CodeProviderUnreachable
		lease.Reason = "provider peer is not registered"
		syncStoredLease(stored, lease)
		return SignedLeaseRenewal{}, errCode(CodeProviderUnreachable, "provider peer is not registered", "provider")
	}
	req := RenewLeaseRequest{
		LeaseID: lease.LeaseID, FencingToken: lease.FencingToken,
		OriginInstallationID: o.installationID, ProviderInstallationID: lease.ProviderInstallationID,
		WorkerID: lease.WorkerID, RequestedAt: now,
	}
	signedReq, err := signRenewRequest(o.keyPair, req)
	if err != nil {
		return SignedLeaseRenewal{}, err
	}
	signedRenewal, renewErr := provider.RenewLease(signedReq)
	if renewErr != nil {
		code := CodeOf(renewErr)
		if !renewalErrorIsUnknownOutcome(code) {
			// Policy revocation/expiry of an authorization stops renewal while
			// leaving the bounded active lease to expire normally.
			lease.Code = code
			lease.Reason = renewErr.Error()
			syncStoredLease(stored, lease)
			o.audit.append(o.leaseAuditRecord(lease, "lease.renewal_stopped", code, renewErr.Error(), now))
			return SignedLeaseRenewal{}, renewErr
		}
		if lease.State != LeaseStateUnreconciled {
			lease.State = LeaseStateUnreconciled
			lease.Outcome = "unknown"
			lease.Code = code
			lease.Reason = renewErr.Error()
			syncStoredLease(stored, lease)
			o.audit.append(o.leaseAuditRecord(lease, "lease.unreconciled", code, renewErr.Error(), now))
		}
		return SignedLeaseRenewal{}, renewErr
	}
	pinned, ok := o.trust.Installation(lease.ProviderInstallationID)
	if !ok || pinned.Status != enrollmentStatusActive {
		return SignedLeaseRenewal{}, errCode(CodeTrustNotPinned, "provider installation is not pinned and active", "providerInstallationId")
	}
	if !signedRenewal.verify(pinned.PublicKey) || signedRenewal.ProviderFingerprint != pinned.Fingerprint {
		lease.State = LeaseStateUnreconciled
		lease.Code = CodeSignatureInvalid
		lease.Reason = "provider renewal signature is invalid"
		syncStoredLease(stored, lease)
		return SignedLeaseRenewal{}, errCode(CodeSignatureInvalid, lease.Reason, "signature")
	}
	r := signedRenewal.Renewal
	if r.LeaseID != lease.LeaseID || r.FencingToken != lease.FencingToken || r.State != LeaseStateActive ||
		!r.ExpiresAt.After(now) || r.ExpiresAt.After(lease.Deadline) ||
		r.ExpiresAt.Sub(now) > lease.LeaseTTL+MaxClockSkew {
		lease.State = LeaseStateUnreconciled
		lease.Code = CodeIdentityInvalid
		lease.Reason = "provider renewal does not match the lease"
		syncStoredLease(stored, lease)
		return SignedLeaseRenewal{}, errCode(CodeIdentityInvalid, lease.Reason, "renewal")
	}
	lease.ExpiresAt = r.ExpiresAt
	lease.RenewBy = r.RenewBy
	lease.RenewedAt = &now
	lease.Draining = r.Draining
	lease.State = LeaseStateActive
	lease.Code = ""
	lease.Reason = ""
	lease.Outcome = "active"
	o.quota.Extend(lease.OriginReservationKey, lease.ExpiresAt.Add(MaxClockSkew+ReconciliationWindow))
	syncStoredLease(stored, lease)
	o.audit.append(o.leaseAuditRecord(lease, "lease.renewed", "", "", now))
	return signedRenewal, nil
}

func renewalErrorIsUnknownOutcome(code string) bool {
	switch code {
	case CodeGrantRevoked, CodeGrantExpired, CodeGrantMissing,
		CodeOfferRevoked, CodeOfferExpired,
		CodeEnrollmentRevoked, CodeEnrollmentMissing,
		CodeRevoked, CodeTrustNotPinned, CodeLeaseTTLExceeded:
		return false
	default:
		return true
	}
}

func terminalOriginLeaseError(lease *OriginLease) error {
	code := CodeLeaseNotActive
	switch lease.State {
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
	msg := lease.Reason
	if msg == "" {
		msg = "lease is not active"
	}
	return errCode(code, msg, "leaseId")
}

// CancelLease sends a signed cancellation and settles it within the bounded
// grace; if the provider is unreachable, expiry/reconciliation enforces the
// bound.
func (o *Origin) CancelLease(leaseID, reason string) (DispatchRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock().UTC()
	lease, stored, err := o.findLeaseLocked(leaseID)
	if err != nil {
		return DispatchRecord{}, err
	}
	if lease.State == LeaseStateCancelled {
		return o.snapshotLocked(stored), nil
	}
	if LeaseTerminal(lease.State) {
		return o.snapshotLocked(stored), terminalOriginLeaseError(lease)
	}
	if reason == "" {
		reason = "cancelled by origin"
	}
	provider := o.providers[lease.ProviderInstallationID]
	if provider == nil {
		lease.State = LeaseStateUnreconciled
		lease.Code = CodeProviderUnreachable
		lease.Reason = "provider peer is not registered; expiry will bound cancellation"
		syncStoredLease(stored, lease)
		return o.snapshotLocked(stored), errCode(CodeProviderUnreachable, lease.Reason, "provider")
	}
	req := CancelLeaseRequest{
		LeaseID: lease.LeaseID, FencingToken: lease.FencingToken, OriginInstallationID: o.installationID,
		ProviderInstallationID: lease.ProviderInstallationID, WorkerID: lease.WorkerID,
		Reason: reason, IssuedAt: now,
	}
	signedReq, err := signCancelRequest(o.keyPair, req)
	if err != nil {
		return o.snapshotLocked(stored), err
	}
	signedStatus, cancelErr := provider.CancelLease(signedReq)
	if cancelErr != nil {
		cancelErr = o.handleUnavailableLocked(lease, stored, CodeOf(cancelErr), cancelErr.Error(), now)
		return o.snapshotLocked(stored), cancelErr
	}
	if err := o.verifyAndApplyStatusLocked(lease, stored, signedStatus, now); err != nil {
		return o.snapshotLocked(stored), err
	}
	return o.snapshotLocked(stored), nil
}

// Reconcile queries providers for all active/unreconciled leases and settles
// deterministic outcomes. It never re-executes an attempt, never publishes
// unverified outputs, and reports unreachable providers as unreconciled until
// expiry.
func (o *Origin) Reconcile() []DispatchRecord {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock().UTC()
	o.pruneOriginLocked(now)
	ids := make([]string, 0, len(o.leases))
	for id, lease := range o.leases {
		if lease.State == LeaseStateActive || lease.State == LeaseStateUnreconciled {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	out := make([]DispatchRecord, 0, len(ids))
	for _, id := range ids {
		lease := o.leases[id]
		stored := o.dispatches[lease.IdempotencyKey]
		if stored == nil {
			continue
		}
		provider := o.providers[lease.ProviderInstallationID]
		if provider == nil {
			_ = o.handleUnavailableLocked(lease, stored, CodeProviderUnreachable, "provider peer is not registered", now)
			out = append(out, o.snapshotLocked(stored))
			continue
		}
		signedStatus, err := provider.LeaseStatus(id)
		if err != nil {
			_ = o.handleUnavailableLocked(lease, stored, CodeOf(err), err.Error(), now)
			out = append(out, o.snapshotLocked(stored))
			continue
		}
		if err := o.verifyAndApplyStatusLocked(lease, stored, signedStatus, now); err != nil {
			_ = o.handleUnavailableLocked(lease, stored, CodeOf(err), err.Error(), now)
		}
		out = append(out, o.snapshotLocked(stored))
	}
	return out
}

// RetryLease creates an explicit new attempt with a higher fencing token
// after the old lease has expired (at-least-once opt-in). Automatic retry is
// never performed by Reconcile.
func (o *Origin) RetryLease(leaseID string) (DispatchRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.clock().UTC()
	lease, stored, err := o.findLeaseLocked(leaseID)
	if err != nil {
		return DispatchRecord{}, err
	}
	if !LeaseTerminal(lease.State) {
		return o.snapshotLocked(stored), errCode(CodeRetryNotAllowed, "lease is still active; retry requires a terminal expired lease", "leaseId")
	}
	if lease.State == LeaseStateCompleted {
		return o.snapshotLocked(stored), errCode(CodeRetryNotAllowed, "completed leases are not retried", "leaseId")
	}
	if now.Before(lease.ExpiresAt.Add(MaxClockSkew)) {
		return o.snapshotLocked(stored), errCode(CodeRetryNotAllowed, "retry is not allowed until the old lease expiry plus clock-skew allowance", "leaseId")
	}
	job := stored.job
	job.Attempt++
	job.PlanHash = ""
	job.IdempotencyKey = fmt.Sprintf("%s#retry-%d", stored.job.IdempotencyKey, job.Attempt)
	_, snap := o.dispatchLocked(job)
	if snap.State == "refused" {
		return snap, errCode(snap.Code, snap.Reason, "retry")
	}
	return snap, nil
}

func (o *Origin) findLeaseLocked(leaseID string) (*OriginLease, *storedDispatch, error) {
	lease, ok := o.leases[leaseID]
	if !ok {
		return nil, nil, errCode(CodeUnknownLease, "lease is unknown or past retention", "leaseId")
	}
	stored := o.dispatches[lease.IdempotencyKey]
	if stored == nil {
		return nil, nil, errCode(CodeUnknownLease, "dispatch record is missing for lease", "leaseId")
	}
	return lease, stored, nil
}

func (o *Origin) verifyAndApplyStatusLocked(lease *OriginLease, stored *storedDispatch, signed SignedLeaseStatus, now time.Time) error {
	pinned, ok := o.trust.Installation(lease.ProviderInstallationID)
	if !ok {
		return errCode(CodeTrustNotPinned, "provider installation is not pinned", "providerInstallationId")
	}
	if pinned.Status != enrollmentStatusActive {
		return errCode(CodeRevoked, "provider installation is revoked", "providerInstallationId")
	}
	if !signed.verify(pinned.PublicKey) || signed.ProviderFingerprint != pinned.Fingerprint {
		return errCode(CodeSignatureInvalid, "provider status signature is invalid", "signature")
	}
	st := signed.Status
	if st.LeaseID != lease.LeaseID || st.FencingToken != lease.FencingToken ||
		st.OriginInstallationID != lease.OriginInstallationID || st.ProviderInstallationID != lease.ProviderInstallationID ||
		st.WorkerID != lease.WorkerID {
		return errCode(CodeIdentityInvalid, "provider status identity does not match lease", "leaseId")
	}
	o.applyProviderStatusLocked(lease, stored, st, now)
	return nil
}

func (o *Origin) applyProviderStatusLocked(lease *OriginLease, stored *storedDispatch, st ProviderLeaseStatus, now time.Time) {
	if LeaseTerminal(lease.State) {
		return
	}
	switch st.State {
	case LeaseStateActive:
		if now.After(lease.ExpiresAt.Add(MaxClockSkew)) {
			o.failLeaseLocked(lease, stored, LeaseStateFailed, CodeLeaseExpired, "provider reported active past the bounded expiry allowance", "unknown", now)
			return
		}
		if st.ExpiresAt.After(lease.ExpiresAt) {
			lease.ExpiresAt = st.ExpiresAt
		}
		if st.RenewedAt != nil {
			v := *st.RenewedAt
			lease.RenewedAt = &v
		}
		wasUnreconciled := lease.State == LeaseStateUnreconciled
		lease.State = LeaseStateActive
		lease.Outcome = "active"
		lease.Code = ""
		lease.Reason = ""
		syncStoredLease(stored, lease)
		if wasUnreconciled {
			o.audit.append(o.leaseAuditRecord(lease, "lease.reconciled_active", "", "", now))
		}
	case LeaseStateCompleted:
		if now.After(lease.ExpiresAt.Add(MaxClockSkew)) {
			lease.Result = nil
			o.failLeaseLocked(lease, stored, LeaseStateFailed, CodeLeaseExpired, "late result rejected after lease expiry allowance", "failure", now)
			return
		}
		verified := verifyResult(lease, st.Result, now)
		if !verified.Accepted {
			lease.Result = &verified
			o.failLeaseLocked(lease, stored, LeaseStateFailed, verified.Code, verified.Message, "failure", now)
			return
		}
		if verified.ExitCode != 0 {
			verified.Accepted = false
			verified.Code = CodeExitNonZero
			verified.Message = fmt.Sprintf("remote transform exited with code %d", verified.ExitCode)
			verified.Outputs = nil
			verified.OutputDigests = nil
			verified.TotalBytes = 0
			lease.Result = &verified
			o.failLeaseLocked(lease, stored, LeaseStateFailed, CodeExitNonZero, verified.Message, "failure", now)
			return
		}
		lease.State = LeaseStateCompleted
		lease.Outcome = "success"
		lease.Code = ""
		lease.Reason = ""
		lease.Result = &verified
		o.releaseOriginQuotaLocked(lease)
		o.stampTerminalLocked(lease, now)
		syncStoredLease(stored, lease)
		o.audit.append(o.leaseAuditRecord(lease, "lease.completed", "", "", now))
	case LeaseStateFailed, LeaseStateKilled, LeaseStateExpired, LeaseStateCancelled, LeaseStateSuperseded:
		outcome := "failure"
		if st.State == LeaseStateCancelled {
			outcome = "cancelled"
		}
		lease.Result = nil
		lease.State = st.State
		lease.Outcome = outcome
		lease.Code = st.Code
		lease.Reason = st.Reason
		o.releaseOriginQuotaLocked(lease)
		o.stampTerminalLocked(lease, now)
		syncStoredLease(stored, lease)
		o.audit.append(o.leaseAuditRecord(lease, "lease."+st.State, st.Code, st.Reason, now))
	default:
		lease.Result = nil
		o.failLeaseLocked(lease, stored, LeaseStateFailed, CodeInvalidRequest, "provider reported an unknown lease state", "unknown", now)
	}
}

func (o *Origin) handleUnavailableLocked(lease *OriginLease, stored *storedDispatch, code, reason string, now time.Time) error {
	if code == "" {
		code = CodeProviderUnreachable
	}
	if now.After(lease.ExpiresAt.Add(MaxClockSkew)) {
		lease.Result = nil
		o.failLeaseLocked(lease, stored, LeaseStateFailed, CodeUnknownOutcome, "lease expired with unknown outcome; automatic retry disabled", "unknown", now)
		return errCode(CodeUnknownOutcome, lease.Reason, "lease")
	}
	wasUnreconciled := lease.State == LeaseStateUnreconciled
	lease.State = LeaseStateUnreconciled
	lease.Outcome = "unknown"
	lease.Code = code
	lease.Reason = reason
	syncStoredLease(stored, lease)
	if !wasUnreconciled {
		o.audit.append(o.leaseAuditRecord(lease, "lease.unreconciled", code, reason, now))
	}
	return errCode(code, reason, "provider")
}

// failLeaseLocked settles a lease into a terminal state, releases origin
// quota, discards unverified output, and records value-free audit.
func (o *Origin) failLeaseLocked(lease *OriginLease, stored *storedDispatch, state, code, reason, outcome string, now time.Time) {
	lease.State = state
	lease.Code = code
	lease.Reason = reason
	lease.Outcome = outcome
	if outcome != "success" && lease.Result != nil && !lease.Result.Accepted {
		// Keep the verification failure metadata but never outputs.
		lease.Result.Outputs = nil
		lease.Result.OutputDigests = nil
	}
	o.releaseOriginQuotaLocked(lease)
	o.stampTerminalLocked(lease, now)
	syncStoredLease(stored, lease)
	o.audit.append(o.leaseAuditRecord(lease, "lease."+state, code, reason, now))
}

func (o *Origin) releaseOriginQuotaLocked(lease *OriginLease) {
	if lease.OriginReservationKey != "" {
		o.quota.Release(lease.OriginReservationKey)
	}
}

func (o *Origin) stampTerminalLocked(lease *OriginLease, now time.Time) {
	t := now
	lease.TerminalAt = &t
}

func syncStoredLease(stored *storedDispatch, lease *OriginLease) {
	stored.state = lease.State
	stored.outcome = lease.Outcome
	stored.code = lease.Code
	stored.reason = lease.Reason
	stored.result = cloneVerifiedResult(lease.Result)
}

func (o *Origin) leaseAuditRecord(lease *OriginLease, action, code, reason string, now time.Time) AuditRecord {
	return AuditRecord{
		At: now, Action: action, JobID: lease.JobID, Pipeline: lease.Pipeline, Attempt: lease.Attempt,
		DatumID: lease.DatumID, OriginInstallationID: lease.OriginInstallationID,
		ProviderInstallationID: lease.ProviderInstallationID, WorkerID: lease.WorkerID,
		ProviderFingerprint: lease.ProviderFingerprint, WorkerFingerprint: lease.WorkerFingerprint,
		GrantID: lease.GrantID, OfferID: lease.OfferID, TrustTier: lease.TrustTier,
		DataClass: lease.DataClass, Residency: lease.Residency, LeaseID: lease.LeaseID,
		FencingToken: lease.FencingToken, InputDigests: inputDigestList(lease.Inputs),
		Capabilities: append([]string(nil), lease.CapabilityConstraints...),
		SandboxClass: lease.SandboxClass, GPUIsolation: lease.GPUIsolation,
		SecretDeliveryMode: lease.SecretDeliveryMode, Outcome: lease.Outcome, Code: code, Reason: reason,
	}
}

func (o *Origin) pruneOriginLocked(now time.Time) {
	type terminalRef struct {
		id string
		at time.Time
	}
	terminal := make([]terminalRef, 0)
	for id, lease := range o.leases {
		if !LeaseTerminal(lease.State) {
			continue
		}
		at := now
		if lease.TerminalAt != nil {
			at = *lease.TerminalAt
		}
		if now.Sub(at) > ReconciliationWindow {
			delete(o.leases, id)
			if stored, ok := o.dispatches[lease.IdempotencyKey]; ok && stored.leaseID == id {
				delete(o.dispatches, lease.IdempotencyKey)
			}
			continue
		}
		terminal = append(terminal, terminalRef{id: id, at: at})
	}
	if len(terminal) > MaxTerminalLeases {
		sort.Slice(terminal, func(i, j int) bool {
			if !terminal[i].at.Equal(terminal[j].at) {
				return terminal[i].at.Before(terminal[j].at)
			}
			return terminal[i].id < terminal[j].id
		})
		for i := range len(terminal) - MaxTerminalLeases {
			lease := o.leases[terminal[i].id]
			delete(o.leases, terminal[i].id)
			if lease != nil {
				if stored, ok := o.dispatches[lease.IdempotencyKey]; ok && stored.leaseID == lease.LeaseID {
					delete(o.dispatches, lease.IdempotencyKey)
				}
			}
		}
	}
}

func (o *Origin) snapshotLocked(stored *storedDispatch) DispatchRecord {
	out := DispatchRecord{
		SchemaVersion: SchemaVersion, Decision: stored.decision,
		State: stored.state, Outcome: stored.outcome, Code: stored.code, Reason: stored.reason,
		Result: cloneVerifiedResult(stored.result),
	}
	if lease, ok := o.leases[stored.leaseID]; ok {
		l := cloneOriginLease(*lease)
		out.Lease = &l
	}
	return out
}

func (o *Origin) AuditRecords() []AuditRecord {
	return o.audit.list()
}

func effectiveMaxOutputBytes(job JobRequirement, cand *PlacementCandidate) int64 {
	max := positiveMinInt64(positiveMinInt64(cand.Grant.MaxOutputBytes, cand.Offer.MaxOutputBytes), cand.Profile.MaxOutputBytes)
	if job.Requirement.OutputBytes > 0 {
		max = positiveMinInt64(max, job.Requirement.OutputBytes)
	}
	return max
}

func effectiveMaxFiles(job JobRequirement, cand *PlacementCandidate) int {
	max := positiveMinInt(positiveMinInt(cand.Grant.MaxFiles, cand.Offer.MaxFiles), cand.Profile.MaxFiles)
	if job.Requirement.Files > 0 {
		max = positiveMinInt(max, job.Requirement.Files)
	}
	return max
}

func cloneQuotaDecisionPtr(q *QuotaDecision) *QuotaDecision {
	if q == nil {
		return nil
	}
	cp := *q
	cp.Diagnostics = append([]QuotaDiagnostic(nil), q.Diagnostics...)
	if q.ExpiresAt != nil {
		v := *q.ExpiresAt
		cp.ExpiresAt = &v
	}
	return &cp
}

func cloneVerifiedResult(r *VerifiedResult) *VerifiedResult {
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
	out.OutputDigests = append([]string(nil), r.OutputDigests...)
	return &out
}

func cloneOriginLease(l OriginLease) OriginLease {
	l.Inputs = append([]InputDigest(nil), l.Inputs...)
	l.CapabilityConstraints = append([]string(nil), l.CapabilityConstraints...)
	l.NegotiatedCapabilities = append([]string(nil), l.NegotiatedCapabilities...)
	l.AllocatedGPUs = append([]string(nil), l.AllocatedGPUs...)
	l.OriginQuotaDecision = cloneQuotaDecisionPtr(l.OriginQuotaDecision)
	l.ProviderQuotaDecision = cloneQuotaDecisionPtr(l.ProviderQuotaDecision)
	l.Result = cloneVerifiedResult(l.Result)
	if l.AcceptedAt != nil {
		v := *l.AcceptedAt
		l.AcceptedAt = &v
	}
	if l.RenewedAt != nil {
		v := *l.RenewedAt
		l.RenewedAt = &v
	}
	if l.TerminalAt != nil {
		v := *l.TerminalAt
		l.TerminalAt = &v
	}
	l.Requirement.HostPaths = append([]string(nil), l.Requirement.HostPaths...)
	return l
}
