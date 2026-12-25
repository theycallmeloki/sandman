package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

func TestDatasetJourneyAggregatesNineStagesDeterministically(t *testing.T) {
	_, h, c1, c2 := datasetPagesFixture(t)

	var out client.DatasetJourney
	code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &out)
	if code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if out.SchemaVersion != client.DatasetJourneySchemaVersion {
		t.Fatalf("schemaVersion = %d", out.SchemaVersion)
	}
	if out.Subject.Repo != "data" || out.Subject.Commit != c2.ID || out.Subject.Branch != "master" {
		t.Fatalf("subject = %+v", out.Subject)
	}
	if out.Base == nil || out.Base.Commit != c1.ID {
		t.Fatalf("base = %+v", out.Base)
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
	if len(out.Stages) != len(wantKeys) {
		t.Fatalf("stages = %d, want %d", len(out.Stages), len(wantKeys))
	}
	for i, want := range wantKeys {
		st := out.Stages[i]
		if st.Key != want || st.Order != i+1 {
			t.Fatalf("stage[%d] = %s/%d, want %s/%d", i, st.Key, st.Order, want, i+1)
		}
		if st.Label == "" || st.Summary == "" {
			t.Fatalf("stage %s missing label/summary: %+v", st.Key, st)
		}
		if st.Counts == nil || st.Reasons == nil || st.Gaps == nil || st.Evidence == nil || st.Links == nil {
			t.Fatalf("stage %s has nil collection: %+v", st.Key, st)
		}
		switch st.Status {
		case client.DatasetJourneyStatusBlocked, client.DatasetJourneyStatusUnknown,
			client.DatasetJourneyStatusNotApplicable, client.DatasetJourneyStatusAttention,
			client.DatasetJourneyStatusOK:
		default:
			t.Fatalf("stage %s has invalid status %q", st.Key, st.Status)
		}
		for _, e := range st.Evidence {
			if e.Kind == "" || e.ID == "" || !strings.HasPrefix(e.Target, "/api/v1/") {
				t.Fatalf("stage %s evidence invalid: %+v", st.Key, e)
			}
		}
		for _, l := range st.Links {
			if l.Rel == "" || l.Label == "" || !strings.HasPrefix(l.Href, "#/") {
				t.Fatalf("stage %s link invalid: %+v", st.Key, l)
			}
		}
	}
	byKey := map[string]client.DatasetJourneyStage{}
	for _, st := range out.Stages {
		byKey[st.Key] = st
	}
	if byKey[client.DatasetJourneyStageDataset].Status != client.DatasetJourneyStatusOK {
		t.Fatalf("dataset stage = %+v", byKey[client.DatasetJourneyStageDataset])
	}
	if byKey[client.DatasetJourneyStageDataset].Counts["files"] != 2 {
		t.Fatalf("dataset stage counts = %v", byKey[client.DatasetJourneyStageDataset].Counts)
	}
	if byKey[client.DatasetJourneyStageQuality].Status != client.DatasetJourneyStatusOK {
		t.Fatalf("quality stage = %+v", byKey[client.DatasetJourneyStageQuality])
	}
	job := byKey[client.DatasetJourneyStageJob]
	if job.Counts["producers"] != 1 {
		t.Fatalf("job stage counts = %v", job.Counts)
	}

	// Repeated requests over unchanged durable state are byte-identical.
	req1 := httptest.NewRequest("GET", "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, nil)
	rr1 := httptest.NewRecorder()
	h.ServeHTTP(rr1, req1)
	req2 := httptest.NewRequest("GET", "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, nil)
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if rr1.Code != http.StatusOK || rr1.Body.String() != rr2.Body.String() {
		t.Fatalf("journey response not deterministic")
	}
}

func TestDatasetJourneyManualCommitFailsClosedNotFabricated(t *testing.T) {
	d := newExplainTestDaemon(t)
	c := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "one"}, nil, nil)
	mux := http.NewServeMux()
	d.registerDatasetPageRoutes(mux)
	h := http.Handler(mux)
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref="+c.ID, &out); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	byKey := map[string]client.DatasetJourneyStage{}
	for _, st := range out.Stages {
		byKey[st.Key] = st
	}
	if got := byKey[client.DatasetJourneyStageJob].Status; got != client.DatasetJourneyStatusNotApplicable {
		t.Fatalf("manual job status = %q, want not_applicable", got)
	}
	if got := byKey[client.DatasetJourneyStageQuality].Status; got != client.DatasetJourneyStatusNotApplicable {
		t.Fatalf("manual quality status = %q, want not_applicable", got)
	}
	if got := byKey[client.DatasetJourneyStageRecoveryRollback].Status; got != client.DatasetJourneyStatusNotApplicable {
		t.Fatalf("manual recovery status = %q, want not_applicable", got)
	}
	if byKey[client.DatasetJourneyStageJob].Status == client.DatasetJourneyStatusOK {
		t.Fatalf("manual commit must not fabricate an ok job stage")
	}
}

func TestDatasetJourneyValidationErrorsAndAuth(t *testing.T) {
	_, h, _, _ := datasetPagesFixture(t)
	cases := []struct {
		path string
		want int
	}{
		{"/api/v1/datasets/journey", http.StatusBadRequest},
		{"/api/v1/datasets/journey?repo=data", http.StatusBadRequest},
		{"/api/v1/datasets/journey?repo=data&ref=master&jobsLimit=-1", http.StatusBadRequest},
		{"/api/v1/datasets/journey?repo=data&ref=master&maxBytes=notanint", http.StatusBadRequest},
		{"/api/v1/datasets/journey?repo=missing&ref=master", http.StatusNotFound},
		{"/api/v1/datasets/journey?repo=data&ref=master&base=other@master", http.StatusBadRequest},
		{"/api/v1/datasets/journey?repo=data&ref=master&job=no-such-job", http.StatusBadRequest},
	}
	for _, tc := range cases {
		if code := datasetTestGet(t, h, tc.path, nil); code != tc.want {
			t.Fatalf("GET %s status = %d, want %d", tc.path, code, tc.want)
		}
	}

	authHandler := basicAuth(authConfig{User: "alice", Password: "s3cret"}, h)
	req := httptest.NewRequest("GET", "/api/v1/datasets/journey?repo=data&ref=master", nil)
	rr := httptest.NewRecorder()
	authHandler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rr.Code)
	}
	req = httptest.NewRequest("GET", "/api/v1/datasets/journey?repo=data&ref=master", nil)
	req.SetBasicAuth("alice", "s3cret")
	rr = httptest.NewRecorder()
	authHandler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d body=%s", rr.Code, rr.Body.String())
	}
	var decoded client.DatasetJourney
	if err := json.Unmarshal(rr.Body.Bytes(), &decoded); err != nil || decoded.SchemaVersion != 1 {
		t.Fatalf("authenticated journey decode: %v", err)
	}
}

func journeyStagesByKey(out client.DatasetJourney) map[string]client.DatasetJourneyStage {
	m := map[string]client.DatasetJourneyStage{}
	for _, st := range out.Stages {
		m[st.Key] = st
	}
	return m
}

func journeyGapCodes(gaps []client.DatasetGap) map[string]bool {
	m := map[string]bool{}
	for _, g := range gaps {
		m[g.Code] = true
	}
	return m
}

func journeyEvidenceIDs(ev []client.DatasetJourneyEvidence) map[string]bool {
	m := map[string]bool{}
	for _, e := range ev {
		m[e.Kind+":"+e.ID] = true
	}
	return m
}

