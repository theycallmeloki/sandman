package revision

import (
	"sort"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/provenance"
	"sandman/internal/store"
)

const (
	assessmentUnavailableCode       = "assessment_unavailable"
	dispositionRecordDeletedCode    = "producer_record_deleted"
	assessmentClassificationExtern  = "external"
	assessmentSurfaceOriginExternal = client.AssessmentOriginExternal
)

// JobRecord is the narrow job projection consumed by comparison derivations.
// The daemon maps its durable job record onto this shape.
type JobRecord struct {
	ID             string
	Pipeline       string
	State          string
	OutputCommit   string
	Version        int
	SpecCommit     string
	Worker         string
	WorkerKind     string
	WorkerLabels   []string
	Manifest       *client.ReproducibilityManifest
	AssessmentID   string
	AssessmentHash string
	Usage          *client.JobUsage
}

// Side is one loaded comparison revision side: its resolved revision,
// provenance projection, narrow producer job records, and revision-level
// assessment summary.
type Side struct {
	Resolved   ResolvedRevision
	Prov       provenance.RevisionProvenance
	ProvOK     bool
	ProvGaps   []client.DatasetGap
	Jobs       map[string]JobRecord
	Assessment *client.AssessmentSummary
}

// Source is the narrow daemon port for side loading and producer assessment.
type Source interface {
	Provenance(repo, commit string) (provenance.RevisionProvenance, error)
	JobRecord(jobID string) (*JobRecord, error)
	JobAssessment(jobID string) *client.AssessmentSummary
	PersistedAssessment(jobID, commit string) *client.AssessmentSummary
	Disposition(rec *store.CommitRec) *client.DispositionSummary
	NoProducerAssessment(rec *store.CommitRec, commit string, disp *client.DispositionSummary) *client.AssessmentSummary
}

// LoadSide loads one comparison side through source, normalizes provenance
// gaps, and derives its revision-level producer assessment summary.
func LoadSide(source Source, resolved ResolvedRevision) *Side {
	side := &Side{Resolved: resolved, Jobs: map[string]JobRecord{}}
	rev, err := source.Provenance(resolved.Ref.Repo, resolved.Ref.Commit)
	if err != nil {
		side.ProvGaps = []client.DatasetGap{{
			Code:    "provenance_unavailable",
			Subject: resolved.Ref.Commit,
			Message: err.Error(),
		}}
	} else {
		side.ProvOK = true
		side.Prov = rev
		for _, g := range rev.Gaps {
			side.ProvGaps = append(side.ProvGaps, client.DatasetGap{Code: g.Code, Subject: g.Subject, Message: g.Message})
		}
		for _, p := range rev.Producers {
			kind := p.Kind
			if kind == "" {
				kind = "job"
			}
			if kind != "job" || p.JobID == "" {
				continue
			}
			rec, lerr := source.JobRecord(p.JobID)
			if lerr == nil && rec != nil {
				side.Jobs[p.JobID] = *rec
			}
		}
	}
	side.ProvGaps = NormalizeGaps(side.ProvGaps)
	side.Assessment = sideAssessment(source, side)
	return side
}

// AssessmentExternal reports whether the summary is the explicit
// external/manual classification rather than a producer assessment.
func AssessmentExternal(s *client.AssessmentSummary) bool {
	return s != nil && (s.Origin == assessmentSurfaceOriginExternal || s.Classification == assessmentClassificationExtern)
}

// NormalizeAssessmentSummary guarantees non-nil reason and warning arrays.
func NormalizeAssessmentSummary(s *client.AssessmentSummary) {
	if s == nil {
		return
	}
	if s.Reasons == nil {
		s.Reasons = []client.AssessmentReason{}
	}
	if s.Warnings == nil {
		s.Warnings = []client.AssessmentWarning{}
	}
}

// UnavailableSummary builds a fail-closed unavailable assessment summary.
func UnavailableSummary(code, message string) *client.AssessmentSummary {
	return &client.AssessmentSummary{
		Available:          false,
		Origin:             client.AssessmentOriginAbsent,
		Persisted:          false,
		RulesVersion:       assessment.RulesVersion,
		Classification:     assessment.ClassificationUnverified,
		ProductionEligible: false,
		Reasons: []client.AssessmentReason{{
			Code:     code,
			Blocking: true,
			Message:  message,
		}},
		Warnings: []client.AssessmentWarning{},
	}
}

// AssessmentFromProvenanceProducer projects one provenance producer's
// assessment into the client summary vocabulary.
func AssessmentFromProvenanceProducer(p provenance.Producer) *client.AssessmentSummary {
	origin := p.Assessment.Origin
	if origin == "" {
		origin = client.AssessmentOriginAbsent
	}
	classification := p.Assessment.Classification
	if classification == "" {
		classification = assessment.ClassificationUnverified
	}
	rulesVersion := p.Assessment.RulesVersion
	if rulesVersion == 0 {
		rulesVersion = assessment.RulesVersion
	}
	reasons := make([]client.AssessmentReason, 0, len(p.Assessment.Reasons))
	for _, r := range p.Assessment.Reasons {
		reasons = append(reasons, client.AssessmentReason{
			Code: r.Code, Blocking: !p.Assessment.ProductionEligible, Message: r.Message,
		})
	}
	if len(reasons) == 0 && !p.Assessment.Available {
		reasons = append(reasons, client.AssessmentReason{
			Code: "assessment_unavailable", Blocking: true, Message: "producer assessment is unavailable",
		})
	}
	return &client.AssessmentSummary{
		Available:          p.Assessment.Available,
		Origin:             origin,
		Persisted:          origin == client.AssessmentOriginPersisted,
		ID:                 p.Assessment.ID,
		AssessmentHash:     p.Assessment.AssessmentHash,
		RulesVersion:       rulesVersion,
		Classification:     classification,
		ProductionEligible: p.Assessment.ProductionEligible,
		Reasons:            reasons,
		Warnings:           []client.AssessmentWarning{},
	}
}

