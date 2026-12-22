package federation

import (
	"strings"
	"testing"
	"time"
)

func TestPlacementAndIdempotencyWithRedactedExplain(t *testing.T) {
	peer := newTestPeer(t, peerOptions{})
	peer.provider.Endpoint = "private-peer.invalid:9595"
	job := baseJob(peer.clock.Now())
	job.SecretNames = []string{"fixture-secret-name"}

	rec := peer.origin.Dispatch(job)
	if rec.Decision.Mode != "federated" || rec.Decision.Chosen == nil {
		t.Fatalf("dispatch decision = %+v", rec.Decision)
	}
	if rec.Decision.PolicyVersion != PlacementPolicyVersion || rec.Decision.Fallback != "none" || !rec.Decision.Federated {
		t.Fatalf("decision metadata = %+v", rec.Decision)
	}
	chosen := rec.Decision.Chosen
	if chosen.WorkerID != peer.workerID || chosen.ProviderInstallationID != peer.provider.InstallationID() ||
		chosen.TrustTier != TrustTierManaged || chosen.GrantID != "grant-1" || chosen.OfferID != "offer-1" {
		t.Fatalf("chosen = %+v", chosen)
	}
	if chosen.SandboxClass != SandboxVM || !containsString(chosen.CapabilityConstraints, CapabilityNoHostPath) ||
		len(chosen.QuotaDecisions) != 2 {
		t.Fatalf("chosen constraints/quota = %+v", chosen)
	}
	if rec.Lease == nil || rec.Lease.State != LeaseStateActive || rec.Lease.FencingToken != 1 || rec.Lease.LeaseID == "" {
		t.Fatalf("lease = %+v", rec.Lease)
	}
	if rec.Lease.ExpiresAt.Sub(peer.clock.Now()) != DefaultLeaseTTL {
		t.Fatalf("lease expiry = %s, want default ttl", rec.Lease.ExpiresAt.Sub(peer.clock.Now()))
	}
	if peer.origin.Quota().ActiveCount() != 1 || peer.provider.Quota().ActiveCount() != 1 {
		t.Fatalf("quota active counts origin=%d provider=%d", peer.origin.Quota().ActiveCount(), peer.provider.Quota().ActiveCount())
	}

	// Duplicate dispatch with the same idempotency key and request returns
	// the recorded lease without new reservations or a new fence.
	dup := peer.origin.Dispatch(job)
	if dup.Lease == nil || dup.Lease.LeaseID != rec.Lease.LeaseID || dup.Lease.FencingToken != 1 {
		t.Fatalf("duplicate dispatch = %+v", dup.Lease)
	}
	if peer.origin.Quota().ActiveCount() != 1 || peer.provider.Quota().ActiveCount() != 1 || peer.provider.ActiveLeaseCount() != 1 {
		t.Fatalf("duplicate dispatch double-charged quotas: origin=%d provider=%d leases=%d",
			peer.origin.Quota().ActiveCount(), peer.provider.Quota().ActiveCount(), peer.provider.ActiveLeaseCount())
	}

	// Reusing an idempotency key with different fields fails closed.
	other := job
	other.Resource.MemoryBytes = 2 << 30
	conflict := peer.origin.Dispatch(other)
	if conflict.Decision.Mode != "refused" || conflict.Decision.RefusalCode != CodeIdempotencyConflict {
		t.Fatalf("idempotency conflict = %+v", conflict.Decision)
	}

	// Explain/audit/lease snapshots never contain endpoints, secret names, or
	// raw key bytes.
	audit := peer.origin.AuditRecords()
	if len(audit) == 0 {
		t.Fatal("expected audit records")
	}
	blobs := []string{
		jsonString(t, rec.Decision),
		jsonString(t, rec),
		jsonString(t, audit),
		jsonString(t, peer.origin.Leases()),
	}
	for _, blob := range blobs {
		if strings.Contains(blob, peer.provider.Endpoint) {
			t.Fatalf("exposed private endpoint in surface: %s", blob)
		}
		if strings.Contains(blob, "fixture-secret-name") {
			t.Fatalf("exposed secret name in surface: %s", blob)
		}
		if strings.Contains(blob, "PRIVATE KEY") {
			t.Fatalf("exposed key material in surface: %s", blob)
		}
	}
	if !strings.Contains(jsonString(t, audit), rec.Lease.Inputs[0].Digest) {
		t.Fatalf("audit does not record input digest: %s", jsonString(t, audit))
	}
}

