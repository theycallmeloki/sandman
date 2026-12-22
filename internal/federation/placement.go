package federation

import (
	"fmt"
	"sort"
	"time"
)

// CandidateSignals carries optional, explicitly sourced placement inputs.
// Pointer fields are unknown when nil; unknown values score zero and are
// never fabricated into optimistic ratios.
type CandidateSignals struct {
	CacheHitBytes     *int64 `json:"cacheHitBytes,omitempty"`
	LoadPermille      *int   `json:"loadPermille,omitempty"`
	QueueDelayMillis  *int64 `json:"queueDelayMillis,omitempty"`
	HistoryMillis     *int64 `json:"historyMillis,omitempty"`
	Health            string `json:"health,omitempty"`
	AffinitySatisfied int    `json:"affinitySatisfied,omitempty"`
	AffinityTotal     int    `json:"affinityTotal,omitempty"`
	FreeGPUs          int    `json:"freeGpus,omitempty"`
	FreeGPUsKnown     bool   `json:"freeGpusKnown,omitempty"`
}

// PlacementCandidate is one origin-side view of a remote worker plus its
// pinned provider installation, offer, grant, enrollment, and profile.
// Endpoint is deliberately excluded from JSON and never copied into explain.
type PlacementCandidate struct {
	CandidateID            string            `json:"candidateId"`
	ProviderInstallationID string            `json:"providerInstallationId"`
	ProviderPinned         bool              `json:"providerPinned"`
	ProviderFingerprint    string            `json:"providerFingerprint,omitempty"`
	WorkerID               string            `json:"workerId"`
	WorkerFingerprint      string            `json:"workerFingerprint,omitempty"`
	TrustTier              string            `json:"trustTier"`
	Enrollment             *Enrollment       `json:"-"`
	Offer                  *FederationOffer  `json:"-"`
	Grant                  *FederationGrant  `json:"-"`
	Profile                CapabilityProfile `json:"-"`
	Labels                 []string          `json:"labels,omitempty"`
	Drained                bool              `json:"drained,omitempty"`
	Disabled               bool              `json:"disabled,omitempty"`
	LastHeartbeat          time.Time         `json:"lastHeartbeat,omitempty"`
	Signals                CandidateSignals  `json:"-"`
	Endpoint               string            `json:"-"`
}

// PlacementInput is the pure evaluation input. OriginQuota, when set, is
// checked without mutation as the pre-admission hard gate.
type PlacementInput struct {
	Now                  time.Time
	OriginInstallationID string
	Job                  JobRequirement
	Candidates           []PlacementCandidate
	OriginQuota          *QuotaLedger
	OriginQuotaKey       string
}

// Rejection is one deterministic hard-gate refusal for a candidate.
type Rejection struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

// ScoreFactor explains one integer scoring term and its source.
type ScoreFactor struct {
	Name   string `json:"name"`
	Points int    `json:"points"`
	Max    int    `json:"max"`
	Value  string `json:"value"`
	Source string `json:"source"` // measured | configured | default | unknown | n/a
}

// CandidateEvaluation is the safe, persisted evaluation of one candidate.
// It contains no addresses, key bytes, secret values, or profile internals.
type CandidateEvaluation struct {
	CandidateID            string        `json:"candidateId"`
	ProviderInstallationID string        `json:"providerInstallationId"`
	WorkerID               string        `json:"workerId"`
	ProviderFingerprint    string        `json:"providerFingerprint,omitempty"`
	WorkerFingerprint      string        `json:"workerFingerprint,omitempty"`
	TrustTier              string        `json:"trustTier,omitempty"`
	Eligible               bool          `json:"eligible"`
	Reasons                []Rejection   `json:"reasons,omitempty"`
	Score                  int           `json:"score"`
	ScoreBreakdown         []ScoreFactor `json:"scoreBreakdown,omitempty"`
	NegotiatedCapabilities []string      `json:"negotiatedCapabilities,omitempty"`
	MissingCapabilities    []string      `json:"missingCapabilities,omitempty"`
	UnknownCapabilities    []string      `json:"unknownCapabilities,omitempty"`
	SandboxClass           string        `json:"sandboxClass,omitempty"`
	GPUIsolation           string        `json:"gpuIsolation,omitempty"`
	ProfileEpoch           int64         `json:"profileEpoch,omitempty"`
	Labels                 []string      `json:"labels,omitempty"`
}

// RejectedCandidate is the explain summary of an ineligible candidate.
type RejectedCandidate struct {
	CandidateID            string      `json:"candidateId"`
	ProviderInstallationID string      `json:"providerInstallationId"`
	WorkerID               string      `json:"workerId"`
	Reasons                []Rejection `json:"reasons"`
}

// PlacementChoice is the selected federated target with grant/offer,
// identity fingerprints, capability constraints, and lease/quota references.
type PlacementChoice struct {
	CandidateID            string          `json:"candidateId"`
	ProviderInstallationID string          `json:"providerInstallationId"`
	WorkerID               string          `json:"workerId"`
	ProviderFingerprint    string          `json:"providerFingerprint,omitempty"`
	WorkerFingerprint      string          `json:"workerFingerprint,omitempty"`
	TrustTier              string          `json:"trustTier"`
	DataClass              string          `json:"dataClass"`
	Residency              string          `json:"residency,omitempty"`
	GrantID                string          `json:"grantId"`
	OfferID                string          `json:"offerId"`
	SandboxClass           string          `json:"sandboxClass,omitempty"`
	GPUIsolation           string          `json:"gpuIsolation,omitempty"`
	CapabilityConstraints  []string        `json:"capabilityConstraints"`
	NegotiatedCapabilities []string        `json:"negotiatedCapabilities,omitempty"`
	LeaseID                string          `json:"leaseId,omitempty"`
	FencingToken           uint64          `json:"fencingToken,omitempty"`
	LeaseExpiresAt         *time.Time      `json:"leaseExpiresAt,omitempty"`
	AllocatedGPUs          []string        `json:"allocatedGpus,omitempty"`
	QuotaDecisions         []QuotaDecision `json:"quotaDecisions,omitempty"`
}

