package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
