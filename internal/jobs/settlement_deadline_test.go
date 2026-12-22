package jobs

import (
	"context"
	"strings"
	"testing"

	"sandman/client"
)

// TestDeadlineCancellationPrecedenceSettlementDeadlinePrecedenceOverEgressFailure pins deadline precedence: a whole-job
// deadline that expires during egress settles killed with timeout evidence
// before a late egress failure or success outcome.
func TestDeadlineCancellationPrecedenceSettlementDeadlinePrecedenceOverEgressFailure(t *testing.T) {
	rec := &memRecord{id: "job-deadline-settle", pipeline: "p", state: "running"}
	plog := &persistLog{}
	store := &fakeStore{}
	pub := &fakePublisher{}
	deadlineHit := false
	settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{
		EgressContext: func(ctx context.Context, cm client.Commit) error {
			deadlineHit = true
			return context.DeadlineExceeded
		},
	})
	settle.Context = context.Background()
	settle.HasEgress = true
	settle.Deadline = func() (bool, string) {
		if deadlineHit {
			return true, "job_timeout: execution deadline exceeded after 20ms"
		}
		return false, ""
	}
	settle.SuccessOutput(client.Commit{ID: "out-deadline"}, false)
	if rec.State() != StateKilled || !strings.HasPrefix(rec.Reason(), "job_timeout:") {
		t.Fatalf("deadline settlement record = state=%q reason=%q, want killed timeout", rec.State(), rec.Reason())
	}
	if pub.calls != 1 {
		t.Fatalf("publication calls = %d, want 1", pub.calls)
	}
	if len(plog.stages) == 0 || plog.stages[len(plog.stages)-1] != "terminal failure" {
		t.Fatalf("persist stages = %v, want terminal failure", plog.stages)
	}
	if rec.State() == StateSuccess {
		t.Fatal("deadline during egress was recorded as terminal success")
	}
}

// TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision pins
// that a deadline observed before publication turns the output into the
// killed all-or-nothing empty revision.
func TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision(t *testing.T) {
	rec := &memRecord{id: "job-deadline-pre", pipeline: "p", state: "running"}
	plog := &persistLog{}
	store := &fakeStore{}
	pub := &fakePublisher{}
	settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{})
	settle.Context = context.Background()
	settle.Deadline = func() (bool, string) {
		return true, "job_timeout: execution deadline exceeded after 5ms"
	}
	settle.SuccessOutput(client.Commit{ID: "out-pre"}, false)
	if rec.State() != StateKilled || !strings.HasPrefix(rec.Reason(), "job_timeout:") {
		t.Fatalf("pre-publication deadline record = state=%q reason=%q", rec.State(), rec.Reason())
	}
	if pub.calls != 1 || !pub.pub.Empty || pub.pub.Notify {
		t.Fatalf("pre-publication deadline publication = %+v calls=%d", pub.pub, pub.calls)
	}
	if len(store.added) != 0 {
		t.Fatalf("pre-publication deadline uploaded output: %v", store.added)
	}
}
