package main

// Focused fixture tests for the decomposed dataset journey stage builders:
// shared resolved-context consumption, parity with the aggregate response,
// bounds/gap derivation, and deterministic ordering.

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/revision"
)

func TestDatasetJourneyStageBuildersConsumeSharedContextAndMatchAggregate(t *testing.T) {
	d, _, c1, c2 := datasetPagesFixture(t)
	params := journeyParams{
		repo: "data", ref: "master", base: c1.ID,
		jobsLimit: 100, evaluationsLimit: 20,
		maxFiles: 50, maxRows: 500, maxBytes: 1048576,
	}
	ctx, err := d.resolveJourneyContext(params)
	if err != nil {
		t.Fatalf("resolveJourneyContext: %v", err)
	}
	state, err := d.buildJourneyState(ctx, params)
	if err != nil {
		t.Fatalf("buildJourneyState: %v", err)
	}
	if state.resolved.Ref.Commit != c2.ID || state.limits.JobsLimit != 100 ||
		state.requested.Base != c1.ID {
		t.Fatalf("journey state did not carry the resolved context: %+v", state)
	}
	if state.overview.Files.Count != 2 || len(state.producers) != 1 {
		t.Fatalf("shared facts = files %d producers %d", state.overview.Files.Count, len(state.producers))
	}

	expectedStages := []client.DatasetJourneyStage{
		state.datasetStage(),
		state.revisionStage(),
		state.jobStage(),
		state.inputsStage(),
		state.pipelineStage(),
		state.qualityStage(),
		state.comparisonStage(),
		state.promotionStage(),
		state.recoveryStage(),
	}
	wantKeys := []string{
		client.DatasetJourneyStageDataset,
		client.DatasetJourneyStageRevision,
		client.DatasetJourneyStageJob,
		client.DatasetJourneyStageInputs,
		client.DatasetJourneyStagePipeline,
		client.DatasetJourneyStageQuality,
		client.DatasetJourneyStageComparison,
		client.DatasetJourneyStagePromotion,
		client.DatasetJourneyStageRecoveryRollback,
	}
	for i, st := range expectedStages {
		if st.Key != wantKeys[i] || st.Order != i+1 {
			t.Fatalf("stage[%d] = %s/%d, want %s/%d", i, st.Key, st.Order, wantKeys[i], i+1)
		}
		assertJourneyStageOrdered(t, st)
	}

	out, err := d.datasetJourney(params)
	if err != nil {
		t.Fatalf("datasetJourney: %v", err)
	}
	if !reflect.DeepEqual(out.Stages, expectedStages) {
		t.Fatalf("aggregate stages diverge from stage builders:\n got=%+v\nwant=%+v", out.Stages, expectedStages)
	}
	if !reflect.DeepEqual(out.Gaps, datasetPageNormalizeGaps(out.Gaps)) {
		t.Fatalf("aggregate gaps are not normalized: %+v", out.Gaps)
	}
	if out.Complete != (len(out.Gaps) == 0 && !out.Truncated) {
		t.Fatalf("aggregate complete=%t disagrees with gaps=%d truncated=%t", out.Complete, len(out.Gaps), out.Truncated)
	}
}

