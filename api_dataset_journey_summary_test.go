package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/investigation"
)

func TestDatasetJourneySummaryMatchesStageEvidence(t *testing.T) {
	_, h, c1, _ := datasetPagesFixture(t)
	var out client.DatasetJourney
	code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &out)
	if code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if out.Summary == nil {
		t.Fatal("journey summary missing")
	}
	byKey := journeyStagesByKey(out)
	summary := *out.Summary
	wantOutcome := client.DatasetJourneyStatusOK
	for _, st := range out.Stages {
		if st.Status == client.DatasetJourneyStatusBlocked {
			wantOutcome = client.DatasetJourneyStatusBlocked
		}
	}
	if wantOutcome != client.DatasetJourneyStatusBlocked {
		wantOutcome = client.DatasetJourneyStatusOK
		for _, st := range out.Stages {
			if st.Status == client.DatasetJourneyStatusUnknown {
				wantOutcome = client.DatasetJourneyStatusUnknown
			}
		}
		if wantOutcome != client.DatasetJourneyStatusUnknown && (!out.Complete || out.Truncated || len(out.Gaps) > 0) {
			wantOutcome = client.DatasetJourneyStatusUnknown
		}
		if wantOutcome == client.DatasetJourneyStatusOK {
			for _, st := range out.Stages {
				if st.Status == client.DatasetJourneyStatusAttention {
					wantOutcome = client.DatasetJourneyStatusAttention
				}
			}
		}
	}
	if summary.Outcome != wantOutcome {
		t.Fatalf("summary outcome = %q, want %q; headline=%q why=%+v", summary.Outcome, wantOutcome, summary.Headline, summary.Why)
	}
	if summary.Headline == "" || summary.WhatHappened == "" {
		t.Fatalf("summary headline/whatHappened empty: %+v", summary)
	}
	for _, key := range []string{
		client.DatasetJourneyStageDataset,
		client.DatasetJourneyStageRevision,
		client.DatasetJourneyStageJob,
		client.DatasetJourneyStageQuality,
		client.DatasetJourneyStageComparison,
	} {
		st := byKey[key]
		if st.Summary != "" && !strings.Contains(summary.WhatHappened, st.Summary) {
			t.Fatalf("whatHappened %q missing stage %s summary %q", summary.WhatHappened, st.Key, st.Summary)
		}
	}
	// Mutation guard: the additive summary never changes the detailed stages.
	if len(out.Stages) != 9 {
		t.Fatalf("stages = %d", len(out.Stages))
	}
	changed := summary.DataChanged
	comparison := byKey[client.DatasetJourneyStageComparison]
	if !changed.Available || changed.BaseCommit != c1.ID || changed.ChangedFiles != comparison.Counts["changedFiles"] {
		t.Fatalf("dataChanged = %+v, comparison counts=%v base=%+v", changed, comparison.Counts, out.Base)
	}
	if changed.Files != byKey[client.DatasetJourneyStageDataset].Counts["files"] ||
		changed.Bytes != byKey[client.DatasetJourneyStageDataset].Counts["bytes"] {
		t.Fatalf("dataChanged files/bytes = %+v, dataset counts=%v", changed, byKey[client.DatasetJourneyStageDataset].Counts)
	}
	trust := summary.Trust
	quality := byKey[client.DatasetJourneyStageQuality]
	if trust.Complete != out.Complete || trust.Truncated != out.Truncated || trust.Gaps != len(out.Gaps) ||
		trust.QualityStatus != quality.Status || trust.QualityOutcome != "passed" {
		t.Fatalf("trust = %+v, journey complete=%t truncated=%t gaps=%d quality=%+v", trust, out.Complete, out.Truncated, len(out.Gaps), quality)
	}
	// Next steps must be backed by an existing authoritative stage target.
	compareLink := journeyLinkByRel(t, comparison, "compare")
	foundCompare := false
	for _, step := range summary.NextSteps {
		if step.Rel == "compare-changes" {
			foundCompare = true
			if step.Href != compareLink.Href || step.Mode != client.DatasetJourneyLinkModeSnapshot || step.Stage != comparison.Key {
				t.Fatalf("compare next step = %+v, want href %q", step, compareLink.Href)
			}
		}
		if step.Href == "" || step.Label == "" || step.Stage == "" {
			t.Fatalf("next step incomplete: %+v", step)
		}
	}
	if !foundCompare {
		t.Fatalf("next steps missing compare-changes: %+v", summary.NextSteps)
	}
	// The summary is derived deterministically with the detailed document.
	var again client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &again); code != http.StatusOK {
		t.Fatalf("repeat journey status = %d", code)
	}
	if !reflect.DeepEqual(out.Summary, again.Summary) {
		t.Fatalf("summary not deterministic: %+v vs %+v", out.Summary, again.Summary)
	}
}