// TieBreakValue is one candidate's deterministic tie-break inputs.
type TieBreakValue struct {
	CandidateID       string `json:"candidateId"`
	CacheHitBytes     int64  `json:"cacheHitBytes"`
	CachedKnown       bool   `json:"cachedKnown"`
	TransferMicros    int64  `json:"transferMicros"`
	TransferKnown     bool   `json:"transferKnown"`
	LoadPermille      int    `json:"loadPermille"`
	LoadKnown         bool   `json:"loadKnown"`
	QueueDelayMillis  int64  `json:"queueDelayMillis"`
	QueueKnown        bool   `json:"queueKnown"`
	HistoryMillis     int64  `json:"historyMillis"`
	HistoryKnown      bool   `json:"historyKnown"`
	HealthRank        int    `json:"healthRank"`
	AffinitySatisfied int    `json:"affinitySatisfied"`
	AffinityTotal     int    `json:"affinityTotal"`
	FreeGPUs          int    `json:"freeGpus"`
	FreeGPUsKnown     bool   `json:"freeGpusKnown"`
}

// PlacementTieBreak explains how the chosen candidate beat the runner-up.
type PlacementTieBreak struct {
	Applied      bool           `json:"applied"`
	Step         string         `json:"step,omitempty"`
	Winner       string         `json:"winner,omitempty"`
	RunnerUp     string         `json:"runnerUp,omitempty"`
	WinnerValues *TieBreakValue `json:"winnerValues,omitempty"`
	RunnerValues *TieBreakValue `json:"runnerValues,omitempty"`
}

// PlacementDecision is the persisted federation-placement-v1 decision and
// explain document. In refused decisions Chosen is nil and no local fallback
// is represented; a job never silently downgrades to local or a weaker tier.
type PlacementDecision struct {
	SchemaVersion        int                   `json:"schemaVersion"`
	PolicyVersion        string                `json:"policyVersion"`
	EvaluatedAt          time.Time             `json:"evaluatedAt"`
	Mode                 string                `json:"mode"` // federated | refused
	JobID                string                `json:"jobId,omitempty"`
	Pipeline             string                `json:"pipeline,omitempty"`
	Attempt              int                   `json:"attempt,omitempty"`
	DatumID              string                `json:"datumId,omitempty"`
	OriginInstallationID string                `json:"originInstallationId,omitempty"`
	DataClass            string                `json:"dataClass,omitempty"`
	Residency            string                `json:"residency,omitempty"`
	HostPin              string                `json:"hostPin,omitempty"`
	Federated            bool                  `json:"federated"`
	Fallback             string                `json:"fallback"` // always "none"
	Chosen               *PlacementChoice      `json:"chosen,omitempty"`
	Candidates           []CandidateEvaluation `json:"candidates,omitempty"`
	RejectedCandidates   []RejectedCandidate   `json:"rejectedCandidates,omitempty"`
	RefusalCode          string                `json:"refusalCode,omitempty"`
	RefusalMessage       string                `json:"refusalMessage,omitempty"`
	WaitingReason        string                `json:"waitingReason,omitempty"`
	QuotaDecision        *QuotaDecision        `json:"quotaDecision,omitempty"`
	TieBreak             PlacementTieBreak     `json:"tieBreak"`
}

type evalRecord struct {
	candidate      PlacementCandidate
	eval           CandidateEvaluation
	transferMicros int64
	transferKnown  bool
}