// TestDatasetJourneyBranchAdvanceKeepsResolvedSnapshot is the deterministic
// regression for the mutable-branch-ref re-resolution bug: data@master is
// advanced after the initial journey resolution and before subordinate
// stages. Every fact attributed to the subject must remain pinned to commit A
// (two files, parent base), never mixing in commit B (three files) or
// reporting A as its own parent. Repeating from a fresh fixture is
// deterministic.
func TestDatasetJourneyBranchAdvanceKeepsResolvedSnapshot(t *testing.T) {
	for run := 1; run <= 2; run++ {
		t.Run(fmt.Sprintf("run%d", run), func(t *testing.T) {
			d, h, c1, c2 := datasetPagesFixture(t)
			var advanced client.Commit
			d.setJourneyStageHook(func(stage string) {
				if stage != "resolved" {
					return
				}
				advanced = datasetTestCommit(t, d, "data", "master", map[string]string{
					"a.txt": "one", "b.txt": "two", "c.txt": "three",
				}, nil, []string{c2.ID})
			})
			t.Cleanup(func() { d.setJourneyStageHook(nil) })

			var out client.DatasetJourney
			code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &out)
			if code != http.StatusOK {
				t.Fatalf("journey status = %d", code)
			}
			if advanced.ID == "" || advanced.ID == c2.ID {
				t.Fatalf("hook did not advance master: %+v", advanced)
			}
			if out.Requested == nil || out.Requested.Repo != "data" || out.Requested.Ref != "master" || out.Requested.Base != c1.ID {
				t.Fatalf("requested metadata = %+v", out.Requested)
			}
			if out.Subject.Repo != "data" || out.Subject.Ref != "master" || out.Subject.Commit != c2.ID || out.Subject.Kind != "branch" || out.Subject.Branch != "master" {
				t.Fatalf("subject = %+v", out.Subject)
			}
			if out.Base == nil || out.Base.Commit != c1.ID {
				t.Fatalf("base = %+v", out.Base)
			}
			if out.Destination == nil || out.Destination.Commit != advanced.ID {
				t.Fatalf("destination = %+v", out.Destination)
			}
			if out.Observed == nil || out.Observed.SubjectHead == nil {
				t.Fatalf("observed heads missing: %+v", out.Observed)
			}
			sh := *out.Observed.SubjectHead
			if sh.Repo != "data" || sh.Branch != "master" || sh.Commit != advanced.ID || sh.SnapshotCommit != c2.ID ||
				!sh.Available || !sh.Moved || !sh.ChangedDuringRequest {
				t.Fatalf("subject head observation = %+v", sh)
			}
			if out.Observed.DestinationHead != nil && out.Observed.DestinationHead.Moved {
				t.Fatalf("destination head should match the plan snapshot: %+v", *out.Observed.DestinationHead)
			}
			if out.Navigation == nil || out.Navigation.SubjectCommit != c2.ID || out.Navigation.CurrentHead != advanced.ID ||
				out.Navigation.ComparisonBaseCommit != c1.ID || out.Navigation.RequestedRef != "master" {
				t.Fatalf("navigation identity = %+v", out.Navigation)
			}

			byKey := journeyStagesByKey(out)
			ds := byKey[client.DatasetJourneyStageDataset]
			if ds.Counts["files"] != 2 {
				t.Fatalf("dataset stage files = %v, want 2 from resolved commit %s", ds.Counts, c2.ID)
			}
			if ds.Counts["bytes"] != int64(len("changed")+len("three")) {
				t.Fatalf("dataset stage bytes = %v", ds.Counts)
			}
			dsGaps := journeyGapCodes(ds.Gaps)
			if !dsGaps["current_head_moved"] || !dsGaps["branch_moved_during_request"] {
				t.Fatalf("dataset stage gaps = %v, want current_head_moved and branch_moved_during_request", ds.Gaps)
			}
			if ds.Status == client.DatasetJourneyStatusOK {
				t.Fatalf("dataset stage must not be ok with an explicit branch gap: %+v", ds)
			}
			if !journeyEvidenceIDs(ds.Evidence)["dataset-files:"+c2.ID] {
				t.Fatalf("dataset evidence must target resolved commit %s: %+v", c2.ID, ds.Evidence)
			}
			for _, rel := range []string{"browse", "preview", "history"} {
				lk := journeyLinkByRel(t, ds, rel)
				_, ref, _, _ := journeyDatasetLinkTarget(t, lk.Href)
				if lk.Mode != client.DatasetJourneyLinkModeSnapshot || lk.Commit != c2.ID || ref != c2.ID {
					t.Fatalf("dataset %s link not pinned to %s: %+v", rel, c2.ID, lk)
				}
			}
			liveBrowse := journeyLinkByRel(t, ds, "latest-browse")
			_, liveRef, _, _ := journeyDatasetLinkTarget(t, liveBrowse.Href)
			if liveBrowse.Mode != client.DatasetJourneyLinkModeLive || liveRef != "master" {
				t.Fatalf("latest-browse live link = %+v", liveBrowse)
			}

			rs := byKey[client.DatasetJourneyStageRevision]
			if rs.Counts["changedFiles"] != 3 {
				t.Fatalf("revision changedFiles = %v, want 3 for base %s..subject %s", rs.Counts, c1.ID, c2.ID)
			}
			wantParent := "parent " + journeyShortID(c1.ID)
			if !strings.Contains(rs.Summary, wantParent) {
				t.Fatalf("revision summary %q missing %q (self-parent regression)", rs.Summary, wantParent)
			}
			if strings.Contains(rs.Summary, "parent "+journeyShortID(c2.ID)) {
				t.Fatalf("revision summary reports subject as its own parent: %q", rs.Summary)
			}

			js := byKey[client.DatasetJourneyStageJob]
			if js.Counts["producers"] != 1 {
				t.Fatalf("job stage counts = %v", js.Counts)
			}
			if !journeyEvidenceIDs(js.Evidence)["job:job-page-producer"] {
				t.Fatalf("job stage evidence = %+v", js.Evidence)
			}
			qs := byKey[client.DatasetJourneyStageQuality]
			if qs.Status != client.DatasetJourneyStatusOK || qs.Counts["producerJobs"] != 1 || qs.Counts["qualityReports"] != 1 {
				t.Fatalf("quality stage = %+v", qs)
			}
			if !journeyEvidenceIDs(qs.Evidence)["quality:"+c2.ID] {
				t.Fatalf("quality evidence must target resolved commit %s: %+v", c2.ID, qs.Evidence)
			}
			cs := byKey[client.DatasetJourneyStageComparison]
			if cs.Counts["changedFiles"] != 3 || !strings.Contains(cs.Summary, journeyShortID(c1.ID)+".."+journeyShortID(c2.ID)) {
				t.Fatalf("comparison stage = %+v", cs)
			}
			if out.Complete || len(out.Gaps) == 0 {
				t.Fatalf("journey complete=%t gaps=%v, want explicit branch gaps", out.Complete, out.Gaps)
			}
			allGaps := journeyGapCodes(out.Gaps)
			if !allGaps["current_head_moved"] || !allGaps["branch_moved_during_request"] {
				t.Fatalf("top-level gaps = %v", out.Gaps)
			}
		})
	}
}

// TestDatasetJourneyFactsMatchPinnedCommitAfterAdvance proves comparison,
// quality, promotion, and recovery stage facts depend only on the resolved
// subject/base snapshot, not on later branch state: a branch request whose
// branch advances during the request must produce the same stages as a direct
// commit-id request for the same resolved commit after the advance.
func TestDatasetJourneyFactsMatchPinnedCommitAfterAdvance(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	var advanced client.Commit
	d.setJourneyStageHook(func(stage string) {
		if stage == "resolved" {
			advanced = datasetTestCommit(t, d, "data", "master", map[string]string{
				"a.txt": "one", "b.txt": "two", "c.txt": "three",
			}, nil, []string{c2.ID})
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })

	var branchDoc client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &branchDoc); code != http.StatusOK {
		t.Fatalf("branch journey status = %d", code)
	}
	if advanced.ID == "" {
		t.Fatal("branch advance hook did not run")
	}
	d.setJourneyStageHook(nil)

	var pinnedDoc client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref="+c2.ID+"&base="+c1.ID, &pinnedDoc); code != http.StatusOK {
		t.Fatalf("pinned journey status = %d", code)
	}
	if pinnedDoc.Subject.Commit != c2.ID || pinnedDoc.Observed != nil && pinnedDoc.Observed.SubjectHead != nil {
		t.Fatalf("pinned subject/observed = %+v / %+v", pinnedDoc.Subject, pinnedDoc.Observed)
	}
	branchByKey := journeyStagesByKey(branchDoc)
	pinnedByKey := journeyStagesByKey(pinnedDoc)
	// Console links intentionally keep the requested display ref; every
	// snapshot fact (status, counts, summary, reasons, gaps, evidence) must
	// match the pinned commit.
	withoutLinks := func(st client.DatasetJourneyStage) client.DatasetJourneyStage {
		st.Links = nil
		return st
	}
	for _, key := range []string{
		client.DatasetJourneyStageRevision,
		client.DatasetJourneyStageJob,
		client.DatasetJourneyStageInputs,
		client.DatasetJourneyStagePipeline,
		client.DatasetJourneyStageQuality,
		client.DatasetJourneyStageComparison,
		client.DatasetJourneyStagePromotion,
		client.DatasetJourneyStageRecoveryRollback,
	} {
		if !reflect.DeepEqual(withoutLinks(branchByKey[key]), withoutLinks(pinnedByKey[key])) {
			t.Fatalf("stage %s differs between advanced branch and pinned commit:\nbranch=%+v\npinned=%+v", key, branchByKey[key], pinnedByKey[key])
		}
	}
}

func TestDatasetJourneyMultipleBranchAdvancesDuringRequest(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	var advanced1, advanced2 client.Commit
	d.setJourneyStageHook(func(stage string) {
		switch stage {
		case "resolved":
			advanced1 = datasetTestCommit(t, d, "data", "master", map[string]string{
				"a.txt": "one", "b.txt": "two", "c.txt": "three",
			}, nil, []string{c2.ID})
		case "plan":
			advanced2 = datasetTestCommit(t, d, "data", "master", map[string]string{
				"a.txt": "one", "b.txt": "two", "c.txt": "three", "d.txt": "four",
			}, nil, []string{advanced1.ID})
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })

	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &out); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if advanced2.ID == "" || out.Subject.Commit != c2.ID || out.Base == nil || out.Base.Commit != c1.ID {
		t.Fatalf("subject/base/advanced = %+v / %+v / %+v", out.Subject, out.Base, advanced2)
	}
	if out.Observed == nil || out.Observed.SubjectHead == nil {
		t.Fatalf("observed = %+v", out.Observed)
	}
	sh := *out.Observed.SubjectHead
	if sh.Commit != advanced2.ID || sh.SnapshotCommit != c2.ID || !sh.Moved || !sh.ChangedDuringRequest {
		t.Fatalf("subject head = %+v", sh)
	}
	if out.Observed.DestinationHead == nil || !out.Observed.DestinationHead.Moved || out.Observed.DestinationHead.Commit != advanced2.ID {
		t.Fatalf("destination head = %+v", out.Observed.DestinationHead)
	}
	if out.Destination == nil || out.Destination.Commit != advanced1.ID {
		t.Fatalf("destination plan snapshot = %+v, want %s", out.Destination, advanced1.ID)
	}
	byKey := journeyStagesByKey(out)
	ds := byKey[client.DatasetJourneyStageDataset]
	if ds.Counts["files"] != 2 {
		t.Fatalf("dataset files = %v, want resolved subject's 2", ds.Counts)
	}
	dsGaps := journeyGapCodes(ds.Gaps)
	if !dsGaps["current_head_moved"] || !dsGaps["branch_moved_during_request"] {
		t.Fatalf("dataset gaps = %v", ds.Gaps)
	}
	ps := byKey[client.DatasetJourneyStagePromotion]
	if !journeyGapCodes(ps.Gaps)["destination_head_moved"] {
		t.Fatalf("promotion stage gaps = %v, want destination_head_moved", ps.Gaps)
	}
	allGaps := journeyGapCodes(out.Gaps)
	if !allGaps["current_head_moved"] || !allGaps["branch_moved_during_request"] || !allGaps["destination_head_moved"] {
		t.Fatalf("top-level gaps = %v", out.Gaps)
	}
	if out.Complete {
		t.Fatal("journey with moved heads must not be complete")
	}
}