func TestDatasetJourneySummaryOutcomeCasesDeriveFromStages(t *testing.T) {
	baseStages := func() []client.DatasetJourneyStage {
		return []client.DatasetJourneyStage{
			{Key: client.DatasetJourneyStageDataset, Order: 1, Label: "Dataset", Status: client.DatasetJourneyStatusOK, Summary: "2 files", Counts: map[string]int64{"files": 2, "bytes": 10}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{{Rel: "latest-browse", Href: "#/datasets/data/master/browse", Mode: client.DatasetJourneyLinkModeLive}}, Truncated: false},
			{Key: client.DatasetJourneyStageRevision, Order: 2, Label: "Revision", Status: client.DatasetJourneyStatusOK, Summary: "commit", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
			{Key: client.DatasetJourneyStageJob, Order: 3, Label: "Job", Status: client.DatasetJourneyStatusOK, Summary: "job", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
			{Key: client.DatasetJourneyStageInputs, Order: 4, Label: "Inputs", Status: client.DatasetJourneyStatusOK, Summary: "inputs", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
			{Key: client.DatasetJourneyStagePipeline, Order: 5, Label: "Pipeline", Status: client.DatasetJourneyStatusOK, Summary: "pipeline", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
			{Key: client.DatasetJourneyStageQuality, Order: 6, Label: "Quality", Status: client.DatasetJourneyStatusOK, Summary: "quality outcome passed", Counts: map[string]int64{"quarantined": 0}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{{Rel: "quality", Href: "#/datasets/data/2222/quality", Mode: client.DatasetJourneyLinkModeSnapshot}}},
			{Key: client.DatasetJourneyStageComparison, Order: 7, Label: "Comparison", Status: client.DatasetJourneyStatusOK, Summary: "comparison", Counts: map[string]int64{"changedFiles": 3}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{{Rel: "compare", Href: "#/datasets/data/2222/compare?base=1111", Mode: client.DatasetJourneyLinkModeSnapshot}}},
			{Key: client.DatasetJourneyStagePromotion, Order: 8, Label: "Promotion", Status: client.DatasetJourneyStatusOK, Summary: "promotion", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{{Rel: "promote", Href: "#/datasets/data/2222/promote", Mode: client.DatasetJourneyLinkModeSnapshot}}},
			{Key: client.DatasetJourneyStageRecoveryRollback, Order: 9, Label: "Recovery", Status: client.DatasetJourneyStatusOK, Summary: "recovery", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		}
	}
	doc := func(stages []client.DatasetJourneyStage) client.DatasetJourney {
		return client.DatasetJourney{
			SchemaVersion: client.DatasetJourneySchemaVersion,
			Subject:       client.DatasetRevisionRef{Repo: "data", Ref: "master", Commit: "2222222222222222"},
			Base:          &client.DatasetRevisionRef{Repo: "data", Ref: "main", Commit: "1111111111111111"},
			Stages:        stages, Gaps: []client.DatasetGap{}, Complete: true,
		}
	}

	// Clean successful investigation.
	clean := doc(baseStages())
	cleanSummary := investigation.SummaryFor(&clean, "passed")
	if cleanSummary.Outcome != client.DatasetJourneyStatusOK ||
		!strings.Contains(cleanSummary.Headline, "All stages ok") ||
		!strings.Contains(cleanSummary.Headline, journeyShortID(clean.Subject.Commit)) {
		t.Fatalf("success summary = %+v", cleanSummary)
	}
	if cleanSummary.Trust.QualityOutcome != "passed" || !cleanSummary.Trust.Complete || cleanSummary.Trust.Gaps != 0 {
		t.Fatalf("success trust = %+v", cleanSummary.Trust)
	}

	// Failed quality plus quarantined output and blocked promotion.
	stages := baseStages()
	stages[2].Status = client.DatasetJourneyStatusBlocked
	stages[2].Reasons = []client.DatasetJourneyReason{{Code: "producer_job_failed", Blocking: true, Message: "producer job job-1 is failure"}}
	stages[5].Status = client.DatasetJourneyStatusBlocked
	stages[5].Counts["quarantined"] = 1
	stages[5].Reasons = []client.DatasetJourneyReason{{Code: "quality_failed", Blocking: true, Message: "quality reports failed"}}
	stages[5].Links = append(stages[5].Links, client.DatasetJourneyLink{Rel: "job", Href: "#/pipelines/data/jobs/job-1", Mode: client.DatasetJourneyLinkModeSnapshot})
	stages[7].Status = client.DatasetJourneyStatusBlocked
	stages[7].Reasons = []client.DatasetJourneyReason{{Code: "promotion_blocked", Blocking: true, Message: "destination promotion plan is not applyable"}}
	d := doc(stages)
	d.Complete = false
	summary := investigation.SummaryFor(&d, "failed")
	if summary.Outcome != client.DatasetJourneyStatusBlocked || !strings.Contains(summary.Headline, "Blocked:") {
		t.Fatalf("blocked summary = %+v", summary)
	}
	if summary.Trust.QualityOutcome != "failed" || summary.Trust.QualityStatus != "blocked" {
		t.Fatalf("blocked trust = %+v", summary.Trust)
	}
	rels := map[string]client.DatasetJourneySummaryNextStep{}
	for _, step := range summary.NextSteps {
		rels[step.Rel] = step
	}
	for _, want := range []string{"inspect-quality", "review-quarantined", "compare-changes", "review-promotion"} {
		if _, ok := rels[want]; !ok {
			t.Fatalf("blocked next steps missing %s: %+v", want, summary.NextSteps)
		}
	}
	if rels["inspect-quality"].Href != "#/datasets/data/2222/quality" || rels["review-quarantined"].Href != "#/pipelines/data/jobs/job-1" {
		t.Fatalf("next step targets = %+v", summary.NextSteps)
	}

	// Moved branch evidence adds the explicit live next step and unknown outcome.
	stages = baseStages()
	stages[0].Status = client.DatasetJourneyStatusUnknown
	stages[0].Gaps = []client.DatasetGap{{Code: "current_head_moved", Subject: "data@master", Message: "current head differs"}}
	d = doc(stages)
	d.Gaps = append(d.Gaps, client.DatasetGap{Code: "current_head_moved", Subject: "data@master", Message: "current head differs"})
	d.Complete = false
	d.Truncated = true
	summary = investigation.SummaryFor(&d, "passed")
	if summary.Outcome != client.DatasetJourneyStatusUnknown || !strings.Contains(summary.Headline, "Investigation incomplete") {
		t.Fatalf("incomplete summary = %+v", summary)
	}
	if !strings.Contains(summary.Trust.Message, "truncated") || summary.Trust.Gaps != 1 {
		t.Fatalf("incomplete trust = %+v", summary.Trust)
	}
	foundLive := false
	for _, step := range summary.NextSteps {
		if step.Rel == "follow-latest-branch" && step.Mode == client.DatasetJourneyLinkModeLive {
			foundLive = true
		}
	}
	if !foundLive {
		t.Fatalf("moved branch missing live next step: %+v", summary.NextSteps)
	}

	// Attention-only outcome.
	stages = baseStages()
	stages[5].Status = client.DatasetJourneyStatusAttention
	stages[5].Reasons = []client.DatasetJourneyReason{{Code: "quality_warned", Blocking: false, Message: "non-blocking warnings"}}
	attentionDoc := doc(stages)
	summary = investigation.SummaryFor(&attentionDoc, "warned")
	if summary.Outcome != client.DatasetJourneyStatusAttention || !strings.Contains(summary.Headline, "Needs attention") {
		t.Fatalf("attention summary = %+v", summary)
	}
	if summary.Trust.QualityOutcome != "warned" {
		t.Fatalf("attention trust = %+v", summary.Trust)
	}

	// No evidence => no fabricated next steps.
	stages = baseStages()
	for i := range stages {
		stages[i].Status = client.DatasetJourneyStatusNotApplicable
		stages[i].Links = []client.DatasetJourneyLink{}
		stages[i].Counts = map[string]int64{}
		stages[i].Summary = ""
	}
	d = doc(stages)
	d.Base = nil
	summary = investigation.SummaryFor(&d, "")
	if summary.Outcome != client.DatasetJourneyStatusNotApplicable {
		t.Fatalf("not-applicable summary = %+v", summary)
	}
	if len(summary.NextSteps) != 0 {
		t.Fatalf("not-applicable fabricated next steps: %+v", summary.NextSteps)
	}
	if summary.DataChanged.Available {
		t.Fatalf("no-base data changed must be unavailable: %+v", summary.DataChanged)
	}
}

func TestDatasetJourneyReproducibleLinkDeterministicAndLiveDestinationSeparate(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
		t.Fatalf("create staging branch: %v", err)
	}
	path := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID + "&destination=data@staging"
	var first client.DatasetJourney
	if code := datasetTestGet(t, h, path, &first); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if first.Reproducible == nil {
		t.Fatal("reproducible identity missing")
	}
	rep := *first.Reproducible
	if rep.Repo != "data" || rep.SubjectCommit != c2.ID || rep.ComparisonBaseCommit != c1.ID || rep.Destination != "data@staging" {
		t.Fatalf("reproducible pins = %+v", rep)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(rep.FindingsSnapshot) {
		t.Fatalf("findings snapshot = %q", rep.FindingsSnapshot)
	}
	if !strings.HasPrefix(rep.Route, "#/investigate/data/"+c2.ID+"?") {
		t.Fatalf("route not pinned to subject commit: %q", rep.Route)
	}
	_, rawQuery, hasQuery := strings.Cut(rep.Route, "?")
	if !hasQuery {
		t.Fatalf("route missing query: %q", rep.Route)
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatalf("parse route query: %v", err)
	}
	if rep.DestinationCommit != c1.ID {
		t.Fatalf("destination commit pin = %q, want %q", rep.DestinationCommit, c1.ID)
	}
	if q.Get("base") != c1.ID || q.Get("destination") != "data@staging" ||
		q.Get("destinationCommit") != c1.ID || q.Get("snapshot") != rep.FindingsSnapshot {
		t.Fatalf("route query = %v", q)
	}
	if !strings.Contains(rep.CLICommand, "sandman investigate data@"+c2.ID) ||
		!strings.Contains(rep.CLICommand, "--base "+c1.ID) ||
		!strings.Contains(rep.CLICommand, "--destination data@staging") ||
		!strings.Contains(rep.CLICommand, "--destination-commit "+c1.ID) {
		t.Fatalf("cli command = %q", rep.CLICommand)
	}
	if rep.LiveDestination == nil || !rep.LiveDestination.Available || rep.LiveDestination.Moved {
		t.Fatalf("live destination initial = %+v", rep.LiveDestination)
	}
	if rep.SnapshotMatch != nil {
		t.Fatalf("snapshotMatch should be omitted without requested snapshot: %+v", rep.SnapshotMatch)
	}

	// Repeated request is byte-identical, including the reproducible route.
	req1 := datasetRawGet(t, h, path)
	req2 := datasetRawGet(t, h, path)
	if req1 != req2 {
		t.Fatalf("journey response with summary/reproducible not byte-identical")
	}

	// Verifying the matching snapshot reports match without mutating anything.
	var verified client.DatasetJourney
	pinnedPath := path + "&destinationCommit=" + c1.ID
	if code := datasetTestGet(t, h, pinnedPath+"&snapshot="+rep.FindingsSnapshot, &verified); code != http.StatusOK {
		t.Fatalf("verify status = %d", code)
	}
	// Opening the exact generated hash route (repo/ref as path segments, query
	// parameters verbatim) restores the same findings snapshot and route.
	routePath := journeyRouteAPIPath(t, rep.Route)
	var reopened client.DatasetJourney
	if code := datasetTestGet(t, h, routePath, &reopened); code != http.StatusOK {
		t.Fatalf("reopen generated route status = %d path=%s", code, routePath)
	}
	if reopened.Reproducible == nil || reopened.Reproducible.FindingsSnapshot != rep.FindingsSnapshot ||
		reopened.Reproducible.Route != rep.Route || reopened.Reproducible.SnapshotMatch == nil ||
		!*reopened.Reproducible.SnapshotMatch || reopened.Subject.Commit != c2.ID ||
		reopened.Base == nil || reopened.Base.Commit != c1.ID {
		t.Fatalf("generated route did not restore pinned investigation: %+v", reopened.Reproducible)
	}
	// A branch request whose destination is inferred (no destination query)
	// still produces a route that reopens to the same snapshot and findings.
	var inferred client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &inferred); code != http.StatusOK {
		t.Fatalf("inferred journey status = %d", code)
	}
	if inferred.Reproducible == nil || inferred.Destination == nil {
		t.Fatalf("inferred reproducible/destination missing: %+v / %+v", inferred.Reproducible, inferred.Destination)
	}
	var inferredReopened client.DatasetJourney
	if code := datasetTestGet(t, h, journeyRouteAPIPath(t, inferred.Reproducible.Route), &inferredReopened); code != http.StatusOK {
		t.Fatalf("reopen inferred route status = %d", code)
	}
	if inferredReopened.Reproducible == nil ||
		inferredReopened.Reproducible.FindingsSnapshot != inferred.Reproducible.FindingsSnapshot ||
		inferredReopened.Reproducible.SnapshotMatch == nil || !*inferredReopened.Reproducible.SnapshotMatch {
		t.Fatalf("inferred route snapshot mismatch: original=%+v reopened=%+v", inferred.Reproducible, inferredReopened.Reproducible)
	}
	if verified.Reproducible == nil || verified.Reproducible.SnapshotMatch == nil || !*verified.Reproducible.SnapshotMatch ||
		verified.Reproducible.RequestedSnapshot != rep.FindingsSnapshot || verified.Reproducible.FindingsSnapshot != rep.FindingsSnapshot {
		t.Fatalf("verified reproducible = %+v", verified.Reproducible)
	}
	if !reflect.DeepEqual(first.Stages, verified.Stages) {
		t.Fatalf("snapshot verification mutated stages")
	}
	var mismatched client.DatasetJourney
	if code := datasetTestGet(t, h, pinnedPath+"&snapshot=deadbeef", &mismatched); code != http.StatusOK {
		t.Fatalf("mismatch status = %d", code)
	}
	if mismatched.Reproducible == nil || mismatched.Reproducible.SnapshotMatch == nil || *mismatched.Reproducible.SnapshotMatch ||
		mismatched.Reproducible.FindingsSnapshot != rep.FindingsSnapshot {
		t.Fatalf("mismatched reproducible = %+v", mismatched.Reproducible)
	}

	// Advance the live destination after the plan snapshot: original pinned
	// findings snapshot stays stable and matches, while live destination is
	// reported separately as changed.
	var moved client.Commit
	d.setJourneyStageHook(func(stage string) {
		if stage == "plan" {
			moved = datasetTestCommit(t, d, "data", "staging", map[string]string{
				"a.txt": "one", "d.txt": "four",
			}, nil, nil)
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })
	var afterMove client.DatasetJourney
	if code := datasetTestGet(t, h, pinnedPath+"&snapshot="+rep.FindingsSnapshot, &afterMove); code != http.StatusOK {
		t.Fatalf("after move status = %d", code)
	}
	if moved.ID == "" || afterMove.Reproducible == nil {
		t.Fatalf("moved=%+v reproducible=%+v", moved, afterMove.Reproducible)
	}
	arep := *afterMove.Reproducible
	if arep.FindingsSnapshot != rep.FindingsSnapshot || arep.Route != rep.Route {
		t.Fatalf("live destination movement mutated pinned reproducible identity: got=%+v want=%+v", arep, rep)
	}
	if arep.SnapshotMatch == nil || !*arep.SnapshotMatch {
		t.Fatalf("pinned findings snapshot should still match after live destination move: %+v", arep)
	}
	if arep.LiveDestination == nil || !arep.LiveDestination.Available || !arep.LiveDestination.Moved ||
		arep.LiveDestination.Commit != moved.ID || arep.LiveDestination.SnapshotCommit != c1.ID {
		t.Fatalf("live destination after move = %+v, moved=%+v", arep.LiveDestination, moved)
	}
	foundDestGap := false
	if afterMove.Summary != nil {
		for _, why := range afterMove.Summary.Why {
			if strings.Contains(why.Message, "destination") || strings.Contains(why.Code, "destination") {
				foundDestGap = true
			}
		}
	}
	if !foundDestGap {
		t.Fatalf("summary should surface the live destination gap: %+v", afterMove.Summary)
	}
}

func journeyRouteAPIPath(t *testing.T, route string) string {
	t.Helper()
	if !strings.HasPrefix(route, "#/investigate/") {
		t.Fatalf("unexpected investigation route: %q", route)
	}
	rest := strings.TrimPrefix(route, "#/investigate/")
	pathPart, rawQuery, hasQuery := strings.Cut(rest, "?")
	parts := strings.SplitN(pathPart, "/", 2)
	if len(parts) != 2 {
		t.Fatalf("investigation route missing repo/ref path: %q", route)
	}
	repo, err := url.PathUnescape(parts[0])
	if err != nil {
		t.Fatalf("decode route repo: %v", err)
	}
	ref, err := url.PathUnescape(parts[1])
	if err != nil {
		t.Fatalf("decode route ref: %v", err)
	}
	out := "/api/v1/datasets/journey?repo=" + url.QueryEscape(repo) + "&ref=" + url.QueryEscape(ref)
	if hasQuery && rawQuery != "" {
		out += "&" + rawQuery
	}
	return out
}

func datasetRawGet(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d body=%s", path, rr.Code, rr.Body.String())
	}
	return rr.Body.String()
}

func TestDatasetJourneyManualCommitSummaryHasNoFabricatedActions(t *testing.T) {
	d := newExplainTestDaemon(t)
	c := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "one"}, nil, nil)
	mux := http.NewServeMux()
	d.registerDatasetPageRoutes(mux)
	h := http.Handler(mux)
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref="+c.ID, &out); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if out.Summary == nil {
		t.Fatal("summary missing for manual commit")
	}
	if out.Summary.Headline == "" || out.Summary.WhatHappened == "" {
		t.Fatalf("manual commit summary incomplete: %+v", out.Summary)
	}
	for _, step := range out.Summary.NextSteps {
		if step.Rel == "inspect-quality" || step.Rel == "review-quarantined" {
			t.Fatalf("manual commit fabricated failed-quality/quarantine next step: %+v", step)
		}
		if step.Href == "" || step.Label == "" {
			t.Fatalf("manual commit next step incomplete: %+v", step)
		}
	}
}

func TestDatasetJourneyStageDefinitionDrivesOrderHistoricalSnapshotAndSummary(t *testing.T) {
	d, _, c1, _ := datasetPagesFixture(t)
	params := journeyParams{
		repo: "data", ref: "master", base: c1.ID, destination: "data@master",
		jobsLimit: 100, evaluationsLimit: 20, maxFiles: 50, maxRows: 500, maxBytes: 1048576,
	}
	ctx, err := d.resolveJourneyContext(params)
	if err != nil {
		t.Fatalf("resolveJourneyContext: %v", err)
	}
	state, err := d.buildJourneyState(ctx, params)
	if err != nil {
		t.Fatalf("buildJourneyState: %v", err)
	}
	out, err := d.datasetJourney(params)
	if err != nil {
		t.Fatalf("datasetJourney: %v", err)
	}
	if len(journeyStageDefinitions) != len(out.Stages) {
		t.Fatalf("stage definitions = %d, stages = %d", len(journeyStageDefinitions), len(out.Stages))
	}
	historicalKeys := []string{}
	for i, def := range journeyStageDefinitions {
		if out.Stages[i].Key != def.Key || out.Stages[i].Order != def.Order || out.Stages[i].Label != def.Label {
			t.Fatalf("stage[%d] = %s/%d/%q, definition = %s/%d/%q", i, out.Stages[i].Key, out.Stages[i].Order, out.Stages[i].Label, def.Key, def.Order, def.Label)
		}
		if def.Historical {
			historicalKeys = append(historicalKeys, def.Key)
		}
	}
	if !reflect.DeepEqual(historicalKeys, []string{"dataset", "revision", "job", "inputs", "pipeline", "quality", "comparison"}) {
		t.Fatalf("historical stage selection = %v", historicalKeys)
	}
	baseSnapshot := journeyFindingsSnapshot(&out, state.limits)
	if baseSnapshot == "" {
		t.Fatal("findings snapshot empty")
	}
	// Live promotion/recovery observations are excluded from the pinned
	// snapshot; changing them must not alter the historical findings digest.
	live := out
	live.Stages = append([]client.DatasetJourneyStage{}, out.Stages...)
	live.Stages[7].Status = client.DatasetJourneyStatusBlocked
	live.Stages[7].Gaps = append(live.Stages[7].Gaps, client.DatasetGap{Code: "destination_head_unavailable", Subject: "data@master", Message: "gone"})
	live.Stages[8].Status = client.DatasetJourneyStatusUnknown
	live.Stages[8].Gaps = append(live.Stages[8].Gaps, client.DatasetGap{Code: "recovery_target_unavailable", Subject: "data@master", Message: "gone"})
	if got := journeyFindingsSnapshot(&live, state.limits); got != baseSnapshot {
		t.Fatalf("promotion/recovery live changes mutated historical findings snapshot: %s vs %s", got, baseSnapshot)
	}
	// Historical stage findings changes do alter the snapshot.
	changed := out
	changed.Stages = append([]client.DatasetJourneyStage{}, out.Stages...)
	changed.Stages[6].Counts = map[string]int64{"answers": 99}
	if got := journeyFindingsSnapshot(&changed, state.limits); got == baseSnapshot {
		t.Fatal("historical comparison change did not alter findings snapshot")
	}
	// Summary outcome order and whatHappened selection follow the same
	// definitions.
	summary := investigation.SummaryFor(&out, "passed")
	for _, def := range journeySummaryStageDefinitions() {
		st := journeyStageByKey(&out, def.Key)
		if st == nil || st.Summary == "" {
			continue
		}
		if !strings.Contains(summary.WhatHappened, st.Summary) {
			t.Fatalf("whatHappened missing summary-definition stage %s: %q", def.Key, summary.WhatHappened)
		}
	}
	for _, def := range journeyStageDefinitions {
		if def.Summary {
			continue
		}
		st := journeyStageByKey(&out, def.Key)
		if st != nil && st.Summary != "" && strings.Contains(summary.WhatHappened, st.Summary) {
			t.Fatalf("whatHappened included non-summary stage %s: %q", def.Key, summary.WhatHappened)
		}
	}
}

func TestDatasetJourneyReproducibleCommandCarriesSnapshotAndEffectiveAddress(t *testing.T) {
	d, h, c1, _ := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
		t.Fatalf("create staging: %v", err)
	}
	path := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID + "&destination=data@staging&jobsLimit=10&evaluationsLimit=5&job=job-page-producer"
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1:14242"
	req.SetBasicAuth("alice", "super-secret")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("journey status = %d: %s", rr.Code, rr.Body.String())
	}
	var out client.DatasetJourney
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode journey: %v", err)
	}
	if out.Reproducible == nil {
		t.Fatal("reproducible identity missing")
	}
	rep := *out.Reproducible
	if !strings.Contains(rep.CLICommand, "--snapshot "+rep.FindingsSnapshot) {
		t.Fatalf("CLI command missing snapshot verification: %q (snapshot %s)", rep.CLICommand, rep.FindingsSnapshot)
	}
	if !strings.Contains(rep.CLICommand, "--addr 127.0.0.1:14242") {
		t.Fatalf("CLI command missing effective address: %q", rep.CLICommand)
	}
	if !strings.Contains(rep.CLICommand, "--job job-page-producer --pipeline producer") {
		t.Fatalf("CLI command missing resolved focus: %q", rep.CLICommand)
	}
	if !strings.Contains(rep.CLICommand, "--jobs-limit 10") || !strings.Contains(rep.CLICommand, "--evaluations-limit 5") {
		t.Fatalf("CLI command missing non-default limits: %q", rep.CLICommand)
	}
	if strings.Contains(rep.CLICommand, "alice") || strings.Contains(rep.CLICommand, "super-secret") {
		t.Fatalf("CLI command leaked credentials: %q", rep.CLICommand)
	}
	// Route uses repo/subjectCommit path segments; extract the query directly.
	_, rawQuery, ok := strings.Cut(rep.Route, "?")
	if !ok {
		t.Fatalf("route missing query: %q", rep.Route)
	}
	routeQ, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatalf("parse route query: %v", err)
	}
	if routeQ.Get("snapshot") != rep.FindingsSnapshot {
		t.Fatalf("route snapshot = %q, want %q", routeQ.Get("snapshot"), rep.FindingsSnapshot)
	}
	if routeQ.Get("job") != out.Focus.JobID || routeQ.Get("pipeline") != out.Focus.Pipeline {
		t.Fatalf("route focus = job %q pipeline %q, want %q/%q", routeQ.Get("job"), routeQ.Get("pipeline"), out.Focus.JobID, out.Focus.Pipeline)
	}
	// A malformed/credential-bearing Host never enters the generated command.
	req2 := httptest.NewRequest(http.MethodGet, path, nil)
	req2.Host = "alice:secret@127.0.0.1:14242"
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("journey with unsafe host status = %d", rr2.Code)
	}
	var unsafeHost client.DatasetJourney
	if err := json.Unmarshal(rr2.Body.Bytes(), &unsafeHost); err != nil {
		t.Fatalf("decode unsafe host journey: %v", err)
	}
	if unsafeHost.Reproducible == nil || strings.Contains(unsafeHost.Reproducible.CLICommand, "--addr") {
		t.Fatalf("unsafe connection address entered generated command: %q", unsafeHost.Reproducible.CLICommand)
	}
}

