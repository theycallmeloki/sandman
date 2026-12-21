package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

func TestDatasetPagesHistory(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "one"}, nil, nil)
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "two"}, nil, []string{c1.ID})
	c3 := datasetTestCommit(t, d, "data", "master", map[string]string{"b.txt": "three"}, nil, []string{c2.ID})
	h := datasetPagesHandler(d)

	var hist client.DatasetHistory
	if code := datasetTestGet(t, h, "/api/v1/datasets/history?repo=data&ref=master&limit=2", &hist); code != http.StatusOK {
		t.Fatalf("history status = %d", code)
	}
	if hist.SchemaVersion != client.DatasetPageSchemaVersion || hist.Repo != "data" || hist.Branch != "master" || hist.Head != c3.ID {
		t.Fatalf("history header = %+v", hist)
	}
	if hist.Total == nil || *hist.Total != 3 || len(hist.Commits) != 2 || hist.Commits[0].ID != c3.ID || hist.Commits[1].ID != c2.ID ||
		!hist.HasMore || hist.Truncated || len(hist.Gaps) != 0 {
		t.Fatalf("history page = %+v", hist)
	}
	if hist.Commits[0].ParentID != c2.ID || !hist.Commits[0].Finished || len(hist.Commits[0].Provenance) != 1 || hist.Commits[0].Provenance[0] != c2.ID {
		t.Fatalf("history commit metadata = %+v", hist.Commits[0])
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/history?repo=data&ref=master&limit=2&offset=2", &hist); code != http.StatusOK {
		t.Fatalf("history offset status = %d", code)
	}
	if hist.Total == nil || *hist.Total != 3 || len(hist.Commits) != 1 || hist.Commits[0].ID != c1.ID || hist.HasMore || hist.Offset != 2 {
		t.Fatalf("history offset page = %+v", hist)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/history?repo=data&ref="+c2.ID, &hist); code != http.StatusOK {
		t.Fatalf("history commit ref status = %d", code)
	}
	if hist.Head != c2.ID || hist.Total == nil || *hist.Total != 2 || len(hist.Commits) != 2 || hist.Commits[1].ID != c1.ID {
		t.Fatalf("history commit ref = %+v", hist)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/history?repo=data", nil); code != http.StatusBadRequest {
		t.Fatalf("history missing ref status = %d", code)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/history?repo=data&ref=master&offset=-1", nil); code != http.StatusBadRequest {
		t.Fatalf("history negative offset status = %d", code)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/history?repo=missing&ref=master", nil); code != http.StatusNotFound {
		t.Fatalf("history missing repo status = %d", code)
	}
}

func datasetFlowHandler(d *daemon) http.Handler { return d.apiHandler() }

func datasetFlowDo(t *testing.T, h http.Handler, method, path, body string, out any) (int, string) {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if out != nil && rr.Code >= 200 && rr.Code < 300 {
		if err := json.Unmarshal(rr.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: decode: %v\n%s", method, path, err, rr.Body.String())
		}
	}
	return rr.Code, rr.Body.String()
}

