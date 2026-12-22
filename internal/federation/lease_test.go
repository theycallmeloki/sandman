package federation

import (
	"strings"
	"testing"
	"time"
)

func manualLeaseRequest(peer *testPeer, job JobRequirement, leaseID, idempotencyKey string, fence uint64) LeaseRequest {
	now := peer.clock.Now()
	ttl := DefaultLeaseTTL
	exp := now.Add(ttl)
	if exp.After(job.Deadline) {
		exp = job.Deadline
	}
	return LeaseRequest{
		SchemaVersion: SchemaVersion, LeaseID: leaseID, IdempotencyKey: idempotencyKey,
		JobID: job.JobID, Pipeline: job.Pipeline, Attempt: job.Attempt, DatumID: job.DatumID,
		FencingToken: fence, PlanHash: job.PlanHash, Inputs: append([]InputDigest(nil), job.Inputs...),
		Resource: job.Resource, Requirement: job.Requirement, Deadline: job.Deadline, LeaseTTL: ttl,
		IssuedAt: now, ExpiresAt: exp, TrustTier: TrustTierManaged, DataClass: job.DataClass,
		Residency: job.Residency, Tenant: job.Tenant, Workspace: job.Workspace,
		Environment: job.Environment, Project: job.Project,
		OriginInstallationID: peer.origin.InstallationID(), ProviderInstallationID: peer.provider.InstallationID(),
		WorkerID: peer.workerID, OriginFingerprint: peer.origin.Fingerprint(),
		ProviderFingerprint: peer.provider.Fingerprint(), WorkerFingerprint: peer.enrollment.Fingerprint,
		GrantID: "grant-1", OfferID: "offer-1",
		CapabilityConstraints: []string{
			CapabilityFederationV1, CapabilityLeases, CapabilityNoHostPath,
			sandboxCapability(SandboxVM), gpuIsolationCapability(GPUIsolationDedicated),
		},
		NegotiatedCapabilities: append([]string(nil), baseProfile(now).Capabilities...),
		SandboxClass:           SandboxVM, GPUIsolation: "",
		SecretDeliveryMode: SecretModeNone, ImageDigest: job.ImageDigest,
	}
}