func summaryThreeQuestionStages() []client.DatasetJourneyStage {
	return []client.DatasetJourneyStage{
		{Key: client.DatasetJourneyStageDataset, Order: 1, Label: "Dataset", Status: client.DatasetJourneyStatusOK, Summary: "2 files",
			Counts: map[string]int64{"files": 2, "bytes": 10}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}, Truncated: false},
		{Key: client.DatasetJourneyStageRevision, Order: 2, Label: "Revision", Status: client.DatasetJourneyStatusOK, Summary: "commit", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStageJob, Order: 3, Label: "Job", Status: client.DatasetJourneyStatusOK, Summary: "1 producer job(s): success=1 failed/killed=0",
			Counts:  map[string]int64{"producers": 1, "success": 1},
			Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStageInputs, Order: 4, Label: "Inputs", Status: client.DatasetJourneyStatusOK, Summary: "inputs", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStagePipeline, Order: 5, Label: "Pipeline", Status: client.DatasetJourneyStatusOK, Summary: "pipeline", Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
		{Key: client.DatasetJourneyStageQuality, Order: 6, Label: "Quality", Status: client.DatasetJourneyStatusOK, Summary: "quality outcome passed",
			Counts: map[string]int64{"quarantined": 0}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{},
			Links: []client.DatasetJourneyLink{{Rel: "quality", Href: "#/datasets/data/2222/quality", Mode: client.DatasetJourneyLinkModeSnapshot}}},
		{Key: client.DatasetJourneyStageComparison, Order: 7, Label: "Comparison", Status: client.DatasetJourneyStatusOK, Summary: "comparison",
			Counts: map[string]int64{"changedFiles": 3}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{},
			Links: []client.DatasetJourneyLink{{Rel: "compare", Href: "#/datasets/data/2222/compare?base=1111", Mode: client.DatasetJourneyLinkModeSnapshot}}},
		{Key: client.DatasetJourneyStagePromotion, Order: 8, Label: "Promotion", Status: client.DatasetJourneyStatusOK, Summary: "destination data@prod: applyable=true blocking=0 warnings=0",
			Counts: map[string]int64{"blocking": 0, "warnings": 0, "applyable": 1}, Reasons: []client.DatasetJourneyReason{}, Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{},
			Links: []client.DatasetJourneyLink{{Rel: "promote", Href: "#/datasets/data/2222/promote", Mode: client.DatasetJourneyLinkModeSnapshot}}},
		{Key: client.DatasetJourneyStageRecoveryRollback, Order: 9, Label: "Recovery", Status: client.DatasetJourneyStatusNotApplicable, Summary: "recovery",
			Counts: map[string]int64{}, Reasons: []client.DatasetJourneyReason{{Code: "no_recovery_action", Blocking: false, Message: "no failed/killed producer and no rollback candidate exist"}},
			Gaps: []client.DatasetGap{}, Evidence: []client.DatasetJourneyEvidence{}, Links: []client.DatasetJourneyLink{}},
	}
}

