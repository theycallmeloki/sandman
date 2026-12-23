package revision

import (
	"testing"

	"sandman/client"
)

type fakeQualitySource map[string]struct {
	doc  client.DatasetQuality
	gaps []client.DatasetGap
	ok   bool
}

func (f fakeQualitySource) Quality(resolved ResolvedRevision, jobsLimit, evaluationsLimit int) (client.DatasetQuality, []client.DatasetGap, bool) {
	if v, ok := f[resolved.Ref.Commit]; ok {
		return v.doc, v.gaps, v.ok
	}
	return client.DatasetQuality{Outcome: "absent"}, nil, true
}

func TestBuildQualityNoBaseGolden(t *testing.T) {
	head := inputTestSide("head")
	src := fakeQualitySource{"head": {
		doc: client.DatasetQuality{
			Outcome: "absent", ProducerJobs: []client.DatasetQualityProducerJob{},
			ContractBindings:    []client.DatasetQualityContractBinding{},
			ContractEvaluations: []client.DatasetQualityContractEvaluation{}, Gaps: []client.DatasetGap{},
		},
		ok: true,
	}}
	got := BuildQuality(head, nil, 100, 20, src)
	want := `{"status":"not_applicable","reasons":[{"code":"no_base","message":"no base revision was resolved"}],"evidence":[{"kind":"quality","id":"head","target":"/api/v1/datasets/quality?evaluationsLimit=20\u0026jobsLimit=100\u0026ref=head\u0026repo=data"}],"gaps":[],"truncated":false,"complete":true,"base":null,"head":{"schemaVersion":0,"revision":{"repo":"","ref":"","kind":"","commit":""},"outcome":"absent","producerJobs":[],"jobsTruncated":false,"contractBindings":[],"contractEvaluations":[],"gaps":[],"complete":false,"truncated":false},"delta":{"outcomeChanged":false,"headOutcome":"","producerChanges":[],"contractChanges":[],"findingsDelta":{"breaking":0,"warning":0,"info":0}}}`
	if raw := mustJSON(t, got); raw != want {
		t.Fatalf("golden mismatch:\n got: %s\nwant: %s", raw, want)
	}
}