func TestDatasetJourneyMissingBaseAndDeletedBaseRef(t *testing.T) {
	_, h, _, _ := datasetPagesFixture(t)
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base=no-such-base", nil); code != http.StatusNotFound {
		t.Fatalf("missing base status = %d, want 404", code)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base=bad@base@ref", nil); code != http.StatusBadRequest {
		t.Fatalf("malformed base status = %d, want 400", code)
	}

	d, h, c1, c2 := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "basebranch", c1.ID); err != nil {
		t.Fatalf("create base branch: %v", err)
	}
	d.setJourneyStageHook(func(stage string) {
		if stage == "resolved" {
			if err := d.store.DeleteBranch("data", "basebranch"); err != nil {
				t.Errorf("delete base branch: %v", err)
			}
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base=basebranch", &out); code != http.StatusOK {
		t.Fatalf("deleted base ref journey status = %d", code)
	}
	if out.Base == nil || out.Base.Commit != c1.ID || out.Base.Ref != "basebranch" || out.Requested == nil || out.Requested.Base != "basebranch" {
		t.Fatalf("resolved base/requested = %+v / %+v", out.Base, out.Requested)
	}
	if out.Subject.Commit != c2.ID {
		t.Fatalf("subject = %+v", out.Subject)
	}
	rs := journeyStagesByKey(out)[client.DatasetJourneyStageRevision]
	if rs.Counts["changedFiles"] != 3 {
		t.Fatalf("revision changedFiles = %v, want 3 from fixed base %s", rs.Counts, c1.ID)
	}
}

func TestDatasetJourneyDeletedSubjectBranchIsExplicitGap(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "release", c2.ID); err != nil {
		t.Fatalf("create release branch: %v", err)
	}
	d.setJourneyStageHook(func(stage string) {
		if stage == "resolved" {
			if err := d.store.DeleteBranch("data", "release"); err != nil {
				t.Errorf("delete release: %v", err)
			}
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=release&base="+c1.ID+"&destination=data@master", &out); code != http.StatusOK {
		t.Fatalf("deleted subject branch journey status = %d", code)
	}
	if out.Subject.Commit != c2.ID || out.Subject.Ref != "release" || out.Observed == nil || out.Observed.SubjectHead == nil {
		t.Fatalf("subject/observed = %+v / %+v", out.Subject, out.Observed)
	}
	sh := *out.Observed.SubjectHead
	if sh.Available || sh.Moved || !sh.ChangedDuringRequest || sh.Commit != "" || sh.SnapshotCommit != c2.ID {
		t.Fatalf("deleted subject head = %+v", sh)
	}
	ds := journeyStagesByKey(out)[client.DatasetJourneyStageDataset]
	if ds.Counts["files"] != 2 {
		t.Fatalf("dataset files = %v, want 2", ds.Counts)
	}
	if !journeyGapCodes(ds.Gaps)["current_head_unavailable"] || !journeyGapCodes(out.Gaps)["current_head_unavailable"] {
		t.Fatalf("deleted branch gaps = %v / %v", ds.Gaps, out.Gaps)
	}
	if out.Complete {
		t.Fatal("journey with deleted subject branch must not be complete")
	}
}

func TestDatasetJourneyDestinationMovementIsExplicitGap(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
		t.Fatalf("create staging branch: %v", err)
	}
	var moved client.Commit
	d.setJourneyStageHook(func(stage string) {
		if stage == "plan" {
			moved = datasetTestCommit(t, d, "data", "staging", map[string]string{
				"a.txt": "one", "d.txt": "four",
			}, nil, nil)
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })
	var out client.DatasetJourney
	code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&destination=data@staging", &out)
	if code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if moved.ID == "" || out.Destination == nil || out.Destination.Commit != c1.ID {
		t.Fatalf("destination plan snapshot = %+v, moved=%+v", out.Destination, moved)
	}
	if out.Observed == nil || out.Observed.DestinationHead == nil {
		t.Fatalf("observed = %+v", out.Observed)
	}
	dh := *out.Observed.DestinationHead
	if dh.Repo != "data" || dh.Branch != "staging" || dh.Commit != moved.ID || dh.SnapshotCommit != c1.ID || !dh.Available || !dh.Moved || !dh.ChangedDuringRequest {
		t.Fatalf("destination head = %+v", dh)
	}
	if out.Observed.SubjectHead == nil || out.Observed.SubjectHead.Moved {
		t.Fatalf("subject head should be unchanged: %+v", out.Observed.SubjectHead)
	}
	if out.Navigation == nil || out.Navigation.PromotionDestination != "data@staging" ||
		out.Navigation.PromotionDestinationCommit != c1.ID || !out.Navigation.PromotionDestinationHeadAvailable ||
		out.Navigation.PromotionDestinationHead != moved.ID || out.Navigation.SubjectCommit != c2.ID {
		t.Fatalf("navigation identity = %+v", out.Navigation)
	}
	ps := journeyStagesByKey(out)[client.DatasetJourneyStagePromotion]
	promote := journeyLinkByRel(t, ps, "promote")
	_, promoteRef, _, promoteQ := journeyDatasetLinkTarget(t, promote.Href)
	if promote.Mode != client.DatasetJourneyLinkModeSnapshot || promote.Commit != c2.ID || promoteRef != c2.ID || promoteQ.Get("destination") != "data@staging" {
		t.Fatalf("promote link not pinned to immutable source %s: %+v", c2.ID, promote)
	}
	destLive := journeyLinkByRel(t, ps, "destination-live")
	_, destRef, _, _ := journeyDatasetLinkTarget(t, destLive.Href)
	if destLive.Mode != client.DatasetJourneyLinkModeLive || destRef != "staging" || !strings.Contains(strings.ToLower(destLive.Label), "live") {
		t.Fatalf("destination live link = %+v", destLive)
	}
	if !journeyGapCodes(ps.Gaps)["destination_head_moved"] || !journeyGapCodes(out.Gaps)["destination_head_moved"] {
		t.Fatalf("destination gaps = %v / %v", ps.Gaps, out.Gaps)
	}
	if out.Subject.Commit != c2.ID || journeyStagesByKey(out)[client.DatasetJourneyStageDataset].Counts["files"] != 2 {
		t.Fatalf("subject facts changed with destination movement: %+v", out.Subject)
	}
	if out.Complete {
		t.Fatal("journey with moved destination must not be complete")
	}
}

func TestDatasetJourneyRebasedSubjectKeepsSnapshotParent(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "rebased", c1.ID); err != nil {
		t.Fatalf("create rebased branch: %v", err)
	}
	rebased := datasetTestCommit(t, d, "data", "rebased", map[string]string{
		"a.txt": "one", "b.txt": "two", "c.txt": "three", "d.txt": "four",
	}, nil, []string{c1.ID})
	d.setJourneyStageHook(func(stage string) {
		if stage == "resolved" {
			if _, err := d.store.RetargetBranch("data", "master", rebased.ID); err != nil {
				t.Errorf("retarget master: %v", err)
			}
		}
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })
	var out client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &out); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if out.Subject.Commit != c2.ID || out.Observed == nil || out.Observed.SubjectHead == nil || out.Observed.SubjectHead.Commit != rebased.ID {
		t.Fatalf("subject/observed = %+v / %+v", out.Subject, out.Observed)
	}
	if out.Observed.SubjectHead.SnapshotCommit != c2.ID || !out.Observed.SubjectHead.Moved {
		t.Fatalf("rebased subject head = %+v", out.Observed.SubjectHead)
	}
	byKey := journeyStagesByKey(out)
	if byKey[client.DatasetJourneyStageDataset].Counts["files"] != 2 {
		t.Fatalf("dataset files = %v, want 2", byKey[client.DatasetJourneyStageDataset].Counts)
	}
	rs := byKey[client.DatasetJourneyStageRevision]
	if !strings.Contains(rs.Summary, "parent "+journeyShortID(c1.ID)) || strings.Contains(rs.Summary, "parent "+journeyShortID(rebased.ID)) {
		t.Fatalf("revision summary = %q", rs.Summary)
	}
	if !journeyGapCodes(out.Gaps)["current_head_moved"] || out.Complete {
		t.Fatalf("rebased gaps/complete = %v / %t", out.Gaps, out.Complete)
	}
}

func journeyDatasetLinkTarget(t *testing.T, href string) (repo, ref, tab string, query url.Values) {
	t.Helper()
	if !strings.HasPrefix(href, "#/datasets/") {
		t.Fatalf("link %q is not a dataset hash route", href)
	}
	raw := strings.TrimPrefix(href, "#/datasets/")
	parts := strings.SplitN(raw, "?", 2)
	segs := strings.Split(parts[0], "/")
	if len(segs) != 3 {
		t.Fatalf("link %q has %d path segments, want repo/ref/tab", href, len(segs))
	}
	repo, err := url.PathUnescape(segs[0])
	if err != nil {
		t.Fatalf("link %q repo escape: %v", href, err)
	}
	ref, err = url.PathUnescape(segs[1])
	if err != nil {
		t.Fatalf("link %q ref escape: %v", href, err)
	}
	tab = segs[2]
	query = url.Values{}
	if len(parts) == 2 && parts[1] != "" {
		q, err := url.ParseQuery(parts[1])
		if err != nil {
			t.Fatalf("link %q query: %v", href, err)
		}
		query = q
	}
	return repo, ref, tab, query
}

func journeyLinkByRel(t *testing.T, st client.DatasetJourneyStage, rel string) client.DatasetJourneyLink {
	t.Helper()
	for _, lk := range st.Links {
		if lk.Rel == rel {
			return lk
		}
	}
	t.Fatalf("stage %s missing link rel %q: %+v", st.Key, rel, st.Links)
	return client.DatasetJourneyLink{}
}