func summaryThreeQuestionDoc(stages []client.DatasetJourneyStage) client.DatasetJourney {
	return client.DatasetJourney{
		SchemaVersion: client.DatasetJourneySchemaVersion,
		Subject:       client.DatasetRevisionRef{Repo: "data", Ref: "master", Commit: "2222222222222222"},
		Base:          &client.DatasetRevisionRef{Repo: "data", Ref: "main", Commit: "1111111111111111"},
		Destination:   &client.DatasetJourneyDestination{Repo: "data", Ref: "data@prod", Commit: "3333333333333333"},
		Stages:        stages, Gaps: []client.DatasetGap{}, Complete: true,
	}
}

func TestDatasetJourneyThreeQuestionAssessmentMatchesStages(t *testing.T) {
	// Successful execution with failed quality: execution stays succeeded, the
	// quality result is a finding (not missing evidence), promotion is blocked.
	stages := summaryThreeQuestionStages()
	stages[5].Status = client.DatasetJourneyStatusBlocked
	stages[5].Counts["quarantined"] = 1
	stages[5].Reasons = []client.DatasetJourneyReason{{Code: "quality_failed", Blocking: true, Message: "quality reports failed"}}
	stages[7].Status = client.DatasetJourneyStatusBlocked
	stages[7].Counts = map[string]int64{"blocking": 2, "warnings": 0}
	stages[7].Reasons = []client.DatasetJourneyReason{{Code: "promotion_blocked", Blocking: true, Message: "destination promotion plan is not applyable (2 blocking check(s))"}}
	doc := summaryThreeQuestionDoc(stages)
	summary := investigation.SummaryFor(&doc, "failed", investigation.SummaryFacts{CostAvailable: true})
	if summary.Execution.Status != client.DatasetJourneyExecutionSucceeded || !summary.Execution.Succeeded ||
		summary.Execution.FailedJobs != 0 || summary.Execution.SucceededJobs != 1 {
		t.Fatalf("failed quality must not turn successful execution into failed: %+v", summary.Execution)
	}
	if summary.Promotion.Status != client.DatasetJourneyPromotionBlocked || summary.Promotion.Blocking != 2 ||
		summary.Promotion.Destination != "data@prod" {
		t.Fatalf("promotion = %+v, want blocked under destination policy", summary.Promotion)
	}
	if summary.Promotion.Reasons[0].Code != "promotion_blocked" || summary.Promotion.Reasons[0].Message != stages[7].Reasons[0].Message {
		t.Fatalf("promotion reasons not copied from stage: %+v", summary.Promotion.Reasons)
	}
	if summary.Evidence.Status != client.DatasetJourneyEvidenceComplete || !summary.Evidence.Complete ||
		!summary.Evidence.CostAvailable || !summary.Evidence.QualityPolicyConfigured || len(summary.Evidence.Items) != 0 {
		t.Fatalf("failed quality with complete evidence must stay evidence-complete: %+v", summary.Evidence)
	}

	// Missing optional evidence: quality policy not configured and cost
	// estimate unavailable, while execution succeeded. Evidence is explicit and
	// incomplete without changing execution success.
	stages = summaryThreeQuestionStages()
	stages[5].Status = client.DatasetJourneyStatusNotApplicable
	stages[5].Summary = "quality outcome : 0 producer job(s), 0 report(s), 0 contract evaluation(s)"
	stages[5].Reasons = []client.DatasetJourneyReason{{Code: "no_quality_policy", Blocking: false, Message: "no quality policy, contract, or producer quality evidence applies"}}
	doc = summaryThreeQuestionDoc(stages)
	summary = investigation.SummaryFor(&doc, "", investigation.SummaryFacts{CostAvailable: false, CostReason: "1 producer job(s) have no measured usage for a cost estimate"})
	if summary.Execution.Status != client.DatasetJourneyExecutionSucceeded {
		t.Fatalf("execution = %+v, want succeeded", summary.Execution)
	}
	if summary.Promotion.Status != client.DatasetJourneyPromotionEligible {
		t.Fatalf("promotion = %+v, want eligible", summary.Promotion)
	}
	if summary.Evidence.Status != client.DatasetJourneyEvidenceIncomplete || summary.Evidence.Complete ||
		summary.Evidence.QualityPolicyConfigured || summary.Evidence.CostAvailable {
		t.Fatalf("evidence = %+v, want explicit incomplete/not configured/cost unavailable", summary.Evidence)
	}
	items := map[string]client.DatasetJourneySummaryEvidenceItem{}
	for _, it := range summary.Evidence.Items {
		items[it.Code] = it
	}
	if _, ok := items["quality_policy_not_configured"]; !ok {
		t.Fatalf("missing quality policy item: %+v", summary.Evidence.Items)
	}
	if cost, ok := items["cost_estimate_unavailable"]; !ok || !strings.Contains(cost.Message, "no measured usage") {
		t.Fatalf("missing cost unavailable item: %+v", summary.Evidence.Items)
	}
	if !strings.Contains(summary.Evidence.Message, "Quality policy not configured") || !strings.Contains(summary.Evidence.Message, "Cost estimate unavailable") {
		t.Fatalf("evidence message not explicit: %q", summary.Evidence.Message)
	}

	// Failed execution, unknown promotion, quality unavailable, gap, and
	// truncation all remain explicit and are not presented as complete.
	stages = summaryThreeQuestionStages()
	stages[2].Status = client.DatasetJourneyStatusBlocked
	stages[2].Counts = map[string]int64{"producers": 1, "failure": 1}
	stages[2].Reasons = []client.DatasetJourneyReason{{Code: "producer_job_failed", Blocking: true, Message: "producer job job-1 is failure"}}
	stages[5].Status = client.DatasetJourneyStatusUnknown
	stages[5].Reasons = []client.DatasetJourneyReason{}
	stages[5].Gaps = []client.DatasetGap{{Code: "quality_unavailable", Subject: "2222", Message: "quality evidence is unavailable"}}
	stages[6].Truncated = true
	stages[6].Gaps = []client.DatasetGap{{Code: "comparison_truncated", Subject: "2222", Message: "comparison hit a bound"}}
	stages[7].Status = client.DatasetJourneyStatusUnknown
	stages[7].Counts = map[string]int64{}
	stages[7].Reasons = []client.DatasetJourneyReason{}
	stages[7].Gaps = []client.DatasetGap{{Code: "promotion_plan_unavailable", Subject: "data@prod", Message: "destination promotion plan is unavailable"}}
	doc = summaryThreeQuestionDoc(stages)
	doc.Gaps = []client.DatasetGap{
		{Code: "quality_unavailable", Subject: "2222", Message: "quality evidence is unavailable"},
		{Code: "comparison_truncated", Subject: "2222", Message: "comparison hit a bound"},
		{Code: "promotion_plan_unavailable", Subject: "data@prod", Message: "destination promotion plan is unavailable"},
	}
	doc.Truncated = true
	doc.Complete = false
	summary = investigation.SummaryFor(&doc, "", investigation.SummaryFacts{CostAvailable: true})
	if summary.Execution.Status != client.DatasetJourneyExecutionFailed || summary.Execution.Succeeded ||
		summary.Execution.FailedJobs != 1 || len(summary.Execution.Reasons) != 1 {
		t.Fatalf("execution = %+v, want failed with stage reason", summary.Execution)
	}
	if summary.Promotion.Status != client.DatasetJourneyPromotionUnknown || len(summary.Promotion.Gaps) != 1 {
		t.Fatalf("promotion = %+v, want unknown with gap", summary.Promotion)
	}
	if summary.Evidence.Status != client.DatasetJourneyEvidenceIncomplete || summary.Evidence.Complete ||
		summary.Evidence.Gaps != 3 || !summary.Evidence.Truncated {
		t.Fatalf("evidence = %+v, want incomplete with gaps/truncation", summary.Evidence)
	}
	codes := map[string]bool{}
	for _, it := range summary.Evidence.Items {
		codes[it.Code] = true
	}
	for _, want := range []string{"quality_evidence_unavailable", "quality_unavailable", "comparison_truncated", "promotion_plan_unavailable", "evidence_truncated"} {
		if !codes[want] {
			t.Fatalf("evidence items missing %s: %+v", want, summary.Evidence.Items)
		}
	}

	// No evidence => no fabricated quality policy/cost claims; execution and
	// promotion map not-applicable stages honestly rather than claiming ok.
	stages = summaryThreeQuestionStages()
	for i := range stages {
		stages[i].Status = client.DatasetJourneyStatusNotApplicable
		stages[i].Reasons = []client.DatasetJourneyReason{}
		stages[i].Gaps = []client.DatasetGap{}
		stages[i].Counts = map[string]int64{}
		stages[i].Summary = ""
	}
	doc = summaryThreeQuestionDoc(stages)
	doc.Base = nil
	doc.Complete = false
	doc.Gaps = []client.DatasetGap{{Code: "assessment_unavailable", Subject: "2222", Message: "assessment evidence is unavailable"}}
	summary = investigation.SummaryFor(&doc, "", investigation.SummaryFacts{CostAvailable: false})
	if summary.Execution.Status != client.DatasetJourneyExecutionNotApplicable || summary.Execution.Succeeded {
		t.Fatalf("not-applicable execution = %+v", summary.Execution)
	}
	if summary.Promotion.Status != client.DatasetJourneyPromotionUnknown {
		t.Fatalf("not-applicable promotion = %+v, want unknown", summary.Promotion)
	}
	if summary.Evidence.Status != client.DatasetJourneyEvidenceIncomplete {
		t.Fatalf("not-applicable evidence = %+v", summary.Evidence)
	}
}

