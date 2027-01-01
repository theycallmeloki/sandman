package assessment

// Pure projections from durable job, quality, and policy evidence into the
// immutable assessment document shapes. Evidence reads stay in the daemon;
// these helpers only transform already-loaded evidence and never perform I/O.

import (
	"strings"

	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/quality"
)

const (
	datumStateSuccess   = "success"
	datumStateRecovered = "recovered"
	datumStateFailure   = "failure"
	datumStateFailed    = "failed"
	datumStateSkipped   = "skipped"
)

// DatumEvidence is the narrow job-record datum evidence consumed by the pure
// datum accounting projection. VisitDatumResults enumerates recorded datum
// result outcomes by id and may be nil when no result evidence exists.
type DatumEvidence struct {
	Processed         int
	Recovered         int
	Failed            int
	Skipped           int
	DatumIDs          []string
	DatumStates       map[string]string
	VisitDatumResults func(visit func(id, outcome string))
}

// DatumCounts is the conserved datum accounting projection.
type DatumCounts struct {
	Total     int
	Processed int
	Recovered int
	Failed    int
	Skipped   int
}

// ProjectDatumCounts computes datum accounting from recorded job evidence.
// Total is the union of known datum ids, falling back to the summed terminal
// counts when no ids were recorded. When no terminal counts were recorded,
// per-datum outcomes fill processed/recovered/failed/skipped; DatumStates
// takes precedence over recorded datum results for the same id.
func ProjectDatumCounts(ev DatumEvidence) DatumCounts {
	out := DatumCounts{
		Processed: ev.Processed,
		Recovered: ev.Recovered,
		Failed:    ev.Failed,
		Skipped:   ev.Skipped,
	}
	needOutcomes := ev.Processed+ev.Recovered+ev.Failed+ev.Skipped == 0
	ids := make(map[string]bool)
	var outcomes map[string]string
	if needOutcomes {
		outcomes = make(map[string]string)
	}
	for _, id := range ev.DatumIDs {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range ev.DatumStates {
		if id != "" {
			ids[id] = true
		}
	}
	if ev.VisitDatumResults != nil {
		ev.VisitDatumResults(func(id, outcome string) {
			if id == "" {
				return
			}
			ids[id] = true
			if needOutcomes {
				outcomes[id] = outcome
			}
		})
	}
	out.Total = len(ids)
	if out.Total == 0 {
		out.Total = out.Processed + out.Recovered + out.Failed + out.Skipped
	}
	if needOutcomes && out.Total > 0 {
		for id := range ids {
			outcome := ev.DatumStates[id]
			if outcome == "" {
				outcome = outcomes[id]
			}
			switch outcome {
			case datumStateSuccess:
				out.Processed++
			case datumStateRecovered:
				out.Recovered++
			case datumStateFailure, datumStateFailed:
				out.Failed++
			case datumStateSkipped:
				out.Skipped++
			}
		}
	}
	return out
}

// ProjectContractSnapshot projects a durable quality contract into the
// compact contract identity stored in an assessment. A nil contract remains
// nil; an unset schema version defaults to the current contract version.
func ProjectContractSnapshot(c *quality.Contract) *ContractSnapshot {
	if c == nil {
		return nil
	}
	schema := c.SchemaVersion
	if schema == 0 {
		schema = quality.ContractSchemaVersion
	}
	return &ContractSnapshot{
		SchemaVersion:        schema,
		Required:             c.Required,
		PolicyHash:           c.PolicyHash,
		ReportHash:           c.ReportHash,
		Outcome:              c.Outcome,
		JobID:                c.JobID,
		Pipeline:             c.Pipeline,
		PipelineVersion:      c.PipelineVersion,
		SpecCommit:           c.SpecCommit,
		OutputCommit:         c.OutputCommit,
		ExecutionPlanHash:    c.ExecutionPlanHash,
		ExecutionIdentityKey: c.ExecutionIdentityKey,
	}
}

// ProjectQuarantinePolicy projects a declared pipeline quality block's
// quarantine policy. Enabled defaults to true and OnFailure defaults to
// "quarantine" when omitted.
func ProjectQuarantinePolicy(q *project.Quality) *QuarantinePolicy {
	if q == nil || q.Quarantine == nil {
		return nil
	}
	enabled := true
	if q.Quarantine.Enabled != nil {
		enabled = *q.Quarantine.Enabled
	}
	onFailure := q.Quarantine.OnFailure
	if onFailure == "" {
		onFailure = project.QualityOnFailureQuarantine
	}
	return &QuarantinePolicy{
		Enabled:    enabled,
		OnFailure:  onFailure,
		Repository: q.Quarantine.Repository,
		Branch:     q.Quarantine.Branch,
		PathPrefix: q.Quarantine.PathPrefix,
	}
}

// ProjectQuarantineEvidence projects a resolved quality quarantine write
// outcome, bounding the diagnostic error to 512 bytes.
func ProjectQuarantineEvidence(q *client.QualityQuarantineEvidence) *QuarantineEvidence {
	if q == nil {
		return nil
	}
	return &QuarantineEvidence{
		Enabled:    q.Enabled,
		Policy:     q.Policy,
		Attempted:  q.Attempted,
		Repository: q.Repository,
		Branch:     q.Branch,
		PathPrefix: q.PathPrefix,
		Commit:     q.Commit,
		Error:      boundedProjectionString(q.Error, 512),
		Historical: q.Historical,
	}
}

func boundedProjectionString(s string, max int) string {
	s = strings.TrimSpace(s)
	if max > 0 && len(s) > max {
		s = s[:max]
	}
	return s
}