// EvaluatePlacement runs federation-placement-v1 hard gates and deterministic
// scoring. It is pure: no quota reservation, lease, or provider mutation is
// performed here.
func EvaluatePlacement(in PlacementInput) PlacementDecision {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	dec := PlacementDecision{
		SchemaVersion:        SchemaVersion,
		PolicyVersion:        PlacementPolicyVersion,
		EvaluatedAt:          now,
		Mode:                 "refused",
		OriginInstallationID: in.OriginInstallationID,
		Federated:            true,
		Fallback:             "none",
	}
	job, err := in.Job.normalized(in.OriginInstallationID, now)
	if err != nil {
		dec.RefusalCode = CodeInvalidRequest
		dec.RefusalMessage = err.Error()
		return dec
	}
	dec.JobID = job.JobID
	dec.Pipeline = job.Pipeline
	dec.Attempt = job.Attempt
	dec.DatumID = job.DatumID
	dec.DataClass = job.DataClass
	dec.Residency = job.Residency
	dec.HostPin = job.HostPin

	// Origin quota pre-admission is a hard gate before candidate scoring.
	if in.OriginQuota != nil {
		key := in.OriginQuotaKey
		if key == "" {
			key = job.IdempotencyKey
		}
		qd := in.OriginQuota.Check(key, job.Resource)
		if !qd.Allowed {
			dec.QuotaDecision = &qd
			dec.RefusalCode = qd.Code
			dec.RefusalMessage = qd.Message
			dec.WaitingReason = "origin quota pre-admission refused"
			return dec
		}
	}

	candidates := append([]PlacementCandidate(nil), in.Candidates...)
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].CandidateID != candidates[j].CandidateID {
			return candidates[i].CandidateID < candidates[j].CandidateID
		}
		return candidates[i].WorkerID < candidates[j].WorkerID
	})
	if job.HostPin != "" {
		filtered := candidates[:0]
		for _, c := range candidates {
			if c.WorkerID == job.HostPin || c.CandidateID == job.HostPin {
				filtered = append(filtered, c)
			}
		}
		candidates = filtered
	}
	if len(candidates) == 0 {
		dec.RefusalCode = CodeUnplaceable
		if job.HostPin != "" {
			dec.RefusalMessage = "host pin did not match any federated candidate"
		} else {
			dec.RefusalMessage = "no federated candidates are enrolled"
		}
		dec.WaitingReason = "no eligible federated target; no local fallback"
		return dec
	}

	records := make([]*evalRecord, 0, len(candidates))
	rejected := make([]RejectedCandidate, 0)
	eligible := make([]*evalRecord, 0, len(candidates))
	for _, cand := range candidates {
		rec := &evalRecord{candidate: cand}
		rec.eval = evaluateCandidate(cand, in, job, now, &rec.transferMicros, &rec.transferKnown)
		records = append(records, rec)
		if rec.eval.Eligible {
			eligible = append(eligible, rec)
		} else {
			rejected = append(rejected, RejectedCandidate{
				CandidateID:            rec.eval.CandidateID,
				ProviderInstallationID: rec.eval.ProviderInstallationID,
				WorkerID:               rec.eval.WorkerID,
				Reasons:                append([]Rejection(nil), rec.eval.Reasons...),
			})
		}
	}

	if len(eligible) == 0 {
		for _, rec := range records {
			dec.Candidates = append(dec.Candidates, rec.eval)
		}
		sort.Slice(dec.Candidates, func(i, j int) bool { return dec.Candidates[i].CandidateID < dec.Candidates[j].CandidateID })
		dec.RejectedCandidates = rejected
		dec.RefusalCode = CodeUnplaceable
		dec.RefusalMessage = "no candidate passed federation hard gates"
		dec.WaitingReason = "no eligible federated target; no local fallback"
		return dec
	}

	scoreCandidates(eligible, job)
	sort.SliceStable(eligible, func(i, j int) bool { return compareEligible(eligible[i], eligible[j]) < 0 })
	winner := eligible[0]
	effReq := effectiveRequirement(job, winner.candidate)
	dec.Chosen = &PlacementChoice{
		CandidateID:            winner.eval.CandidateID,
		ProviderInstallationID: winner.eval.ProviderInstallationID,
		WorkerID:               winner.eval.WorkerID,
		ProviderFingerprint:    winner.eval.ProviderFingerprint,
		WorkerFingerprint:      winner.eval.WorkerFingerprint,
		TrustTier:              winner.eval.TrustTier,
		DataClass:              job.DataClass,
		Residency:              job.Residency,
		GrantID:                winner.candidate.Grant.ID,
		OfferID:                winner.candidate.Offer.ID,
		SandboxClass:           winner.eval.SandboxClass,
		GPUIsolation:           winner.eval.GPUIsolation,
		CapabilityConstraints:  capabilityConstraints(effReq, winner.eval.SandboxClass, winner.eval.GPUIsolation),
		NegotiatedCapabilities: append([]string(nil), winner.eval.NegotiatedCapabilities...),
	}
	dec.Mode = "federated"
	for _, rec := range records {
		dec.Candidates = append(dec.Candidates, rec.eval)
	}
	sort.Slice(dec.Candidates, func(i, j int) bool { return dec.Candidates[i].CandidateID < dec.Candidates[j].CandidateID })
	dec.RejectedCandidates = rejected
	dec.TieBreak = buildTieBreak(winner, eligible)
	return dec
}

