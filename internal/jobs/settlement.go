package jobs

import (
	"context"
	"errors"

	"sandman/client"
)

// SettlementHooks are the daemon services terminal settlement invokes after
// the core state transition: provenance resolution for output commits,
// per-job statistics and egress completion, best-effort dedup persistence,
// and downstream/statistics notification. Nil hooks are skipped.
type SettlementHooks struct {
	Provenance func(inputs []string) []string
	WriteStats func() string
	Egress     func(commit client.Commit) error
	// EgressContext, when set, takes precedence over Egress so the shared
	// job cancellation/deadline context reaches the egress phase.
	EgressContext func(ctx context.Context, commit client.Commit) error
	SaveDedup     func(stage string)
	InspectCommit func(commitID string) (client.Commit, error)
	NotifyCommit  func(commit client.Commit)
	Logf          func(format string, args ...any)
}

// Settlement binds one job's terminal record and output to the settlement
// policy: terminal state is durably recorded before output publication, a
// killed job stays killed and its output is not a downstream wave, a failed
// upload closes the output empty, statistics and egress run after the
// output revision is durable but before downstream notification, and a
// duplicate settlement is a no-op.
type Settlement struct {
	Rec          Record
	Recorder     *Recorder
	Outputs      *Completer
	OutputRepo   string
	OutputBranch string
	OutputDir    string
	EnableStats  bool
	HasEgress    bool
	Hooks        SettlementHooks
	// Policy is the effective side-effect policy of the job. Nil preserves
	// the historical live default for callers that do not set a policy.
	Policy *client.SideEffectPolicy
	// Context is the job's shared cancellation/deadline context. Nil is
	// treated as context.Background by context-aware hooks.
	Context context.Context
	// Deadline, when set, reports whole-job deadline expiration and its
	// deterministic terminal reason. It takes precedence over a late
	// quality/egress/settlement outcome.
	Deadline func() (bool, string)
	// BeforePublish seals durable producer evidence after output assembly
	// and before the revision becomes visible.
	BeforePublish func(commitID string, empty bool, publishErr error) error
}

func (s *Settlement) context() context.Context {
	if s.Context == nil {
		return context.Background()
	}
	return s.Context
}

// killRequested reports whether the shared job deadline or cancellation
// requires a deterministic killed settlement before a normal outcome.
func (s *Settlement) killRequested() (bool, string) {
	if s.Deadline != nil {
		if expired, why := s.Deadline(); expired {
			if why == "" {
				why = "job deadline exceeded"
			}
			return true, why
		}
	}
	if err := s.context().Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return true, "job deadline exceeded"
		}
		return true, ReasonCancelled
	}
	return false, ""
}

func (s *Settlement) settleKilled(why, stage string) bool {
	if why == "" {
		why = ReasonCancelled
	}
	if err := s.Recorder.Settle(StateKilled, why, stage); err != nil && !errors.Is(err, ErrAlreadyTerminal) {
		s.logf("job %s: %s persistence: %v", s.Rec.JobID(), stage, err)
	}
	return true
}

// policyErr validates the settlement policy against this settlement's
// output branch. A mismatch is the structured policy error.
func (s *Settlement) policyErr() error {
	if s.Policy == nil {
		return nil
	}
	if err := s.Policy.Validate(); err != nil {
		return err
	}
	if s.Policy.OutputBranchIsolated && s.OutputBranch != s.Policy.OutputBranch {
		return &client.SideEffectPolicyMismatchError{
			Field: "outputBranch", Got: s.OutputBranch, Want: s.Policy.OutputBranch,
		}
	}
	return nil
}

// PolicyError reports the structured policy validation/mismatch error for
// this settlement, or nil when the policy is valid for its output branch.
func (s *Settlement) PolicyError() error {
	return s.policyErr()
}

