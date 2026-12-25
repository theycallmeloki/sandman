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
	cleanSummary := journeySummaryFor(&clean, "passed")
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
	summary := journeySummaryFor(&d, "failed")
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
	summary = journeySummaryFor(&d, "passed")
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
	summary = journeySummaryFor(&attentionDoc, "warned")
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
	summary = journeySummaryFor(&d, "")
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
	summary := journeySummaryFor(&out, "passed")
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