func TestDatasetJourneySummaryThreeQuestionMatchesLiveFixtureStages(t *testing.T) {
	_, h, c1, _ := datasetPagesFixture(t)
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &out); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if out.Summary == nil {
		t.Fatal("summary missing")
	}
	byKey := journeyStagesByKey(out)
	job := byKey[client.DatasetJourneyStageJob]
	if out.Summary.Execution.Reasons == nil || out.Summary.Execution.Gaps == nil ||
		out.Summary.Promotion.Reasons == nil || out.Summary.Promotion.Gaps == nil ||
		out.Summary.Evidence.Items == nil {
		t.Fatalf("three-question arrays must be non-nil: %+v", out.Summary)
	}
	if out.Summary.Execution.Producers != job.Counts["producers"] ||
		out.Summary.Execution.SucceededJobs != job.Counts["success"] ||
		len(out.Summary.Execution.Reasons) != len(job.Reasons) {
		t.Fatalf("execution %+v does not match job stage %+v", out.Summary.Execution, job)
	}
	promoStage := byKey[client.DatasetJourneyStagePromotion]
	if out.Summary.Promotion.Blocking != promoStage.Counts["blocking"] ||
		len(out.Summary.Promotion.Reasons) != len(promoStage.Reasons) {
		t.Fatalf("promotion %+v does not match promotion stage %+v", out.Summary.Promotion, promoStage)
	}
	switch promoStage.Status {
	case client.DatasetJourneyStatusOK, client.DatasetJourneyStatusAttention:
		if out.Summary.Promotion.Status != client.DatasetJourneyPromotionEligible {
			t.Fatalf("promotion status = %q for stage status %q", out.Summary.Promotion.Status, promoStage.Status)
		}
	case client.DatasetJourneyStatusBlocked:
		if out.Summary.Promotion.Status != client.DatasetJourneyPromotionBlocked {
			t.Fatalf("promotion status = %q for blocked stage", out.Summary.Promotion.Status)
		}
	}
	if out.Summary.Evidence.Gaps != len(out.Gaps) || out.Summary.Evidence.Truncated != out.Truncated {
		t.Fatalf("evidence rollup %+v does not match journey gaps=%d truncated=%t", out.Summary.Evidence, len(out.Gaps), out.Truncated)
	}
	if out.Summary.Evidence.Complete != (len(out.Summary.Evidence.Items) == 0) {
		t.Fatalf("evidence complete flag contradicts items: %+v", out.Summary.Evidence)
	}
}

