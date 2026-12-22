package jobs

import "sandman/client"

// OutcomeInput is the job-record view terminal outcome compilation needs.
// The daemon adapts its persisted job record to this view; this package owns
// the pure dimension derivation and publication decision rules.
type OutcomeInput struct {
	State        string
	OutputCommit string
	Processed    int
	Recovered    int
	Failed       int
	Skipped      int
	DatumStates  map[string]string
	TimedOut     bool
	Quality      *client.JobQuality
	Outcome      *client.JobOutcome
}

// CloneOutcome returns a defensive copy of a job outcome, including nested
// quarantine evidence.
func CloneOutcome(in *client.JobOutcome) *client.JobOutcome {
	if in == nil {
		return nil
	}
	cp := *in
	if in.Quarantine != nil {
		q := *in.Quarantine
		cp.Quarantine = &q
	}
	return &cp
}

// ExecutionOutcome maps the durable terminal state and datum counters to the
// explicit execution dimension.
func ExecutionOutcome(in OutcomeInput) string {
	switch in.State {
	case StateSuccess:
		return client.ExecutionOutcomeSuccess
	case StateKilled, StateSkipped:
		return client.ExecutionOutcomeCancelled
	case StateFailure:
		succ := in.Processed + in.Recovered + in.Skipped
		if succ == 0 && len(in.DatumStates) > 0 {
			for _, st := range in.DatumStates {
				switch st {
				case StateSuccess, "recovered", StateSkipped:
					succ++
				}
			}
		}
		if in.Failed > 0 && succ > 0 {
			return client.ExecutionOutcomePartialFailure
		}
		return client.ExecutionOutcomeFailure
	}
	return client.ExecutionOutcomeFailure
}

// DataQualityOutcome maps quality evidence to the explicit data-quality
// dimension. A timeout/cancellation that interrupts an unsuccessful quality
// evaluation is unavailable evidence, never a data-quality rejection.
func DataQualityOutcome(in OutcomeInput) string {
	if in.Quality == nil {
		return client.DataQualityOutcomeSkipped
	}
	switch in.Quality.State {
	case client.QualityStatePassed:
		return client.DataQualityOutcomePassed
	case client.QualityStateUnavailable:
		return client.DataQualityOutcomeUnavailable
	case client.QualityStateFailed, client.QualityStateQuarantined, client.QualityStateQuarantineFailed:
		if in.State == StateKilled || in.TimedOut || (in.Outcome != nil && in.Outcome.DataQuality == client.DataQualityOutcomeUnavailable) {
			return client.DataQualityOutcomeUnavailable
		}
		return client.DataQualityOutcomeRejected
	default:
		if in.Quality.Passed {
			return client.DataQualityOutcomePassed
		}
		return client.DataQualityOutcomeRejected
	}
}

// PublicationOutcomeDefault derives the publication dimension from the job's
// quality and output-commit evidence when no explicit publication decision
// was recorded.
func PublicationOutcomeDefault(in OutcomeInput) string {
	if in.Quality != nil && in.Quality.Quarantined && !in.Quality.Passed {
		return client.PublicationOutcomeQuarantined
	}
	if in.Outcome != nil {
		switch in.Outcome.OutputCommitLifecycle {
		case client.CommitLifecycleRetained:
			return client.PublicationOutcomeRetained
		case client.CommitLifecycleAbandoned, client.CommitLifecycleDiscarded:
			return client.PublicationOutcomeSuppressed
		}
	}
	if in.OutputCommit == "" {
		return client.PublicationOutcomeSuppressed
	}
	switch in.State {
	case StateSuccess, StateFailure, StateKilled:
		return client.PublicationOutcomePublished
	}
	return client.PublicationOutcomeSuppressed
}

// FinalizeOutcome refreshes the independent dimensions on a terminal job
// outcome before persistence. Explicit publication evidence recorded by the
// orchestrator is preserved; execution and data-quality dimensions always
// reflect the authoritative terminal state/evidence. A non-terminal input is
// returned unchanged. The existing outcome is reused when present.
func FinalizeOutcome(in OutcomeInput, existing *client.JobOutcome) *client.JobOutcome {
	if !IsTerminal(in.State) {
		return existing
	}
	o := existing
	if o == nil {
		o = &client.JobOutcome{}
	}
	o.SchemaVersion = client.JobOutcomeSchemaVersion
	o.Execution = ExecutionOutcome(in)
	o.DataQuality = DataQualityOutcome(in)
	if o.Publication == "" {
		o.Publication = PublicationOutcomeDefault(in)
	}
	// A legacy/default suppressed outcome that later gains a published
	// output commit (the propagated-failure path records terminal failure
	// before opening/linking the empty output revision) is re-derived.
	if o.Publication == client.PublicationOutcomeSuppressed && o.PublicationReason == "" &&
		in.OutputCommit != "" && (in.Quality == nil || in.Quality.Passed) {
		o.Publication = PublicationOutcomeDefault(in)
	}
	if o.OutputCommitLifecycle == "" {
		if lc := publicationLifecycle(o.Publication, in.OutputCommit); lc != "" {
			o.OutputCommitLifecycle = lc
		}
	}
	return o
}

// SetPublicationOutcome records the orchestrator's explicit publication
// disposition before the terminal state is persisted, so the durable outcome
// and the crash-recovery pass agree on the managed commit disposition.
func SetPublicationOutcome(in OutcomeInput, existing *client.JobOutcome, publication, policy, reason string) *client.JobOutcome {
	o := existing
	if o == nil {
		o = &client.JobOutcome{}
	}
	o.Publication = publication
	o.PublicationReason = reason
	if policy != "" {
		o.PartialOutputPolicy = policy
	}
	if lc := publicationLifecycle(publication, in.OutputCommit); lc != "" {
		o.OutputCommitLifecycle = lc
	}
	return o
}

// publicationLifecycle maps a publication disposition to the managed output
// commit's terminal lifecycle, leaving the lifecycle unchanged when no commit
// was opened.
func publicationLifecycle(publication, outputCommit string) string {
	switch publication {
	case client.PublicationOutcomeRetained:
		return client.CommitLifecycleRetained
	case client.PublicationOutcomeQuarantined, client.PublicationOutcomeSuppressed:
		if outputCommit != "" {
			return client.CommitLifecycleAbandoned
		}
	case client.PublicationOutcomePublished:
		if outputCommit != "" {
			return client.CommitLifecycleFinished
		}
	}
	return ""
}