func TestBuildQualityProducerAndContractChanges(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	src := fakeQualitySource{
		"base": {
			doc: client.DatasetQuality{
				Revision: testRevisionRef("base"), Outcome: "passed",
				ProducerJobs: []client.DatasetQualityProducerJob{{
					JobID: "job-base", Pipeline: "data",
					Quality: client.DatasetQualityJobSummary{State: "passed", ReportAvailable: true, ReportHash: "h1", Checks: client.DatasetQualityCheckCounts{Passed: 2}},
				}},
				ContractBindings: []client.DatasetQualityContractBinding{},
				ContractEvaluations: []client.DatasetQualityContractEvaluation{{
					EvaluationID: "eval-base", Contract: client.DatasetContractRef{Name: "orders", Version: 1, Hash: "c1"},
					PathGlob: "*.csv", Outcome: "pass", ReportHash: "r1",
					Findings: client.DatasetQualityFindingCounts{Warning: 1},
				}},
				Gaps: []client.DatasetGap{}, Complete: true,
			},
			ok: true,
		},
		"head": {
			doc: client.DatasetQuality{
				Revision: testRevisionRef("head"), Outcome: "failed",
				ProducerJobs: []client.DatasetQualityProducerJob{{
					JobID: "job-head", Pipeline: "data",
					Quality: client.DatasetQualityJobSummary{State: "failed", ReportAvailable: true, ReportHash: "h2", Checks: client.DatasetQualityCheckCounts{Passed: 1, Failed: 1}},
				}},
				ContractBindings: []client.DatasetQualityContractBinding{},
				ContractEvaluations: []client.DatasetQualityContractEvaluation{{
					EvaluationID: "eval-head", Contract: client.DatasetContractRef{Name: "orders", Version: 1, Hash: "c1"},
					PathGlob: "*.csv", Outcome: "fail", ReportHash: "r2",
					Findings: client.DatasetQualityFindingCounts{Breaking: 2},
				}},
				Gaps: []client.DatasetGap{}, Complete: true,
			},
			ok: true,
		},
	}
	got := BuildQuality(head, base, 100, 20, src)
	if got.Status != client.RevisionComparisonStatusChanged || !got.Complete || got.Truncated {
		t.Fatalf("quality = %+v", got.RevisionComparisonAnswer)
	}
	if got.Delta.BaseOutcome != "passed" || got.Delta.HeadOutcome != "failed" || !got.Delta.OutcomeChanged ||
		got.Delta.FindingsDelta != (client.RevisionComparisonQualityFindingDelta{Breaking: 2, Warning: -1}) {
		t.Fatalf("delta = %+v", got.Delta)
	}
	if len(got.Delta.ProducerChanges) != 1 {
		t.Fatalf("producer changes = %+v", got.Delta.ProducerChanges)
	}
	pc := got.Delta.ProducerChanges[0]
	if pc.Pipeline != "data" || pc.Change != "changed" || pc.BaseJobID != "job-base" || pc.HeadJobID != "job-head" ||
		len(pc.ChangedFields) != 3 || pc.ChangedFields[0] != "state" || pc.ChangedFields[1] != "reportHash" ||
		pc.ChangedFields[2] != "checks" || pc.BaseChecks == nil || pc.HeadChecks == nil {
		t.Fatalf("producer change = %+v", pc)
	}
	if len(got.Delta.ContractChanges) != 1 {
		t.Fatalf("contract changes = %+v", got.Delta.ContractChanges)
	}
	cc := got.Delta.ContractChanges[0]
	if cc.Change != "changed" || cc.Contract.Name != "orders" || cc.PathGlob != "*.csv" ||
		cc.BaseOutcome != "pass" || cc.HeadOutcome != "fail" ||
		len(cc.ChangedFields) != 3 || cc.ChangedFields[0] != "outcome" ||
		cc.ChangedFields[1] != "findings" || cc.ChangedFields[2] != "reportHash" {
		t.Fatalf("contract change = %+v fields=%+v", cc, cc.ChangedFields)
	}
	if len(got.Evidence) != 6 {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
}

func TestBuildQualityMissingEvidenceFailsClosed(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	unavailable := client.DatasetQuality{
		Outcome: "unavailable", ProducerJobs: []client.DatasetQualityProducerJob{},
		ContractBindings:    []client.DatasetQualityContractBinding{},
		ContractEvaluations: []client.DatasetQualityContractEvaluation{},
		Gaps:                []client.DatasetGap{{Code: "quality_evidence_unavailable", Subject: "head", Message: "missing"}},
	}
	src := fakeQualitySource{
		"base": {doc: client.DatasetQuality{Outcome: "passed", ProducerJobs: []client.DatasetQualityProducerJob{}, ContractBindings: []client.DatasetQualityContractBinding{}, ContractEvaluations: []client.DatasetQualityContractEvaluation{}, Gaps: []client.DatasetGap{}}, ok: true},
		"head": {doc: unavailable, gaps: unavailable.Gaps, ok: true},
	}
	got := BuildQuality(head, base, 100, 20, src)
	if got.Status != client.RevisionComparisonStatusUnknown || got.Complete ||
		!GapPresent(got.Gaps, "quality_evidence_unavailable") ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "quality_evidence_incomplete" {
		t.Fatalf("quality = %+v gaps=%+v", got.RevisionComparisonAnswer, got.Gaps)
	}
}

func TestBuildQualityNoEvidenceNotApplicable(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	doc := client.DatasetQuality{
		Outcome: "absent", ProducerJobs: []client.DatasetQualityProducerJob{},
		ContractBindings:    []client.DatasetQualityContractBinding{},
		ContractEvaluations: []client.DatasetQualityContractEvaluation{}, Gaps: []client.DatasetGap{},
	}
	src := fakeQualitySource{
		"base": {doc: doc, ok: true},
		"head": {doc: doc, ok: true},
	}
	got := BuildQuality(head, base, 100, 20, src)
	if got.Status != client.RevisionComparisonStatusNotApplicable || !got.Complete ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "no_quality_evidence" {
		t.Fatalf("quality = %+v", got.RevisionComparisonAnswer)
	}
}