func evaluateCandidate(cand PlacementCandidate, in PlacementInput, job JobRequirement, now time.Time, transferMicros *int64, transferKnown *bool) CandidateEvaluation {
	eval := CandidateEvaluation{
		CandidateID:            cand.CandidateID,
		ProviderInstallationID: cand.ProviderInstallationID,
		WorkerID:               cand.WorkerID,
		ProviderFingerprint:    cand.ProviderFingerprint,
		WorkerFingerprint:      cand.WorkerFingerprint,
		TrustTier:              cand.TrustTier,
		Labels:                 append([]string(nil), cand.Labels...),
	}
	add := func(err error) {
		if err == nil {
			return
		}
		if fe, ok := err.(*Error); ok {
			eval.Reasons = append(eval.Reasons, Rejection{Code: fe.Code, Message: fe.Message, Field: fe.Field})
			return
		}
		eval.Reasons = append(eval.Reasons, Rejection{Code: CodeInvalidRequest, Message: err.Error()})
	}
	addCode := func(code, msg, field string) {
		eval.Reasons = append(eval.Reasons, Rejection{Code: code, Message: msg, Field: field})
	}

	// 1. Administrative overrides: drain/disable/revocation/expiry/pins.
	if cand.Disabled {
		addCode(CodeDisabled, "candidate is administratively disabled", "disabled")
	}
	if cand.Drained {
		addCode(CodeDrained, "candidate is administratively drained", "drained")
	}
	if err := cand.Grant.active(now); err != nil {
		add(err)
	} else {
		if cand.Grant.SubjectInstallationID != cand.ProviderInstallationID {
			addCode(CodeGrantScopeDenied, "grant subject does not match provider installation", "grant.subjectInstallationId")
		}
		if cand.Grant.IssuerInstallationID != "" && cand.Grant.IssuerInstallationID != in.OriginInstallationID {
			addCode(CodeGrantScopeDenied, "grant issuer does not match origin installation", "grant.issuerInstallationId")
		}
		if len(cand.Grant.AllowedWorkerIDs) > 0 && !containsString(cand.Grant.AllowedWorkerIDs, cand.WorkerID) {
			addCode(CodeGrantScopeDenied, "worker is outside the grant's allowed workers", "grant.allowedWorkerIds")
		}
		if !containsString(cand.Grant.AllowedTrustTiers, cand.TrustTier) {
			addCode(CodeTrustTierNotAllowed, "grant does not allow the candidate trust tier", "grant.allowedTrustTiers")
		}
	}
	if err := cand.Offer.active(now); err != nil {
		add(err)
	} else {
		if cand.Offer.ProviderInstallationID != cand.ProviderInstallationID {
			addCode(CodeOfferScopeDenied, "offer provider does not match candidate provider", "offer.providerInstallationId")
		}
		if !containsString(cand.Offer.AcceptedOriginInstallationIDs, in.OriginInstallationID) {
			addCode(CodeOfferScopeDenied, "offer does not accept this origin installation", "offer.acceptedOriginInstallationIds")
		}
		if !containsString(cand.Offer.AcceptedTrustTiers, cand.TrustTier) {
			addCode(CodeTrustTierNotAllowed, "offer does not accept the candidate trust tier", "offer.acceptedTrustTiers")
		}
	}
	if !cand.ProviderPinned {
		addCode(CodeTrustNotPinned, "provider installation is not pinned and active", "providerFingerprint")
	}
	if cand.Enrollment == nil {
		addCode(CodeEnrollmentMissing, "worker has no enrollment record", "workerId")
	} else {
		enr := cand.Enrollment
		switch enr.Status {
		case enrollmentStatusActive:
		case enrollmentStatusRevoked:
			addCode(CodeEnrollmentRevoked, "worker enrollment is revoked", "workerId")
		default:
			addCode(CodeEnrollmentMissing, "worker enrollment is not active", "workerId")
		}
		if enr.WorkerID != cand.WorkerID || enr.InstallationID != cand.ProviderInstallationID {
			addCode(CodeIdentityInvalid, "enrollment identity does not match candidate", "workerId")
		}
		if cand.WorkerFingerprint != "" && enr.Fingerprint != cand.WorkerFingerprint {
			addCode(CodeIdentityInvalid, "worker key fingerprint does not match enrollment", "workerFingerprint")
		}
		if enr.TrustTier != cand.TrustTier {
			addCode(CodeTrustTierNotAllowed, "candidate trust tier does not match enrollment", "trustTier")
		}
	}
	if len(job.AllowedTrustTiers) == 0 || !containsString(job.AllowedTrustTiers, cand.TrustTier) {
		addCode(CodeTrustTierNotAllowed, "job does not explicitly allow the candidate trust tier", "allowedTrustTiers")
	}
	if cand.TrustTier != TrustTierManaged && cand.TrustTier != TrustTierUntrusted {
		addCode(CodeTrustTierNotAllowed, "candidate is not federated", "trustTier")
	}
	// Heartbeat freshness (new placement only; in-flight leases use renewal).
	if cand.LastHeartbeat.IsZero() {
		addCode(CodeHeartbeatStale, "worker heartbeat is missing", "lastHeartbeat")
	} else {
		age := now.Sub(cand.LastHeartbeat)
		if age > HeartbeatTTL || age < -MaxClockSkew {
			addCode(CodeHeartbeatStale, "worker heartbeat is stale or has an invalid future timestamp", "lastHeartbeat")
		}
	}

	// 2. Federation eligibility hard gates: scope, data class, residency,
	// secrets, host paths, capabilities, resource/transfer bounds.
	if cand.Grant != nil && cand.Offer != nil {
		if !scopeAllowed(job.Tenant, cand.Grant.AllowedTenants) || !scopeAllowed(job.Tenant, cand.Offer.AcceptedTenants) {
			addCode(CodeGrantScopeDenied, "tenant is not allowed by grant and offer", "tenant")
		}
		if !scopeAllowed(job.Workspace, cand.Grant.AllowedWorkspaces) || !scopeAllowed(job.Workspace, cand.Offer.AcceptedWorkspaces) {
			addCode(CodeGrantScopeDenied, "workspace is not allowed by grant and offer", "workspace")
		}
		if !scopeAllowed(job.Environment, cand.Grant.AllowedEnvironments) || !scopeAllowed(job.Environment, cand.Offer.AcceptedEnvironments) {
			addCode(CodeGrantScopeDenied, "environment is not allowed by grant and offer", "environment")
		}
		if !scopeAllowed(job.Project, cand.Grant.AllowedProjects) || !scopeAllowed(job.Project, cand.Offer.AcceptedProjects) {
			addCode(CodeGrantScopeDenied, "project is not allowed by grant and offer", "project")
		}
	}

	if job.DataClass == DataClassUnknown || !knownDataClass(job.DataClass) {
		addCode(CodeDataClassUnknown, "data class is unknown and denied for federation", "dataClass")
	} else {
		if cand.Grant != nil && !containsString(cand.Grant.AllowedDataClasses, job.DataClass) {
			addCode(CodeDataClassNotAllowed, "grant does not allow the data class", "dataClass")
		}
		if cand.Offer != nil && !containsString(cand.Offer.AcceptedDataClasses, job.DataClass) {
			addCode(CodeDataClassNotAllowed, "offer does not accept the data class", "dataClass")
		}
		if len(cand.Profile.AcceptedDataClasses) > 0 && !containsString(cand.Profile.AcceptedDataClasses, job.DataClass) {
			addCode(CodeDataClassNotAllowed, "worker profile does not accept the data class", "dataClass")
		}
	}
	if job.Residency != "" {
		if cand.Grant != nil && !containsString(cand.Grant.AllowedResidencies, job.Residency) {
			addCode(CodeResidencyNotAllowed, "grant does not allow the residency", "residency")
		}
		if cand.Offer != nil && !containsString(cand.Offer.AcceptedResidencies, job.Residency) {
			addCode(CodeResidencyNotAllowed, "offer does not accept the residency", "residency")
		}
		if len(cand.Profile.AcceptedResidencies) > 0 && !containsString(cand.Profile.AcceptedResidencies, job.Residency) {
			addCode(CodeResidencyNotAllowed, "worker profile does not accept the residency", "residency")
		}
	}

	// Secret delivery defaults to denied. Untrusted targets never receive
	// secrets; the prototype negotiates policy only and carries no values.
	mode := job.Requirement.SecretDeliveryMode
	if mode == "" {
		mode = SecretModeNone
	}
	if job.Requirement.SecretsRequired && mode == SecretModeNone {
		addCode(CodeSecretDeliveryDenied, "job requires secrets but secret delivery mode is none", "secretDeliveryMode")
	}
	if mode != SecretModeNone {
		if mode != SecretModeEnv {
			addCode(CodeSecretDeliveryDenied, "unsupported secret delivery mode", "secretDeliveryMode")
		}
		if cand.TrustTier == TrustTierUntrusted {
			addCode(CodeSecretDeliveryDenied, "untrusted federated workers never receive secrets", "secretDeliveryMode")
		}
		if cand.Grant != nil && !secretModesAllow(cand.Grant.AllowedSecretDeliveryModes, mode) {
			addCode(CodeSecretDeliveryDenied, "grant does not allow the secret delivery mode", "grant.allowedSecretDeliveryModes")
		}
		if cand.Offer != nil && !secretModesAllow(cand.Offer.AllowedSecretDeliveryModes, mode) {
			addCode(CodeSecretDeliveryDenied, "offer does not allow the secret delivery mode", "offer.allowedSecretDeliveryModes")
		}
		if len(cand.Profile.SecretDeliveryModes) > 0 && !containsString(cand.Profile.SecretDeliveryModes, mode) {
			addCode(CodeSecretDeliveryDenied, "worker profile does not allow the secret delivery mode", "secretDeliveryModes")
		}
	}

	if len(job.Requirement.HostPaths) > 0 {
		addCode(CodeHostPathDenied, "origin-supplied host paths are rejected for federated execution", "hostPaths")
	}
	if cand.Offer != nil && !cand.Offer.NoHostPath {
		addCode(CodeOfferScopeDenied, "offer does not enforce federation.noHostPath", "offer.noHostPath")
	}

	// Build the effective requirement as the intersection of job, grant, and
	// offer minima.
	effReq := job.Requirement
	if cand.Grant != nil {
		effReq.MinSandbox = maxSandboxClass(effReq.MinSandbox, cand.Grant.MinSandbox)
		effReq.RequireEncryptedScratch = effReq.RequireEncryptedScratch || cand.Grant.RequireEncryptedScratch
	}
	if cand.Offer != nil {
		effReq.MinSandbox = maxSandboxClass(effReq.MinSandbox, cand.Offer.MinSandbox)
		effReq.RequireEncryptedScratch = effReq.RequireEncryptedScratch || cand.Offer.RequireEncryptedScratch
	}
	if cand.TrustTier == TrustTierUntrusted || sensitiveDataClass(job.DataClass) {
		effReq.RequireEncryptedScratch = true
	}
	neg := Negotiate(cand.Profile, effReq, job.Resource, cand.TrustTier, now)
	eval.NegotiatedCapabilities = neg.NegotiatedCapabilities
	eval.MissingCapabilities = neg.MissingCapabilities
	eval.UnknownCapabilities = neg.UnknownCapabilities
	eval.SandboxClass = neg.SandboxClass
	eval.GPUIsolation = neg.GPUIsolation
	eval.ProfileEpoch = neg.ProfileEpoch
	if !neg.Compatible {
		addCode(neg.Code, neg.Message, neg.Field)
	}
	if effReq.RequireEncryptedScratch && cand.Offer != nil && !cand.Offer.EncryptedScratch {
		addCode(CodeOfferScopeDenied, "offer does not declare encrypted scratch enforcement", "offer.encryptedScratch")
	}

	// Resource maxima: grant, offer, and advertised per-attempt profile.
	if cand.Grant != nil {
		if field, ok := resourceWithin(cand.Grant.MaxResources, job.Resource); !ok {
			addCode(CodeResourceLimitExceeded, "request exceeds grant resource maximum", "grant.maxResources."+field)
		}
	}
	if cand.Offer != nil {
		if field, ok := resourceWithin(cand.Offer.MaxResources, job.Resource); !ok {
			addCode(CodeResourceLimitExceeded, "request exceeds offer resource maximum", "offer.maxResources."+field)
		}
	}
	profileMax := ResourceRequest{
		CPUMillis:   cand.Profile.MaxCPUMillis,
		MemoryBytes: cand.Profile.MaxMemoryBytes,
		DiskBytes:   cand.Profile.MaxDiskBytes,
		Concurrency: cand.Profile.MaxInFlight,
	}
	if field, ok := resourceWithin(profileMax, job.Resource); !ok {
		addCode(CodeResourceLimitExceeded, "request exceeds worker profile resource maximum", "profile.maxResources."+field)
	}
	if cand.Offer != nil && (cand.Offer.MaxLeaseDuration <= 0 || cand.Profile.MaxLeaseDuration <= 0) {
		addCode(CodeLeaseTTLExceeded, "offer and worker profile must both declare a bounded max lease duration", "leaseTtl")
	}

	// Transfer bounds are fail-closed when a bound was not declared.
	if cand.Grant != nil {
		if !transferWithin(cand.Grant.MaxInputBytes, job.Requirement.InputBytes) {
			addCode(CodeTransferLimitExceeded, "input bytes exceed grant maximum", "grant.maxInputBytes")
		}
		if !transferWithin(cand.Grant.MaxOutputBytes, job.Requirement.OutputBytes) {
			addCode(CodeTransferLimitExceeded, "output bytes exceed grant maximum", "grant.maxOutputBytes")
		}
		if !filesWithin(cand.Grant.MaxFiles, job.Requirement.Files) {
			addCode(CodeTransferLimitExceeded, "file count exceeds grant maximum", "grant.maxFiles")
		}
	}
	if cand.Offer != nil {
		if !transferWithin(cand.Offer.MaxInputBytes, job.Requirement.InputBytes) {
			addCode(CodeTransferLimitExceeded, "input bytes exceed offer maximum", "offer.maxInputBytes")
		}
		if !transferWithin(cand.Offer.MaxOutputBytes, job.Requirement.OutputBytes) {
			addCode(CodeTransferLimitExceeded, "output bytes exceed offer maximum", "offer.maxOutputBytes")
		}
		if !filesWithin(cand.Offer.MaxFiles, job.Requirement.Files) {
			addCode(CodeTransferLimitExceeded, "file count exceeds offer maximum", "offer.maxFiles")
		}
	}
	if !transferWithin(cand.Profile.MaxInputBytes, job.Requirement.InputBytes) {
		addCode(CodeTransferLimitExceeded, "input bytes exceed worker profile maximum", "profile.maxInputBytes")
	}
	if !transferWithin(cand.Profile.MaxOutputBytes, job.Requirement.OutputBytes) {
		addCode(CodeTransferLimitExceeded, "output bytes exceed worker profile maximum", "profile.maxOutputBytes")
	}
	if !filesWithin(cand.Profile.MaxFiles, job.Requirement.Files) {
		addCode(CodeTransferLimitExceeded, "file count exceeds worker profile maximum", "profile.maxFiles")
	}

	// GPU count/constraint inventory and isolation allowlists.
	if job.Resource.GPUs > 0 {
		mode := job.Resource.GPUIsolation
		if mode == "" {
			mode = GPUIsolationDedicated
		}
		if cand.Grant != nil && len(cand.Grant.AllowedGPUIsolation) > 0 && !containsString(cand.Grant.AllowedGPUIsolation, mode) {
			addCode(CodeGrantScopeDenied, "grant does not allow the GPU isolation mode", "grant.allowedGpuIsolation")
		}
		if cand.Offer != nil && len(cand.Offer.AllowedGPUIsolation) > 0 && !containsString(cand.Offer.AllowedGPUIsolation, mode) {
			addCode(CodeOfferScopeDenied, "offer does not allow the GPU isolation mode", "offer.allowedGpuIsolation")
		}
		avail := 0
		for _, gpu := range cand.Profile.GPUs {
			if job.Resource.GPUModel != "" && gpu.Model != job.Resource.GPUModel {
				continue
			}
			if job.Resource.GPUMinMemoryMiB > 0 && gpu.MemoryMiB < job.Resource.GPUMinMemoryMiB {
				continue
			}
			if gpu.Isolation != "" && gpu.Isolation != mode {
				continue
			}
			avail++
		}
		if avail < job.Resource.GPUs {
			addCode(CodeCapacityUnavailable, "worker does not advertise enough matching GPU devices", "resource.gpus")
		}
	}

	// Rolling transfer estimate for scoring/tie-break uses only declared link
	// capacity. Missing values remain unknown.
	if job.Requirement.InputBytes > 0 && cand.Profile.LinkBytesPerSec > 0 {
		*transferMicros = job.Requirement.InputBytes * 1_000_000 / cand.Profile.LinkBytesPerSec
		*transferKnown = true
	}

	eval.Eligible = len(eval.Reasons) == 0
	sort.Slice(eval.Reasons, func(i, j int) bool {
		if eval.Reasons[i].Code != eval.Reasons[j].Code {
			return eval.Reasons[i].Code < eval.Reasons[j].Code
		}
		if eval.Reasons[i].Field != eval.Reasons[j].Field {
			return eval.Reasons[i].Field < eval.Reasons[j].Field
		}
		return eval.Reasons[i].Message < eval.Reasons[j].Message
	})
	return eval
}

