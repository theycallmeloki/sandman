package revision

import (
	"errors"
	"reflect"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/provenance"
	"sandman/internal/store"
)

type fakeSource struct {
	prov          provenance.RevisionProvenance
	provErr       error
	jobs          map[string]*JobRecord
	jobAssess     map[string]*client.AssessmentSummary
	persisted     map[string]*client.AssessmentSummary
	disposition   *client.DispositionSummary
	noProducer    *client.AssessmentSummary
	provenanceHit int
}

func (f *fakeSource) Provenance(repo, commit string) (provenance.RevisionProvenance, error) {
	f.provenanceHit++
	return f.prov, f.provErr
}

func (f *fakeSource) JobRecord(jobID string) (*JobRecord, error) {
	if rec := f.jobs[jobID]; rec != nil {
		return rec, nil
	}
	return nil, errors.New("job record missing")
}

func (f *fakeSource) JobAssessment(jobID string) *client.AssessmentSummary {
	return f.jobAssess[jobID]
}

func (f *fakeSource) PersistedAssessment(jobID, commit string) *client.AssessmentSummary {
	return f.persisted[jobID]
}

func (f *fakeSource) Disposition(rec *store.CommitRec) *client.DispositionSummary {
	return f.disposition
}

func (f *fakeSource) NoProducerAssessment(rec *store.CommitRec, commit string, disp *client.DispositionSummary) *client.AssessmentSummary {
	if f.noProducer != nil {
		return f.noProducer
	}
	return &client.AssessmentSummary{
		Available: false, Origin: client.AssessmentOriginExternal,
		Classification: "external", ProductionEligible: false,
		Reasons: []client.AssessmentReason{{Code: "external_unassessed", Blocking: true}},
	}
}

func testSide(commit string, prov provenance.RevisionProvenance) ResolvedRevision {
	return ResolvedRevision{
		Ref: testRevisionRef(commit),
		Rec: &store.CommitRec{ID: commit, ManagedJobID: "job-" + commit},
	}
}

func TestLoadSideSingleProducerAssessment(t *testing.T) {
	summary := &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
		RulesVersion: 1, Classification: assessment.ClassificationProductionReady,
		ProductionEligible: true,
		Reasons:            []client.AssessmentReason{},
		Warnings:           []client.AssessmentWarning{},
	}
	src := &fakeSource{
		prov: provenance.RevisionProvenance{
			Repo: "data", Commit: "head", Found: true,
			Producers: []provenance.Producer{{Kind: "job", JobID: "job-head", Pipeline: "data"}},
		},
		jobs:      map[string]*JobRecord{"job-head": {ID: "job-head"}},
		jobAssess: map[string]*client.AssessmentSummary{"job-head": summary},
	}
	side := LoadSide(src, testSide("head", provenance.RevisionProvenance{}))
	if !side.ProvOK || len(side.Jobs) != 1 {
		t.Fatalf("side loaded = %+v", side)
	}
	if side.Assessment == nil || !side.Assessment.Available ||
		side.Assessment.Classification != assessment.ClassificationProductionReady ||
		!side.Assessment.ProductionEligible || side.Assessment.Origin != client.AssessmentOriginPersisted {
		t.Fatalf("assessment = %+v", side.Assessment)
	}
}

func TestLoadSideMissingProducerJobUsesPersistedThenDisposition(t *testing.T) {
	for _, tc := range []struct {
		name        string
		persisted   map[string]*client.AssessmentSummary
		disposition *client.DispositionSummary
		wantCode    string
		wantMsg     string
	}{
		{
			name: "persisted",
			persisted: map[string]*client.AssessmentSummary{
				"job-head": {
					Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
					Classification:     assessment.ClassificationProductionReady,
					ProductionEligible: true, Reasons: []client.AssessmentReason{},
					Warnings: []client.AssessmentWarning{},
				},
			},
			wantCode: "", // persisted summary keeps no unavailable reason
		},
		{
			name: "deleted disposition",
			disposition: &client.DispositionSummary{
				Origin: client.DispositionOriginPersisted,
			},
			wantCode: "producer_record_deleted",
			wantMsg:  "producer job record is unavailable; durable producer disposition is preserved",
		},
		{
			name: "disposition reason",
			disposition: &client.DispositionSummary{
				Origin: client.DispositionOriginPersisted,
				Reason: client.DispositionReason{Code: "producer_failed", Message: "failed"},
			},
			wantCode: "producer_failed",
			wantMsg:  "producer job record is unavailable; durable producer disposition reports producer_failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{
				prov: provenance.RevisionProvenance{
					Repo: "data", Commit: "head", Found: true,
					Producers: []provenance.Producer{{Kind: "job", JobID: "job-head", Pipeline: "data"}},
				},
				jobs:        map[string]*JobRecord{},
				persisted:   tc.persisted,
				disposition: tc.disposition,
			}
			side := LoadSide(src, testSide("head", provenance.RevisionProvenance{}))
			if side.Assessment == nil {
				t.Fatal("assessment is nil")
			}
			if side.Assessment.Disposition != tc.disposition {
				t.Fatalf("disposition = %+v", side.Assessment.Disposition)
			}
			if tc.wantCode == "" {
				if !side.Assessment.Available || side.Assessment.Origin != client.AssessmentOriginPersisted {
					t.Fatalf("assessment = %+v", side.Assessment)
				}
				return
			}
			if side.Assessment.Available || len(side.Assessment.Reasons) != 1 ||
				side.Assessment.Reasons[0].Code != tc.wantCode ||
				side.Assessment.Reasons[0].Message != tc.wantMsg ||
				!side.Assessment.Reasons[0].Blocking {
				t.Fatalf("assessment = %+v", side.Assessment)
			}
		})
	}
}