// TestDatasetJourneyNavigationLinksResolveOriginalCommitAfterBranchAdvance is
// the navigation-identity regression: after the subject branch advances from
// the two-file revision to a three-file head, every revision-specific console
// link and evidence URL stays pinned to the resolved subject/base commits and
// resolves the original revision, while explicitly labelled live links follow
// the requested branch and resolve the newer head.
func TestDatasetJourneyNavigationLinksResolveOriginalCommitAfterBranchAdvance(t *testing.T) {
	d, _, c1, c2 := datasetPagesFixture(t)
	mux := http.NewServeMux()
	d.registerDatasetRoutes(mux)
	d.registerDatasetPageRoutes(mux)
	d.registerDatasetPreviewRoutes(mux)
	d.registerDatasetProfileRoutes(mux)
	h := http.Handler(mux)
	var advanced client.Commit
	d.setJourneyStageHook(func(stage string) {
		if stage != "resolved" {
			return
		}
		advanced = datasetTestCommit(t, d, "data", "master", map[string]string{
			"a.txt": "one", "b.txt": "two", "c.txt": "three",
		}, nil, []string{c2.ID})
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })

	var out client.DatasetJourney
	code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &out)
	if code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if advanced.ID == "" || advanced.ID == c2.ID {
		t.Fatalf("hook did not advance master: %+v", advanced)
	}
	if out.Navigation == nil {
		t.Fatal("navigation identity missing")
	}
	nav := *out.Navigation
	if nav.RequestedRepo != "data" || nav.RequestedRef != "master" || nav.RequestedBase != c1.ID ||
		nav.SubjectRef != "master" || nav.SubjectCommit != c2.ID ||
		nav.CurrentBranch != "master" || !nav.CurrentHeadAvailable || nav.CurrentHead != advanced.ID ||
		nav.ComparisonBaseRef != c1.ID || nav.ComparisonBaseCommit != c1.ID ||
		nav.PromotionDestination != "data@master" || nav.PromotionDestinationCommit != advanced.ID ||
		!nav.PromotionDestinationHeadAvailable || nav.PromotionDestinationHead != advanced.ID {
		t.Fatalf("navigation identity = %+v", nav)
	}

	byKey := journeyStagesByKey(out)
	snapshotRels := map[string]bool{
		"browse": true, "preview": true, "history": true, "compare": true,
		"lineage": true, "quality": true, "promote": true, "rollback": true,
	}
	liveRels := map[string]bool{
		"latest-browse": true, "branch-history": true, "destination-live": true,
	}
	seenSnapshot := map[string]bool{}
	seenLive := map[string]bool{}
	for _, st := range out.Stages {
		for _, lk := range st.Links {
			if snapshotRels[lk.Rel] {
				seenSnapshot[lk.Rel] = true
				if lk.Mode != client.DatasetJourneyLinkModeSnapshot || lk.Commit != c2.ID {
					t.Fatalf("stage %s link %s not snapshot-pinned: %+v", st.Key, lk.Rel, lk)
				}
				if !strings.Contains(lk.Label, "commit") {
					t.Fatalf("stage %s snapshot link label not revision-specific: %+v", st.Key, lk)
				}
				repo, ref, _, q := journeyDatasetLinkTarget(t, lk.Href)
				if repo != "data" || ref != c2.ID {
					t.Fatalf("stage %s snapshot link %s resolves %s@%s, want data@%s", st.Key, lk.Rel, repo, ref, c2.ID)
				}
				if lk.Rel == "compare" && q.Get("base") != c1.ID {
					t.Fatalf("stage %s compare link base = %q, want pinned base %s", st.Key, q.Get("base"), c1.ID)
				}
				if q.Get("base") != "" && q.Get("base") != c1.ID {
					t.Fatalf("stage %s link %s base = %q, want pinned base %s", st.Key, lk.Rel, q.Get("base"), c1.ID)
				}
			} else if liveRels[lk.Rel] {
				seenLive[lk.Rel] = true
				if lk.Mode != client.DatasetJourneyLinkModeLive || lk.Commit != "" {
					t.Fatalf("stage %s live link %s not explicitly live: %+v", st.Key, lk.Rel, lk)
				}
				if !strings.Contains(strings.ToLower(lk.Label), "live") {
					t.Fatalf("stage %s live link label not explicit: %+v", st.Key, lk)
				}
				repo, ref, tab, _ := journeyDatasetLinkTarget(t, lk.Href)
				wantRepo, wantRef, wantTab := "data", "master", "browse"
				if lk.Rel == "branch-history" {
					wantTab = "history"
				}
				if repo != wantRepo || ref != wantRef || tab != wantTab {
					t.Fatalf("stage %s live link %s = %s@%s/%s, want %s@%s/%s", st.Key, lk.Rel, repo, ref, tab, wantRepo, wantRef, wantTab)
				}
			} else if lk.Rel != "job" && lk.Rel != "pipeline" && lk.Rel != "manifest" && lk.Rel != "replay" {
				t.Fatalf("stage %s unexpected link rel %q: %+v", st.Key, lk.Rel, lk)
			}
		}
		for _, ev := range st.Evidence {
			if !strings.HasPrefix(ev.Target, "/api/v1/datasets/") {
				continue
			}
			u, err := url.Parse(ev.Target)
			if err != nil {
				t.Fatalf("stage %s evidence %s target: %v", st.Key, ev.Kind, err)
			}
			q := u.Query()
			if q.Get("ref") != c2.ID {
				t.Fatalf("stage %s evidence %s ref = %q, want pinned subject commit %s", st.Key, ev.Kind, q.Get("ref"), c2.ID)
			}
			if b := q.Get("base"); b != "" && b != c1.ID {
				t.Fatalf("stage %s evidence %s base = %q, want pinned base %s", st.Key, ev.Kind, b, c1.ID)
			}
			if ev.ID != c2.ID && ev.Kind != "promotion-record" && ev.Kind != "promotion-plan" {
				// Revision-specific evidence ids name the resolved commit.
				if ev.Kind != "dataset-overview" && ev.Kind != "dataset-files" && ev.Kind != "dataset-history" && ev.Kind != "compare" && ev.Kind != "lineage" && ev.Kind != "quality" {
					continue
				}
				t.Fatalf("stage %s evidence %s id = %q, want resolved commit %s", st.Key, ev.Kind, ev.ID, c2.ID)
			}
			var scratch json.RawMessage
			if code := datasetTestGet(t, h, ev.Target, &scratch); code != http.StatusOK {
				t.Fatalf("stage %s evidence %s target %s status = %d", st.Key, ev.Kind, ev.Target, code)
			}
		}
	}
	for rel := range snapshotRels {
		if !seenSnapshot[rel] {
			t.Fatalf("missing snapshot link rel %q", rel)
		}
	}
	for rel := range liveRels {
		if !seenLive[rel] {
			t.Fatalf("missing live link rel %q", rel)
		}
	}

	// Following the pinned browse/compare/quality links resolves the original
	// two-file commit, while the explicit live link resolves the newer head.
	var overview client.DatasetOverview
	browse := journeyLinkByRel(t, byKey[client.DatasetJourneyStageDataset], "browse")
	_, ref, _, _ := journeyDatasetLinkTarget(t, browse.Href)
	if code := datasetTestGet(t, h, "/api/v1/datasets/overview?repo=data&ref="+url.QueryEscape(ref), &overview); code != http.StatusOK {
		t.Fatalf("pinned browse overview status = %d", code)
	}
	if overview.Revision.Commit != c2.ID || overview.Files.Count != 2 {
		t.Fatalf("pinned browse resolved %+v files=%d, want %s/2", overview.Revision, overview.Files.Count, c2.ID)
	}
	preview := journeyLinkByRel(t, byKey[client.DatasetJourneyStageDataset], "preview")
	_, previewRef, previewTab, _ := journeyDatasetLinkTarget(t, preview.Href)
	if previewTab != "preview" {
		t.Fatalf("preview link tab = %q, want preview", previewTab)
	}
	var previewOverview client.DatasetOverview
	if code := datasetTestGet(t, h, "/api/v1/datasets/overview?repo=data&ref="+url.QueryEscape(previewRef), &previewOverview); code != http.StatusOK {
		t.Fatalf("pinned preview overview status = %d", code)
	}
	if previewOverview.Revision.Commit != c2.ID || previewOverview.Files.Count != 2 {
		t.Fatalf("pinned preview resolved %+v files=%d, want %s/2", previewOverview.Revision, previewOverview.Files.Count, c2.ID)
	}
	comp := journeyLinkByRel(t, byKey[client.DatasetJourneyStageComparison], "compare")
	_, compRef, _, compQ := journeyDatasetLinkTarget(t, comp.Href)
	var compare client.RevisionComparison
	if code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=data&ref="+url.QueryEscape(compRef)+"&base="+url.QueryEscape(compQ.Get("base")), &compare); code != http.StatusOK {
		t.Fatalf("pinned compare status = %d", code)
	}
	if compare.Head.Commit != c2.ID || compare.Base == nil || compare.Base.Commit != c1.ID {
		t.Fatalf("pinned compare resolved head=%+v base=%+v, want %s..%s", compare.Head, compare.Base, c1.ID, c2.ID)
	}
	quality := journeyLinkByRel(t, byKey[client.DatasetJourneyStageQuality], "quality")
	_, qRef, _, _ := journeyDatasetLinkTarget(t, quality.Href)
	var qdoc client.DatasetQuality
	if code := datasetTestGet(t, h, "/api/v1/datasets/quality?repo=data&ref="+url.QueryEscape(qRef), &qdoc); code != http.StatusOK {
		t.Fatalf("pinned quality status = %d", code)
	}
	if qdoc.Outcome != "passed" {
		t.Fatalf("pinned quality outcome = %q, want passed", qdoc.Outcome)
	}
	live := journeyLinkByRel(t, byKey[client.DatasetJourneyStageDataset], "latest-browse")
	_, liveRef, _, _ := journeyDatasetLinkTarget(t, live.Href)
	var liveOverview client.DatasetOverview
	if code := datasetTestGet(t, h, "/api/v1/datasets/overview?repo=data&ref="+url.QueryEscape(liveRef), &liveOverview); code != http.StatusOK {
		t.Fatalf("live browse overview status = %d", code)
	}
	if liveOverview.Revision.Commit != advanced.ID || liveOverview.Files.Count != 3 {
		t.Fatalf("live browse resolved %+v files=%d, want newer head %s/3", liveOverview.Revision, liveOverview.Files.Count, advanced.ID)
	}
}