// rejectPolicyMismatch fails the job with the structured policy error and
// reports true when the policy is invalid or mismatched.
func (s *Settlement) rejectPolicyMismatch() bool {
	err := s.policyErr()
	if err == nil {
		return false
	}
	_ = s.Recorder.Fail(err.Error(), "side-effect policy mismatch")
	return true
}

func (s *Settlement) statsEnabled() bool {
	if !s.EnableStats {
		return false
	}
	if s.Policy == nil {
		return true
	}
	return s.Policy.AllowsStats()
}

func (s *Settlement) egressEnabled() bool {
	if !s.HasEgress {
		return false
	}
	if s.Policy == nil {
		return true
	}
	return s.Policy.AllowsEgress()
}

func (s *Settlement) downstreamEnabled() bool {
	if s.Policy == nil {
		return true
	}
	return s.Policy.AllowsDownstream()
}

// NewSettlement constructs a settlement over a job record, its recorder,
// and the output completer.
func NewSettlement(rec Record, recorder *Recorder, outputs *Completer, repo, branch, outDir string, hooks SettlementHooks) *Settlement {
	return &Settlement{
		Rec:          rec,
		Recorder:     recorder,
		Outputs:      outputs,
		OutputRepo:   repo,
		OutputBranch: branch,
		OutputDir:    outDir,
		Hooks:        hooks,
	}
}

func (s *Settlement) logf(format string, args ...any) {
	if s.Hooks.Logf != nil {
		s.Hooks.Logf(format, args...)
	}
}

func (s *Settlement) provenance() []string {
	if s.Hooks.Provenance == nil {
		return nil
	}
	return s.Hooks.Provenance(s.Rec.InputCommits())
}

func (s *Settlement) saveDedupBestEffort(stage string) {
	if s.Hooks.SaveDedup != nil {
		s.Hooks.SaveDedup(stage)
	}
}

func (s *Settlement) output(open client.Commit, empty, killed bool, after func(client.Commit, error)) Output {
	return Output{
		Repo:          s.OutputRepo,
		Branch:        s.OutputBranch,
		Provenance:    s.provenance(),
		Open:          open,
		Dir:           s.OutputDir,
		Empty:         empty,
		Killed:        killed,
		Manual:        s.Rec.Manual() || !s.downstreamEnabled(),
		BeforePublish: s.BeforePublish,
		After:         after,
	}
}

func (s *Settlement) publish(open client.Commit, empty, killed bool, after func(client.Commit, error)) {
	s.Outputs.PublishAndRecord(s.Recorder, s.output(open, empty, killed, after))
}

// PropagatedFailure settles a job whose upstream stage failed: its terminal
// failure is recorded first, then an empty output revision is started,
// linked on the record, and published (suppressed when cancelled or
// manual). The empty revision keeps the DAG continuous so the failure
// reaches every downstream stage.
func (s *Settlement) PropagatedFailure(reason string, killed bool) {
	if s.rejectPolicyMismatch() {
		return
	}
	// A caller that persists immutable assessments defers fixing the
	// assessment until the empty output commit is linked on the terminal
	// failure record.
	if deferrer, ok := s.Rec.(interface{ DeferAssessment() }); ok {
		deferrer.DeferAssessment()
	}
	if err := s.Recorder.Fail(reason, "propagated terminal failure"); err != nil {
		// terminal state must be durable before the output commit finishes;
		// do not publish without it.
		return
	}
	oc, err := s.Outputs.Store.StartCommit(s.OutputRepo, s.OutputBranch, "")
	if err != nil {
		return
	}
	if err := s.Recorder.SetOutputCommit(oc.ID, "propagated output commit"); err != nil {
		return
	}
	s.publish(oc, true, killed, nil)
}

// ZeroDatumSuccess settles a job whose frozen inputs contribute no datums:
// success with no output commit, so an empty wave never propagates through
// the DAG.
func (s *Settlement) ZeroDatumSuccess() error {
	if err := s.policyErr(); err != nil {
		s.rejectPolicyMismatch()
		return err
	}
	return s.Recorder.Succeed("terminal success")
}