func healthPoints(health string) (int, int) {
	switch health {
	case "healthy":
		return 50, 3
	case "degraded":
		return 25, 2
	case "unhealthy":
		return 0, 1
	default:
		return 0, 0
	}
}

func scoreCandidates(eligible []*evalRecord, job JobRequirement) {
	// Relative minima across eligible candidates for transfer, queue delay,
	// and historical duration; unknown values contribute zero.
	minTransfer := int64(0)
	minTransferSet := false
	minQueue := int64(0)
	minQueueSet := false
	minHistory := int64(0)
	minHistorySet := false
	for _, rec := range eligible {
		if rec.transferKnown {
			if !minTransferSet || rec.transferMicros < minTransfer {
				minTransfer, minTransferSet = rec.transferMicros, true
			}
		}
		if v := rec.candidate.Signals.QueueDelayMillis; v != nil {
			if !minQueueSet || *v < minQueue {
				minQueue, minQueueSet = *v, true
			}
		}
		if v := rec.candidate.Signals.HistoryMillis; v != nil {
			if !minHistorySet || *v < minHistory {
				minHistory, minHistorySet = *v, true
			}
		}
	}
	for _, rec := range eligible {
		sig := rec.candidate.Signals
		factors := make([]ScoreFactor, 0, 7)
		total := 0
		add := func(name string, points, max int, value, source string) {
			factors = append(factors, ScoreFactor{Name: name, Points: points, Max: max, Value: value, Source: source})
			total += points
		}

		// Cache (250)
		if sig.CacheHitBytes != nil && job.Requirement.InputBytes > 0 {
			pts := int(*sig.CacheHitBytes) * 250 / int(job.Requirement.InputBytes)
			if pts > 250 {
				pts = 250
			}
			if pts < 0 {
				pts = 0
			}
			add("cache", pts, 250, fmt.Sprintf("%d/%d bytes", *sig.CacheHitBytes, job.Requirement.InputBytes), "measured")
		} else if job.Requirement.InputBytes <= 0 {
			add("cache", 0, 250, "no input", "n/a")
		} else {
			add("cache", 0, 250, "unknown", "unknown")
		}

		// Transfer (150)
		if rec.transferKnown && minTransferSet && rec.transferMicros > 0 {
			pts := int(int64(150) * minTransfer / rec.transferMicros)
			if pts > 150 {
				pts = 150
			}
			add("transfer", pts, 150, fmt.Sprintf("%dus", rec.transferMicros), "configured")
		} else if job.Requirement.InputBytes <= 0 {
			add("transfer", 0, 150, "no input", "n/a")
		} else {
			add("transfer", 0, 150, "unknown", "unknown")
		}

		// Load (250)
		if sig.LoadPermille != nil {
			load := *sig.LoadPermille
			if load < 0 {
				load = 0
			}
			if load > 1000 {
				load = 1000
			}
			add("load", 250*(1000-load)/1000, 250, fmt.Sprintf("%dpermille", load), "measured")
		} else {
			add("load", 0, 250, "unknown", "unknown")
		}

		// Queue delay (150)
		if sig.QueueDelayMillis != nil && minQueueSet {
			pts := 0
			if *sig.QueueDelayMillis <= 0 {
				pts = 150
			} else {
				pts = int(int64(150) * minQueue / *sig.QueueDelayMillis)
			}
			if pts > 150 {
				pts = 150
			}
			add("queueDelay", pts, 150, fmt.Sprintf("%dms", *sig.QueueDelayMillis), "measured")
		} else {
			add("queueDelay", 0, 150, "unknown", "unknown")
		}

		// History (100)
		if sig.HistoryMillis != nil && minHistorySet {
			pts := 0
			if *sig.HistoryMillis <= 0 {
				pts = 100
			} else {
				pts = int(int64(100) * minHistory / *sig.HistoryMillis)
			}
			if pts > 100 {
				pts = 100
			}
			add("history", pts, 100, fmt.Sprintf("%dms", *sig.HistoryMillis), "measured")
		} else {
			add("history", 0, 100, "unknown", "unknown")
		}

		// Health (50)
		hp, _ := healthPoints(sig.Health)
		src := "measured"
		if hp == 0 && sig.Health == "" {
			src = "unknown"
		}
		add("health", hp, 50, valueOrUnknown(sig.Health), src)

		// Affinity (50)
		if sig.AffinityTotal > 0 {
			sat := sig.AffinitySatisfied
			if sat < 0 {
				sat = 0
			}
			if sat > sig.AffinityTotal {
				sat = sig.AffinityTotal
			}
			add("affinity", 50*sat/sig.AffinityTotal, 50, fmt.Sprintf("%d/%d", sat, sig.AffinityTotal), "configured")
		} else {
			add("affinity", 0, 50, "n/a", "n/a")
		}

		rec.eval.Score = total
		rec.eval.ScoreBreakdown = factors
	}
}