// TestDatasetJourneyPinsSubjectAndBaseAfterBothBranchesAdvance proves both
// the resolved subject and an explicitly requested comparison base stay
// pinned after each branch ref moves to a newer commit.
func TestDatasetJourneyPinsSubjectAndBaseAfterBothBranchesAdvance(t *testing.T) {
	d, _, c1, c2 := datasetPagesFixture(t)
	mux := http.NewServeMux()
	d.registerDatasetRoutes(mux)
	d.registerDatasetPageRoutes(mux)
	d.registerDatasetPreviewRoutes(mux)
	d.registerDatasetProfileRoutes(mux)
	h := http.Handler(mux)
	if _, err := d.store.RetargetBranch("data", "basebranch", c1.ID); err != nil {
		t.Fatalf("create basebranch: %v", err)
	}
	var advancedSubject, advancedBase client.Commit
	d.setJourneyStageHook(func(stage string) {
		if stage != "resolved" {
			return
		}
		advancedSubject = datasetTestCommit(t, d, "data", "master", map[string]string{
			"a.txt": "one", "b.txt": "two", "c.txt": "three",
		}, nil, []string{c2.ID})
		advancedBase = datasetTestCommit(t, d, "data", "basebranch", map[string]string{
			"base-only.txt": "base-moved",
		}, nil, []string{c1.ID})
	})
	t.Cleanup(func() { d.setJourneyStageHook(nil) })

	var out client.DatasetJourney
	code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base=basebranch", &out)
	if code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if advancedSubject.ID == "" || advancedBase.ID == "" {
		t.Fatalf("hook did not advance both branches: subject=%+v base=%+v", advancedSubject, advancedBase)
	}
	if out.Subject.Commit != c2.ID || out.Base == nil || out.Base.Commit != c1.ID {
		t.Fatalf("subject/base = %+v / %+v, want pinned %s / %s", out.Subject, out.Base, c2.ID, c1.ID)
	}
	nav := out.Navigation
	if nav == nil || nav.SubjectCommit != c2.ID || nav.CurrentHead != advancedSubject.ID ||
		nav.ComparisonBaseRef != "basebranch" || nav.ComparisonBaseCommit != c1.ID {
		t.Fatalf("navigation identity = %+v", nav)
	}
	byKey := journeyStagesByKey(out)
	for _, key := range []string{client.DatasetJourneyStageRevision, client.DatasetJourneyStageInputs, client.DatasetJourneyStageComparison} {
		lk := journeyLinkByRel(t, byKey[key], "compare")
		_, ref, _, q := journeyDatasetLinkTarget(t, lk.Href)
		if lk.Mode != client.DatasetJourneyLinkModeSnapshot || lk.Commit != c2.ID || ref != c2.ID || q.Get("base") != c1.ID {
			t.Fatalf("stage %s compare link not pinned to %s base %s: %+v", key, c2.ID, c1.ID, lk)
		}
	}
	for _, key := range []string{client.DatasetJourneyStageInputs, client.DatasetJourneyStageQuality, client.DatasetJourneyStageRevision} {
		for _, ev := range byKey[key].Evidence {
			if !strings.HasPrefix(ev.Target, "/api/v1/datasets/") {
				continue
			}
			u, err := url.Parse(ev.Target)
			if err != nil {
				t.Fatalf("evidence target parse: %v", err)
			}
			if u.Query().Get("ref") != c2.ID {
				t.Fatalf("stage %s evidence %s ref not pinned: %s", key, ev.Kind, ev.Target)
			}
			if strings.HasSuffix(u.Path, "/compare") && u.Query().Get("base") != c1.ID {
				t.Fatalf("stage %s compare evidence base not pinned: %s", key, ev.Target)
			}
		}
	}
	// Following the pinned compare link still compares the original base c1
	// even though basebranch now points at advancedBase.
	lk := journeyLinkByRel(t, byKey[client.DatasetJourneyStageComparison], "compare")
	_, ref, _, q := journeyDatasetLinkTarget(t, lk.Href)
	var compare client.RevisionComparison
	if code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=data&ref="+url.QueryEscape(ref)+"&base="+url.QueryEscape(q.Get("base")), &compare); code != http.StatusOK {
		t.Fatalf("pinned compare status = %d", code)
	}
	if compare.Head.Commit != c2.ID || compare.Base == nil || compare.Base.Commit != c1.ID {
		t.Fatalf("compare resolved head=%+v base=%+v, want %s..%s", compare.Head, compare.Base, c1.ID, c2.ID)
	}
	var liveOverview client.DatasetOverview
	if code := datasetTestGet(t, h, "/api/v1/datasets/overview?repo=data&ref=master", &liveOverview); code != http.StatusOK {
		t.Fatalf("live master overview status = %d", code)
	}
	if liveOverview.Revision.Commit != advancedSubject.ID {
		t.Fatalf("master live head = %s, want advanced %s", liveOverview.Revision.Commit, advancedSubject.ID)
	}
	var liveBase client.DatasetOverview
	if code := datasetTestGet(t, h, "/api/v1/datasets/overview?repo=data&ref=basebranch", &liveBase); code != http.StatusOK {
		t.Fatalf("live basebranch overview status = %d", code)
	}
	if liveBase.Revision.Commit != advancedBase.ID {
		t.Fatalf("basebranch live head = %s, want advanced %s", liveBase.Revision.Commit, advancedBase.ID)
	}
}

func journeyTestDo(t *testing.T, h http.Handler, method, path, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func journeyTestErrorCode(t *testing.T, raw []byte) string {
	t.Helper()
	var envelope map[string]string
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode error envelope %s: %v", raw, err)
	}
	return envelope["code"]
}

// TestDatasetJourneyDeletedDestinationPreservesHistoricalFindings is the
// lifecycle regression: a shared reproducible investigation link captured
// while the promotion destination branch existed must reopen after that
// branch is deleted and return 200 with the identical historical stages and
// findings snapshot, while the promotion stage reports explicit unavailability
// and recovery reports the unavailable target limitation.
func TestDatasetJourneyDeletedDestinationPreservesHistoricalFindings(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
		t.Fatalf("create staging branch: %v", err)
	}
	path := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID + "&destination=data@staging"
	var before client.DatasetJourney
	if code := datasetTestGet(t, h, path, &before); code != http.StatusOK {
		t.Fatalf("journey status = %d", code)
	}
	if before.Reproducible == nil || before.Reproducible.FindingsSnapshot == "" {
		t.Fatal("captured reproducible identity missing")
	}
	snapshot := before.Reproducible.FindingsSnapshot
	if before.Destination == nil || before.Destination.Commit != c1.ID {
		t.Fatalf("captured destination = %+v", before.Destination)
	}
	routePath := journeyRouteAPIPath(t, before.Reproducible.Route)
	if err := d.store.DeleteBranch("data", "staging"); err != nil {
		t.Fatalf("delete staging branch: %v", err)
	}

	var after client.DatasetJourney
	if code := datasetTestGet(t, h, routePath, &after); code != http.StatusOK {
		t.Fatalf("reopen shared journey after destination deletion status = %d, want 200", code)
	}
	if after.Subject.Commit != c2.ID || after.Base == nil || after.Base.Commit != c1.ID {
		t.Fatalf("subject/base after deletion = %+v / %+v", after.Subject, after.Base)
	}
	if after.Reproducible == nil {
		t.Fatal("reopened reproducible identity missing")
	}
	if after.Reproducible.FindingsSnapshot != snapshot {
		t.Fatalf("findings snapshot changed after destination deletion: got %s want %s", after.Reproducible.FindingsSnapshot, snapshot)
	}
	if after.Reproducible.SnapshotMatch == nil || !*after.Reproducible.SnapshotMatch {
		t.Fatalf("shared snapshot verification = %+v", after.Reproducible.SnapshotMatch)
	}
	if after.Reproducible.Route != before.Reproducible.Route || after.Reproducible.DestinationCommit != c1.ID {
		t.Fatalf("reproducible route/destination pin changed: got %+v want route=%q destCommit=%s", after.Reproducible, before.Reproducible.Route, c1.ID)
	}
	beforeByKey := journeyStagesByKey(before)
	afterByKey := journeyStagesByKey(after)
	stageFacts := func(st client.DatasetJourneyStage) client.DatasetJourneyStage {
		return client.DatasetJourneyStage{
			Key: st.Key, Order: st.Order, Label: st.Label, Status: st.Status,
			Counts: st.Counts, Reasons: st.Reasons, Gaps: st.Gaps,
			Evidence: st.Evidence, Truncated: st.Truncated,
		}
	}
	for _, def := range journeyHistoricalStageDefinitions() {
		if !reflect.DeepEqual(stageFacts(beforeByKey[def.Key]), stageFacts(afterByKey[def.Key])) {
			t.Fatalf("historical stage %s changed after destination deletion:\nbefore=%+v\nafter=%+v", def.Key, beforeByKey[def.Key], afterByKey[def.Key])
		}
	}
	prom := afterByKey[client.DatasetJourneyStagePromotion]
	if prom.Status != client.DatasetJourneyStatusUnknown {
		t.Fatalf("promotion stage status = %q, want unknown", prom.Status)
	}
	promGaps := journeyGapCodes(prom.Gaps)
	if !promGaps["promotion_plan_unavailable"] || !promGaps["destination_head_unavailable"] {
		t.Fatalf("promotion gaps = %+v, want promotion_plan_unavailable and destination_head_unavailable", prom.Gaps)
	}
	if !strings.Contains(prom.Summary, "unavailable") {
		t.Fatalf("promotion summary not explicit: %q", prom.Summary)
	}
	rec := afterByKey[client.DatasetJourneyStageRecoveryRollback]
	if !journeyGapCodes(rec.Gaps)["recovery_target_unavailable"] {
		t.Fatalf("recovery stage missing explicit target limitation: %+v", rec.Gaps)
	}
	if rec.Status == client.DatasetJourneyStatusBlocked {
		t.Fatalf("recovery target limitation must be non-fatal: %+v", rec)
	}
	if after.Destination == nil || after.Destination.Ref != "data@staging" || after.Destination.Commit != "" {
		t.Fatalf("destination identity = %+v", after.Destination)
	}
	if after.Navigation == nil || after.Navigation.PromotionDestination != "data@staging" ||
		after.Navigation.PromotionDestinationCommit != "" || after.Navigation.PromotionDestinationHeadAvailable {
		t.Fatalf("navigation destination = %+v", after.Navigation)
	}
	if after.Observed == nil || after.Observed.DestinationHead == nil {
		t.Fatalf("destination head observation missing: %+v", after.Observed)
	}
	dh := *after.Observed.DestinationHead
	if dh.Available || dh.Commit != "" || dh.SnapshotCommit != c1.ID {
		t.Fatalf("destination head observation = %+v", dh)
	}
	if after.Reproducible.LiveDestination == nil || after.Reproducible.LiveDestination.Available || after.Reproducible.LiveDestination.Moved ||
		after.Reproducible.LiveDestination.SnapshotCommit != c1.ID {
		t.Fatalf("live destination after deletion = %+v", after.Reproducible.LiveDestination)
	}
	if after.Summary == nil || after.Summary.Outcome != client.DatasetJourneyStatusUnknown {
		t.Fatalf("summary outcome after deletion = %+v", after.Summary)
	}
	// The same pinned subject without a destination query reconstructs the
	// exact historical findings snapshot as well.
	var noDest client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref="+c2.ID+"&base="+c1.ID+"&snapshot="+snapshot, &noDest); code != http.StatusOK {
		t.Fatalf("pinned no-destination journey status = %d", code)
	}
	if noDest.Reproducible == nil || noDest.Reproducible.FindingsSnapshot != snapshot ||
		noDest.Reproducible.SnapshotMatch == nil || !*noDest.Reproducible.SnapshotMatch {
		t.Fatalf("pinned no-destination snapshot = %+v", noDest.Reproducible)
	}
}

