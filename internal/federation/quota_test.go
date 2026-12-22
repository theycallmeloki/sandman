package federation

import (
	"testing"
	"time"
)

func TestTwoSidedQuotaRefusalAndRelease(t *testing.T) {
	t.Run("origin quota refused before dispatch", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{
			originLimits: ResourceRequest{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 2 << 30, Concurrency: 1},
		})
		first := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if first.Decision.Mode != "federated" || first.Lease == nil {
			t.Fatalf("first dispatch = %+v", first.Decision)
		}
		secondJob := baseJob(peer.clock.Now())
		secondJob.JobID = "job-2"
		secondJob.IdempotencyKey = "idem-job-2"
		second := peer.origin.Dispatch(secondJob)
		if second.Decision.Mode != "refused" || second.Lease != nil ||
			second.Decision.RefusalCode != CodeOriginQuotaRefused || second.Decision.QuotaDecision == nil ||
			second.Decision.QuotaDecision.Side != QuotaSideOrigin {
			t.Fatalf("origin quota refusal = %+v", second.Decision)
		}
		if len(second.Decision.QuotaDecision.Diagnostics) == 0 ||
			second.Decision.QuotaDecision.Diagnostics[0].Dimension != "cpuMillis" {
			t.Fatalf("origin quota diagnostics = %+v", second.Decision.QuotaDecision)
		}
		if peer.provider.ActiveLeaseCount() != 1 || peer.provider.Quota().ActiveCount() != 1 ||
			peer.origin.Quota().ActiveCount() != 1 {
			t.Fatalf("quota refusal leaked leases: provider=%d providerQuota=%d origin=%d",
				peer.provider.ActiveLeaseCount(), peer.provider.Quota().ActiveCount(), peer.origin.Quota().ActiveCount())
		}
		// Release via cancel, then the same second job can be admitted.
		if _, err := peer.origin.CancelLease(first.Lease.LeaseID, "test"); err != nil {
			t.Fatalf("cancel: %v", err)
		}
		afterCancel := peer.origin.Dispatch(secondJob)
		if afterCancel.Decision.Mode != "federated" || afterCancel.Lease == nil {
			t.Fatalf("dispatch after release = %+v", afterCancel.Decision)
		}
	})
	t.Run("origin quota queue semantics", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{
			originAdmission: AdmissionQueue,
			originLimits:    ResourceRequest{CPUMillis: 1000, Concurrency: 1},
		})
		first := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if first.Lease == nil {
			t.Fatalf("first dispatch = %+v", first.Decision)
		}
		job := baseJob(peer.clock.Now())
		job.JobID = "job-queued"
		job.IdempotencyKey = "idem-queued"
		rec := peer.origin.Dispatch(job)
		if rec.Decision.Mode != "refused" || rec.Decision.RefusalCode != CodeOriginQuotaQueued ||
			rec.Decision.QuotaDecision == nil || rec.Decision.QuotaDecision.Admission != QuotaQueued {
			t.Fatalf("queue refusal = %+v", rec.Decision)
		}
		if peer.provider.ActiveLeaseCount() != 1 {
			t.Fatalf("queued request reached provider: active=%d", peer.provider.ActiveLeaseCount())
		}
	})
	t.Run("provider quota refusal releases origin reservation", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{
			providerLimits: ResourceRequest{CPUMillis: 500},
		})
		rec := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if rec.Decision.Mode != "refused" || rec.Lease != nil ||
			rec.Decision.RefusalCode != CodeProviderQuotaRefused ||
			!hasRejectionCode(rec.Decision, CodeProviderQuotaRefused) {
			t.Fatalf("provider quota refusal = %+v", rec.Decision)
		}
		if rec.Decision.QuotaDecision == nil || rec.Decision.QuotaDecision.Side != QuotaSideProvider {
			t.Fatalf("provider quota decision = %+v", rec.Decision.QuotaDecision)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 ||
			peer.provider.ActiveLeaseCount() != 0 {
			t.Fatalf("provider refusal leaked reservation: origin=%d provider=%d leases=%d",
				peer.origin.Quota().ActiveCount(), peer.provider.Quota().ActiveCount(), peer.provider.ActiveLeaseCount())
		}
	})
	t.Run("provider aggregate quota isolates concurrent attempts", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{
			providerLimits: ResourceRequest{CPUMillis: 1500},
		})
		first := peer.origin.Dispatch(baseJob(peer.clock.Now()))
		if first.Lease == nil {
			t.Fatalf("first dispatch = %+v", first.Decision)
		}
		secondJob := baseJob(peer.clock.Now())
		secondJob.JobID = "job-2"
		secondJob.IdempotencyKey = "idem-job-2"
		second := peer.origin.Dispatch(secondJob)
		if second.Decision.Mode != "refused" || second.Decision.RefusalCode != CodeProviderQuotaRefused {
			t.Fatalf("second dispatch = %+v", second.Decision)
		}
		if len(second.Decision.QuotaDecision.Diagnostics) == 0 {
			t.Fatalf("missing diagnostics: %+v", second.Decision.QuotaDecision)
		}
		if peer.origin.Quota().ActiveCount() != 1 || peer.provider.Quota().ActiveCount() != 1 ||
			peer.provider.ActiveLeaseCount() != 1 {
			t.Fatalf("active counts origin=%d providerQuota=%d leases=%d",
				peer.origin.Quota().ActiveCount(), peer.provider.Quota().ActiveCount(), peer.provider.ActiveLeaseCount())
		}
		usage := peer.provider.Quota().Usage()
		if usage.CPUMillis != 1000 {
			t.Fatalf("provider usage = %+v, want 1000 cpuMillis", usage)
		}
	})
	t.Run("provider per-attempt maximum", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{
			providerMax: ResourceRequest{CPUMillis: 1000},
		})
		job := baseJob(peer.clock.Now())
		job.Resource.CPUMillis = 1500
		rec := peer.origin.Dispatch(job)
		if rec.Decision.Mode != "refused" || rec.Decision.RefusalCode != CodeResourceLimitExceeded ||
			rec.Decision.QuotaDecision == nil || rec.Decision.QuotaDecision.Side != QuotaSideProvider {
			t.Fatalf("provider max refusal = %+v", rec.Decision)
		}
		if peer.origin.Quota().ActiveCount() != 0 || peer.provider.Quota().ActiveCount() != 0 {
			t.Fatal("per-attempt refusal leaked reservation")
		}
	})
}