func TestLeaseAcceptanceDuplicatesAndFencing(t *testing.T) {
	peer := newTestPeer(t, peerOptions{})
	job := baseJob(peer.clock.Now())
	rec := peer.origin.Dispatch(job)
	if rec.Lease == nil {
		t.Fatalf("dispatch = %+v", rec.Decision)
	}
	lease := rec.Lease

	// Provider-level duplicate dispatch with the same lease/idempotency/fence
	// returns the recorded acceptance without reserving twice.
	req := manualLeaseRequest(peer, job, lease.LeaseID, lease.IdempotencyKey, lease.FencingToken)
	req.ExpiresAt = lease.ExpiresAt
	req.LeaseTTL = lease.LeaseTTL
	signed, err := signLeaseRequest(peer.originKey, req)
	if err != nil {
		t.Fatal(err)
	}
	dupAcc, err := peer.provider.AcceptLease(signed)
	if err != nil {
		t.Fatalf("duplicate provider accept: %v", err)
	}
	if dupAcc.Acceptance.LeaseID != lease.LeaseID || dupAcc.Acceptance.FencingToken != lease.FencingToken {
		t.Fatalf("duplicate acceptance = %+v", dupAcc.Acceptance)
	}
	if peer.provider.Quota().ActiveCount() != 1 || peer.provider.ActiveLeaseCount() != 1 || peer.origin.Quota().ActiveCount() != 1 {
		t.Fatalf("duplicate provider accept double-charged: providerQuota=%d leases=%d originQuota=%d",
			peer.provider.Quota().ActiveCount(), peer.provider.ActiveLeaseCount(), peer.origin.Quota().ActiveCount())
	}

	// Lower fence is stale; equal fence on another lease conflicts.
	staleReq := manualLeaseRequest(peer, job, "lease_other", "idem-other", lease.FencingToken-1)
	signedStale, _ := signLeaseRequest(peer.originKey, staleReq)
	if _, err := peer.provider.AcceptLease(signedStale); CodeOf(err) != CodeStaleFencingToken {
		t.Fatalf("stale fence code = %s (%v)", CodeOf(err), err)
	}
	conflictReq := manualLeaseRequest(peer, job, "lease_other", "idem-other", lease.FencingToken)
	signedConflict, _ := signLeaseRequest(peer.originKey, conflictReq)
	if _, err := peer.provider.AcceptLease(signedConflict); CodeOf(err) != CodeFencingTokenConflict {
		t.Fatalf("equal fence conflict code = %s (%v)", CodeOf(err), err)
	}
	if peer.provider.Quota().ActiveCount() != 1 || peer.provider.ActiveLeaseCount() != 1 {
		t.Fatal("fenced rejection leaked provider state")
	}

	// Renewal with a stale fence is rejected.
	renewReq := RenewLeaseRequest{
		LeaseID: lease.LeaseID, FencingToken: 0, OriginInstallationID: peer.origin.InstallationID(),
		ProviderInstallationID: peer.provider.InstallationID(), WorkerID: peer.workerID, RequestedAt: peer.clock.Now(),
	}
	signedRenewStale, _ := signRenewRequest(peer.originKey, renewReq)
	if _, err := peer.provider.RenewLease(signedRenewStale); CodeOf(err) != CodeStaleFencingToken {
		t.Fatalf("stale renewal code = %s (%v)", CodeOf(err), err)
	}

	// A higher fencing token for the same job/datum supersedes and kills the
	// older active attempt, releasing its provider reservation and GPU.
	job2 := baseJob(peer.clock.Now())
	job2.Attempt = 2
	job2.IdempotencyKey = "idem-job-1-attempt-2"
	job2.Resource.GPUs = 1
	rec2 := peer.origin.Dispatch(job2)
	if rec2.Lease == nil || rec2.Lease.FencingToken != 2 || rec2.Lease.LeaseID == lease.LeaseID {
		t.Fatalf("second attempt lease = %+v decision=%+v", rec2.Lease, rec2.Decision)
	}
	if rec2.Lease.LeaseID == "" || len(rec2.Lease.AllocatedGPUs) != 1 {
		t.Fatalf("second attempt allocation = %+v", rec2.Lease)
	}
	if peer.provider.Quota().ActiveCount() != 1 || peer.provider.ActiveLeaseCount() != 1 {
		t.Fatalf("superseded lease leaked provider resources: quota=%d leases=%d",
			peer.provider.Quota().ActiveCount(), peer.provider.ActiveLeaseCount())
	}
	statusOld, err := peer.provider.LeaseStatus(lease.LeaseID)
	if err != nil {
		t.Fatal(err)
	}
	if statusOld.Status.State != LeaseStateSuperseded || statusOld.Status.Code != CodeLeaseSuperseded {
		t.Fatalf("old lease status = %+v", statusOld.Status)
	}
	if _, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, successResult(lease, "late-old")); CodeOf(err) != CodeLeaseSuperseded {
		t.Fatalf("old attempt result code = %s (%v)", CodeOf(err), err)
	}
	// Origin reconciles the superseded attempt and releases its reservation.
	if _, err := peer.origin.CancelLease(lease.LeaseID, "unused"); err == nil {
		// Cancel on a lease the provider considers superseded should settle
		// through status, not error; if it returns nil that's fine too.
	}
	originOld, ok := peer.origin.Lease(lease.LeaseID)
	if !ok {
		t.Fatal("old origin lease missing")
	}
	if originOld.State != LeaseStateSuperseded {
		// Reconcile explicitly (Cancel above may already have settled it).
		peer.origin.Reconcile()
		originOld, _ = peer.origin.Lease(lease.LeaseID)
	}
	if originOld.State != LeaseStateSuperseded || originOld.Outcome != "failure" || originOld.Result != nil {
		t.Fatalf("old origin lease = %+v", originOld)
	}
	// Only the new attempt's reservation remains at the origin.
	if peer.origin.Quota().ActiveCount() != 1 {
		t.Fatalf("origin quota after supersede = %d", peer.origin.Quota().ActiveCount())
	}
}

