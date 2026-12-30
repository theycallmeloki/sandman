package record

import (
	"sandman/client"
	"sandman/internal/jobs"
	"sandman/internal/quality"
)

// outcomeInput adapts a persisted job record to the pure outcome view.
func outcomeInput(rec *Job) jobs.OutcomeInput {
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

// ExecutionOutcome maps the durable terminal state and datum counters to
// the explicit execution dimension.
func ExecutionOutcome(rec *Job) string {
	return jobs.ExecutionOutcome(outcomeInput(rec))
}

// DataQualityOutcome maps quality evidence to the explicit data-quality
// dimension. A timeout/cancellation that interrupts an unsuccessful quality
// evaluation is unavailable evidence, never a data-quality rejection.
func DataQualityOutcome(rec *Job) string {
	return jobs.DataQualityOutcome(outcomeInput(rec))
}

func PublicationOutcomeDefault(rec *Job) string {
	return jobs.PublicationOutcomeDefault(outcomeInput(rec))
}

// FinalizeOutcome refreshes the independent dimensions on a terminal job
// record before persistence. Explicit publication evidence recorded by the
// orchestrator is preserved; execution and data-quality dimensions always
// reflect the authoritative terminal state/evidence.
func FinalizeOutcome(rec *Job) {
	if rec == nil || !jobs.IsTerminal(rec.State) {
		return
	}
	rec.Outcome = jobs.FinalizeOutcome(outcomeInput(rec), rec.Outcome)
}

// SetPublicationOutcome records the orchestrator's explicit publication
// disposition before the terminal state is persisted, so the durable outcome
// and the crash-recovery pass agree on the managed commit disposition.
func SetPublicationOutcome(rec *Job, publication, policy, reason string) {
	if rec == nil {
		return
	}
	rec.Outcome = jobs.SetPublicationOutcome(outcomeInput(rec), rec.Outcome, publication, policy, reason)
}

// Listing returns the lightweight client projection of a job.
func (rec *Job) Listing() client.Job {
	// Legacy records without a durable outcome derive the same independent
	// dimensions on read without mutating the persisted record.
	cp := *rec
	if cp.Outcome == nil && jobs.IsTerminal(cp.State) {
		FinalizeOutcome(&cp)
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
		Phases:            Phases(rec),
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
		Usage:             CloneUsage(rec.Usage),
		Quota:             cloneJobQuotaDecision(rec.Quota),
		DiskPressure:      cloneDiskPressureDecision(rec.DiskPressure),
		Quality:           CloneQuality(rec.Quality),
		QualityContract:   quality.ToPromotionContract(rec.QualityContract),
		Outcome:           jobs.CloneOutcome(cp.Outcome),
		AssessmentID:      rec.AssessmentID,
		AssessmentHash:    rec.AssessmentHash,
		DispositionID:     rec.DispositionID,
		DispositionHash:   rec.DispositionHash,
	}
}

// Phases adapts durable phase timestamps to the pure jobs phase
// projection. It never reads the wall clock.
func Phases(rec *Job) *client.JobPhases {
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
		Terminal:            jobs.IsTerminal(rec.State) || rec.State == "failed",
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

func PromotionDatumCounts(rec *Job) client.PromotionDatumCounts {
	counts := client.PromotionDatumCounts{
		Processed: rec.Processed,
		Recovered: rec.Recovered,
		Failed:    rec.Failed,
		Skipped:   rec.Skipped,
	}
	ids := map[string]bool{}
	for _, id := range rec.DatumIDs {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumStates {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumResults {
		if id != "" {
			ids[id] = true
		}
	}
	counts.Total = len(ids)
	if counts.Total == 0 {
		counts.Total = counts.Processed + counts.Recovered + counts.Failed + counts.Skipped
	}
	if counts.Processed+counts.Recovered+counts.Failed+counts.Skipped == 0 {
		for id := range ids {
			outcome := rec.DatumStates[id]
			if outcome == "" {
				outcome = rec.DatumResults[id].Outcome
			}
			switch outcome {
			case jobs.StateSuccess:
				counts.Processed++
			case "recovered":
				counts.Recovered++
			case jobs.StateFailure, "failed":
				counts.Failed++
			case jobs.StateSkipped:
				counts.Skipped++
			}
		}
	}
	return counts
}

func PartialOutput(rec *Job) bool {
	if rec == nil || rec.OutputCommit == "" {
		return false
	}
	// Killed/abandoned outputs are all-or-nothing empty, and a terminal
	// failure without any failed datum (for example a quality rejection of a
	// fully processed revision) is not partial datum output.
	if rec.State != jobs.StateFailure {
		return false
	}
	counts := PromotionDatumCounts(rec)
	if counts.Processed+counts.Recovered == 0 {
		return false
	}
	return counts.Failed > 0
}

// CloneQuality deep-copies the compact quality summary so readers/index
// entries never share slices/pointers with the live job record.
func CloneQuality(q *client.JobQuality) *client.JobQuality {
	if q == nil {
		return nil
	}
	cp := *q
	cp.FailedChecks = append([]string(nil), q.FailedChecks...)
	if q.Quarantine != nil {
		qv := *q.Quarantine
		cp.Quarantine = &qv
	}
	return &cp
}