func TestBoundedLeaseTTLAndQuotaLedgerLifecycle(t *testing.T) {
	t.Run("lease ttl clamped to declared maximum", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.LeaseTTL = 10 * time.Minute
		rec := peer.origin.Dispatch(job)
		if rec.Lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		if rec.Lease.LeaseTTL != DefaultLeaseTTL {
			t.Fatalf("lease ttl = %s, want clamped %s", rec.Lease.LeaseTTL, DefaultLeaseTTL)
		}
		if rec.Lease.ExpiresAt.Sub(peer.clock.Now()) != DefaultLeaseTTL {
			t.Fatalf("lease expiry = %s", rec.Lease.ExpiresAt.Sub(peer.clock.Now()))
		}
	})
	t.Run("lease ttl clamped to absolute deadline", func(t *testing.T) {
		peer := newTestPeer(t, peerOptions{})
		job := baseJob(peer.clock.Now())
		job.Deadline = peer.clock.Now().Add(10 * time.Second)
		job.LeaseTTL = DefaultLeaseTTL
		rec := peer.origin.Dispatch(job)
		if rec.Lease == nil {
			t.Fatalf("dispatch = %+v", rec.Decision)
		}
		if rec.Lease.LeaseTTL != 10*time.Second || !rec.Lease.ExpiresAt.Equal(job.Deadline) {
			t.Fatalf("deadline-clamped lease = %+v", rec.Lease)
		}
	})
	t.Run("quota ledger idempotency expiry and release", func(t *testing.T) {
		clock := newTestClock()
		l := NewQuotaLedger("test", QuotaSideOrigin, ResourceRequest{CPUMillis: 2000, Concurrency: 2}, ResourceRequest{}, "", clock.Now)
		req := ResourceRequest{CPUMillis: 1000, Concurrency: 1}
		first := l.Reserve("k1", req, time.Minute)
		if !first.Allowed || first.ReservationID != "k1" || first.ExpiresAt == nil {
			t.Fatalf("first reserve = %+v", first)
		}
		again := l.Reserve("k1", req, time.Minute)
		if !again.Allowed || l.Usage().CPUMillis != 1000 {
			t.Fatalf("idempotent reserve double-charged: %+v usage=%+v", again, l.Usage())
		}
		conflict := l.Reserve("k1", ResourceRequest{CPUMillis: 500, Concurrency: 1}, time.Minute)
		if conflict.Allowed || conflict.Code != CodeIdempotencyConflict {
			t.Fatalf("idempotency conflict = %+v", conflict)
		}
		if !l.Release("k1") || l.Release("k1") {
			t.Fatal("release is not exactly-once idempotent")
		}
		if len(l.Keys()) != 0 || l.Usage().CPUMillis != 0 {
			t.Fatalf("usage after release = %+v", l.Usage())
		}
		if !l.Reserve("k2", req, time.Minute).Allowed {
			t.Fatal("reserve after release failed")
		}
		clock.Advance(2 * time.Minute)
		if l.ActiveCount() != 0 || l.Usage().CPUMillis != 0 {
			t.Fatalf("expired reservation retained: usage=%+v", l.Usage())
		}
		if l.Reserve("", req, time.Minute).Allowed {
			t.Fatal("empty reservation key accepted")
		}
		if l.Reserve("k3", req, 0).Allowed {
			t.Fatal("zero ttl accepted")
		}
	})
}
