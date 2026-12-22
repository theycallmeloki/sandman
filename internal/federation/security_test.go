package federation

import (
	"strings"
	"testing"
	"time"
)

func managedJob(now time.Time) JobRequirement {
	job := baseJob(now)
	job.Requirement.SecretsRequired = false
	return job
}

func untrustedJob(now time.Time) JobRequirement {
	job := baseJob(now)
	job.AllowedTrustTiers = []string{TrustTierUntrusted}
	return job
}

func TestUntrustedSecurityBoundariesFailClosed(t *testing.T) {
	t.Run("managed explicit secret policy carries no values", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		peer.provider.Endpoint = "private-peer.invalid:9595"
		job := baseJob(peer.clock.Now())
		job.Requirement.SecretsRequired = true
		job.Requirement.SecretDeliveryMode = SecretModeEnv
		job.SecretNames = []string{"fixture-secret-name"}
		rec := peer.origin.Dispatch(job)
		if rec.Decision.Mode != "federated" || rec.Lease == nil {
			t.Fatalf("managed explicit secret policy = %+v", rec.Decision)
		}
		if rec.Lease.SecretDeliveryMode != SecretModeEnv {
			t.Fatalf("lease secret mode = %q", rec.Lease.SecretDeliveryMode)
		}
		result := successResult(rec.Lease, "fixture-result-body")
		if _, err := peer.provider.CompleteLease(rec.Lease.LeaseID, rec.Lease.FencingToken, result); err != nil {
			t.Fatal(err)
		}
		peer.origin.Reconcile()
		decisionJSON := jsonString(t, rec.Decision)
		auditJSON := jsonString(t, peer.origin.AuditRecords())
		for _, blob := range []string{decisionJSON, auditJSON} {
			if strings.Contains(blob, peer.provider.Endpoint) {
				t.Fatalf("surface leaked endpoint: %s", blob)
			}
			if strings.Contains(blob, "fixture-secret-name") {
				t.Fatalf("surface leaked secret name: %s", blob)
			}
			if strings.Contains(blob, "fixture-result-body") {
				t.Fatalf("surface leaked result body: %s", blob)
			}
		}
	})
	t.Run("managed secret policy can be denied by grant", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		grant := baseGrant(peer.provider.InstallationID(), peer.clock.Now())
		grant.AllowedSecretDeliveryModes = []string{SecretModeNone}
		if err := peer.origin.AddGrant(grant); err != nil {
			t.Fatal(err)
		}
		job := baseJob(peer.clock.Now())
		job.Requirement.SecretsRequired = true
		job.Requirement.SecretDeliveryMode = SecretModeEnv
		rec := peer.origin.Dispatch(job)
		if rec.Lease != nil || !hasRejectionCode(rec.Decision, CodeSecretDeliveryDenied) {
			t.Fatalf("grant secret denial = %+v", rec.Decision)
		}
	})
	t.Run("untrusted secrets denied even when policy allows env", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{trustTier: TrustTierUntrusted})
		job := untrustedJob(peer.clock.Now())
		job.Requirement.SecretsRequired = true
		job.Requirement.SecretDeliveryMode = SecretModeEnv
		rec := peer.origin.Dispatch(job)
		if rec.Lease != nil || !hasRejectionCode(rec.Decision, CodeSecretDeliveryDenied) {
			t.Fatalf("untrusted secret denial = %+v", rec.Decision)
		}
		if peer.provider.ActiveLeaseCount() != 0 || peer.origin.Quota().ActiveCount() != 0 {
			t.Fatal("untrusted secret denial leaked state")
		}
	})
	t.Run("untrusted host path and sandbox/scratch boundaries", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{trustTier: TrustTierUntrusted})
		job := untrustedJob(peer.clock.Now())
		job.Requirement.HostPaths = []string{"/host/secret"}
		rec := peer.origin.Dispatch(job)
		if rec.Lease != nil || !hasRejectionCode(rec.Decision, CodeHostPathDenied) {
			t.Fatalf("untrusted host path = %+v", rec.Decision)
		}

		// The untrusted tier requires encrypted scratch on the offer.
		offer := baseOffer(peer.provider.InstallationID(), peer.origin.InstallationID(), peer.clock.Now())
		offer.EncryptedScratch = false
		peer2 := newTestPeer(t, peerOptions{trustTier: TrustTierUntrusted, offer: &offer})
		job2 := untrustedJob(peer2.clock.Now())
		job2.DataClass = DataClassConfidential
		rec2 := peer2.origin.Dispatch(job2)
		if rec2.Lease != nil || !hasRejectionCode(rec2.Decision, CodeOfferScopeDenied) {
			t.Fatalf("untrusted encrypted scratch boundary = %+v", rec2.Decision)
		}

		// Time-sliced/MIG GPU isolation is not acceptable for untrusted.
		peer3 := newTestPeer(t, peerOptions{trustTier: TrustTierUntrusted})
		job3 := untrustedJob(peer3.clock.Now())
		job3.Resource.GPUs = 1
		job3.Resource.GPUIsolation = GPUIsolationMIG
		rec3 := peer3.origin.Dispatch(job3)
		if rec3.Lease != nil || !hasRejectionCode(rec3.Decision, CodeCapabilityIncompatible) {
			t.Fatalf("untrusted MIG boundary = %+v", rec3.Decision)
		}

		// Container-only profile cannot satisfy the untrusted tier's vm minimum.
		profile := baseProfile(peer3.clock.Now())
		profile.Capabilities = removeString(profile.Capabilities, sandboxCapability(SandboxVM))
		peer4 := newTestPeer(t, peerOptions{trustTier: TrustTierUntrusted, profile: &profile})
		rec4 := peer4.origin.Dispatch(untrustedJob(peer4.clock.Now()))
		if rec4.Lease != nil || !hasRejectionCode(rec4.Decision, CodeCapabilityIncompatible) {
			t.Fatalf("untrusted sandbox boundary = %+v", rec4.Decision)
		}
	})
	t.Run("untrusted baseline placement enforces strong constraints", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{trustTier: TrustTierUntrusted})
		job := untrustedJob(peer.clock.Now())
		rec := peer.origin.Dispatch(job)
		if rec.Decision.Mode != "federated" || rec.Lease == nil {
			t.Fatalf("untrusted baseline = %+v", rec.Decision)
		}
		if rec.Lease.TrustTier != TrustTierUntrusted || rec.Lease.SandboxClass != SandboxVM ||
			!containsString(rec.Lease.CapabilityConstraints, CapabilityEncryptScratch) {
			t.Fatalf("untrusted lease constraints = %+v", rec.Lease)
		}
	})
}