func TestDatasetPageWorkflowNavigationAndActions(t *testing.T) {
	d, _, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	h := datasetFlowHandler(d)

	// The dataset page shell, helper module, and routed view are embedded and
	// served with the rest of the dashboard assets.
	for _, p := range []string{"/", "/ui/app.js", "/ui/dataset.js", "/ui/views/Dataset.js"} {
		code, body := datasetFlowDo(t, h, "GET", p, "", nil)
		if code != http.StatusOK || body == "" {
			t.Fatalf("GET %s = %d (%d bytes)", p, code, len(body))
		}
	}

	// Warm the existing derived job index (rebuilt lazily on first read) so
	// the snapshot below measures control-plane state mutations only.
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/jobs?history=0", "", nil); code != http.StatusOK {
		t.Fatalf("warm jobs index = %d %s", code, raw)
	}

	// Read-only dataset tab flow: overview -> browse -> preview -> compare ->
	// lineage -> quality -> history -> consumers. Every GET must leave state
	// byte-identical.
	before := promotionTestSnapshotState(t, d)
	basePath := "/api/v1/datasets/overview?repo=data&ref=" + source.ID
	var ov client.DatasetOverview
	if code, raw := datasetFlowDo(t, h, "GET", basePath, "", &ov); code != http.StatusOK {
		t.Fatalf("overview = %d %s", code, raw)
	}
	if ov.Revision.Commit != source.ID || ov.Files.Count != 2 || !ov.ChangedFiles.HasBase ||
		ov.Quality.State != "passed" || ov.Promotion.Destination != "data@staging" {
		t.Fatalf("overview = %+v", ov)
	}
	var files client.DatasetFiles
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/files?repo=data&ref="+source.ID+"&sort=path", "", &files); code != http.StatusOK || files.Total != 2 {
		t.Fatalf("files = %d %s", code, raw)
	}
	var prev client.DatasetFilePreview
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/file?repo=data&ref="+source.ID+"&path=a.txt", "", &prev); code != http.StatusOK || !prev.PreviewAvailable || prev.Preview == nil || prev.Preview.Text != "new" {
		t.Fatalf("preview = %d %s %+v", code, raw, prev)
	}
	var changed client.DatasetChangedFiles
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/changed-files?repo=data&ref="+source.ID, "", &changed); code != http.StatusOK || !changed.HasBase || changed.Base.Commit != base.ID || changed.Total != 3 {
		t.Fatalf("changed-files = %d %s %+v", code, raw, changed)
	}
	var diff client.DatasetDiff
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/diff?fromRepo=data&fromRef="+base.ID+"&toRepo=data&toRef="+source.ID, "", &diff); code != http.StatusOK || diff.Summary.TotalChanges != 3 {
		t.Fatalf("diff = %d %s %+v", code, raw, diff)
	}
	var lin client.DatasetLineage
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/lineage?repo=data&ref="+source.ID, "", &lin); code != http.StatusOK || lin.Root != source.ID || len(lin.Nodes) == 0 {
		t.Fatalf("lineage = %d %s %+v", code, raw, lin)
	}
	var qual client.DatasetQuality
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/quality?repo=data&ref="+source.ID, "", &qual); code != http.StatusOK || qual.Outcome != "passed" || len(qual.ProducerJobs) != 1 {
		t.Fatalf("quality = %d %s %+v", code, raw, qual)
	}
	var hist client.DatasetHistory
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/history?repo=data&ref="+source.ID, "", &hist); code != http.StatusOK || len(hist.Commits) != 2 || hist.Commits[1].ID != base.ID {
		t.Fatalf("history = %d %s %+v", code, raw, hist)
	}
	var consumers client.DatasetConsumers
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/consumers?repo=data&ref="+source.ID, "", &consumers); code != http.StatusOK || consumers.Revision.Commit != source.ID {
		t.Fatalf("consumers = %d %s %+v", code, raw, consumers)
	}
	var promos client.PromotionList
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/promotions?destination=data@production", "", &promos); code != http.StatusOK || len(promos.Promotions) != 0 {
		t.Fatalf("promotions list = %d %s %+v", code, raw, promos)
	}
	after := promotionTestSnapshotState(t, d)
	if len(before) != len(after) {
		added := []string{}
		for k := range after {
			if _, ok := before[k]; !ok {
				added = append(added, k)
			}
		}
		t.Fatalf("read-only dataset flow mutated state: %d -> %d files added=%v", len(before), len(after), added)
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("read-only dataset flow mutated %s", k)
		}
	}

	// Promote preview is read-only and its reviewed plan is applicable.
	planBody := `{"action":"promote","source":"data@` + source.ID + `","destination":"data@production","validationPolicy":"require"}`
	var plan client.PromotionPlan
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions/plan", planBody, &plan); code != http.StatusOK {
		t.Fatalf("promote plan = %d %s", code, raw)
	}
	if !plan.Applyable || plan.ExpectedDestinationHead != base.ID || plan.ResultRevision != source.ID || plan.PlanHash == "" {
		t.Fatalf("promote plan = %+v", plan)
	}
	afterPlan := promotionTestSnapshotState(t, d)
	if len(afterPlan) != len(after) {
		t.Fatalf("promotion plan mutated state: %d -> %d files", len(after), len(afterPlan))
	}
	for k, v := range afterPlan {
		if before[k] != v {
			t.Fatalf("promotion plan mutated %s", k)
		}
	}

	// Apply the reviewed plan with pinned head/source/plan hash and key.
	applyKey := "dataset-page-promote-key"
	applyBody := `{"action":"promote","source":"data@` + source.ID + `","destination":"data@production","expectedDestinationHead":"` + base.ID +
		`","expectedSourceCommit":"` + source.ID + `","expectedPlanHash":"` + plan.PlanHash + `","validationPolicy":"require","idempotencyKey":"` + applyKey + `"}`
	var rec client.PromotionRecord
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions", applyBody, &rec); code != http.StatusOK {
		t.Fatalf("promote apply = %d %s", code, raw)
	}
	if rec.Status != promotion.StatusCompleted || !rec.Result.BranchMoved || rec.Result.ToHead != source.ID {
		t.Fatalf("promote record = %+v", rec)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("production head = %q, want %s", head, source.ID)
	}

	// Overview now shows the completed promotion and rollback availability.
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/overview?repo=data&ref=production", "", &ov); code != http.StatusOK {
		t.Fatalf("overview after promote = %d %s", code, raw)
	}
	if ov.Promotion.LatestRecordID != rec.ID || ov.Promotion.LatestStatus != promotion.StatusCompleted || !ov.Promotion.RollbackAvailable {
		t.Fatalf("promotion observation = %+v", ov.Promotion)
	}

	// Rollback preview + apply restores the prior revision without downstream
	// delivery replay.
	rollbackPlanBody := `{"action":"rollback","destination":"data@production","validationPolicy":"require"}`
	var rplan client.PromotionPlan
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions/plan", rollbackPlanBody, &rplan); code != http.StatusOK {
		t.Fatalf("rollback plan = %d %s", code, raw)
	}
	if !rplan.Applyable || rplan.ResultRevision != base.ID || rplan.RollbackOf != rec.ID || rplan.DownstreamPolicy != "none" {
		t.Fatalf("rollback plan = %+v", rplan)
	}
	rollbackKey := "dataset-page-rollback-key"
	rollbackBody := `{"action":"rollback","destination":"data@production","expectedDestinationHead":"` + source.ID +
		`","expectedPlanHash":"` + rplan.PlanHash + `","validationPolicy":"require","idempotencyKey":"` + rollbackKey + `"}`
	var rrec client.PromotionRecord
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions", rollbackBody, &rrec); code != http.StatusOK {
		t.Fatalf("rollback apply = %d %s", code, raw)
	}
	if rrec.Action != promotion.ActionRollback || rrec.Status != promotion.StatusCompleted || rrec.Result.DownstreamTriggered || rrec.RollbackOf != rec.ID {
		t.Fatalf("rollback record = %+v", rrec)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("production head after rollback = %q, want %s", head, base.ID)
	}
}