func TestDatasetJourneyDestinationLifecycleMatrix(t *testing.T) {
	t.Run("missing subject unavailable", func(t *testing.T) {
		_, h, _, _ := datasetPagesFixture(t)
		if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=missing", nil); code != http.StatusNotFound {
			t.Fatalf("missing subject status = %d, want 404", code)
		}
	})
	t.Run("missing base explicit error", func(t *testing.T) {
		_, h, _, _ := datasetPagesFixture(t)
		if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base=missing", nil); code != http.StatusNotFound {
			t.Fatalf("missing base status = %d, want 404", code)
		}
	})
	t.Run("malformed destination explicit error", func(t *testing.T) {
		_, h, _, _ := datasetPagesFixture(t)
		if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&destination=bad@", nil); code != http.StatusBadRequest {
			t.Fatalf("malformed destination status = %d, want 400", code)
		}
	})
	t.Run("deleted destination historical available promotion and recovery unavailable", func(t *testing.T) {
		d, h, c1, c2 := datasetPagesFixture(t)
		if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
			t.Fatalf("create staging: %v", err)
		}
		if err := d.store.DeleteBranch("data", "staging"); err != nil {
			t.Fatalf("delete staging: %v", err)
		}
		var out client.DatasetJourney
		code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&destination=data@staging", &out)
		if code != http.StatusOK {
			t.Fatalf("deleted destination journey status = %d, want 200", code)
		}
		if out.Subject.Commit != c2.ID || out.Base == nil || out.Base.Commit != c1.ID {
			t.Fatalf("historical subject/base = %+v / %+v", out.Subject, out.Base)
		}
		byKey := journeyStagesByKey(out)
		if byKey[client.DatasetJourneyStageDataset].Status == client.DatasetJourneyStatusUnknown {
			t.Fatalf("dataset stage should remain historical: %+v", byKey[client.DatasetJourneyStageDataset])
		}
		if !journeyGapCodes(byKey[client.DatasetJourneyStagePromotion].Gaps)["promotion_plan_unavailable"] {
			t.Fatalf("promotion gaps = %+v", byKey[client.DatasetJourneyStagePromotion].Gaps)
		}
		if !journeyGapCodes(byKey[client.DatasetJourneyStageRecoveryRollback].Gaps)["recovery_target_unavailable"] {
			t.Fatalf("recovery gaps = %+v", byKey[client.DatasetJourneyStageRecoveryRollback].Gaps)
		}
	})
	t.Run("moved destination preserved and reported separately", func(t *testing.T) {
		d, h, c1, c2 := datasetPagesFixture(t)
		if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
			t.Fatalf("create staging: %v", err)
		}
		var first client.DatasetJourney
		if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&destination=data@staging", &first); code != http.StatusOK {
			t.Fatalf("initial journey status = %d", code)
		}
		moved := datasetTestCommit(t, d, "data", "staging", map[string]string{"a.txt": "one", "d.txt": "four"}, nil, nil)
		reopen := journeyRouteAPIPath(t, first.Reproducible.Route)
		var after client.DatasetJourney
		if code := datasetTestGet(t, h, reopen, &after); code != http.StatusOK {
			t.Fatalf("reopen moved journey status = %d", code)
		}
		if after.Reproducible == nil || after.Reproducible.FindingsSnapshot != first.Reproducible.FindingsSnapshot ||
			after.Reproducible.SnapshotMatch == nil || !*after.Reproducible.SnapshotMatch {
			t.Fatalf("destination movement mutated findings snapshot: first=%+v after=%+v", first.Reproducible, after.Reproducible)
		}
		if after.Reproducible.LiveDestination == nil || !after.Reproducible.LiveDestination.Moved ||
			after.Reproducible.LiveDestination.Commit != moved.ID || after.Reproducible.LiveDestination.SnapshotCommit != c1.ID {
			t.Fatalf("live destination movement = %+v", after.Reproducible.LiveDestination)
		}
		prom := journeyStagesByKey(after)[client.DatasetJourneyStagePromotion]
		if !journeyGapCodes(prom.Gaps)["destination_head_moved"] {
			t.Fatalf("promotion gaps = %+v, want destination_head_moved", prom.Gaps)
		}
		if after.Subject.Commit != c2.ID || after.Base == nil || after.Base.Commit != c1.ID {
			t.Fatalf("historical snapshot changed with destination movement: %+v / %+v", after.Subject, after.Base)
		}
	})
	t.Run("promotion mutation remains strict on missing destination", func(t *testing.T) {
		d, _, c1, c2 := datasetPagesFixture(t)
		if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
			t.Fatalf("create staging: %v", err)
		}
		if err := d.store.DeleteBranch("data", "staging"); err != nil {
			t.Fatalf("delete staging: %v", err)
		}
		mux := http.NewServeMux()
		d.registerPromotionRoutes(mux)
		h := http.Handler(mux)
		body := fmt.Sprintf(`{"source":"data@%s","destination":"data@staging"}`, c2.ID)
		code, raw := journeyTestDo(t, h, http.MethodPost, "/api/v1/promotions/plan", body)
		if code != http.StatusNotFound || journeyTestErrorCode(t, raw) != "destination_branch_not_found" {
			t.Fatalf("strict plan after deletion = %d %s", code, raw)
		}
		applyBody := fmt.Sprintf(`{"source":"data@%s","destination":"data@staging","expectedDestinationHead":"%s","idempotencyKey":"strict-apply-key"}`, c2.ID, c1.ID)
		code, raw = journeyTestDo(t, h, http.MethodPost, "/api/v1/promotions", applyBody)
		if code != http.StatusNotFound || journeyTestErrorCode(t, raw) != "destination_branch_not_found" {
			t.Fatalf("strict apply after deletion = %d %s", code, raw)
		}
	})
}

func TestDatasetJourneyFocusValidationAndSharedLinks(t *testing.T) {
	_, h, c1, c2 := datasetPagesFixture(t)

	var jobFocus client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&job=job-page-producer", &jobFocus); code != http.StatusOK {
		t.Fatalf("job focus status = %d", code)
	}
	if jobFocus.Focus.Stage != "job" || jobFocus.Focus.JobID != "job-page-producer" || jobFocus.Focus.Pipeline != "producer" {
		t.Fatalf("job focus = %+v", jobFocus.Focus)
	}
	if jobFocus.Requested == nil || jobFocus.Requested.Job != "job-page-producer" || jobFocus.Requested.Pipeline != "" {
		t.Fatalf("requested focus = %+v", jobFocus.Requested)
	}
	if jobFocus.Reproducible == nil || jobFocus.Reproducible.JobID != "job-page-producer" || jobFocus.Reproducible.Pipeline != "producer" {
		t.Fatalf("reproducible job focus = %+v", jobFocus.Reproducible)
	}
	var reopened client.DatasetJourney
	if code := datasetTestGet(t, h, journeyRouteAPIPath(t, jobFocus.Reproducible.Route), &reopened); code != http.StatusOK {
		t.Fatalf("reopen job focus link status = %d", code)
	}
	if reopened.Focus.Stage != "job" || reopened.Focus.JobID != "job-page-producer" || reopened.Focus.Pipeline != "producer" ||
		reopened.Requested == nil || reopened.Requested.Job != "job-page-producer" || reopened.Requested.Pipeline != "producer" {
		t.Fatalf("reopened focus = %+v requested=%+v", reopened.Focus, reopened.Requested)
	}

	var matching client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&job=job-page-producer&pipeline=producer", &matching); code != http.StatusOK {
		t.Fatalf("matching job+pipeline focus status = %d", code)
	}
	if matching.Focus.Pipeline != "producer" || matching.Requested.Pipeline != "producer" {
		t.Fatalf("matching focus = %+v requested=%+v", matching.Focus, matching.Requested)
	}

	for _, tc := range []struct {
		name       string
		query      string
		wantCode   string
		messageBit string
	}{
		{"contradictory job pipeline", "job=job-page-producer&pipeline=ghost", "focus_mismatch", "producer"},
		{"nonexistent standalone pipeline", "pipeline=ghost", "pipeline_not_related", "ghost"},
		{"unrelated standalone pipeline", "pipeline=consumer", "pipeline_not_related", "consumer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, raw := journeyTestDo(t, h, http.MethodGet, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&"+tc.query, "")
			if code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", code, raw)
			}
			if got := journeyTestErrorCode(t, raw); got != tc.wantCode {
				t.Fatalf("error code = %q, want %q: %s", got, tc.wantCode, raw)
			}
			if !strings.Contains(string(raw), tc.messageBit) {
				t.Fatalf("error message missing %q: %s", tc.messageBit, raw)
			}
		})
	}

	var standalone client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&pipeline=producer", &standalone); code != http.StatusOK {
		t.Fatalf("standalone valid pipeline focus status = %d", code)
	}
	if standalone.Focus.Stage != "pipeline" || standalone.Focus.JobID != "" || standalone.Focus.Pipeline != "producer" {
		t.Fatalf("standalone focus = %+v", standalone.Focus)
	}
	if standalone.Requested == nil || standalone.Requested.Pipeline != "producer" {
		t.Fatalf("standalone requested = %+v", standalone.Requested)
	}
	if standalone.Reproducible == nil || standalone.Reproducible.Pipeline != "producer" || standalone.Reproducible.JobID != "" {
		t.Fatalf("standalone reproducible = %+v", standalone.Reproducible)
	}
	var standaloneReopened client.DatasetJourney
	if code := datasetTestGet(t, h, journeyRouteAPIPath(t, standalone.Reproducible.Route), &standaloneReopened); code != http.StatusOK {
		t.Fatalf("reopen standalone pipeline link status = %d", code)
	}
	if standaloneReopened.Focus.Pipeline != "producer" || standaloneReopened.Requested.Pipeline != "producer" ||
		standaloneReopened.Subject.Commit != c2.ID {
		t.Fatalf("reopened standalone focus = %+v requested=%+v subject=%+v", standaloneReopened.Focus, standaloneReopened.Requested, standaloneReopened.Subject)
	}
}