func TestDatasetJourneyIncidentSummaryContentUnknownsStalenessAndPinnedLink(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
		t.Fatalf("create staging: %v", err)
	}
	path := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID + "&destination=data@staging"
	var first client.DatasetJourney
	if code := datasetTestGet(t, h, path, &first); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if first.IncidentSummary == nil || strings.TrimSpace(first.IncidentSummary.Text) == "" {
		t.Fatal("incident summary missing")
	}
	inc := *first.IncidentSummary
	if first.Reproducible == nil || inc.InvestigationLink != "http://example.com/"+first.Reproducible.Route {
		t.Fatalf("incident link = %q, reusable route = %+v", inc.InvestigationLink, first.Reproducible)
	}
	if !inc.SnapshotAvailable || inc.FindingsSnapshot != first.Reproducible.FindingsSnapshot ||
		inc.SnapshotStatus != "available" {
		t.Fatalf("incident snapshot availability = %+v", inc)
	}
	text := inc.Text
	for _, want := range []string{
		"Sandman incident investigation summary",
		"Dataset: data@master at commit " + c2.ID,
		"Execution: succeeded — producer job execution succeeded",
		"Cause: ",
		"Output: data@" + c2.ID,
		"Promotion: ",
		"Parent revision: data at commit ",
		"Evidence: ",
		"Investigation link: http://example.com/" + first.Reproducible.Route,
		"Snapshot: available (findings snapshot " + first.Reproducible.FindingsSnapshot + ")",
		"no actions were inferred",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("incident text missing %q:\n%s", want, text)
		}
	}
	if inc.Cause != first.IncidentSummary.Cause || inc.Evidence != first.IncidentSummary.Evidence {
		t.Fatalf("incident structured fields inconsistent: %+v", inc)
	}
	for _, forbidden := range []string{"sandman promote", "sandman rollback", "restart", "retry now", "TODO"} {
		if strings.Contains(strings.ToLower(text), forbidden) {
			t.Fatalf("incident text fabricated action %q:\n%s", forbidden, text)
		}
	}

	// Advance the live destination: the pinned investigation link, snapshot,
	// and historical incident facts stay stable; live destination is explicit.
	moved := client.Commit{}
	d.setJourneyStageHook(func(stage string) {
		if stage == "plan" {
			moved = datasetTestCommit(t, d, "data", "staging", map[string]string{"a.txt": "one", "d.txt": "four"}, nil, nil)
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })
	var afterMove client.DatasetJourney
	if code := datasetTestGet(t, h, path+"&snapshot="+first.Reproducible.FindingsSnapshot, &afterMove); code != http.StatusOK {
		t.Fatalf("after move status = %d", code)
	}
	if moved.ID == "" || afterMove.IncidentSummary == nil {
		t.Fatalf("moved=%+v incident=%+v", moved, afterMove.IncidentSummary)
	}
	ainc := *afterMove.IncidentSummary
	if ainc.InvestigationLink != inc.InvestigationLink || ainc.FindingsSnapshot != inc.FindingsSnapshot ||
		ainc.Execution != inc.Execution || ainc.Cause != inc.Cause || ainc.Output != inc.Output || ainc.Base != inc.Base || ainc.BaseRelationship != inc.BaseRelationship || ainc.BaseLabel != inc.BaseLabel {
		t.Fatalf("live destination movement mutated pinned incident summary:\nbefore=%+v\nafter=%+v", inc, ainc)
	}
	if ainc.SnapshotStatus != "available; matches shared snapshot" {
		t.Fatalf("incident snapshot status after move = %q", ainc.SnapshotStatus)
	}
	if !strings.Contains(ainc.Promotion, "live destination data@staging changed") {
		t.Fatalf("incident promotion missing live destination staleness: %q", ainc.Promotion)
	}
	if ainc.Text == inc.Text {
		t.Fatal("incident text should surface live destination movement explicitly")
	}

	// A mismatched shared snapshot is explicit, never presented as matching.
	mismatchPath := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID + "&destination=data@staging&snapshot=deadbeef"
	var mismatched client.DatasetJourney
	if code := datasetTestGet(t, h, mismatchPath, &mismatched); code != http.StatusOK {
		t.Fatalf("mismatch status = %d", code)
	}
	if mismatched.IncidentSummary == nil || mismatched.IncidentSummary.SnapshotStatus != "available; differs from shared snapshot" ||
		!strings.Contains(mismatched.IncidentSummary.Text, "differs from shared snapshot") {
		t.Fatalf("mismatched incident snapshot not explicit: %+v", mismatched.IncidentSummary)
	}

	// Unknown/gap evidence and missing reproducible/base identity stay explicit.
	missing := investigation.IncidentSummaryFor(&client.DatasetJourney{
		SchemaVersion: client.DatasetJourneySchemaVersion,
		Subject:       client.DatasetRevisionRef{Repo: "data", Ref: "master", Commit: "2222222222222222"},
		Stages:        []client.DatasetJourneyStage{{Key: client.DatasetJourneyStageJob, Status: client.DatasetJourneyStatusUnknown, Summary: "producer evidence is unavailable"}},
		Gaps:          []client.DatasetGap{{Code: "provenance_unavailable", Subject: "2222222222222222", Message: "producer provenance evidence is unavailable"}},
		Complete:      false,
		Summary: &client.DatasetJourneySummary{
			Execution: client.DatasetJourneySummaryExecution{Status: client.DatasetJourneyExecutionUnknown, Message: "producer provenance evidence is unavailable"},
			Promotion: client.DatasetJourneySummaryPromotion{Status: client.DatasetJourneyPromotionUnknown, Message: "destination promotion policy evidence is unavailable"},
			Evidence:  client.DatasetJourneySummaryEvidence{Status: client.DatasetJourneyEvidenceIncomplete, Message: "evidence incomplete: Evidence gap (provenance_unavailable)"},
		},
	})
	if missing == nil {
		t.Fatal("missing incident summary nil")
	}
	for _, want := range []string{
		"Execution: unknown — producer provenance evidence is unavailable",
		"Cause: unknown: producer provenance evidence is unavailable",
		"Promotion: unknown — destination promotion policy evidence is unavailable",
		"Comparison base: none resolved",
		"Evidence: incomplete — Evidence gap (provenance_unavailable)",
		"Investigation link: unavailable",
		"Snapshot: unavailable (findings snapshot is unavailable)",
	} {
		if !strings.Contains(missing.Text, want) {
			t.Fatalf("unknown/gap incident text missing %q:\n%s", want, missing.Text)
		}
	}
	if missing.SnapshotAvailable || missing.InvestigationLink != "unavailable" {
		t.Fatalf("missing shadow fields = %+v", missing)
	}
}

