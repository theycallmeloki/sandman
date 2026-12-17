package jobs

import (
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

func TestSettlementHistoricalPolicyIsolatesSideEffects(t *testing.T) {
	t.Run("success disables stats egress and downstream", func(t *testing.T) {
		rec := &memRecord{id: "hist-ok", pipeline: "p", state: "running", manual: false, inputCommits: []string{"in1"}}
		plog := &persistLog{}
		store := &fakeStore{}
		pub := &fakePublisher{}
		statsCalls, egressCalls, notified := 0, 0, 0
		var dedupStages []string
		hooks := SettlementHooks{
			Provenance: func(inputs []string) []string { return append([]string{"prov"}, inputs...) },
			WriteStats: func() string {
				statsCalls++
				return "stats-should-not-exist"
			},
			Egress: func(client.Commit) error {
				egressCalls++
				return nil
			},
			SaveDedup: func(stage string) { dedupStages = append(dedupStages, stage) },
			InspectCommit: func(id string) (client.Commit, error) {
				return client.Commit{ID: id}, nil
			},
			NotifyCommit: func(cm client.Commit) { notified++ },
		}
		policy := client.HistoricalSideEffectPolicy("replay-hist")
		settle, _ := newTestSettlement(rec, plog, store, pub, hooks)
		settle.OutputBranch = policy.OutputBranch
		settle.Policy = &policy
		settle.EnableStats = true
		settle.HasEgress = true
		settle.SuccessOutput(client.Commit{ID: "out-h", Repo: "out-repo", Branch: "replay-hist"}, false)

		if pub.calls != 1 {
			t.Fatalf("publish calls = %d, want 1", pub.calls)
		}
		if pub.pub.Notify {
			t.Fatalf("historical publication must not notify downstream: %+v", pub.pub)
		}
		if statsCalls != 0 {
			t.Fatalf("historical execution wrote stats: calls=%d", statsCalls)
		}
		if egressCalls != 0 {
			t.Fatalf("historical execution ran egress: calls=%d", egressCalls)
		}
		if rec.StatsCommit() != "" {
			t.Fatalf("historical execution recorded stats commit %q", rec.StatsCommit())
		}
		if rec.State() != StateSuccess {
			t.Fatalf("settled state = %q, want success", rec.State())
		}
		if !reflect.DeepEqual(dedupStages, []string{"success"}) {
			t.Fatalf("dedup hook stages = %v, want isolated hook still invoked", dedupStages)
		}
		settle.NotifyStats()
		if notified != 0 {
			t.Fatalf("historical stats notification = %d, want 0", notified)
		}
	})

	t.Run("failure disables stats/egress and downstream notification", func(t *testing.T) {
		rec := &memRecord{id: "hist-fail", pipeline: "p", state: "running", manual: false}
		plog := &persistLog{}
		store := &fakeStore{}
		pub := &fakePublisher{}
		statsCalls, egressCalls, notified := 0, 0, 0
		hooks := SettlementHooks{
			WriteStats: func() string {
				statsCalls++
				return "stats-f"
			},
			Egress: func(client.Commit) error {
				egressCalls++
				return nil
			},
			InspectCommit: func(id string) (client.Commit, error) { return client.Commit{ID: id}, nil },
			NotifyCommit:  func(client.Commit) { notified++ },
		}
		policy := client.HistoricalSideEffectPolicy("backfill")
		settle, _ := newTestSettlement(rec, plog, store, pub, hooks)
		settle.OutputBranch = policy.OutputBranch
		settle.Policy = &policy
		settle.EnableStats = true
		settle.HasEgress = true
		settle.ExecutionFailure(client.Commit{ID: "out-hf"}, false, "datum failed", nil)
		if rec.State() != StateFailure {
			t.Fatalf("state = %q, want failure", rec.State())
		}
		if pub.calls != 1 || pub.pub.Notify {
			t.Fatalf("historical failure publication = %+v (calls=%d), want suppressed notify", pub.pub, pub.calls)
		}
		if statsCalls != 0 || egressCalls != 0 || notified != 0 {
			t.Fatalf("historical failure side effects: stats=%d egress=%d notified=%d", statsCalls, egressCalls, notified)
		}
		if rec.StatsCommit() != "" {
			t.Fatalf("historical failure stats commit = %q", rec.StatsCommit())
		}
	})
}

func TestSettlementInvalidPolicyFailsClosedForZeroDatumAndStatsNotify(t *testing.T) {
	t.Run("zero datum success rejects invalid policy", func(t *testing.T) {
		rec := &memRecord{id: "hist-zero", pipeline: "p", state: "running"}
		plog := &persistLog{}
		store := &fakeStore{}
		pub := &fakePublisher{}
		policy := client.HistoricalSideEffectPolicy("replay-zero")
		policy.EgressEnabled = true
		settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{})
		settle.Policy = &policy
		if err := settle.ZeroDatumSuccess(); err == nil {
			t.Fatal("invalid policy zero-datum success did not error")
		}
		if rec.State() != StateFailure || !strings.Contains(rec.Reason(), "side-effect policy mismatch") {
			t.Fatalf("state/reason = %q/%q, want policy failure", rec.State(), rec.Reason())
		}
		if !reflect.DeepEqual(plog.stages, []string{"side-effect policy mismatch"}) {
			t.Fatalf("persist stages = %v", plog.stages)
		}
	})

	t.Run("invalid policy never notifies stats", func(t *testing.T) {
		rec := &memRecord{id: "hist-stats", pipeline: "p", state: StateSuccess, statsCommit: "stats-1"}
		plog := &persistLog{}
		store := &fakeStore{}
		pub := &fakePublisher{}
		notified := 0
		policy := client.HistoricalSideEffectPolicy("replay-stats")
		policy.StatsEnabled = true // invalid historical override
		policy.DownstreamEnabled = true
		settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{
			InspectCommit: func(id string) (client.Commit, error) {
				return client.Commit{ID: id}, nil
			},
			NotifyCommit: func(client.Commit) { notified++ },
		})
		settle.Policy = &policy
		settle.NotifyStats()
		if notified != 0 {
			t.Fatalf("invalid policy notified stats %d time(s)", notified)
		}
	})
}