func TestJourneyStageBuildersBoundsAndGaps(t *testing.T) {
	ref := client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "commit-2222", Branch: "master"}
	base := &journeyState{
		resolved:  revision.ResolvedRevision{Ref: ref},
		requested: journeyRequestedRef{Repo: "data", Ref: "master", Base: "base"},
		limits:    journeyLimits{JobsLimit: 10, EvaluationsLimit: 5, MaxFiles: 2, MaxRows: 3, MaxBytes: 100},
		overview: client.DatasetOverview{
			Files: client.DatasetOverviewFiles{Count: 3, Truncated: true},
			Gaps: []client.DatasetGap{
				{Code: "view_unreadable", Subject: "commit-2222", Message: "view unreadable"},
				{Code: "view_truncated", Subject: "commit-2222", Message: "resolved file view was truncated"},
				{Code: "unrelated_gap", Subject: "x", Message: "not a view gap"},
			},
		},
	}
	st := base.datasetStage()
	if st.Status != client.DatasetJourneyStatusUnknown || !st.Truncated || st.Counts["files"] != 3 {
		t.Fatalf("truncated dataset stage = status=%s truncated=%t counts=%v", st.Status, st.Truncated, st.Counts)
	}
	if st.Counts["bytes"] != 0 {
		t.Fatalf("dataset stage bytes = %d, want 0", st.Counts["bytes"])
	}
	codes := map[string]bool{}
	viewTruncated := 0
	for _, g := range st.Gaps {
		if g.Code == "view_truncated" {
			viewTruncated++
		}
		codes[g.Code] = true
	}
	if viewTruncated != 1 || !codes["view_unreadable"] || codes["unrelated_gap"] {
		t.Fatalf("dataset stage gaps = %+v", st.Gaps)
	}
	assertJourneyStageOrdered(t, st)

	// No declared quality evidence is an explicit not-applicable reason, not
	// a fabricated pass.
	if got := base.qualityStage(); got.Status != client.DatasetJourneyStatusNotApplicable || len(got.Reasons) != 1 ||
		got.Reasons[0].Code != "no_quality_policy" {
		t.Fatalf("absent quality stage = %+v", got)
	}

	// A quality evaluation error is a bounded unavailable gap, not an ok stage.
	base.qerr = errors.New("quality store unreadable")
	qst := base.qualityStage()
	if qst.Status != client.DatasetJourneyStatusUnknown || len(qst.Gaps) != 1 ||
		qst.Gaps[0].Code != "quality_unavailable" || !strings.Contains(qst.Gaps[0].Message, "quality store unreadable") {
		t.Fatalf("quality error stage = %+v", qst)
	}
	assertJourneyStageOrdered(t, qst)
}

func TestFinalizeJourneyRollupDedupesGapsAndBounds(t *testing.T) {
	out := client.DatasetJourney{
		Stages: []client.DatasetJourneyStage{
			{
				Key:       client.DatasetJourneyStageDataset,
				Truncated: true,
				Gaps: []client.DatasetGap{
					{Code: "b_gap", Subject: "s", Message: "second"},
					{Code: "a_gap", Subject: "s", Message: "first"},
					{Code: "b_gap", Subject: "s", Message: "second"},
				},
			},
			{
				Key:  client.DatasetJourneyStageRevision,
				Gaps: []client.DatasetGap{{Code: "a_gap", Subject: "s", Message: "first"}},
			},
		},
	}
	finalizeJourneyRollup(&out)
	if !out.Truncated || out.Complete {
		t.Fatalf("rollup truncation = %t complete=%t", out.Truncated, out.Complete)
	}
	gaps := datasetPageNormalizeGaps([]client.DatasetGap{
		{Code: "b_gap", Subject: "s", Message: "second"},
		{Code: "a_gap", Subject: "s", Message: "first"},
		{Code: "b_gap", Subject: "s", Message: "second"},
		{Code: "a_gap", Subject: "s", Message: "first"},
	})
	if !reflect.DeepEqual(out.Gaps, gaps) {
		t.Fatalf("rollup gaps = %+v, want %+v", out.Gaps, gaps)
	}
}

func assertJourneyStageOrdered(t *testing.T, st client.DatasetJourneyStage) {
	t.Helper()
	for i := 1; i < len(st.Reasons); i++ {
		a, b := st.Reasons[i-1], st.Reasons[i]
		if a.Code > b.Code || (a.Code == b.Code && a.Blocking && !b.Blocking) ||
			(a.Code == b.Code && a.Blocking == b.Blocking && a.Message > b.Message) {
			t.Fatalf("stage %s reasons not sorted: %+v", st.Key, st.Reasons)
		}
	}
	if !reflect.DeepEqual(st.Gaps, datasetPageNormalizeGaps(st.Gaps)) {
		t.Fatalf("stage %s gaps not normalized: %+v", st.Key, st.Gaps)
	}
	for i := 1; i < len(st.Evidence); i++ {
		a, b := st.Evidence[i-1], st.Evidence[i]
		if a.Kind > b.Kind || (a.Kind == b.Kind && (a.ID > b.ID || (a.ID == b.ID && a.Target > b.Target))) {
			t.Fatalf("stage %s evidence not sorted: %+v", st.Key, st.Evidence)
		}
	}
	for i := 1; i < len(st.Links); i++ {
		a, b := st.Links[i-1], st.Links[i]
		if a.Rel > b.Rel || (a.Rel == b.Rel && (a.Href > b.Href || (a.Href == b.Href && a.Label > b.Label))) {
			t.Fatalf("stage %s links not sorted: %+v", st.Key, st.Links)
		}
	}
}