func TestLoadSideMultipleProducersAggregateConservatively(t *testing.T) {
	src := &fakeSource{
		prov: provenance.RevisionProvenance{
			Repo: "data", Commit: "head", Found: true,
			Producers: []provenance.Producer{
				{Kind: "job", JobID: "job-a", Pipeline: "a"},
				{Kind: "connector", Pipeline: "source"},
			},
		},
		jobs: map[string]*JobRecord{"job-a": {ID: "job-a"}},
		jobAssess: map[string]*client.AssessmentSummary{
			"job-a": {
				Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
				RulesVersion: 1, Classification: assessment.ClassificationProductionReady,
				ProductionEligible: true,
				Reasons:            []client.AssessmentReason{},
				Warnings:           []client.AssessmentWarning{},
			},
		},
	}
	side := LoadSide(src, testSide("head", provenance.RevisionProvenance{}))
	got := side.Assessment
	if got == nil || got.Available || got.ProductionEligible ||
		got.Classification != assessment.ClassificationUnverified ||
		got.Origin != client.AssessmentOriginAbsent {
		t.Fatalf("aggregate = %+v", got)
	}
	foundConnector := false
	for _, r := range got.Reasons {
		if r.Code == "assessment_unavailable" && r.Message == "producer assessment is unavailable" {
			foundConnector = true
		}
	}
	if !foundConnector {
		t.Fatalf("connector unavailable reason missing: %+v", got.Reasons)
	}
}

func TestLoadSideProvenanceUnavailableAttachesDisposition(t *testing.T) {
	disp := &client.DispositionSummary{Origin: client.DispositionOriginPersisted}
	src := &fakeSource{provErr: errors.New("provenance offline"), disposition: disp}
	side := LoadSide(src, testSide("head", provenance.RevisionProvenance{}))
	if side.ProvOK || len(side.ProvGaps) != 1 || side.ProvGaps[0].Code != "provenance_unavailable" ||
		side.ProvGaps[0].Subject != "head" || side.ProvGaps[0].Message != "provenance offline" {
		t.Fatalf("prov gaps = %+v", side.ProvGaps)
	}
	if side.Assessment == nil || side.Assessment.Available || side.Assessment.Disposition != disp ||
		len(side.Assessment.Reasons) != 1 || side.Assessment.Reasons[0].Code != "provenance_unavailable" {
		t.Fatalf("assessment = %+v", side.Assessment)
	}
}

func TestAssessmentFromProvenanceProducerDefaultsAndReasons(t *testing.T) {
	p := provenance.Producer{
		Assessment: provenance.Assessment{
			Available: false,
			Reasons:   []provenance.Reason{{Code: "missing_manifest", Message: "no manifest"}},
		},
	}
	got := AssessmentFromProvenanceProducer(p)
	if got.Origin != client.AssessmentOriginAbsent || got.Persisted ||
		got.Classification != assessment.ClassificationUnverified ||
		got.RulesVersion != assessment.RulesVersion {
		t.Fatalf("summary = %+v", got)
	}
	if len(got.Reasons) != 1 || got.Reasons[0].Code != "missing_manifest" || !got.Reasons[0].Blocking {
		t.Fatalf("reasons = %+v", got.Reasons)
	}

	empty := AssessmentFromProvenanceProducer(provenance.Producer{})
	if len(empty.Reasons) != 1 || empty.Reasons[0].Code != "assessment_unavailable" {
		t.Fatalf("empty reasons = %+v", empty.Reasons)
	}
}

func TestAggregateAssessmentSummariesDeterministic(t *testing.T) {
	summaries := []*client.AssessmentSummary{
		{
			Available: true, Persisted: true, RulesVersion: 1,
			Classification: assessment.ClassificationProductionReady, ProductionEligible: true,
			Reasons:  []client.AssessmentReason{{Code: "b", Message: "second"}, {Code: "a", Message: "first"}},
			Warnings: []client.AssessmentWarning{{Code: "w2", Message: "two"}, {Code: "w1", Message: "one"}},
		},
		{
			Available: true, Persisted: true, RulesVersion: 2,
			Classification: assessment.ClassificationQualityRejected, ProductionEligible: false,
			Reasons:  []client.AssessmentReason{{Code: "a", Message: "first"}, {Code: "c", Blocking: true}},
			Warnings: []client.AssessmentWarning{{Code: "w1", Message: "one"}},
		},
	}
	got := AggregateAssessmentSummaries(summaries)
	if got.Classification != assessment.ClassificationQualityRejected || got.ProductionEligible ||
		!got.Available || got.Origin != client.AssessmentOriginPersisted || !got.Persisted ||
		got.RulesVersion != 2 {
		t.Fatalf("aggregate = %+v", got)
	}
	wantReasons := []client.AssessmentReason{
		{Code: "a", Message: "first"},
		{Code: "b", Message: "second"},
		{Code: "c", Blocking: true},
	}
	if !reflect.DeepEqual(got.Reasons, wantReasons) {
		t.Fatalf("reasons = %+v want %+v", got.Reasons, wantReasons)
	}
	wantWarnings := []client.AssessmentWarning{{Code: "w1", Message: "one"}, {Code: "w2", Message: "two"}}
	if !reflect.DeepEqual(got.Warnings, wantWarnings) {
		t.Fatalf("warnings = %+v want %+v", got.Warnings, wantWarnings)
	}
}
