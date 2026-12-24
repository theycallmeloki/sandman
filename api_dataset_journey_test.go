package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