func TestPlacementRefusalSemanticsWithExplain(t *testing.T) {
	t.Run("capability mismatch", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		profile := baseProfile(peer.clock.Now())
		profile.Epoch = 2
		profile.Capabilities = removeString(profile.Capabilities, CapabilityLeases)
		if err := peer.provider.UpdateWorkerProfile(peer.workerID, profile); err != nil {
			t.Fatal(err)
		}
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if rec.Decision.Mode != "refused" || rec.Decision.Chosen != nil ||
			!hasRejectionCode(rec.Decision, CodeCapabilityMissing) {
			t.Fatalf("capability refusal = %+v", rec.Decision)
		}
		if rec.Decision.Fallback != "none" || rec.Lease != nil || peer.provider.ActiveLeaseCount() != 0 ||
			peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatalf("refusal mutated state: %+v leases=%d", rec.Decision, peer.provider.ActiveLeaseCount())
		}
	})
	t.Run("legacy protocol", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		profile := baseProfile(peer.clock.Now())
		profile.Epoch = 2
		profile.Protocol = 0
		if err := peer.provider.UpdateWorkerProfile(peer.workerID, profile); err != nil {
			t.Fatal(err)
		}
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if !hasRejectionCode(rec.Decision, CodeProtocolIncompatible) {
			t.Fatalf("legacy protocol refusal = %+v", rec.Decision)
		}
	})
	t.Run("stale capability report", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		peer.clock.Advance(CapabilityReportMaxAge + time.Second)
		if err := peer.provider.HeartbeatWorker(peer.workerID); err != nil {
			t.Fatal(err)
		}
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if !hasRejectionCode(rec.Decision, CodeCapabilityStale) {
			t.Fatalf("stale capability refusal = %+v", rec.Decision)
		}
	})
	t.Run("heartbeat stale", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		peer.clock.Advance(HeartbeatTTL + time.Second)
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if !hasRejectionCode(rec.Decision, CodeHeartbeatStale) {
			t.Fatalf("heartbeat refusal = %+v", rec.Decision)
		}
	})
	t.Run("grant expired", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		grant := baseGrant(peer.provider.InstallationID(), peer.clock.Now())
		grant.ExpiresAt = peer.clock.Now().Add(-time.Minute)
		if err := peer.origin.AddGrant(grant); err != nil {
			t.Fatal(err)
		}
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if !hasRejectionCode(rec.Decision, CodeGrantExpired) {
			t.Fatalf("expired grant refusal = %+v", rec.Decision)
		}
	})
	t.Run("grant revoked", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		if err := peer.origin.RevokeGrant("grant-1", "operator revoke"); err != nil {
			t.Fatal(err)
		}
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if !hasRejectionCode(rec.Decision, CodeGrantRevoked) {
			t.Fatalf("revoked grant refusal = %+v", rec.Decision)
		}
	})
	t.Run("offer revoked", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		peer.provider.RevokeOffer("operator revoke")
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if !hasRejectionCode(rec.Decision, CodeOfferRevoked) {
			t.Fatalf("revoked offer refusal = %+v", rec.Decision)
		}
	})
	t.Run("data class unknown", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.DataClass = ""
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeDataClassUnknown) {
			t.Fatalf("unknown data class refusal = %+v", rec.Decision)
		}
	})
	t.Run("data class denied", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		grant := baseGrant(peer.provider.InstallationID(), peer.clock.Now())
		grant.AllowedDataClasses = []string{DataClassInternal}
		if err := peer.origin.AddGrant(grant); err != nil {
			t.Fatal(err)
		}
		job := baseJob(peer.clock.Now())
		job.DataClass = DataClassRestricted
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeDataClassNotAllowed) {
			t.Fatalf("data class denial = %+v", rec.Decision)
		}
	})
	t.Run("residency denied", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Residency = "region-b"
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeResidencyNotAllowed) {
			t.Fatalf("residency denial = %+v", rec.Decision)
		}
	})
	t.Run("trust tier not allowed", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.AllowedTrustTiers = nil
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeTrustTierNotAllowed) {
			t.Fatalf("trust tier denial = %+v", rec.Decision)
		}
	})
	t.Run("scope denied", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Project = "project-b"
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeGrantScopeDenied) {
			t.Fatalf("scope denial = %+v", rec.Decision)
		}
	})
	t.Run("secret default denied", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Requirement.SecretsRequired = true
		job.Requirement.SecretDeliveryMode = SecretModeNone
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeSecretDeliveryDenied) {
			t.Fatalf("secret denial = %+v", rec.Decision)
		}
	})
	t.Run("host path denied", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Requirement.HostPaths = []string{"/var/run/docker.sock"}
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeHostPathDenied) {
			t.Fatalf("host path denial = %+v", rec.Decision)
		}
	})
	t.Run("transfer limit exceeded", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Requirement.OutputBytes = 64 << 20
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeTransferLimitExceeded) {
			t.Fatalf("transfer bound denial = %+v", rec.Decision)
		}
	})
	t.Run("resource limit exceeded", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Resource.CPUMillis = 9000
		rec := peer.origin.Dispatch(job)
		if !hasRejectionCode(rec.Decision, CodeResourceLimitExceeded) {
			t.Fatalf("resource bound denial = %+v", rec.Decision)
		}
	})
	t.Run("host pin cannot bypass gates", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.HostPin = "some-other-worker"
		rec := peer.origin.Dispatch(job)
		if rec.Decision.Mode != "refused" || rec.Decision.Chosen != nil ||
			!strings.Contains(rec.Decision.RefusalMessage, "host pin") {
			t.Fatalf("missing pin refusal = %+v", rec.Decision)
		}
		if peer.provider.ActiveLeaseCount() != 0 || peer.origin.Quota().ActiveCount() != 0 {
			t.Fatal("pin refusal leaked resources")
		}
	})
	t.Run("no candidates", func(t *testing.T) {
		key := testKey(t, "origin-alone")
		clock := newTestClock()
		origin, err := NewOrigin(key, clock.Now, ResourceRequest{}, ResourceRequest{}, "")
		if err != nil {
			t.Fatal(err)
		}
		rec := origin.Dispatch(baseJob(clock.Now()))
		if rec.Decision.Mode != "refused" || rec.Decision.RefusalCode != CodeUnplaceable ||
			!strings.Contains(rec.Decision.RefusalMessage, "no federated candidates") {
			t.Fatalf("no-candidate refusal = %+v", rec.Decision)
		}
	})
}

