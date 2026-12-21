package main

import (
	"net/http"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

// TestDatasetExplorationPreviewProfileAndActionFlow exercises one operator
// exploration session end to end against the full daemon API handler: browse,
// preview, bounded profiling, history, promote, rollback, and the post-action
// page observations. Read-only steps must leave control-plane state
// byte-identical; actions apply once and replay by idempotency key.
func TestDatasetExplorationPreviewProfileAndActionFlow(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := datasetTestCommit(t, d, "data", "master", map[string]string{
		"orders.csv": "id,amount\n1,10.50\n2,20.00\n",
		"notes.txt":  "base notes\n",
		"old.csv":    "x\n1\n",
	}, nil, nil)
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := datasetTestCommit(t, d, "data", "staging", map[string]string{
		"orders.csv": "id,amount,active\n1,10.5,true\n2,20,false\n3,,true\n",
		"notes.txt":  "candidate notes for preview\n",
		"new.csv":    "k,v\na,1\n",
	}, []string{"old.csv"}, []string{base.ID})
	job := promotionTestJobRec("job-explore-producer", "explore", source.ID, "manifest-explore", source.Provenance)
	job.InputCommits = []string{base.ID}
	job.Quality = &client.JobQuality{
		State:           client.QualityStatePassed,
		Passed:          true,
		ReportAvailable: true,
	}
	promotionTestWriteJob(t, d, job)
	if err := quality.SaveReport(d.jobDir(job.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion,
		JobID:         job.ID,
		Pipeline:      job.Pipeline,
		OutputCommit:  source.ID,
		Passed:        true,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusPassed,
			Passed: true, Reason: "ok",
		}},
	}); err != nil {
		t.Fatalf("save quality report: %v", err)
	}

	h := d.apiHandler()
	// Warm the lazily rebuilt derived job index so the snapshot below measures
	// only mutations caused by the exploration requests.
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/jobs?history=0", "", nil); code != http.StatusOK {
		t.Fatalf("warm jobs index = %d %s", code, raw)
	}
	before := promotionTestSnapshotState(t, d)

	// Browse the resolved revision.
	var files client.DatasetFiles
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/files?repo=data&ref="+source.ID+"&sort=path", "", &files); code != http.StatusOK {
		t.Fatalf("files = %d %s", code, raw)
	}
	if files.Total != 3 || len(files.Files) != 3 || files.Files[0].Path != "new.csv" ||
		files.Files[1].Path != "notes.txt" || files.Files[2].Path != "orders.csv" || !files.Complete {
		t.Fatalf("browse files = %+v", files)
	}

	// Preview a text file and a bounded table slice.
	var textPrev client.DatasetFilePreview
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/file?repo=data&ref="+source.ID+"&path=notes.txt", "", &textPrev); code != http.StatusOK {
		t.Fatalf("text preview = %d %s", code, raw)
	}
	if !textPrev.PreviewAvailable || textPrev.Preview == nil || textPrev.Preview.Kind != "text" ||
		textPrev.Preview.Text != "candidate notes for preview\n" ||
		textPrev.RawPath != "/api/v1/commits/"+source.ID+"/files/notes.txt" {
		t.Fatalf("text preview = %+v body=%+v", textPrev, textPrev.Preview)
	}
	var tablePrev client.DatasetFilePreview
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/file?repo=data&ref="+source.ID+"&path=orders.csv&maxRows=1", "", &tablePrev); code != http.StatusOK {
		t.Fatalf("table preview = %d %s", code, raw)
	}
	if !tablePrev.PreviewAvailable || tablePrev.Preview == nil || tablePrev.Preview.Kind != "table" ||
		len(tablePrev.Preview.Columns) != 3 || tablePrev.Preview.Columns[2] != "active" ||
		len(tablePrev.Preview.Rows) != 1 || tablePrev.Preview.Rows[0][0] != "1" ||
		tablePrev.Preview.Rows[0][2] != "true" || !tablePrev.Preview.Truncated ||
		tablePrev.Preview.Truncation != "rows" {
		t.Fatalf("table preview = %+v body=%+v", tablePrev, tablePrev.Preview)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/file?repo=data&ref="+source.ID+"&path=missing.txt", nil); code != http.StatusNotFound {
		t.Fatalf("missing preview status = %d", code)
	}

	// Bounded profile: format distribution, column inference, missing values,
	// numeric summary, and parent schema changes, deterministic across reads.
	profilePath := "/api/v1/datasets/profile?repo=data&ref=" + source.ID + "&maxFiles=10&maxRows=100&maxBytes=10000"
	code1, raw1 := datasetFlowDo(t, h, "GET", profilePath, "", nil)
	code2, raw2 := datasetFlowDo(t, h, "GET", profilePath, "", nil)
	if code1 != http.StatusOK || code2 != http.StatusOK || raw1 != raw2 {
		t.Fatalf("profile determinism = %d/%d equal=%t", code1, code2, raw1 == raw2)
	}
	var prof client.DatasetProfile
	if code, raw := datasetFlowDo(t, h, "GET", profilePath, "", &prof); code != http.StatusOK {
		t.Fatalf("profile = %d %s", code, raw)
	}
	if prof.SchemaVersion != client.DatasetPageSchemaVersion || prof.Revision.Commit != source.ID ||
		prof.Limits.MaxFiles != 10 || prof.Limits.MaxRows != 100 || prof.Limits.MaxBytes != 10000 ||
		!prof.Complete || prof.Truncated || len(prof.Gaps) != 0 {
		t.Fatalf("profile header = %+v limits=%+v gaps=%v", prof, prof.Limits, prof.Gaps)
	}
	if prof.Summary.TotalFiles != 3 || prof.Summary.TabularFiles != 2 || prof.Summary.FilesProfiled != 2 ||
		prof.Summary.SchemaChanges != 3 {
		t.Fatalf("profile summary = %+v", prof.Summary)
	}
	formats := map[string]int{}
	for _, f := range prof.Formats {
		formats[f.Format] = f.Files
	}
	if formats["csv"] != 2 || formats["text"] != 1 {
		t.Fatalf("profile formats = %+v", prof.Formats)
	}
	var orders *client.DatasetProfileTable
	for i := range prof.Tables {
		if prof.Tables[i].Path == "orders.csv" {
			orders = &prof.Tables[i]
		}
	}
	if orders == nil || orders.RowsRead != 3 || orders.Truncated || len(orders.Columns) != 3 {
		t.Fatalf("orders profile = %+v", orders)
	}
	cols := map[string]client.DatasetProfileColumn{}
	for _, c := range orders.Columns {
		cols[c.Name] = c
	}
	if cols["id"].Type != "integer" || cols["amount"].Type != "number" || cols["amount"].MissingCount != 1 ||
		cols["active"].Type != "boolean" || cols["amount"].Numeric == nil ||
		cols["amount"].Numeric.Min != 10.5 || cols["amount"].Numeric.Max != 20 {
		t.Fatalf("orders columns = %+v", orders.Columns)
	}
	changes := map[string]string{}
	for _, c := range prof.SchemaChanges {
		changes[c.Path+":"+c.Kind+":"+c.Column] = c.To
	}
	if len(changes) != 3 || changes["new.csv:added_file:"] != "" ||
		changes["old.csv:removed_file:"] != "" || changes["orders.csv:added_column:active"] != "boolean" {
		t.Fatalf("profile schema changes = %+v", prof.SchemaChanges)
	}
	// Bounds above the documented caps clamp to the server maxima; negatives
	// are request errors.
	var clamped client.DatasetProfile
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/profile?repo=data&ref="+source.ID+"&maxFiles=9999&maxRows=99999&maxBytes=99999999", "", &clamped); code != http.StatusOK {
		t.Fatalf("clamped profile = %d %s", code, raw)
	}
	if clamped.Limits.MaxFiles != 200 || clamped.Limits.MaxRows != 5000 || clamped.Limits.MaxBytes != 8388608 {
		t.Fatalf("clamped limits = %+v", clamped.Limits)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/profile?repo=data&ref="+source.ID+"&maxFiles=-1", nil); code != http.StatusBadRequest {
		t.Fatalf("negative profile bound status = %d", code)
	}

	// History and promotion evidence before any action.
	var hist client.DatasetHistory
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/history?repo=data&ref="+source.ID, "", &hist); code != http.StatusOK {
		t.Fatalf("history = %d %s", code, raw)
	}
	if hist.Head != source.ID || len(hist.Commits) != 2 || hist.Commits[0].ID != source.ID ||
		hist.Commits[1].ID != base.ID || hist.Total == nil || *hist.Total != 2 {
		t.Fatalf("history = %+v", hist)
	}
	var promos client.PromotionList
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/promotions?destination=data@production", "", &promos); code != http.StatusOK || len(promos.Promotions) != 0 {
		t.Fatalf("promotions before apply = %d %s", code, raw)
	}

	// Every exploration read above left state byte-identical.
	after := promotionTestSnapshotState(t, d)
	if len(before) != len(after) {
		t.Fatalf("read-only exploration mutated state: %d -> %d files", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("read-only exploration mutated %s", k)
		}
	}

	// Promote preview is read-only; apply pins the reviewed plan and key.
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
	for k, v := range after {
		if afterPlan[k] != v {
			t.Fatalf("promotion plan mutated %s", k)
		}
	}

	applyBody := `{"action":"promote","source":"data@` + source.ID + `","destination":"data@production","expectedDestinationHead":"` + base.ID +
		`","expectedSourceCommit":"` + source.ID + `","expectedPlanHash":"` + plan.PlanHash + `","validationPolicy":"require","idempotencyKey":"explore-promote-key"}`
	var rec client.PromotionRecord
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions", applyBody, &rec); code != http.StatusOK {
		t.Fatalf("promote apply = %d %s", code, raw)
	}
	if rec.Status != promotion.StatusCompleted || !rec.Result.BranchMoved || rec.Result.ToHead != source.ID {
		t.Fatalf("promote record = %+v", rec)
	}
	var replay client.PromotionRecord
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions", applyBody, &replay); code != http.StatusOK {
		t.Fatalf("promote replay = %d %s", code, raw)
	}
	if replay.ID != rec.ID || !replay.Replayed || replay.Status != promotion.StatusCompleted {
		t.Fatalf("promote replay = %+v", replay)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("production head = %q, want %s", head, source.ID)
	}

	// The page observes the completed promotion and its rollback availability,
	// and the History tab can merge the promotion record for the destination.
	var ov client.DatasetOverview
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/overview?repo=data&ref=production", "", &ov); code != http.StatusOK {
		t.Fatalf("overview after promote = %d %s", code, raw)
	}
	if ov.Revision.Commit != source.ID || ov.Promotion.Destination != "data@production" ||
		ov.Promotion.LatestRecordID != rec.ID || ov.Promotion.LatestStatus != promotion.StatusCompleted ||
		!ov.Promotion.RollbackAvailable {
		t.Fatalf("overview after promote = %+v promotion=%+v", ov, ov.Promotion)
	}
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/promotions?destination=data@production", "", &promos); code != http.StatusOK ||
		len(promos.Promotions) != 1 || promos.Promotions[0].ID != rec.ID {
		t.Fatalf("promotions after apply = %d %s %+v", code, raw, promos)
	}
	var postProfile client.DatasetProfile
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/profile?repo=data&ref=production&maxRows=100&maxBytes=10000", "", &postProfile); code != http.StatusOK {
		t.Fatalf("profile after promote = %d %s", code, raw)
	}
	if postProfile.Revision.Commit != source.ID || postProfile.Revision.Ref != "production" || !postProfile.Complete {
		t.Fatalf("profile after promote = %+v", postProfile)
	}

	// Rollback preview and apply restore the prior revision. Rollback never
	// notifies or replays downstream pipelines.
	rollbackPlanBody := `{"action":"rollback","destination":"data@production","validationPolicy":"require"}`
	var rplan client.PromotionPlan
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions/plan", rollbackPlanBody, &rplan); code != http.StatusOK {
		t.Fatalf("rollback plan = %d %s", code, raw)
	}
	if !rplan.Applyable || rplan.ResultRevision != base.ID || rplan.RollbackOf != rec.ID || rplan.DownstreamPolicy != "none" {
		t.Fatalf("rollback plan = %+v", rplan)
	}
	rollbackBody := `{"action":"rollback","destination":"data@production","expectedDestinationHead":"` + source.ID +
		`","expectedPlanHash":"` + rplan.PlanHash + `","validationPolicy":"require","idempotencyKey":"explore-rollback-key"}`
	var rrec client.PromotionRecord
	if code, raw := datasetFlowDo(t, h, "POST", "/api/v1/promotions", rollbackBody, &rrec); code != http.StatusOK {
		t.Fatalf("rollback apply = %d %s", code, raw)
	}
	if rrec.Action != promotion.ActionRollback || rrec.Status != promotion.StatusCompleted ||
		rrec.Result.DownstreamTriggered || rrec.RollbackOf != rec.ID {
		t.Fatalf("rollback record = %+v", rrec)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("production head after rollback = %q, want %s", head, base.ID)
	}

	// Exploration after rollback reflects the restored revision: base text
	// preview and a complete profile with no schema changes (root commit).
	var restored client.DatasetFilePreview
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/file?repo=data&ref=production&path=notes.txt", "", &restored); code != http.StatusOK ||
		restored.Preview == nil || restored.Preview.Text != "base notes\n" {
		t.Fatalf("restored preview = %d %s %+v", code, raw, restored)
	}
	var restoredProfile client.DatasetProfile
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/profile?repo=data&ref=production", "", &restoredProfile); code != http.StatusOK {
		t.Fatalf("restored profile = %d %s", code, raw)
	}
	var restoredOrders *client.DatasetProfileTable
	for i := range restoredProfile.Tables {
		if restoredProfile.Tables[i].Path == "orders.csv" {
			restoredOrders = &restoredProfile.Tables[i]
		}
	}
	if restoredProfile.Revision.Commit != base.ID || !restoredProfile.Complete || len(restoredProfile.SchemaChanges) != 0 ||
		len(restoredProfile.Tables) != 2 || restoredOrders == nil ||
		len(restoredOrders.Columns) != 2 || restoredOrders.Columns[1].Name != "amount" {
		t.Fatalf("restored profile = %+v", restoredProfile)
	}
	if code, raw := datasetFlowDo(t, h, "GET", "/api/v1/datasets/overview?repo=data&ref=production", "", &ov); code != http.StatusOK ||
		ov.Promotion.LatestRecordID != rrec.ID || ov.Promotion.LatestStatus != promotion.StatusCompleted ||
		ov.Promotion.RollbackAvailable {
		t.Fatalf("overview after rollback = %d %s %+v promotion=%+v", code, raw, ov, ov.Promotion)
	}
	if strings.Contains(raw1, "candidate notes") {
		t.Fatalf("profile leaked preview content: %s", raw1)
	}
}