func TestDatasetJourneySummaryAssessmentPreservesStageKeysAndSnapshotParity(t *testing.T) {
	d, h, c1, _ := datasetPagesFixture(t)
	path := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if out.Reproducible == nil || out.Summary == nil || out.IncidentSummary == nil {
		t.Fatalf("missing additive projections: summary=%v reproducible=%v incident=%v", out.Summary != nil, out.Reproducible != nil, out.IncidentSummary != nil)
	}
	params := journeyParams{repo: "data", ref: "master", base: c1.ID, destination: "data@master", jobsLimit: 100, evaluationsLimit: 20, maxFiles: 50, maxRows: 500, maxBytes: 1048576}
	ctx, err := d.resolveJourneyContext(params)
	if err != nil {
		t.Fatalf("resolve context: %v", err)
	}
	state, err := d.buildJourneyState(ctx, params)
	if err != nil {
		t.Fatalf("build state: %v", err)
	}
	if got := journeyFindingsSnapshot(&out, state.limits); got != out.Reproducible.FindingsSnapshot {
		t.Fatalf("findings snapshot parity mismatch: %s vs %s", got, out.Reproducible.FindingsSnapshot)
	}
	// Adding/changing the presentation summary and incident summary must never
	// mutate the historical findings snapshot or stage keys.
	mutated := out
	mutated.Summary = &client.DatasetJourneySummary{Headline: "changed presentation", Outcome: client.DatasetJourneyStatusBlocked}
	mutated.IncidentSummary = &client.DatasetJourneyIncidentSummary{Text: "changed text"}
	if got := journeyFindingsSnapshot(&mutated, state.limits); got != out.Reproducible.FindingsSnapshot {
		t.Fatalf("presentation projection changed findings snapshot: %s vs %s", got, out.Reproducible.FindingsSnapshot)
	}
	keys := make([]string, 0, len(out.Stages))
	for _, st := range out.Stages {
		keys = append(keys, st.Key)
	}
	wantKeys := []string{"dataset", "revision", "job", "inputs", "pipeline", "quality", "comparison", "promotion", "recovery_rollback"}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Fatalf("stage keys changed: %v", keys)
	}
	// Historical snapshot parity between repeated requests including summary,
	// incident text, and reproducible identity.
	var again client.DatasetJourney
	if code := datasetTestGet(t, h, path, &again); code != http.StatusOK {
		t.Fatalf("repeat journey status = %d", code)
	}
	if !reflect.DeepEqual(out.Summary, again.Summary) || !reflect.DeepEqual(out.IncidentSummary, again.IncidentSummary) ||
		out.Reproducible.FindingsSnapshot != again.Reproducible.FindingsSnapshot {
		t.Fatalf("summary/incident/snapshot not deterministic across repeats")
	}
}

func TestDatasetJourneySummaryFactsForCompareCostAvailability(t *testing.T) {
	compare := client.RevisionComparison{}
	compare.Answers.Cost.Head = client.RevisionComparisonCostSide{Complete: true, Estimate: client.CostBreakdown{Total: client.CostLine{Available: true}}}
	if facts := investigation.SummaryFactsForCompare(compare); !facts.CostAvailable || facts.CostReason != "" {
		t.Fatalf("complete cost facts = %+v", facts)
	}
	compare.Answers.Cost.Head = client.RevisionComparisonCostSide{
		Complete: true, Estimate: client.CostBreakdown{Total: client.CostLine{Available: false, Reason: "incomplete_estimate"}},
		MissingUsageJobs: []string{"job-1"},
	}
	facts := investigation.SummaryFactsForCompare(compare)
	if facts.CostAvailable || !strings.Contains(facts.CostReason, "no measured usage") {
		t.Fatalf("missing usage cost facts = %+v", facts)
	}
	compare.Answers.Cost.Head = client.RevisionComparisonCostSide{
		Complete:             false,
		UnavailableProducers: []client.RevisionComparisonCostUnavailable{{Kind: "job", ID: "job-2", Reason: "usage_not_recorded"}},
	}
	facts = investigation.SummaryFactsForCompare(compare)
	if facts.CostAvailable || !strings.Contains(facts.CostReason, "usage_not_recorded") {
		t.Fatalf("unavailable producer cost facts = %+v", facts)
	}
}