func TestLeaseRenewalDrainAndRevocation(t *testing.T) {
	t.Run("renew extends to deadline and enforces drain", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		rec := peer.origin.Dispatch(job)
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		peer.clock.Advance(10 * time.Second)
		renewal, err := peer.origin.RenewLease(lease.LeaseID)
		if err != nil {
			t.Fatalf("renew: %v", err)
		}
		if renewal.Renewal.LeaseID != lease.LeaseID || !renewal.Renewal.ExpiresAt.Equal(peer.clock.Now().Add(DefaultLeaseTTL)) {
			t.Fatalf("renewal = %+v", renewal.Renewal)
		}
		updated, _ := peer.origin.Lease(lease.LeaseID)
		if updated.RenewedAt == nil || !updated.ExpiresAt.Equal(renewal.Renewal.ExpiresAt) {
			t.Fatalf("updated lease = %+v", updated)
		}
		// Drain blocks new placements but allows the in-flight lease to renew
		// and complete with draining reported.
		if err := peer.provider.DrainWorker(peer.workerID, "maintenance"); err != nil {
			t.Fatal(err)
		}
		job2 := baseJob(peer.clock.Now())
		job2.JobID = "job-2"
		job2.IdempotencyKey = "idem-job-2"
		refused := peer.origin.Dispatch(job2)
		if !hasRejectionCode(refused.Decision, CodeDrained) || refused.Lease != nil {
			t.Fatalf("drained placement = %+v", refused.Decision)
		}
		peer.clock.Advance(5 * time.Second)
		drainingRenewal, err := peer.origin.RenewLease(lease.LeaseID)
		if err != nil {
			t.Fatalf("renew while draining: %v", err)
		}
		if !drainingRenewal.Renewal.Draining {
			t.Fatalf("drain state not reported on renewal: %+v", drainingRenewal.Renewal)
		}
		if _, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, successResult(&updated, "ok")); err != nil {
			t.Fatalf("complete while draining: %v", err)
		}
		records := peer.origin.Reconcile()
		if len(records) != 1 || records[0].State != LeaseStateCompleted || records[0].Result == nil || !records[0].Result.Accepted {
			t.Fatalf("reconcile completed = %+v", records)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatal("completed lease leaked quota")
		}
	})
	t.Run("grant revocation stops renewal and expiry releases", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		if err := peer.origin.RevokeGrant("grant-1", "revoked"); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.origin.RenewLease(lease.LeaseID); CodeOf(err) != CodeGrantRevoked {
			t.Fatalf("revoked grant renewal code = %s (%v)", CodeOf(err), err)
		}
		peer.clock.Advance(DefaultLeaseTTL + MaxClockSkew + time.Second)
		peer.origin.Reconcile()
		settled, _ := peer.origin.Lease(lease.LeaseID)
		if settled.State != LeaseStateExpired || settled.Outcome != "failure" || settled.Code != CodeLeaseExpired {
			t.Fatalf("expired lease after revocation = %+v", settled)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 ||
			peer.provider.ActiveLeaseCount() != 0 {
			t.Fatalf("expired lease leaked resources: origin=%d provider=%d active=%d",
				peer.origin.Quota().ActiveCount(), peer.provider.Quota().ActiveCount(), peer.provider.ActiveLeaseCount())
		}
	})
	t.Run("offer and enrollment revocation stop renewal", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if rec.Lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		peer.provider.RevokeOffer("provider revoked")
		if _, err := peer.origin.RenewLease(rec.Lease.LeaseID); CodeOf(err) != CodeOfferRevoked {
			t.Fatalf("revoked offer renewal code = %s (%v)", CodeOf(err), err)
		}
		if err := peer.origin.RevokeWorker(peer.workerID, "worker revoked"); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.origin.RenewLease(rec.Lease.LeaseID); CodeOf(err) != CodeEnrollmentRevoked {
			t.Fatalf("revoked enrollment renewal code = %s (%v)", CodeOf(err), err)
		}
	})
	t.Run("profile shrink blocks new placement but not active lease", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		profile := baseProfile(peer.clock.Now())
		profile.Epoch = 2
		profile.Capabilities = removeString(profile.Capabilities, CapabilityLeases)
		if err := peer.provider.UpdateWorkerProfile(peer.workerID, profile); err != nil {
			t.Fatal(err)
		}
		peer.clock.Advance(5 * time.Second)
		if _, err := peer.origin.RenewLease(lease.LeaseID); err != nil {
			t.Fatalf("active lease renewal after profile shrink: %v", err)
		}
		job2 := baseJob(peer.clock.Now())
		job2.JobID = "job-2"
		job2.IdempotencyKey = "idem-job-2"
		refused := peer.origin.Dispatch(job2)
		if !hasRejectionCode(refused.Decision, CodeCapabilityMissing) {
			t.Fatalf("new placement after capability shrink = %+v", refused.Decision)
		}
	})
	t.Run("expiry and deadline reject late results", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		if _, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, successResult(lease, "late")); err != nil {
			t.Fatal(err)
		}
		peer.clock.Advance(lease.ExpiresAt.Sub(peer.clock.Now()) + MaxClockSkew + time.Second)
		peer.origin.Reconcile()
		settled, _ := peer.origin.Lease(lease.LeaseID)
		if settled.State != LeaseStateFailed || settled.Outcome != "failure" ||
			settled.Code != CodeLeaseExpired || settled.Result != nil {
			t.Fatalf("late result settlement = %+v", settled)
		}
		if peer.origin.Quota().ActiveCount() != 0 {
			t.Fatal("late result leaked origin quota")
		}
	})
	t.Run("absolute deadline kills provider lease", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Deadline = peer.clock.Now().Add(10 * time.Second)
		rec := peer.origin.Dispatch(job)
		if rec.Lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		peer.clock.Advance(11 * time.Second)
		peer.origin.Reconcile()
		settled, _ := peer.origin.Lease(rec.Lease.LeaseID)
		if settled.State != LeaseStateKilled || settled.Code != CodeDeadlineExceeded || settled.Outcome != "failure" {
			t.Fatalf("deadline settlement = %+v", settled)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatal("deadline settlement leaked quota")
		}
	})
}