func valueOrUnknown(v string) string {
	if v == "" {
		return "unknown"
	}
	return v
}

func tieBreakValue(rec *evalRecord) TieBreakValue {
	sig := rec.candidate.Signals
	tv := TieBreakValue{
		CandidateID:       rec.eval.CandidateID,
		CacheHitBytes:     -1,
		TransferMicros:    int64(1<<62 - 1),
		LoadPermille:      1 << 30,
		QueueDelayMillis:  int64(1<<62 - 1),
		HistoryMillis:     int64(1<<62 - 1),
		FreeGPUs:          -1,
		AffinitySatisfied: sig.AffinitySatisfied,
		AffinityTotal:     sig.AffinityTotal,
	}
	if sig.CacheHitBytes != nil {
		tv.CacheHitBytes, tv.CachedKnown = *sig.CacheHitBytes, true
	}
	if rec.transferKnown {
		tv.TransferMicros, tv.TransferKnown = rec.transferMicros, true
	}
	if sig.LoadPermille != nil {
		tv.LoadPermille, tv.LoadKnown = *sig.LoadPermille, true
	}
	if sig.QueueDelayMillis != nil {
		tv.QueueDelayMillis, tv.QueueKnown = *sig.QueueDelayMillis, true
	}
	if sig.HistoryMillis != nil {
		tv.HistoryMillis, tv.HistoryKnown = *sig.HistoryMillis, true
	}
	_, tv.HealthRank = healthPoints(sig.Health)
	if sig.FreeGPUsKnown {
		tv.FreeGPUs, tv.FreeGPUsKnown = sig.FreeGPUs, true
	}
	return tv
}