// FailAndPublishEmpty records a terminal failure and, once durable,
// publishes the already-open output commit empty (the DAG stays
// continuous). saveDedupStage, when non-empty, persists the rebuildable
// dedup table after publication. A persistence failure or duplicate
// settlement suppresses publication.
func (s *Settlement) FailAndPublishEmpty(open client.Commit, reason, stage, saveDedupStage string) {
	if s.rejectPolicyMismatch() {
		return
	}
	if err := s.Recorder.Fail(reason, stage); err == nil {
		s.publish(open, true, false, nil)
	}
	if saveDedupStage != "" {
		s.saveDedupBestEffort(saveDedupStage)
	}
}

// MergeFailure settles a failure to merge the job's output directory: the
// terminal failure is recorded (publishing the empty revision when durable)
// and the dedup table is saved best-effort.
func (s *Settlement) MergeFailure(open client.Commit, reason string) {
	s.FailAndPublishEmpty(open, reason, "terminal failure", "merge failure")
}

// ExecutionFailure settles a job after its datums ran: cancellation turns
// the outcome killed (and leaves the output all-or-nothing empty), any
// datum failure records failure. A failed job preserves its successful
// datums' partial output when not killed. After publication, statistics and
// dedup completion run as on the failure path.
func (s *Settlement) ExecutionFailure(open client.Commit, killed bool, reason string, mergePartial func() bool) {
	if s.rejectPolicyMismatch() {
		return
	}
	state, why := StateFailure, reason
	if killed {
		state, why = StateKilled, ReasonCancelled
		if kr, ok := s.Rec.(interface{ KilledReason() string }); ok && kr.KilledReason() != "" {
			why = kr.KilledReason()
		} else if expired, deadWhy := s.deadlineReason(); expired {
			why = deadWhy
		}
	}
	// the terminal state is durable before the output commit finishes, so
	// the downstream trigger observes the failure
	if err := s.Recorder.Settle(state, why, "terminal failure"); err != nil {
		// persistence failure or duplicate settlement: do not publish a
		// revision whose producing job state is not durable.
		return
	}
	partial := false
	if !killed && mergePartial != nil {
		partial = mergePartial()
	}
	s.publish(open, !partial, killed, nil)
	if s.statsEnabled() {
		// the failed job's datum records are still published on the stats
		// branch (output + statistics commits)
		if s.Hooks.WriteStats != nil {
			if statsID := s.Hooks.WriteStats(); statsID != "" {
				s.Rec.SetStatsCommit(statsID)
			}
		}
	}
	s.saveDedupBestEffort("failed job")
	if s.Rec.StatsCommit() != "" && s.downstreamEnabled() {
		// the failed path notifies the statistics revision regardless of
		// manual/success state
		s.notifyStatsCommit()
	}
}

func (s *Settlement) deadlineReason() (bool, string) {
	if s.Deadline != nil {
		if expired, why := s.Deadline(); expired {
			if why == "" {
				why = "job deadline exceeded"
			}
			return true, why
		}
	}
	if errors.Is(s.context().Err(), context.DeadlineExceeded) {
		return true, "job deadline exceeded"
	}
	return false, ""
}

// SuccessOutput publishes a successful job's output through the terminal
// publication path. The after-publish work (statistics, egress, terminal
// success recording, dedup) runs after the revision is durable and before
// downstream notification. A duplicate settlement does not publish again.
func (s *Settlement) SuccessOutput(open client.Commit, killed bool) {
	if IsTerminal(s.Rec.State()) {
		return
	}
	if s.rejectPolicyMismatch() {
		return
	}
	// A deadline or cancellation observed before publication turns the
	// revision into the killed all-or-nothing empty revision instead of
	// publishing staged output.
	if expired, why := s.killRequested(); expired {
		_ = why
		s.ExecutionFailure(open, true, "", nil)
		return
	}
	// Stamp the terminal finished time before the revision becomes visible;
	// the terminal success record preserves this timestamp.
	if s.Rec.Finished() == "" && s.Recorder != nil {
		s.Rec.SetFinished(s.Recorder.now())
	}
	s.publish(open, false, killed, s.CompleteSuccess)
}