func TestFailureReconciliationAndResultVerification(t *testing.T) {
	t.Run("provider unreachable is unreconciled then unknown after expiry", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		peer.provider.SetReachable(false)
		peer.clock.Advance(10 * time.Second)
		if _, err := peer.origin.RenewLease(lease.LeaseID); CodeOf(err) != CodeProviderUnreachable {
			t.Fatalf("unreachable renewal code = %s (%v)", CodeOf(err), err)
		}
		mid, _ := peer.origin.Lease(lease.LeaseID)
		if mid.State != LeaseStateUnreconciled || mid.Outcome != "unknown" || peer.origin.Quota().ActiveCount() != 1 {
			t.Fatalf("unreconciled lease = %+v originQuota=%d", mid, peer.origin.Quota().ActiveCount())
		}
		peer.origin.Reconcile()
		mid, _ = peer.origin.Lease(lease.LeaseID)
		if mid.State != LeaseStateUnreconciled {
			t.Fatalf("pre-expiry reconcile changed state: %+v", mid)
		}
		peer.clock.Advance(lease.ExpiresAt.Sub(peer.clock.Now()) + MaxClockSkew + time.Second)
		reconciled := peer.origin.Reconcile()
		if len(reconciled) != 1 || reconciled[0].State != LeaseStateFailed || reconciled[0].Outcome != "unknown" ||
			reconciled[0].Code != CodeUnknownOutcome || reconciled[0].Result != nil {
			t.Fatalf("expired unreachable reconcile = %+v", reconciled)
		}
		settled, _ := peer.origin.Lease(lease.LeaseID)
		if settled.Result != nil || peer.origin.Quota().ActiveCount() != 0 {
			t.Fatalf("unknown outcome leaked result/quota: %+v", settled)
		}
		if len(peer.origin.Leases()) != 1 {
			t.Fatalf("automatic retry created another lease: %+v", peer.origin.Leases())
		}
		audit := jsonString(t, peer.origin.AuditRecords())
		if !strings.Contains(audit, "lease.unreconciled") || !strings.Contains(audit, "lease.failed") ||
			!strings.Contains(audit, CodeUnknownOutcome) {
			t.Fatalf("reconciliation audit = %s", audit)
		}
		peer.provider.SetReachable(true)
		providerStatus, err := peer.provider.LeaseStatus(lease.LeaseID)
		if err != nil {
			t.Fatal(err)
		}
		if providerStatus.Status.State != LeaseStateExpired {
			t.Fatalf("provider lease after expiry = %+v", providerStatus.Status)
		}
		if peer.provider.Quota().ActiveCount() != 0 || peer.provider.ActiveLeaseCount() != 0 {
			t.Fatal("provider expiry leaked resources")
		}
	})
	t.Run("provider failure settles deterministically", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		if failed := peer.provider.FailWorker(peer.workerID, "worker crashed"); failed != 1 {
			t.Fatalf("fail worker count = %d", failed)
		}
		records := peer.origin.Reconcile()
		if len(records) != 1 || records[0].State != LeaseStateFailed || records[0].Code != CodeWorkerLost ||
			records[0].Outcome != "failure" || records[0].Result != nil {
			t.Fatalf("worker loss reconcile = %+v", records)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatal("worker loss leaked quota")
		}
		auditBefore := len(peer.origin.AuditRecords())
		if again := peer.origin.Reconcile(); len(again) != 0 {
			t.Fatalf("second reconcile returned records: %+v", again)
		}
		if len(peer.origin.AuditRecords()) != auditBefore {
			t.Fatal("idempotent reconcile appended duplicate audit")
		}
	})
	t.Run("worker heartbeat stale during execution fails lease", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		peer.clock.Advance(HeartbeatTTL + time.Second)
		if _, err := peer.origin.RenewLease(lease.LeaseID); CodeOf(err) != CodeWorkerHeartbeatStale {
			t.Fatalf("stale worker renewal code = %s (%v)", CodeOf(err), err)
		}
		peer.origin.Reconcile()
		settled, _ := peer.origin.Lease(lease.LeaseID)
		if settled.State != LeaseStateFailed || settled.Code != CodeWorkerHeartbeatStale || settled.Outcome != "failure" {
			t.Fatalf("stale worker settlement = %+v", settled)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatal("stale worker lease leaked quota")
		}
	})
	t.Run("unverified outputs are discarded", func(t *testing.T) {
		cases := []struct {
			name      string
			mutate    func(*ResultPayload)
			mutateJob func(*JobRequirement)
			code      string
		}{
			{
				name: "digest mismatch", code: CodeOutputDigestMismatch,
				mutate: func(r *ResultPayload) { r.Outputs[0].Content = []byte("tampered bytes") },
			},
			{
				name: "size mismatch", code: CodeOutputSizeMismatch,
				mutate: func(r *ResultPayload) { r.Outputs[0].SizeBytes++ },
			},
			{
				name: "path traversal", code: CodeOutputPathInvalid,
				mutate: func(r *ResultPayload) { r.Outputs[0].Path = "../escape" },
			},
			{
				name: "duplicate output path", code: CodeDuplicateOutputPath,
				mutate: func(r *ResultPayload) {
					dup := r.Outputs[0]
					r.Outputs = append(r.Outputs, dup)
				},
				mutateJob: func(j *JobRequirement) { j.Requirement.Files = 2 },
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				peer := newTestPeer(t, peerOptions{})
				job := baseJob(peer.clock.Now())
				if tc.mutateJob != nil {
					tc.mutateJob(&job)
				}
				rec := peer.origin.Dispatch(job)
				lease := rec.Lease
				if lease == nil {
					t.Fatalf("dispatch = %+v", rec.Decision)
				}
				result := successResult(lease, "trusted-output")
				tc.mutate(&result)
				if _, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, result); err != nil {
					t.Fatalf("provider complete: %v", err)
				}
				verified := peer.origin.Reconcile()
				if len(verified) != 1 || verified[0].State != LeaseStateFailed || verified[0].Code != tc.code ||
					verified[0].Result == nil || verified[0].Result.Accepted ||
					len(verified[0].Result.Outputs) != 0 || len(verified[0].Result.OutputDigests) != 0 {
					t.Fatalf("verification outcome = %+v", verified)
				}
				if peer.origin.Quota().ActiveCount() != 0 {
					t.Fatal("failed verification leaked origin quota")
				}
				audit := jsonString(t, peer.origin.AuditRecords())
				if strings.Contains(audit, "trusted-output") {
					t.Fatalf("audit leaked output content: %s", audit)
				}
			})
		}
	})
	t.Run("provider output bound fails lease", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Requirement.OutputBytes = 4
		rec := peer.origin.Dispatch(job)
		if rec.Lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		lease := rec.Lease
		result := ResultPayload{
			ExitCode: 0,
			Outputs: []OutputFile{
				{Path: "out.txt", Digest: DigestBytes([]byte("too-large")), SizeBytes: 9, Content: []byte("too-large")},
			},
		}
		_, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, result)
		if CodeOf(err) != CodeTransferLimitExceeded {
			t.Fatalf("provider output bound code = %s (%v)", CodeOf(err), err)
		}
		peer.origin.Reconcile()
		settled, _ := peer.origin.Lease(lease.LeaseID)
		if settled.State != LeaseStateFailed || settled.Code != CodeTransferLimitExceeded || settled.Result != nil {
			t.Fatalf("bounded output settlement = %+v", settled)
		}
	})
	t.Run("nonzero exit fails without publishing outputs", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		result := successResult(lease, "nonzero-body")
		result.ExitCode = 2
		if _, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, result); err != nil {
			t.Fatal(err)
		}
		peer.origin.Reconcile()
		settled, _ := peer.origin.Lease(lease.LeaseID)
		if settled.State != LeaseStateFailed || settled.Code != CodeExitNonZero ||
			settled.Result == nil || settled.Result.Accepted || len(settled.Result.Outputs) != 0 {
			t.Fatalf("nonzero exit settlement = %+v", settled)
		}
	})
	t.Run("bounded log is truncated", func(t *testing.T) {
		profile := baseProfile(newTestClock().Now())
		profile.MaxLogBytes = 64
		peer := newTestPeer(t, peerOptions{profile: &profile})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		result := successResult(lease, "ok")
		result.LogTail = strings.Repeat("x", 1000)
		if _, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, result); err != nil {
			t.Fatal(err)
		}
		verified := peer.origin.Reconcile()
		if len(verified) != 1 || verified[0].State != LeaseStateCompleted || verified[0].Result == nil ||
			!verified[0].Result.Accepted || len(verified[0].Result.LogTail) != 64 || !verified[0].Result.LogTruncated {
			t.Fatalf("bounded log result = %+v", verified)
		}
	})
	t.Run("provider retention compacts terminal leases", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		lease := rec.Lease
		if lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		if _, err := peer.provider.CompleteLease(lease.LeaseID, lease.FencingToken, successResult(lease, "retained")); err != nil {
			t.Fatal(err)
		}
		peer.clock.Advance(ReconciliationWindow + time.Minute)
		if _, err := peer.provider.LeaseStatus(lease.LeaseID); CodeOf(err) != CodeUnknownLease {
			t.Fatalf("retention status code = %s (%v)", CodeOf(err), err)
		}
		peer.origin.Reconcile()
		settled, _ := peer.origin.Lease(lease.LeaseID)
		if settled.State != LeaseStateFailed || settled.Outcome != "unknown" || settled.Code != CodeUnknownOutcome ||
			settled.Result != nil {
			t.Fatalf("retention settlement = %+v", settled)
		}
		if peer.origin.Quota().ActiveCount() != 0 {
			t.Fatal("retention settlement leaked origin quota")
		}
	})
}