// TestDatasetJourneyManualRevisionIncidentCauseIsLimitation reproduces the
// manual-revision regression: missing optional quality evidence must be an
// explicit evidence limitation, never presented as an incident cause, and the
// evidence-incomplete phrase must not be repeated.
func TestDatasetJourneyManualRevisionIncidentCauseIsLimitation(t *testing.T) {
	d := newExplainTestDaemon(t)
	c := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "one"}, nil, nil)
	mux := http.NewServeMux()
	d.registerDatasetPageRoutes(mux)
	h := http.Handler(mux)
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref="+c.ID, &out); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if out.Summary == nil || out.Summary.Execution.Status != client.DatasetJourneyExecutionNotApplicable {
		t.Fatalf("manual summary execution = %+v", out.Summary)
	}
	inc := out.IncidentSummary
	if inc == nil {
		t.Fatal("manual incident summary missing")
	}
	if inc.CauseKind != client.DatasetJourneyCauseNone || inc.Cause != "no execution failure identified" {
		t.Fatalf("manual cause = kind %q text %q, want none/no execution failure identified", inc.CauseKind, inc.Cause)
	}
	if strings.Contains(strings.ToLower(inc.Cause), "quality") {
		t.Fatalf("manual cause presented quality evidence as cause: %q", inc.Cause)
	}
	if len(inc.Limitations) == 0 {
		t.Fatal("manual incident limitations missing")
	}
	var qualityLimitation bool
	for _, l := range inc.Limitations {
		if strings.Contains(l, "Quality policy") {
			qualityLimitation = true
		}
	}
	if !qualityLimitation {
		t.Fatalf("manual limitations = %v, want quality policy limitation", inc.Limitations)
	}
	if strings.Count(strings.ToLower(inc.Text), "evidence incomplete") != 0 {
		t.Fatalf("incident text repeats evidence-incomplete phrasing:\n%s", inc.Text)
	}
	if !strings.Contains(inc.Text, "Cause: no execution failure identified") ||
		!strings.Contains(inc.Text, "Limitations: ") {
		t.Fatalf("manual incident text missing cause/limitations lines:\n%s", inc.Text)
	}
}

// TestDatasetJourneyIncidentCauseMatrix encodes cause vs blocked-explanation
// vs evidence-limitation semantics across execution failure, quality failure,
// promotion block, successful execution, manual/no producer, missing history,
// and missing optional evidence.
func TestDatasetJourneyIncidentCauseMatrix(t *testing.T) {
	makeIncident := func(mutate func([]client.DatasetJourneyStage), qualityOutcome string, facts investigation.SummaryFacts) *client.DatasetJourneyIncidentSummary {
		stages := summaryThreeQuestionStages()
		mutate(stages)
		doc := summaryThreeQuestionDoc(stages)
		doc.Gaps = []client.DatasetGap{}
		for _, st := range stages {
			doc.Gaps = append(doc.Gaps, st.Gaps...)
		}
		summary := investigation.SummaryFor(&doc, qualityOutcome, facts)
		doc.Summary = &summary
		return investigation.IncidentSummaryFor(&doc)
	}
	const costReason = "1 producer job(s) have no measured usage for a cost estimate"

	t.Run("execution failure", func(t *testing.T) {
		inc := makeIncident(func(st []client.DatasetJourneyStage) {
			st[2].Status = client.DatasetJourneyStatusBlocked
			st[2].Counts = map[string]int64{"producers": 1, "failure": 1}
			st[2].Reasons = []client.DatasetJourneyReason{{Code: "producer_job_failed", Blocking: true, Message: "producer job job-1 is failure"}}
		}, "", investigation.SummaryFacts{CostAvailable: true})
		if inc.CauseKind != client.DatasetJourneyCauseExecutionFailed || !strings.Contains(inc.Cause, "producer_job_failed") {
			t.Fatalf("cause = %q kind=%q", inc.Cause, inc.CauseKind)
		}
	})
	t.Run("quality failure", func(t *testing.T) {
		inc := makeIncident(func(st []client.DatasetJourneyStage) {
			st[5].Status = client.DatasetJourneyStatusBlocked
			st[5].Reasons = []client.DatasetJourneyReason{{Code: "quality_failed", Blocking: true, Message: "quality reports or contract evaluations failed"}}
		}, "failed", investigation.SummaryFacts{CostAvailable: true})
		if inc.CauseKind != client.DatasetJourneyCauseQualityFailed || !strings.Contains(inc.Cause, "quality_failed") {
			t.Fatalf("cause = %q kind=%q", inc.Cause, inc.CauseKind)
		}
	})
	t.Run("promotion blocked explanation", func(t *testing.T) {
		inc := makeIncident(func(st []client.DatasetJourneyStage) {
			st[7].Status = client.DatasetJourneyStatusBlocked
			st[7].Counts = map[string]int64{"blocking": 1}
			st[7].Reasons = []client.DatasetJourneyReason{{Code: "promotion_blocked", Blocking: true, Message: "destination promotion plan is not applyable (1 blocking check(s))"}}
		}, "passed", investigation.SummaryFacts{CostAvailable: true})
		if inc.CauseKind != client.DatasetJourneyCausePromotionBlocked || !strings.Contains(inc.Cause, "promotion_blocked") {
			t.Fatalf("cause = %q kind=%q", inc.Cause, inc.CauseKind)
		}
	})
	t.Run("successful execution with missing optional evidence", func(t *testing.T) {
		inc := makeIncident(func(st []client.DatasetJourneyStage) {
			st[5].Status = client.DatasetJourneyStatusNotApplicable
			st[5].Reasons = []client.DatasetJourneyReason{{Code: "no_quality_policy", Blocking: false, Message: "no quality policy, contract, or producer quality evidence applies"}}
		}, "", investigation.SummaryFacts{CostAvailable: false, CostReason: costReason})
		if inc.CauseKind != client.DatasetJourneyCauseNone || inc.Cause != "no execution failure identified" {
			t.Fatalf("cause = %q kind=%q", inc.Cause, inc.CauseKind)
		}
		limits := strings.Join(inc.Limitations, "; ")
		if !strings.Contains(limits, "Quality policy not configured") || !strings.Contains(limits, "Cost estimate unavailable") {
			t.Fatalf("limitations = %v", inc.Limitations)
		}
		if strings.Contains(strings.ToLower(inc.Cause), "quality") || strings.Contains(strings.ToLower(inc.Cause), "evidence") {
			t.Fatalf("optional evidence leaked into cause: %q", inc.Cause)
		}
		if strings.Contains(inc.Text, "Evidence: incomplete — evidence incomplete") || strings.Contains(inc.Text, "evidence complete:") {
			t.Fatalf("evidence phrasing repeated:\n%s", inc.Text)
		}
		if !strings.Contains(inc.Text, "Cause: no execution failure identified") ||
			!strings.Contains(inc.Text, "Limitations: Quality policy not configured; Cost estimate unavailable") {
			t.Fatalf("clean cause/limitations wording missing:\n%s", inc.Text)
		}
	})
	t.Run("manual no producer", func(t *testing.T) {
		inc := makeIncident(func(st []client.DatasetJourneyStage) {
			for i := range st {
				st[i].Status = client.DatasetJourneyStatusNotApplicable
				st[i].Reasons = []client.DatasetJourneyReason{}
				st[i].Counts = map[string]int64{}
				st[i].Summary = ""
				st[i].Gaps = []client.DatasetGap{}
			}
			st[2].Reasons = []client.DatasetJourneyReason{{Code: "no_producer_job", Blocking: false, Message: "revision has no managed producing job"}}
			st[5].Reasons = []client.DatasetJourneyReason{{Code: "no_quality_policy", Blocking: false, Message: "no quality policy, contract, or producer quality evidence applies"}}
		}, "", investigation.SummaryFacts{CostAvailable: false, CostReason: costReason})
		if inc.CauseKind != client.DatasetJourneyCauseNone || inc.Cause != "no execution failure identified" {
			t.Fatalf("manual cause = %q kind=%q", inc.Cause, inc.CauseKind)
		}
		if !strings.Contains(strings.Join(inc.Limitations, "; "), "Quality policy not configured") {
			t.Fatalf("manual limitations = %v", inc.Limitations)
		}
	})
	t.Run("missing history unknown", func(t *testing.T) {
		inc := makeIncident(func(st []client.DatasetJourneyStage) {
			st[2].Status = client.DatasetJourneyStatusUnknown
			st[2].Counts = map[string]int64{}
			st[2].Gaps = []client.DatasetGap{{Code: "provenance_unavailable", Subject: "2222222222222222", Message: "producer provenance evidence is unavailable"}}
		}, "", investigation.SummaryFacts{CostAvailable: true})
		// The stage gap makes the execution unknown; the cause stays unknown
		// and the gap is also an explicit evidence limitation.
		if inc.CauseKind != client.DatasetJourneyCauseUnknown || !strings.HasPrefix(inc.Cause, "unknown:") {
			t.Fatalf("unknown cause = %q kind=%q", inc.Cause, inc.CauseKind)
		}
		if !strings.Contains(strings.Join(inc.Limitations, "; "), "Evidence gap (provenance_unavailable)") {
			t.Fatalf("unknown limitations = %v", inc.Limitations)
		}
	})
}