// compareEligible orders candidates by existing placement convention:
// score, then cache, transfer, load, queue delay, history, health, affinity,
// free GPUs, and lexicographic identity.
func compareEligible(a, b *evalRecord) int {
	if a.eval.Score != b.eval.Score {
		if a.eval.Score > b.eval.Score {
			return -1
		}
		return 1
	}
	av, bv := tieBreakValue(a), tieBreakValue(b)
	if cmp := cmpInt64Desc(av.CacheHitBytes, bv.CacheHitBytes); cmp != 0 {
		return cmp
	}
	if cmp := cmpInt64Asc(av.TransferMicros, bv.TransferMicros); cmp != 0 {
		return cmp
	}
	if cmp := cmpInt64Asc(int64(av.LoadPermille), int64(bv.LoadPermille)); cmp != 0 {
		return cmp
	}
	if cmp := cmpInt64Asc(av.QueueDelayMillis, bv.QueueDelayMillis); cmp != 0 {
		return cmp
	}
	if cmp := cmpInt64Asc(av.HistoryMillis, bv.HistoryMillis); cmp != 0 {
		return cmp
	}
	if cmp := cmpInt64Desc(int64(av.HealthRank), int64(bv.HealthRank)); cmp != 0 {
		return cmp
	}
	if av.AffinityTotal > 0 && bv.AffinityTotal > 0 {
		lhs := av.AffinitySatisfied * bv.AffinityTotal
		rhs := bv.AffinitySatisfied * av.AffinityTotal
		if lhs != rhs {
			if lhs > rhs {
				return -1
			}
			return 1
		}
	}
	if cmp := cmpInt64Desc(int64(av.FreeGPUs), int64(bv.FreeGPUs)); cmp != 0 {
		return cmp
	}
	if a.eval.CandidateID < b.eval.CandidateID {
		return -1
	}
	if a.eval.CandidateID > b.eval.CandidateID {
		return 1
	}
	return 0
}