func TestExplicitRetryFencing(t *testing.T) {
	peer := newTestPeer(t, peerOptions{})
	job := baseJob(peer.clock.Now())
	rec := peer.origin.Dispatch(job)
	oldLease := rec.Lease
	if oldLease == nil {
		t.Fatalf("dispatch = %+v", rec.Decision)
	}
	if _, err := peer.origin.RetryLease(oldLease.LeaseID); CodeOf(err) != CodeRetryNotAllowed {
		t.Fatalf("active retry code = %s (%v)", CodeOf(err), err)
	}
	peer.clock.Advance(oldLease.ExpiresAt.Sub(peer.clock.Now()) + MaxClockSkew + time.Second)
	// Refresh worker liveness/profile so the new attempt is placeable.
	profile, _ := peer.provider.Worker(peer.workerID)
	profile.Profile.Epoch = 2
	profile.Profile.ReportedAt = peer.clock.Now()
	if err := peer.provider.UpdateWorkerProfile(peer.workerID, profile.Profile); err != nil {
		t.Fatal(err)
	}
	if err := peer.provider.HeartbeatWorker(peer.workerID); err != nil {
		t.Fatal(err)
	}
	peer.origin.Reconcile()
	settled, _ := peer.origin.Lease(oldLease.LeaseID)
	if settled.State != LeaseStateExpired {
		t.Fatalf("old lease before retry = %+v", settled)
	}
	retryRec, err := peer.origin.RetryLease(oldLease.LeaseID)
	if err != nil {
		t.Fatalf("explicit retry: %v (decision=%+v)", err, retryRec.Decision)
	}
	if retryRec.Lease == nil || retryRec.Lease.FencingToken != 2 || retryRec.Lease.LeaseID == oldLease.LeaseID {
		t.Fatalf("retry lease = %+v", retryRec.Lease)
	}
	if retryRec.Lease.Attempt != 2 || !strings.HasSuffix(retryRec.Lease.IdempotencyKey, "#retry-2") {
		t.Fatalf("retry identity = %+v", retryRec.Lease)
	}
	if peer.provider.ActiveLeaseCount() != 1 || peer.origin.Quota().ActiveCount() != 1 {
		t.Fatalf("retry quota/lease counts provider=%d origin=%d",
			peer.provider.ActiveLeaseCount(), peer.origin.Quota().ActiveCount())
	}
	// The old fence cannot produce an accepted result.
	if _, err := peer.provider.CompleteLease(oldLease.LeaseID, oldLease.FencingToken, successResult(oldLease, "old")); CodeOf(err) != CodeLeaseExpired {
		t.Fatalf("old fence completion code = %s (%v)", CodeOf(err), err)
	}
	// Completing the new attempt settles only the new lease.
	newResult := successResult(retryRec.Lease, "retry-ok")
	if _, err := peer.provider.CompleteLease(retryRec.Lease.LeaseID, retryRec.Lease.FencingToken, newResult); err != nil {
		t.Fatal(err)
	}
	records := peer.origin.Reconcile()
	if len(records) != 1 || records[0].State != LeaseStateCompleted || records[0].Lease.LeaseID != retryRec.Lease.LeaseID {
		t.Fatalf("retry reconcile = %+v", records)
	}
	oldFinal, _ := peer.origin.Lease(oldLease.LeaseID)
	if oldFinal.State != LeaseStateExpired {
		t.Fatalf("old lease mutated by retry result: %+v", oldFinal)
	}
}
