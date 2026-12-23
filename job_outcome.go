package main

// Job outcome derivation, wire projection, and clone helpers. The pure
// terminal outcome compilation and publication decision rules live in
// internal/jobs; this file adapts the persisted jobRec to that boundary and
// projects records onto the client.Job wire shape.

import (
	"sandman/client"
	"sandman/internal/jobs"
)

// outcomeInput adapts a persisted job record to the pure outcome view.
func outcomeInput(rec *jobRec) jobs.OutcomeInput {
	if rec == nil {
		return jobs.OutcomeInput{}
	}
	return jobs.OutcomeInput{
		State:        rec.State,
		OutputCommit: rec.OutputCommit,
		Processed:    rec.Processed,
		Recovered:    rec.Recovered,
		Failed:       rec.Failed,
		Skipped:      rec.Skipped,
		DatumStates:  rec.DatumStates,
		TimedOut:     rec.TimedOut,
		Quality:      rec.Quality,
		Outcome:      rec.Outcome,
	}
}

func cloneJobOutcome(in *client.JobOutcome) *client.JobOutcome {
	return jobs.CloneOutcome(in)
}

// executionOutcome maps the durable terminal state and datum counters to
// the explicit execution dimension.
func executionOutcome(rec *jobRec) string {
	return jobs.ExecutionOutcome(outcomeInput(rec))
}

// dataQualityOutcome maps quality evidence to the explicit data-quality
// dimension. A timeout/cancellation that interrupts an unsuccessful quality
// evaluation is unavailable evidence, never a data-quality rejection.
func dataQualityOutcome(rec *jobRec) string {
	return jobs.DataQualityOutcome(outcomeInput(rec))
}

func publicationOutcomeDefault(rec *jobRec) string {
	return jobs.PublicationOutcomeDefault(outcomeInput(rec))
}

// finalizeJobOutcome refreshes the independent dimensions on a terminal job
// record before persistence. Explicit publication evidence recorded by the
// orchestrator is preserved; execution and data-quality dimensions always
// reflect the authoritative terminal state/evidence.
func finalizeJobOutcome(rec *jobRec) {
	if rec == nil || !terminalJobState(rec.State) {
		return
	}
	rec.Outcome = jobs.FinalizeOutcome(outcomeInput(rec), rec.Outcome)
}

// setJobPublicationOutcome records the orchestrator's explicit publication
// disposition before the terminal state is persisted, so the durable outcome
// and the crash-recovery pass agree on the managed commit disposition.
func setJobPublicationOutcome(rec *jobRec, publication, policy, reason string) {
	if rec == nil {
		return
	}
	rec.Outcome = jobs.SetPublicationOutcome(outcomeInput(rec), rec.Outcome, publication, policy, reason)
}

func (rec *jobRec) job() client.Job {
	// Legacy records without a durable outcome derive the same independent
	// dimensions on read without mutating the persisted record.
	cp := *rec
	if cp.Outcome == nil && terminalJobState(cp.State) {
		finalizeJobOutcome(&cp)
	}
	planHash := rec.ExecutionPlanHash
	if planHash == "" && rec.ExecutionPlan != nil {
		planHash = rec.ExecutionPlan.IdentityHash()
	}
	return client.Job{
		ID:                rec.ID,
		Pipeline:          rec.Pipeline,
		State:             rec.State,
		Reason:            rec.Reason,
		InputCommits:      rec.InputCommits,
		OutputCommit:      rec.OutputCommit,
		Started:           rec.Started,
		ExecutionStarted:  rec.ExecutionStarted,
		Finished:          rec.Finished,
		Phases:            jobPhasesFromRec(rec),
		Image:             rec.Image,
		ImageDigest:       rec.ImageDigest,
		Version:           rec.Version,
		StatsCommit:       rec.StatsCommit,
		Processed:         rec.Processed,
		Recovered:         rec.Recovered,
		Failed:            rec.Failed,
		Skipped:           rec.Skipped,
		ExecutionPlanHash: planHash,
		TimedOut:          rec.TimedOut,
		Timeout:           cloneJobTimeout(rec.Timeout),
		Usage:             cloneJobUsage(rec.Usage),
		Quota:             cloneJobQuotaDecision(rec.Quota),
		DiskPressure:      cloneDiskPressureDecision(rec.DiskPressure),
		Quality:           cloneJobQuality(rec.Quality),
		QualityContract:   promotionQualityContract(rec.QualityContract),
		Outcome:           cloneJobOutcome(cp.Outcome),
		AssessmentID:      rec.AssessmentID,
		AssessmentHash:    rec.AssessmentHash,
		DispositionID:     rec.DispositionID,
		DispositionHash:   rec.DispositionHash,
	}
}

// jobPhasesFromRec adapts durable phase timestamps to the pure jobs phase
// projection. It never reads the wall clock.
func jobPhasesFromRec(rec *jobRec) *client.JobPhases {
	if rec == nil {
		return nil
	}
	in := jobs.PhaseInput{
		Started:             rec.Started,
		ExecutionStarted:    rec.ExecutionStarted,
		Finished:            rec.Finished,
		PlacementStarted:    rec.PlacementStarted,
		PlacementFinished:   rec.PlacementFinished,
		PreparationStarted:  rec.PreparationStarted,
		PreparationFinished: rec.PreparationFinished,
		EvaluationStarted:   rec.EvaluationStarted,
		EvaluationFinished:  rec.EvaluationFinished,
		PublicationStarted:  rec.PublicationStarted,
		Terminal:            isTerminalJobState(rec.State),
	}
	if rec.Timeout != nil {
		in.TimeoutPhase = rec.Timeout.Phase
	}
	return jobs.Phases(in)
}

func cloneJobTimeout(in *client.JobTimeout) *client.JobTimeout {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneDiskPressureDecision(in *client.DiskPressureDecision) *client.DiskPressureDecision {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneJobQuotaDecision(in *client.JobQuotaDecision) *client.JobQuotaDecision {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Diagnostics = append([]client.QuotaDiagnostic(nil), in.Diagnostics...)
	return &cp
}