func TestPlacementScoringTieBreakAndPin(t *testing.T) {
	clock := newTestClock()
	now := clock.Now()
	profile := baseProfile(now)
	offer := baseOffer("fpin_provider", "finst_origin", now)
	grant := baseGrant("fpin_provider", now)
	grant.IssuerInstallationID = "finst_origin"

	makeCandidate := func(id string, signals CandidateSignals) PlacementCandidate {
		workerID := "fpin_provider/" + id
		enr := &Enrollment{
			WorkerID: workerID, InstallationID: "fpin_provider", WorkerName: id,
			Fingerprint: WorkerFingerprint(testKey(t, id).PublicKey()), TrustTier: TrustTierManaged,
			Status: enrollmentStatusActive, EnrolledAt: now,
		}
		return PlacementCandidate{
			CandidateID: workerID + "@grant-1", ProviderInstallationID: "fpin_provider",
			ProviderPinned: true, ProviderFingerprint: "sha256:provider", WorkerID: workerID,
			WorkerFingerprint: enr.Fingerprint, TrustTier: TrustTierManaged,
			Enrollment: enr, Offer: &offer, Grant: &grant, Profile: cloneProfile(profile),
			LastHeartbeat: now, Signals: signals, Endpoint: "private-" + id + ".invalid",
		}
	}
	highCache := int64(900)
	lowCache := int64(100)
	lowLoad := 100
	highLoad := 800
	queueLow := int64(5)
	queueHigh := int64(50)
	historyLow := int64(1000)
	historyHigh := int64(5000)

	candA := makeCandidate("worker-a", CandidateSignals{
		CacheHitBytes: &highCache, LoadPermille: &lowLoad, QueueDelayMillis: &queueLow,
		HistoryMillis: &historyLow, Health: "healthy", FreeGPUs: 2, FreeGPUsKnown: true,
	})
	candB := makeCandidate("worker-b", CandidateSignals{
		CacheHitBytes: &lowCache, LoadPermille: &highLoad, QueueDelayMillis: &queueHigh,
		HistoryMillis: &historyHigh, Health: "degraded", FreeGPUs: 1, FreeGPUsKnown: true,
	})
	job := baseJob(now)
	job.IdempotencyKey = "idem-score"
	in := PlacementInput{Now: now, OriginInstallationID: "finst_origin", Job: job, Candidates: []PlacementCandidate{candB, candA}}
	dec := EvaluatePlacement(in)
	if dec.Mode != "federated" || dec.Chosen == nil || dec.Chosen.WorkerID != "fpin_provider/worker-a" {
		t.Fatalf("scoring choice = %+v", dec)
	}
	if dec.TieBreak.Step != "score" || dec.TieBreak.Winner != candA.CandidateID || dec.TieBreak.RunnerUp != candB.CandidateID {
		t.Fatalf("tie break = %+v", dec.TieBreak)
	}
	var factors []ScoreFactor
	for _, c := range dec.Candidates {
		if c.CandidateID == candA.CandidateID {
			factors = c.ScoreBreakdown
		}
	}
	for _, f := range factors {
		if f.Name == "load" && f.Source != "measured" {
			t.Fatalf("load factor source = %+v", f)
		}
	}
	// Determinism: re-evaluating the same input produces identical JSON.
	if jsonString(t, dec) != jsonString(t, EvaluatePlacement(in)) {
		t.Fatal("placement evaluation is not deterministic")
	}

	// Unknown signals score zero and are explicit; known signals win ties.
	unknownA := makeCandidate("worker-a", CandidateSignals{})
	knownB := makeCandidate("worker-b", CandidateSignals{LoadPermille: &lowLoad, Health: "healthy"})
	decUnknown := EvaluatePlacement(PlacementInput{
		Now: now, OriginInstallationID: "finst_origin", Job: job,
		Candidates: []PlacementCandidate{unknownA, knownB},
	})
	if decUnknown.Chosen == nil || decUnknown.Chosen.WorkerID != "fpin_provider/worker-b" {
		t.Fatalf("unknown signal choice = %+v", decUnknown)
	}
	for _, c := range decUnknown.Candidates {
		if c.CandidateID == unknownA.CandidateID {
			for _, f := range c.ScoreBreakdown {
				if f.Name == "load" && (f.Points != 0 || f.Source != "unknown") {
					t.Fatalf("unknown load factor = %+v", f)
				}
			}
		}
	}

	// Equal scores and signals break ties lexicographically by candidate id.
	identicalA := makeCandidate("worker-a", CandidateSignals{})
	identicalB := makeCandidate("worker-b", CandidateSignals{})
	decTie := EvaluatePlacement(PlacementInput{
		Now: now, OriginInstallationID: "finst_origin", Job: job,
		Candidates: []PlacementCandidate{identicalB, identicalA},
	})
	if decTie.Chosen == nil || decTie.Chosen.CandidateID != identicalA.CandidateID ||
		decTie.TieBreak.Step != "candidateId" {
		t.Fatalf("lexicographic tie = %+v tie=%+v", decTie.Chosen, decTie.TieBreak)
	}

	// A host pin narrows candidates but cannot select an ineligible target.
	jobPin := job
	jobPin.HostPin = "fpin_provider/worker-b"
	jobPin.Requirement.SecretsRequired = true
	jobPin.Requirement.SecretDeliveryMode = SecretModeNone
	decPin := EvaluatePlacement(PlacementInput{
		Now: now, OriginInstallationID: "finst_origin", Job: jobPin,
		Candidates: []PlacementCandidate{candA, candB},
	})
	if decPin.Mode != "refused" || decPin.Chosen != nil || !hasRejectionCode(decPin, CodeSecretDeliveryDenied) {
		t.Fatalf("pinned ineligible target = %+v", decPin)
	}
	// Explain never contains candidate endpoints.
	if strings.Contains(jsonString(t, dec), "private-") {
		t.Fatalf("explain leaked endpoint: %s", jsonString(t, dec))
	}
}