func TestDatasetPageAccessControlsAndCrossOriginGuard(t *testing.T) {
	d, _, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	d.auth = authConfig{User: "alice", Password: "fixture-pass"}
	h := d.apiHandler()
	authReq := func(method, path, body string, auth, sameOrigin bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if auth {
			req.SetBasicAuth("alice", "fixture-pass")
		}
		if sameOrigin {
			req.Header.Set("Origin", "http://example.com")
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// Every dataset read route and the embedded dataset UI require auth.
	readPaths := []string{
		"/api/v1/datasets/overview?repo=data&ref=" + source.ID,
		"/api/v1/datasets/files?repo=data&ref=" + source.ID,
		"/api/v1/datasets/file?repo=data&ref=" + source.ID + "&path=a.txt",
		"/api/v1/datasets/profile?repo=data&ref=" + source.ID,
		"/api/v1/datasets/changed-files?repo=data&ref=" + source.ID,
		"/api/v1/datasets/quality?repo=data&ref=" + source.ID,
		"/api/v1/datasets/consumers?repo=data&ref=" + source.ID,
		"/api/v1/datasets/history?repo=data&ref=" + source.ID,
		"/api/v1/datasets/lineage?repo=data&ref=" + source.ID,
		"/api/v1/promotions?destination=data@production",
		"/ui/views/Dataset.js",
		"/ui/dataset.js",
	}
	for _, p := range readPaths {
		rec := authReq("GET", p, "", false, false)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"unauthorized"`) {
			t.Fatalf("unauth GET %s = %d %s", p, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != `Basic realm="sandman"` {
			t.Fatalf("unauth GET %s challenge = %q", p, got)
		}
		if ok := authReq("GET", p, "", true, false); ok.Code == http.StatusUnauthorized {
			t.Fatalf("authorized GET %s still 401: %s", p, ok.Body.String())
		} else if ok.Code >= 400 {
			t.Fatalf("authorized GET %s = %d %s", p, ok.Code, ok.Body.String())
		}
	}

	// Unauthenticated plan/apply are refused before any mutation.
	if rec := authReq("POST", "/api/v1/promotions/plan", `{"action":"promote","source":"data@`+source.ID+`","destination":"data@production"}`, false, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth plan = %d %s", rec.Code, rec.Body.String())
	}
	applyBody := `{"action":"promote","source":"data@` + source.ID + `","destination":"data@production","expectedDestinationHead":"` + base.ID +
		`","validationPolicy":"require","idempotencyKey":"cross-origin-key"}`
	if rec := authReq("POST", "/api/v1/promotions", applyBody, false, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth apply = %d %s", rec.Code, rec.Body.String())
	}

	// Authorized browser apply from a foreign Origin (or Sec-Fetch-Site
	// cross-site) is refused with 403 forbidden and moves nothing.
	before := promotionTestSnapshotState(t, d)
	req := httptest.NewRequest("POST", "/api/v1/promotions", strings.NewReader(applyBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")
	req.SetBasicAuth("alice", "fixture-pass")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), `"forbidden"`) {
		t.Fatalf("cross-origin apply = %d %s", rr.Code, rr.Body.String())
	}
	req = httptest.NewRequest("POST", "/api/v1/promotions", strings.NewReader(applyBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.SetBasicAuth("alice", "fixture-pass")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-site fetch apply = %d %s", rr.Code, rr.Body.String())
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("cross-origin apply moved production head to %q", head)
	}
	// The 403 attempts may audit themselves, but no branch/ref/delivery/promotion
	// mutation occurred: the destination ref and promotion records are intact.
	after := promotionTestSnapshotState(t, d)
	for k, v := range before {
		if strings.Contains(k, "/refs/") && after[k] != v {
			t.Fatalf("cross-origin apply mutated ref %s", k)
		}
	}
	// A same-origin browser apply with a fresh idempotency key and pins is allowed.
	planReq := httptest.NewRequest("POST", "/api/v1/promotions/plan", strings.NewReader(`{"action":"promote","source":"data@`+source.ID+`","destination":"data@production","validationPolicy":"require"}`))
	planReq.Header.Set("Content-Type", "application/json")
	planReq.SetBasicAuth("alice", "fixture-pass")
	planRR := httptest.NewRecorder()
	h.ServeHTTP(planRR, planReq)
	if planRR.Code != http.StatusOK {
		t.Fatalf("authorized plan = %d %s", planRR.Code, planRR.Body.String())
	}
	var plan client.PromotionPlan
	if err := json.Unmarshal(planRR.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	sameBody := `{"action":"promote","source":"data@` + source.ID + `","destination":"data@production","expectedDestinationHead":"` + base.ID +
		`","expectedSourceCommit":"` + source.ID + `","expectedPlanHash":"` + plan.PlanHash + `","validationPolicy":"require","idempotencyKey":"same-origin-key"}`
	same := authReq("POST", "/api/v1/promotions", sameBody, true, true)
	if same.Code != http.StatusOK {
		t.Fatalf("same-origin apply = %d %s", same.Code, same.Body.String())
	}
	var applied client.PromotionRecord
	if err := json.Unmarshal(same.Body.Bytes(), &applied); err != nil || applied.Status != promotion.StatusCompleted {
		t.Fatalf("same-origin apply record = %+v err=%v", applied, err)
	}
}

// TestCrossOriginPromotionApplyGuardWithoutAuth pins that CSRF origin checks
// still apply when Basic Auth is disabled (trusted-LAN compatibility mode).
func TestCrossOriginPromotionApplyGuardWithoutAuth(t *testing.T) {
	d, _, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	h := d.apiHandler()
	body := `{"action":"promote","source":"data@` + source.ID + `","destination":"data@production","expectedDestinationHead":"` + base.ID + `","validationPolicy":"require","idempotencyKey":"noauth-cross"}`
	req := httptest.NewRequest("POST", "/api/v1/promotions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), `"forbidden"`) {
		t.Fatalf("auth-disabled cross-origin apply = %d %s", rr.Code, rr.Body.String())
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("cross-origin apply moved head to %q", head)
	}
}