// CompleteSuccess is the success path's post-publication work. It may turn
// the job into a failure (upload/egress failure), and it records the
// terminal success only after statistics and egress complete, so a
// downstream trigger always observes the final job state.
func (s *Settlement) CompleteSuccess(fin client.Commit, pubErr error) {
	if s.rejectPolicyMismatch() {
		return
	}
	if pubErr != nil {
		// finishOutput closed the commit empty; the job fails and the
		// empty revision is still the terminal output that notifies
		// downstream.
		_ = s.Recorder.Fail("upload output: "+pubErr.Error(), "terminal failure")
		return
	}
	// Deadline/cancellation precedence applies throughout settlement: a
	// timeout during statistics, egress, or before the success record wins
	// deterministically over a late success or egress failure.
	if expired, why := s.killRequested(); expired {
		s.settleKilled(why, "terminal failure")
		s.saveDedupBestEffort("cancelled settlement")
		return
	}
	if s.statsEnabled() && s.Hooks.WriteStats != nil {
		if statsID := s.Hooks.WriteStats(); statsID != "" {
			s.Rec.SetStatsCommit(statsID)
		}
	}
	if expired, why := s.killRequested(); expired {
		s.settleKilled(why, "terminal failure")
		s.saveDedupBestEffort("cancelled settlement")
		return
	}
	if s.egressEnabled() && (s.Hooks.EgressContext != nil || s.Hooks.Egress != nil) {
		var err error
		if s.Hooks.EgressContext != nil {
			err = s.Hooks.EgressContext(s.context(), fin)
		} else {
			err = s.Hooks.Egress(fin)
		}
		if err != nil {
			if expired, why := s.killRequested(); expired {
				s.settleKilled(why, "terminal failure")
				s.saveDedupBestEffort("cancelled settlement")
				return
			}
			if perr := s.Recorder.Fail("egress: "+err.Error(), "egress failure"); perr != nil && !errors.Is(perr, ErrAlreadyTerminal) {
				// persistJob logged and recorded the pipeline failure;
				// downstream notification observes the pipeline state.
				s.logf("job %s: egress terminal persistence: %v", s.Rec.JobID(), perr)
			}
			s.saveDedupBestEffort("egress failure")
			return
		}
	}
	if expired, why := s.killRequested(); expired {
		s.settleKilled(why, "terminal failure")
		s.saveDedupBestEffort("cancelled settlement")
		return
	}
	if perr := s.Recorder.Succeed("terminal success"); perr != nil && !errors.Is(perr, ErrAlreadyTerminal) {
		// persistJob logged and recorded the pipeline failure; the
		// downstream trigger sees the pipeline is no longer running.
		s.logf("job %s: terminal success persistence: %v", s.Rec.JobID(), perr)
	}
	s.saveDedupBestEffort("success")
}

// NotifyStats notifies the downstream trigger of the second (statistics)
// wave after a successful non-manual job. It reads the terminal record so a
// job that settled failed has no statistics wave.
func (s *Settlement) NotifyStats() {
	if s.Rec.State() != StateSuccess || s.Rec.Manual() || s.Rec.StatsCommit() == "" {
		return
	}
	if !s.statsEnabled() || !s.downstreamEnabled() {
		return
	}
	s.notifyStatsCommit()
}

func (s *Settlement) notifyStatsCommit() {
	if s.Hooks.InspectCommit == nil || s.Hooks.NotifyCommit == nil {
		return
	}
	if sc, err := s.Hooks.InspectCommit(s.Rec.StatsCommit()); err == nil {
		s.Hooks.NotifyCommit(sc)
	}
}