func TestSecurityFailClosedIdentityTrustAndBoundedAudit(t *testing.T) {
	t.Run("revoked provider pin fails placement", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		if err := peer.origin.Trust().RevokeInstallation(peer.provider.InstallationID(), "revoked"); err != nil {
			t.Fatal(err)
		}
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if rec.Lease != nil || !hasRejectionCode(rec.Decision, CodeTrustNotPinned) {
			t.Fatalf("revoked provider pin = %+v", rec.Decision)
		}
		if peer.provider.ActiveLeaseCount() != 0 || peer.origin.Quota().ActiveCount() != 0 {
			t.Fatal("revoked provider pin leaked state")
		}
	})
	t.Run("provider refusing revoked origin releases origin quota", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		if err := peer.provider.Trust().RevokeInstallation(peer.origin.InstallationID(), "compromised"); err != nil {
			t.Fatal(err)
		}
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if rec.Lease != nil || rec.Decision.RefusalCode != CodeRevoked ||
			!hasRejectionCode(rec.Decision, CodeRevoked) {
			t.Fatalf("revoked origin refusal = %+v", rec.Decision)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 ||
			peer.provider.ActiveLeaseCount() != 0 {
			t.Fatal("revoked origin refusal leaked quota")
		}
	})
	t.Run("unpinned origin lease request denied", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		otherOriginKey := testKey(t, "other-origin")
		otherID, _ := InstallationIDForPublicKey(otherOriginKey.PublicKey())
		job := baseJob(peer.clock.Now())
		req := manualLeaseRequest(peer, job, "lease_unpinned", "idem-unpinned", 5)
		req.OriginInstallationID = otherID
		req.OriginFingerprint = KeyFingerprint(otherOriginKey.PublicKey())
		signed, err := signLeaseRequest(otherOriginKey, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := peer.provider.AcceptLease(signed); CodeOf(err) != CodeTrustNotPinned {
			t.Fatalf("unpinned origin code = %s (%v)", CodeOf(err), err)
		}
		if peer.provider.ActiveLeaseCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatal("unpinned origin leaked provider state")
		}
	})
	t.Run("tampered lease signature denied", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		req := manualLeaseRequest(peer, job, "lease_tampered", "idem-tampered", 7)
		signed, err := signLeaseRequest(peer.originKey, req)
		if err != nil {
			t.Fatal(err)
		}
		signed.Request.Resource.CPUMillis++
		if _, err := peer.provider.AcceptLease(signed); CodeOf(err) != CodeSignatureInvalid {
			t.Fatalf("tampered signature code = %s (%v)", CodeOf(err), err)
		}
		if peer.provider.ActiveLeaseCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatal("tampered lease leaked provider state")
		}
	})
	t.Run("unknown profile and offer bounds fail closed", func(t *testing.T) {
		profile := baseProfile(newTestClock().Now())
		profile.MaxLeaseDuration = 0
		peer := newTestPeer(t, peerOptions{profile: &profile})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if rec.Lease != nil || !hasRejectionCode(rec.Decision, CodeLeaseTTLExceeded) {
			t.Fatalf("unbounded profile lease = %+v", rec.Decision)
		}

		peer2 := newTestPeer(t, peerOptions{})
		offer2 := peer2.provider.Offer()
		offer2.NoHostPath = false
		if err := peer2.provider.UpdateOffer(offer2); err != nil {
			t.Fatal(err)
		}
		rec2 := peer2.origin.Dispatch(baseJob(peer2.clock.Now()))
		if rec2.Lease != nil || !hasRejectionCode(rec2.Decision, CodeOfferScopeDenied) {
			t.Fatalf("offer without noHostPath = %+v", rec2.Decision)
		}
		peer3 := newTestPeer(t, peerOptions{})
		offer3 := peer3.provider.Offer()
		offer3.MaxLeaseDuration = 0
		if err := peer3.provider.UpdateOffer(offer3); err != nil {
			t.Fatal(err)
		}
		rec3 := peer3.origin.Dispatch(baseJob(peer3.clock.Now()))
		if rec3.Lease != nil || !hasRejectionCode(rec3.Decision, CodeLeaseTTLExceeded) {
			t.Fatalf("offer without lease bound = %+v", rec3.Decision)
		}
	})
	t.Run("audit ring is bounded and value free", func(t *testing.T) {
		var log auditLog
		now := newTestClock().Now()
		for i := range MaxAuditRecords + 5 {
			log.append(AuditRecord{At: now, Action: "test", LeaseID: "lease", FencingToken: uint64(i)})
		}
		recs := log.list()
		if len(recs) != MaxAuditRecords {
			t.Fatalf("audit length = %d, want %d", len(recs), MaxAuditRecords)
		}
		if recs[0].Seq != 6 || recs[len(recs)-1].Seq != int64(MaxAuditRecords+5) {
			t.Fatalf("audit ring seq = %d..%d", recs[0].Seq, recs[len(recs)-1].Seq)
		}
		for _, r := range recs {
			if strings.Contains(r.Action, "secret") || strings.Contains(r.Reason, "secret") {
				t.Fatalf("unexpected sensitive audit entry: %+v", r)
			}
		}
	})
	t.Run("audit record carries only digest references", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		rec := peer.origin.Dispatch(job)
		if rec.Lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		if _, err := peer.provider.CompleteLease(rec.Lease.LeaseID, rec.Lease.FencingToken, successResult(rec.Lease, "super-secret-output-body")); err != nil {
			t.Fatal(err)
		}
		peer.origin.Reconcile()
		audit := jsonString(t, peer.origin.AuditRecords())
		if strings.Contains(audit, "super-secret-output-body") || strings.Contains(audit, "input-one") {
			t.Fatalf("audit leaked content: %s", audit)
		}
		if !strings.Contains(audit, job.Inputs[0].Digest) {
			t.Fatalf("audit missing input digest: %s", audit)
		}
	})
}
