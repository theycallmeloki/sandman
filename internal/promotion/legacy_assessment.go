package promotion

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/quality"
)

// LegacyAssessmentInput is the structured promotion evidence snapshot used to
// derive a read-only revision assessment for a terminal producer job that
// predates persisted assessments.
//
// Deliberate legacy adapter: promotion uses only evidence it has already
// verified (execution state, partial output, manifest availability, quality
// evidence state/contract) and does not invent gaps for evidence promotion
// does not require (for example archived pipeline versions or execution plan
// content). Provenance and inspect/explain keep the full legacy derivation
// (buildRevisionAssessment) for their surfaces; each legacy decision is
// explicit and tested rather than an accidental duplicate of the classifier.
type LegacyAssessmentInput struct {
	JobID                string
	Pipeline             string
	PipelineVersion      int
	SpecCommit           string
	ExecutionPlanHash    string
	ExecutionIdentityKey string
	ManifestID           string
	State                string
	OutputCommit         string
	PartialOutput        bool
	Datums               client.PromotionDatumCounts
	ManifestAvailable    bool
	QualityState         string
	QualitySummaryState  string
	QualityContract      *client.PromotionQualityContract
}

// DeriveLegacyAssessment derives the read-only assessment equivalent of a
// terminal producer record that predates persisted assessments. Classification
// and eligibility still come exclusively from assessment.Classify.
func DeriveLegacyAssessment(in LegacyAssessmentInput) *assessment.Assessment {
	outcome := assessment.OutcomeSuccess
	if in.State != "success" {
		outcome = assessment.OutcomeFailure
	}
	if in.PartialOutput {
		outcome = assessment.OutcomePartial
	}
	qualityDeclared := in.QualitySummaryState != "" || in.QualityContract != nil
	qualityRequired := in.QualitySummaryState != "" || (in.QualityContract != nil && in.QualityContract.Required)
	evidenceState := quality.NormalizeEvidenceState(in.QualityState)
	summaryRejected := quality.SummaryRejected(in.QualitySummaryState)
	if summaryRejected {
		// A rejected job summary is authoritative quality-rejection evidence
		// even when the report itself is missing/unreadable (C1/C2 parity).
		switch evidenceState {
		case assessment.QualityFailed, assessment.QualityUnavailable,
			assessment.QualityWrongRevision, assessment.QualityMismatchedHash:
		default:
			evidenceState = assessment.QualityFailed
		}
	}
	q := assessment.Quality{
		Declared:      qualityDeclared,
		Required:      qualityRequired,
		EvidenceState: evidenceState,
		FailedChecks:  []string{},
	}
	if in.QualityContract != nil {
		q.PolicyHash = legacyOptString(in.QualityContract.PolicyHash)
		q.ReportHash = legacyOptString(in.QualityContract.ReportHash)
	}
	if in.QualitySummaryState != "" {
		q.State = legacyOptString(in.QualitySummaryState)
		if summaryRejected {
			q.State = legacyOptString(client.QualityStateFailed)
		}
	}

	gaps := []assessment.Gap{}
	if !in.ManifestAvailable {
		gaps = append(gaps, assessment.Gap{
			Code:    assessment.ReasonManifestMissing,
			Source:  "manifest",
			Message: "producing job manifest is unavailable",
		})
	}
	appendQualityGap := func() {
		switch in.QualityState {
		case quality.OutcomeUnavailable:
			gaps = append(gaps, assessment.Gap{
				Code:    assessment.ReasonQualityEvidenceUnavailable,
				Source:  "quality",
				Message: "required quality evidence is unavailable",
			})
		case quality.OutcomeWrongRevision:
			gaps = append(gaps, assessment.Gap{
				Code:    assessment.ReasonQualityWrongRevision,
				Source:  "quality",
				Message: "quality evidence belongs to a different revision or execution identity",
			})
		case quality.OutcomeMismatchedHash:
			gaps = append(gaps, assessment.Gap{
				Code:    assessment.ReasonQualityMismatchedHash,
				Source:  "quality",
				Message: "quality evidence integrity mismatch",
			})
		}
	}
	if summaryRejected {
		// Preserve the underlying evidence taxonomy alongside the rejection.
		appendQualityGap()
		q.EvidenceState = assessment.QualityFailed
	} else {
		appendQualityGap()
	}

	pubOutcome := "published"
	var lifecycle *string
	if in.OutputCommit != "" {
		lifecycle = legacyOptString(assessment.LifecycleFinished)
	} else {
		pubOutcome = "not_applicable"
	}
	subjectRepo := in.Pipeline
	if subjectRepo == "" {
		subjectRepo = "unknown"
	}
	pipelineVersion := in.PipelineVersion
	if pipelineVersion < 1 {
		pipelineVersion = 1
	}
	a := assessment.Assessment{
		SchemaVersion: assessment.SchemaVersion,
		RulesVersion:  assessment.RulesVersion,
		Subject: assessment.Subject{
			Repo:                 subjectRepo,
			Pipeline:             in.Pipeline,
			PipelineVersion:      pipelineVersion,
			SpecCommit:           in.SpecCommit,
			JobID:                in.JobID,
			OutputCommit:         in.OutputCommit,
			ExecutionPlanHash:    in.ExecutionPlanHash,
			ExecutionIdentityKey: in.ExecutionIdentityKey,
			ManifestID:           in.ManifestID,
		},
		Execution: assessment.Execution{
			State:   in.State,
			Outcome: outcome,
		},
		Datums: assessment.Datums{
			Total:         in.Datums.Total,
			Processed:     in.Datums.Processed,
			Recovered:     in.Datums.Recovered,
			Failed:        in.Datums.Failed,
			Skipped:       in.Datums.Skipped,
			PartialOutput: in.PartialOutput,
		},
		Quality: q,
		PublicationPolicy: assessment.PublicationPolicy{
			RequireValidEvidence: true,
			QualityRequired:      qualityRequired,
			PartialOutputPolicy:  "none",
		},
		Publication: assessment.Publication{
			Outcome:               pubOutcome,
			OutputCommitLifecycle: lifecycle,
		},
		Evidence: assessment.Evidence{
			Complete: len(gaps) == 0,
			Gaps:     gaps,
			Digests: assessment.Digests{
				Manifest:        legacyOptString(in.ManifestID),
				ExecutionPlan:   legacyOptString(in.ExecutionPlanHash),
				Commit:          legacyOptString(in.OutputCommit),
				QualityReport:   q.ReportHash,
				QualityContract: legacyJSONDigest(in.QualityContract),
			},
		},
	}
	a.SetClassificationHints(false, false, false)
	assessment.Classify(&a)
	a.Normalize()
	sort.Slice(a.Evidence.Gaps, func(i, j int) bool {
		if a.Evidence.Gaps[i].Code != a.Evidence.Gaps[j].Code {
			return a.Evidence.Gaps[i].Code < a.Evidence.Gaps[j].Code
		}
		if a.Evidence.Gaps[i].Source != a.Evidence.Gaps[j].Source {
			return a.Evidence.Gaps[i].Source < a.Evidence.Gaps[j].Source
		}
		return a.Evidence.Gaps[i].Message < a.Evidence.Gaps[j].Message
	})
	return &a
}

func legacyOptString(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func legacyJSONDigest(v any) *string {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:])
	return &h
}

// LegacyProducerAssessment projects the client producer snapshot into the
// structured promotion legacy-derivation input and invokes the authoritative
// component. It is a thin documented adapter, not a second rule set.
func LegacyProducerAssessment(pj *client.PromotionProducerJob, qualityState, summaryState string) *assessment.Assessment {
	if pj == nil {
		return nil
	}
	return DeriveLegacyAssessment(LegacyAssessmentInput{
		JobID:                pj.JobID,
		Pipeline:             pj.Pipeline,
		PipelineVersion:      pj.PipelineVersion,
		SpecCommit:           pj.SpecCommit,
		ExecutionPlanHash:    pj.ExecutionPlanHash,
		ExecutionIdentityKey: pj.ExecutionIdentityKey,
		ManifestID:           pj.ManifestID,
		State:                pj.State,
		OutputCommit:         pj.OutputCommit,
		PartialOutput:        pj.PartialOutput,
		Datums:               pj.Datums,
		ManifestAvailable:    pj.ManifestAvailable,
		QualityState:         qualityState,
		QualitySummaryState:  summaryState,
		QualityContract:      pj.QualityContract,
	})
}