func TestSettlementPolicyMismatchFailsStructured(t *testing.T) {
	t.Run("invalid historical policy", func(t *testing.T) {
		rec := &memRecord{id: "hist-bad", pipeline: "p", state: "running"}
		plog := &persistLog{}
		store := &fakeStore{}
		pub := &fakePublisher{}
		policy := client.HistoricalSideEffectPolicy("replay-x")
		policy.EgressEnabled = true // invalid persisted policy
		settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{})
		settle.OutputBranch = policy.OutputBranch
		settle.Policy = &policy
		settle.SuccessOutput(client.Commit{ID: "out-bad"}, false)
		if pub.calls != 0 {
			t.Fatalf("policy-mismatched settlement published %d revision(s)", pub.calls)
		}
		if rec.State() != StateFailure {
			t.Fatalf("state = %q, want failure", rec.State())
		}
		if !strings.Contains(rec.Reason(), "side-effect policy mismatch") || !strings.Contains(rec.Reason(), "egressEnabled") {
			t.Fatalf("reason = %q, want structured mismatch with field", rec.Reason())
		}
		if len(plog.stages) == 0 || plog.stages[len(plog.stages)-1] != "side-effect policy mismatch" {
			t.Fatalf("persist stages = %v", plog.stages)
		}
	})

	t.Run("output branch mismatch", func(t *testing.T) {
		rec := &memRecord{id: "hist-branch", pipeline: "p", state: "running"}
		plog := &persistLog{}
		store := &fakeStore{}
		pub := &fakePublisher{}
		policy := client.HistoricalSideEffectPolicy("replay-isolated")
		settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{})
		// newTestSettlement uses output branch "master"; policy requires
		// replay-isolated.
		settle.Policy = &policy
		settle.SuccessOutput(client.Commit{ID: "out-branch"}, false)
		if pub.calls != 0 {
			t.Fatalf("branch-mismatched settlement published %d revision(s)", pub.calls)
		}
		if rec.State() != StateFailure || !strings.Contains(rec.Reason(), "outputBranch") {
			t.Fatalf("state/reason = %q/%q, want outputBranch mismatch", rec.State(), rec.Reason())
		}
	})
}