func TestDatasetJourneyClientContractDeletedDestination(t *testing.T) {
	d, h, c1, _ := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
		t.Fatalf("create staging: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	before, err := c.DatasetJourney(client.DatasetJourneyQuery{Repo: "data", Ref: "master", Base: c1.ID, Destination: "data@staging"})
	if err != nil {
		t.Fatalf("client journey before deletion: %v", err)
	}
	if before.Reproducible == nil {
		t.Fatal("before reproducible missing")
	}
	if err := d.store.DeleteBranch("data", "staging"); err != nil {
		t.Fatalf("delete staging: %v", err)
	}
	after, err := c.DatasetJourney(client.DatasetJourneyQuery{
		Repo: "data", Ref: before.Subject.Commit, Base: c1.ID,
		Destination: "data@staging", DestinationCommit: before.Reproducible.DestinationCommit,
		Snapshot: before.Reproducible.FindingsSnapshot,
	})
	if err != nil {
		t.Fatalf("client journey after deletion: %v", err)
	}
	if after.Reproducible == nil || after.Reproducible.FindingsSnapshot != before.Reproducible.FindingsSnapshot ||
		after.Reproducible.SnapshotMatch == nil || !*after.Reproducible.SnapshotMatch {
		t.Fatalf("client after deletion reproducible = %+v", after.Reproducible)
	}
	byKey := journeyStagesByKey(after)
	if byKey[client.DatasetJourneyStagePromotion].Status != client.DatasetJourneyStatusUnknown ||
		!journeyGapCodes(byKey[client.DatasetJourneyStagePromotion].Gaps)["promotion_plan_unavailable"] {
		t.Fatalf("client promotion stage = %+v", byKey[client.DatasetJourneyStagePromotion])
	}
	if !journeyGapCodes(after.Gaps)["recovery_target_unavailable"] {
		t.Fatalf("client top-level gaps = %+v", after.Gaps)
	}
}

func TestDatasetJourneyResolvesDestinationPlanOncePerRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		delete bool
		move   bool
	}{
		{name: "available"},
		{name: "moved", move: true},
		{name: "deleted", delete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, h, c1, _ := datasetPagesFixture(t)
			if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
				t.Fatalf("create staging: %v", err)
			}
			if tc.delete {
				if err := d.store.DeleteBranch("data", "staging"); err != nil {
					t.Fatalf("delete staging: %v", err)
				}
			}
			count := 0
			d.setJourneyDestinationPlanHook(func() { count++ })
			t.Cleanup(func() { d.setJourneyDestinationPlanHook(nil) })
			if tc.move {
				d.setJourneyStageHook(func(stage string) {
					if stage == "plan" {
						datasetTestCommit(t, d, "data", "staging", map[string]string{"a.txt": "one", "d.txt": "four"}, nil, nil)
					}
				})
				t.Cleanup(func() { d.setJourneyStageHook(nil) })
			}
			var out client.DatasetJourney
			if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID+"&destination=data@staging", &out); code != http.StatusOK {
				t.Fatalf("journey status = %d", code)
			}
			if count != 1 {
				t.Fatalf("destination plan resolutions = %d, want exactly 1", count)
			}
		})
	}
}

func TestDatasetJourneySharedDestinationResultConsumedByComparisonAndPromotion(t *testing.T) {
	d, _, c1, _ := datasetPagesFixture(t)
	if _, err := d.store.RetargetBranch("data", "staging", c1.ID); err != nil {
		t.Fatalf("create staging: %v", err)
	}
	params := journeyParams{
		repo: "data", ref: "master", base: c1.ID, destination: "data@staging",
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
	if state.dest.Plan == nil || !state.destAvailable() {
		t.Fatalf("shared destination plan missing: %+v", state.dest)
	}
	compDest := state.compare.Answers.Promotion.Destination
	if compDest == nil || compDest.PlanHash != state.dest.Plan.PlanHash || compDest.ExpectedDestinationHead != state.dest.Plan.ExpectedDestinationHead {
		t.Fatalf("comparison destination = %+v, shared plan = %+v", compDest, state.dest.Plan)
	}
	prom := state.promotionStage()
	if !journeyEvidenceIDs(prom.Evidence)["promotion-plan:"+state.dest.Plan.PlanHash] {
		t.Fatalf("promotion stage evidence = %+v", prom.Evidence)
	}
	if err := d.store.DeleteBranch("data", "staging"); err != nil {
		t.Fatalf("delete staging: %v", err)
	}
	state2, err := d.buildJourneyState(ctx, params)
	if err != nil {
		t.Fatalf("buildJourneyState deleted destination: %v", err)
	}
	if state2.dest.Plan != nil || state2.destAvailable() {
		t.Fatalf("deleted destination resolved plan: %+v", state2.dest)
	}
	if state2.compare.Answers.Promotion.Destination != nil {
		t.Fatalf("deleted destination leaked plan into historical comparison: %+v", state2.compare.Answers.Promotion.Destination)
	}
	if state2.compare.Head.Commit != ctx.Subject.Ref.Commit {
		t.Fatalf("historical comparison unavailable after destination deletion: %+v", state2.compare.Head)
	}
}

// TestDatasetJourneyDeletedProducerFocusHistoricalRegression reproduces the
// shared-link regression: a focused investigation captured while the producing
// job existed must still open after that job record is deleted when durable
// producer disposition evidence proves the relationship. The historical
// findings stay available with an explicit unavailable-focus status, an
// honest snapshot mismatch, no fabricated manifest/execution details, and the
// same unfocused revision remains available.
func TestDatasetJourneyDeletedProducerFocusHistoricalRegression(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	path := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID + "&job=job-page-producer"
	var before client.DatasetJourney
	if code := datasetTestGet(t, h, path, &before); code != http.StatusOK {
		t.Fatalf("before deletion status = %d", code)
	}
	if before.Focus.Stage != "job" || before.Focus.JobID != "job-page-producer" || !before.Focus.Available || before.Focus.Historical {
		t.Fatalf("before deletion focus = %+v", before.Focus)
	}
	if before.Reproducible == nil || before.Reproducible.Route == "" || before.Reproducible.FindingsSnapshot == "" {
		t.Fatalf("before deletion reproducible = %+v", before.Reproducible)
	}
	route := before.Reproducible.Route
	if err := d.deleteJobDirect("job-page-producer"); err != nil {
		t.Fatalf("delete producing job: %v", err)
	}
	if _, err := d.loadJobRec("job-page-producer"); err == nil {
		t.Fatal("deleted job record still readable")
	}

	// Same immutable revision without focus stays available.
	var unfocused client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref=master&base="+c1.ID, &unfocused); code != http.StatusOK {
		t.Fatalf("unfocused revision status = %d", code)
	}
	if unfocused.Subject.Commit != c2.ID {
		t.Fatalf("unfocused subject = %+v", unfocused.Subject)
	}

	// Reopening the captured shared link returns historical findings with an
	// explicit unavailable producer-focus status.
	var after client.DatasetJourney
	if code := datasetTestGet(t, h, journeyRouteAPIPath(t, route), &after); code != http.StatusOK {
		t.Fatalf("reopen focused link after job deletion status = %d", code)
	}
	if after.Subject.Commit != c2.ID || after.Focus.Stage != "job" || after.Focus.JobID != "job-page-producer" ||
		after.Focus.Pipeline != "producer" || after.Focus.Available || !after.Focus.Historical ||
		after.Focus.UnavailableReason == "" {
		t.Fatalf("historical focus = %+v", after.Focus)
	}
	if after.Requested == nil || after.Requested.Job != "job-page-producer" {
		t.Fatalf("requested focus = %+v", after.Requested)
	}
	if after.Reproducible == nil || after.Reproducible.JobID != "job-page-producer" {
		t.Fatalf("reproducible focus = %+v", after.Reproducible)
	}
	if after.Reproducible.SnapshotMatch == nil || *after.Reproducible.SnapshotMatch {
		t.Fatalf("snapshot match after job deletion = %+v, want explicit mismatch", after.Reproducible)
	}
	if after.IncidentSummary == nil ||
		!strings.Contains(after.IncidentSummary.SnapshotStatus, "differs from shared snapshot") ||
		!strings.Contains(after.IncidentSummary.Output, "historical focus; producer record unavailable") {
		t.Fatalf("incident after deletion = %+v", after.IncidentSummary)
	}
	byKey := journeyStagesByKey(after)
	jobStage := byKey[client.DatasetJourneyStageJob]
	var gapOK bool
	for _, g := range jobStage.Gaps {
		if g.Code == "producer_job_unreadable" && strings.Contains(g.Message, "durable producer disposition") {
			gapOK = true
		}
	}
	if !gapOK {
		t.Fatalf("job stage gaps = %+v, want durable disposition evidence gap", jobStage.Gaps)
	}
	for _, ev := range jobStage.Evidence {
		if ev.Kind == "manifest" || ev.Kind == "job" || ev.Kind == "explain-job" {
			t.Fatalf("deleted producer fabricated evidence %+v", ev)
		}
	}
	var dispositionEvidence bool
	for _, ev := range jobStage.Evidence {
		if ev.Kind == "producer-disposition" {
			dispositionEvidence = true
		}
	}
	if !dispositionEvidence {
		t.Fatalf("job stage evidence missing durable producer disposition: %+v", jobStage.Evidence)
	}
	for _, lk := range jobStage.Links {
		if lk.Rel == "manifest" || lk.Rel == "job" {
			t.Fatalf("deleted producer emitted unavailable job link %+v", lk)
		}
	}
}