func cmpInt64Desc(a, b int64) int {
	if a == b {
		return 0
	}
	if a > b {
		return -1
	}
	return 1
}

func cmpInt64Asc(a, b int64) int {
	if a == b {
		return 0
	}
	if a < b {
		return -1
	}
	return 1
}

func buildTieBreak(winner *evalRecord, eligible []*evalRecord) PlacementTieBreak {
	wv := tieBreakValue(winner)
	tb := PlacementTieBreak{Applied: true, Winner: winner.eval.CandidateID, WinnerValues: &wv}
	if len(eligible) < 2 {
		tb.Step = "only_eligible_candidate"
		return tb
	}
	runner := eligible[1]
	rv := tieBreakValue(runner)
	tb.RunnerUp = runner.eval.CandidateID
	tb.RunnerValues = &rv
	if winner.eval.Score != runner.eval.Score {
		tb.Step = "score"
		return tb
	}
	switch {
	case wv.CacheHitBytes != rv.CacheHitBytes:
		tb.Step = "cache"
	case wv.TransferMicros != rv.TransferMicros:
		tb.Step = "transfer"
	case wv.LoadPermille != rv.LoadPermille:
		tb.Step = "load"
	case wv.QueueDelayMillis != rv.QueueDelayMillis:
		tb.Step = "queueDelay"
	case wv.HistoryMillis != rv.HistoryMillis:
		tb.Step = "history"
	case wv.HealthRank != rv.HealthRank:
		tb.Step = "health"
	case wv.AffinityTotal > 0 && wv.AffinitySatisfied*rv.AffinityTotal != rv.AffinitySatisfied*wv.AffinityTotal:
		tb.Step = "affinity"
	case wv.FreeGPUs != rv.FreeGPUs:
		tb.Step = "freeGpus"
	default:
		tb.Step = "candidateId"
	}
	return tb
}

func effectiveRequirement(job JobRequirement, cand PlacementCandidate) Requirement {
	req := job.Requirement
	if cand.Grant != nil {
		req.MinSandbox = maxSandboxClass(req.MinSandbox, cand.Grant.MinSandbox)
		req.RequireEncryptedScratch = req.RequireEncryptedScratch || cand.Grant.RequireEncryptedScratch
	}
	if cand.Offer != nil {
		req.MinSandbox = maxSandboxClass(req.MinSandbox, cand.Offer.MinSandbox)
		req.RequireEncryptedScratch = req.RequireEncryptedScratch || cand.Offer.RequireEncryptedScratch
	}
	if cand.TrustTier == TrustTierUntrusted || sensitiveDataClass(job.DataClass) {
		req.RequireEncryptedScratch = true
	}
	return req
}

func capabilityConstraints(req Requirement, sandbox, gpuIsolation string) []string {
	out := []string{CapabilityFederationV1, CapabilityLeases, CapabilityNoHostPath}
	if sandbox != "" {
		out = append(out, sandboxCapability(sandbox))
	}
	if req.RequireEncryptedScratch {
		out = append(out, CapabilityEncryptScratch)
	}
	if req.InputBytes > DefaultInlineTransferBound || req.RequireStreamInputs {
		out = append(out, CapabilityStreamInputs)
	}
	if req.OutputBytes > DefaultInlineTransferBound || req.RequireResultStream {
		out = append(out, CapabilityResultStream)
	}
	if gpuIsolation != "" {
		out = append(out, gpuIsolationCapability(gpuIsolation))
	}
	for _, c := range req.RequiredCapabilities {
		if !containsString(out, c) {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}