// AggregateAssessmentSummaries conservatively aggregates per-producer
// assessments into one revision-level summary.
func AggregateAssessmentSummaries(summaries []*client.AssessmentSummary) *client.AssessmentSummary {
	normalized := make([]*client.AssessmentSummary, 0, len(summaries))
	for _, s := range summaries {
		if s == nil {
			s = UnavailableSummary(assessmentUnavailableCode, "producer assessment is unavailable")
		}
		normalized = append(normalized, s)
	}
	inputs := make([]assessment.ProducerAggregateInput, 0, len(normalized))
	rulesVersion := 0
	reasons := []client.AssessmentReason{}
	warnings := []client.AssessmentWarning{}
	seenReasons := map[string]bool{}
	seenWarnings := map[string]bool{}
	for _, s := range normalized {
		inputs = append(inputs, assessment.ProducerAggregateInput{
			Classification:     s.Classification,
			Available:          s.Available,
			ProductionEligible: s.ProductionEligible,
			Persisted:          s.Persisted,
		})
		if s.Available && s.RulesVersion > rulesVersion {
			rulesVersion = s.RulesVersion
		}
		for _, r := range s.Reasons {
			key := r.Code + "\x00" + r.Message
			if !seenReasons[key] {
				seenReasons[key] = true
				reasons = append(reasons, r)
			}
		}
		for _, w := range s.Warnings {
			key := w.Code + "\x00" + w.Message
			if !seenWarnings[key] {
				seenWarnings[key] = true
				warnings = append(warnings, w)
			}
		}
	}
	agg := assessment.AggregateProducers(inputs)
	if rulesVersion == 0 {
		rulesVersion = assessment.RulesVersion
	}
	origin := client.AssessmentOriginAbsent
	if agg.AllAvailable && agg.AllPersisted {
		origin = client.AssessmentOriginPersisted
	} else if agg.AllAvailable && agg.AnyAvailable {
		origin = client.AssessmentOriginLegacyDerived
	}
	sort.Slice(reasons, func(i, j int) bool {
		if reasons[i].Code != reasons[j].Code {
			return reasons[i].Code < reasons[j].Code
		}
		if reasons[i].Message != reasons[j].Message {
			return reasons[i].Message < reasons[j].Message
		}
		return !reasons[i].Blocking && reasons[j].Blocking
	})
	sort.Slice(warnings, func(i, j int) bool {
		if warnings[i].Code != warnings[j].Code {
			return warnings[i].Code < warnings[j].Code
		}
		return warnings[i].Message < warnings[j].Message
	})
	return &client.AssessmentSummary{
		Available:          agg.AllAvailable,
		Origin:             origin,
		Persisted:          agg.AllAvailable && agg.AllPersisted,
		RulesVersion:       rulesVersion,
		Classification:     agg.Classification,
		ProductionEligible: agg.ProductionEligible,
		Reasons:            reasons,
		Warnings:           warnings,
	}
}

func missingProducerAssessment(source Source, jobID, commit string, disp *client.DispositionSummary) *client.AssessmentSummary {
	if a := source.PersistedAssessment(jobID, commit); a != nil {
		return a
	}
	code := assessmentUnavailableCode
	message := "producer job record is unavailable"
	if disp != nil {
		if disp.Origin == client.DispositionOriginPersisted && disp.Reason.Code != "" && disp.Reason.Code != "producer_complete" {
			code = disp.Reason.Code
			message = "producer job record is unavailable; durable producer disposition reports " + code
		} else if disp.Origin == client.DispositionOriginPersisted {
			code = dispositionRecordDeletedCode
			message = "producer job record is unavailable; durable producer disposition is preserved"
		} else if disp.Reason.Code != "" {
			code = disp.Reason.Code
			message = "producer job record is unavailable; " + disp.Reason.Message
		}
	}
	return UnavailableSummary(code, message)
}

func sideAssessment(source Source, side *Side) *client.AssessmentSummary {
	rec := side.Resolved.Rec
	disp := source.Disposition(rec)
	if !side.ProvOK {
		s := UnavailableSummary("provenance_unavailable", "revision provenance is unavailable")
		s.Disposition = disp
		NormalizeAssessmentSummary(s)
		return s
	}
	var summaries []*client.AssessmentSummary
	for _, p := range side.Prov.Producers {
		kind := p.Kind
		if kind == "" {
			kind = "job"
		}
		if kind != "job" || p.JobID == "" {
			summaries = append(summaries, AssessmentFromProvenanceProducer(p))
			continue
		}
		if _, ok := side.Jobs[p.JobID]; ok {
			s := source.JobAssessment(p.JobID)
			if s == nil {
				s = UnavailableSummary(assessmentUnavailableCode,
					"producer job is not terminal; assessment is unavailable")
			}
			summaries = append(summaries, s)
			continue
		}
		summaries = append(summaries, missingProducerAssessment(source, p.JobID, side.Resolved.Ref.Commit, disp))
	}
	var out *client.AssessmentSummary
	switch {
	case len(summaries) == 0:
		out = source.NoProducerAssessment(rec, side.Resolved.Ref.Commit, disp)
	case len(summaries) == 1:
		cp := *summaries[0]
		out = &cp
	default:
		out = AggregateAssessmentSummaries(summaries)
	}
	if disp != nil {
		out.Disposition = disp
	}
	NormalizeAssessmentSummary(out)
	return out
}