// TestDatasetJourneyDeletedProducerUnprovableFocusAndRecoveryLink verifies
// that an unprovable deleted producer or an unrelated existing producer is
// rejected with an actionable error and a revision-only recovery link, both
// in the API envelope and via the client error type.
func TestDatasetJourneyDeletedProducerUnprovableFocusAndRecoveryLink(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	jobPath := "/api/v1/datasets/journey?repo=data&ref=master&base=" + c1.ID + "&job=job-page-producer"
	var before client.DatasetJourney
	if code := datasetTestGet(t, h, jobPath, &before); code != http.StatusOK {
		t.Fatalf("before deletion status = %d", code)
	}
	if err := d.deleteJobDirect("job-page-producer"); err != nil {
		t.Fatalf("delete job: %v", err)
	}
	// Remove the durable disposition so no relationship proof remains.
	if err := os.RemoveAll(filepath.Join(d.dispositionsRoot(), c2.ID)); err != nil {
		t.Fatalf("remove disposition evidence: %v", err)
	}
	recoveryLink := "#/investigate/data/" + c2.ID
	code, raw := journeyTestDo(t, h, http.MethodGet, jobPath, "")
	if code != http.StatusBadRequest || journeyTestErrorCode(t, raw) != "job_not_related" {
		t.Fatalf("unprovable deleted producer = %d %s", code, raw)
	}
	var env map[string]string
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope %s: %v", raw, err)
	}
	if env["recoveryLink"] != recoveryLink {
		t.Fatalf("recoveryLink = %q, want %q (%s)", env["recoveryLink"], recoveryLink, raw)
	}
	if !strings.Contains(env["error"], recoveryLink) || !strings.Contains(env["error"], "no verified producer relationship") {
		t.Fatalf("actionable error missing recovery link/reason: %q", env["error"])
	}

	// The same rejection is observable through the Go client with the stable
	// recovery link field.
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	_, err := c.DatasetJourney(client.DatasetJourneyQuery{Repo: "data", Ref: "master", Base: c1.ID, Job: "job-page-producer"})
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("client error = %v, want *client.Error", err)
	}
	if apiErr.Status != http.StatusBadRequest || apiErr.Code != "job_not_related" || apiErr.RecoveryLink != recoveryLink {
		t.Fatalf("client error = %+v, want 400 job_not_related recovery %q", apiErr, recoveryLink)
	}

	// An existing unrelated producer remains rejected with the same recovery
	// link, and the unfocused revision remains available.
	unrelated := promotionTestJobRec("job-unrelated-producer", "other", c1.ID, "manifest-other", nil)
	promotionTestWriteJob(t, d, unrelated)
	unrelatedPath := "/api/v1/datasets/journey?repo=data&ref=" + c2.ID + "&job=job-unrelated-producer"
	code, raw = journeyTestDo(t, h, http.MethodGet, unrelatedPath, "")
	if code != http.StatusBadRequest || journeyTestErrorCode(t, raw) != "job_not_related" ||
		!strings.Contains(string(raw), recoveryLink) {
		t.Fatalf("unrelated existing producer = %d %s", code, raw)
	}
	var unfocused client.DatasetJourney
	if code := datasetTestGet(t, h, "/api/v1/datasets/journey?repo=data&ref="+c2.ID, &unfocused); code != http.StatusOK {
		t.Fatalf("unfocused revision after rejection status = %d", code)
	}
}

// TestDatasetJourneyDeletedSourceRevisionWithFocusUnavailable verifies that a
// deleted source revision reports the revision as unavailable (404) rather
// than a misleading producer-focus error.
func TestDatasetJourneyDeletedSourceRevisionWithFocusUnavailable(t *testing.T) {
	d, h, c1, c2 := datasetPagesFixture(t)
	path := "/api/v1/datasets/journey?repo=data&ref=" + c2.ID + "&base=" + c1.ID + "&job=job-page-producer"
	if code := datasetTestGet(t, h, path, nil); code != http.StatusOK {
		t.Fatalf("journey before revision deletion status = %d", code)
	}
	if err := d.deleteCommit(c2.ID); err != nil {
		t.Fatalf("delete source revision: %v", err)
	}
	code, raw := journeyTestDo(t, h, http.MethodGet, path, "")
	if code != http.StatusNotFound {
		t.Fatalf("deleted source revision status = %d, want 404: %s", code, raw)
	}
	if strings.Contains(string(raw), "job_not_related") || strings.Contains(string(raw), "focus_mismatch") {
		t.Fatalf("deleted source revision returned misleading focus error: %s", raw)
	}
	if !strings.Contains(string(raw), "not found") {
		t.Fatalf("deleted source revision error is not explicit: %s", raw)
	}
}

// TestDatasetJourneyBaseRelationshipLabels covers the relationship label
// model across API fields, summary, and incident output for newer base, older
// non-parent base, other-branch base, immediate parent (implicit and explicit),
// and no base. Argument order never implies chronology.
func TestDatasetJourneyBaseRelationshipLabels(t *testing.T) {
	d := newExplainTestDaemon(t)
	c0 := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "0"}, nil, nil)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "1"}, nil, nil)
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "2"}, nil, nil)
	if _, err := d.store.RetargetBranch("data", "other", c0.ID); err != nil {
		t.Fatalf("create other branch: %v", err)
	}
	cOther := datasetTestCommit(t, d, "data", "other", map[string]string{"a.txt": "other"}, nil, nil)
	h := datasetPagesHandler(d)

	cases := []struct {
		name       string
		path       string
		wantKind   string
		wantLabel  string
		wantSource string
		wantBase   string
	}{
		{"newer base", "/api/v1/datasets/journey?repo=data&ref=" + c1.ID + "&base=" + c2.ID,
			client.DatasetJourneyBaseRelationshipComparisonBase, client.DatasetJourneyBaseRelationshipLabelComparisonBase, "explicit", c2.ID},
		{"older non-parent base", "/api/v1/datasets/journey?repo=data&ref=" + c2.ID + "&base=" + c0.ID,
			client.DatasetJourneyBaseRelationshipComparisonBase, client.DatasetJourneyBaseRelationshipLabelComparisonBase, "explicit", c0.ID},
		{"other branch base", "/api/v1/datasets/journey?repo=data&ref=" + c2.ID + "&base=" + cOther.ID,
			client.DatasetJourneyBaseRelationshipComparisonBase, client.DatasetJourneyBaseRelationshipLabelComparisonBase, "explicit", cOther.ID},
		{"implicit immediate parent", "/api/v1/datasets/journey?repo=data&ref=" + c2.ID,
			client.DatasetJourneyBaseRelationshipParent, client.DatasetJourneyBaseRelationshipLabelParent, "parent", c1.ID},
		{"explicit immediate parent simplified", "/api/v1/datasets/journey?repo=data&ref=" + c2.ID + "&base=" + c1.ID,
			client.DatasetJourneyBaseRelationshipParent, client.DatasetJourneyBaseRelationshipLabelParent, "explicit", c1.ID},
		{"no base", "/api/v1/datasets/journey?repo=data&ref=" + c0.ID,
			client.DatasetJourneyBaseRelationshipNone, client.DatasetJourneyBaseRelationshipLabelComparisonBase, "none", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out client.DatasetJourney
			if code := datasetTestGet(t, h, tc.path, &out); code != http.StatusOK {
				t.Fatalf("journey status = %d", code)
			}
			rel := out.BaseRelationship
			if rel == nil || rel.Kind != tc.wantKind || rel.Label != tc.wantLabel || rel.Source != tc.wantSource || rel.Commit != tc.wantBase {
				t.Fatalf("baseRelationship = %+v, want kind=%s label=%s source=%s commit=%s", rel, tc.wantKind, tc.wantLabel, tc.wantSource, tc.wantBase)
			}
			if out.Summary == nil || out.Summary.DataChanged.BaseRelationship != tc.wantKind || out.Summary.DataChanged.BaseLabel != tc.wantLabel {
				t.Fatalf("summary dataChanged = %+v", out.Summary)
			}
			inc := out.IncidentSummary
			if inc == nil || inc.BaseRelationship != tc.wantKind || inc.BaseLabel != tc.wantLabel {
				t.Fatalf("incident relationship = %+v", inc)
			}
			wantLine := tc.wantLabel + ": "
			if tc.wantBase == "" {
				wantLine += "none resolved"
			} else if tc.wantKind == client.DatasetJourneyBaseRelationshipParent {
				wantLine += "data at commit " + tc.wantBase
			} else {
				wantLine += "data at commit " + tc.wantBase
			}
			if !strings.Contains(inc.Text, wantLine) {
				t.Fatalf("incident text missing %q:\n%s", wantLine, inc.Text)
			}
			if strings.Contains(inc.Text, "Previous:") {
				t.Fatalf("incident text still uses Previous label:\n%s", inc.Text)
			}
		})
	}
}
