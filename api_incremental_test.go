package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"sandman/client"
)

func incrementalTestPipeline(t *testing.T, d *daemon, name string) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name: name, Transform: &client.Transform{Image: "alpine"},
			Input: explainTestInput("in"), EnableStats: true,
		},
		State: stateRunning, Version: 1,
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", name, err)
	}
}

func incrementalTestJob(t *testing.T, d *daemon, rec *jobRec) {
	t.Helper()
	promotionTestWriteJob(t, d, rec)
}

func incrementalFindDatum(inc *client.JobIncremental, id string) *client.IncrementalDatum {
	for i := range inc.Datums {
		if inc.Datums[i].DatumID == id {
			return &inc.Datums[i]
		}
	}
	return nil
}

func TestIncrementalExplainNewDatumAndDeterministicJSON(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "p")
	rec := &jobRec{
		ID: "j-new", Pipeline: "p", State: stateSuccess, Version: 1, OutputCommit: "out-1",
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		DatumIDs:    []string{"b.txt", "a.txt"},
		DatumStates: map[string]string{"a.txt": stateSuccess, "b.txt": stateSuccess},
		Processed:   2,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: "ha", Outcome: stateSuccess, OutputCommit: "out-1"},
			"b.txt": {Hash: "hb", Outcome: stateSuccess, OutputCommit: "out-1"},
		},
	}
	incrementalTestJob(t, d, rec)

	out, err := d.explainJob("j-new")
	if err != nil {
		t.Fatalf("explainJob: %v", err)
	}
	if out.Incremental == nil {
		t.Fatal("incremental block missing")
	}
	inc := out.Incremental
	if inc.SchemaVersion != client.IncrementalSchemaVersion || !inc.Available || !inc.Complete {
		t.Fatalf("incremental header = %+v", inc)
	}
	if inc.CachePolicy.Mode != "live" {
		t.Fatalf("cache policy = %+v", inc.CachePolicy)
	}
	if inc.Counts.Total != 2 || inc.Counts.Processed != 2 || inc.Counts.Skipped != 0 {
		t.Fatalf("counts = %+v", inc.Counts)
	}
	if len(inc.Counts.ByReason) != 1 || inc.Counts.ByReason[0].Code != client.IncrementalReasonNewDatum || inc.Counts.ByReason[0].Count != 2 {
		t.Fatalf("byReason = %+v", inc.Counts.ByReason)
	}
	if len(inc.Datums) != 2 || inc.Datums[0].DatumID != "a.txt" || inc.Datums[1].DatumID != "b.txt" {
		t.Fatalf("datums not sorted: %+v", inc.Datums)
	}
	if inc.Datums[0].ReasonCode != client.IncrementalReasonNewDatum || inc.Datums[0].Source != "cache" ||
		len(inc.Datums[0].Evidence) != 2 || inc.Datums[0].Evidence[0].Kind != "datum" {
		t.Fatalf("datum reason/evidence = %+v", inc.Datums[0])
	}
	if inc.TransferCache.Available || inc.TransferCache.Known || inc.TransferCache.Source != "none" ||
		inc.TransferCache.Hits != nil || len(inc.TransferCache.Gaps) != 1 ||
		inc.TransferCache.Gaps[0].Code != "worker_cache_evidence_unavailable" {
		t.Fatalf("transfer cache = %+v", inc.TransferCache)
	}
	if len(inc.Gaps) != 0 || inc.DatumsTruncated || !inc.Complete {
		t.Fatalf("gaps/complete = %+v truncated=%t", inc.Gaps, inc.DatumsTruncated)
	}

	// Repeated HTTP GETs over unchanged state are byte-identical.
	mux := http.NewServeMux()
	d.registerExplainRoutes(mux)
	h := http.Handler(mux)
	do := func() string {
		req := httptest.NewRequest("GET", "/api/v1/explain/job/j-new", nil)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("explain status = %d body=%s", rr.Code, rr.Body.String())
		}
		return rr.Body.String()
	}
	body1, body2 := do(), do()
	if body1 != body2 {
		t.Fatal("explain response with incremental block is not deterministic")
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body1), &doc); err != nil {
		t.Fatalf("decode explain body: %v", err)
	}
	if _, ok := doc["incremental"]; !ok {
		t.Fatalf("incremental key missing from explain JSON")
	}
}

func TestIncrementalExplainSkippedAndCarriedReasons(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "p")

	// Live dedup hit: skipped with a successful prior cached entry.
	live := &jobRec{
		ID: "j-live", Pipeline: "p", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSkipped}, Skipped: 1,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: "ha", Outcome: stateSuccess, Files: []fileRef{{Path: "a.txt", Hash: "blob-a", Size: 1}}},
		},
	}
	incrementalTestJob(t, d, live)
	res, err := d.explainJob("j-live")
	if err != nil {
		t.Fatalf("explain live: %v", err)
	}
	dt := incrementalFindDatum(res.Incremental, "a.txt")
	if dt == nil || dt.ReasonCode != client.IncrementalReasonLiveDedupHit || dt.Source != "live_dedup" || dt.Outcome != client.IncrementalOutcomeSkipped {
		t.Fatalf("live skipped datum = %+v", dt)
	}

	// Skipped without evidence is unknown and paired with a gap.
	unknown := &jobRec{
		ID: "j-unknown", Pipeline: "p", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:05Z", Finished: "2026-01-01T00:00:06Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSkipped}, Skipped: 1,
		DatumResults: map[string]datumState{"a.txt": {Hash: "", Outcome: stateSkipped}},
	}
	incrementalTestJob(t, d, unknown)
	res, err = d.explainJob("j-unknown")
	if err != nil {
		t.Fatalf("explain unknown: %v", err)
	}
	dt = incrementalFindDatum(res.Incremental, "a.txt")
	if dt == nil || dt.ReasonCode != client.IncrementalReasonUnknown {
		t.Fatalf("unknown skipped datum = %+v", dt)
	}
	if len(res.Incremental.Gaps) != 1 || res.Incremental.Gaps[0].Code != "cache_reason_unavailable" || res.Incremental.Complete {
		t.Fatalf("unknown skipped gaps/complete = %+v complete=%t", res.Incremental.Gaps, res.Incremental.Complete)
	}

	// Failed-only replay: carried datums are carried_replay_result, the
	// selected failed datum is failed_only_selected.
	replay := &jobRec{
		ID: "j-replay", Pipeline: "p", State: stateFailure, Version: 1,
		ReplayOf: "j-orig", ReplayMode: client.ReplayModeFailedOnly, ReplayOnlyDatums: []string{"b.txt"},
		Started: "2026-01-01T00:00:10Z", Finished: "2026-01-01T00:00:11Z",
		DatumIDs:    []string{"a.txt", "b.txt"},
		DatumStates: map[string]string{"a.txt": stateSkipped, "b.txt": stateFailed},
		Skipped:     1, Failed: 1,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: "ha", Outcome: stateSkipped, CarriedFromJob: "j-orig", CarriedFromOutputCommit: "out-orig"},
			"b.txt": {Hash: "hb", Outcome: stateFailed},
		},
	}
	incrementalTestJob(t, d, replay)
	res, err = d.explainJob("j-replay")
	if err != nil {
		t.Fatalf("explain replay: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil || got.ReasonCode != client.IncrementalReasonCarriedReplayResult || got.CarriedFromJob != "j-orig" {
		t.Fatalf("carried datum = %+v", got)
	}
	if got := incrementalFindDatum(res.Incremental, "b.txt"); got == nil || got.ReasonCode != client.IncrementalReasonFailedOnlySelected {
		t.Fatalf("selected failed datum = %+v", got)
	}
	if res.Incremental.Counts.Total != 2 || res.Incremental.Counts.Skipped != 1 || res.Incremental.Counts.Failed != 1 {
		t.Fatalf("replay counts = %+v", res.Incremental.Counts)
	}
	if res.Incremental.CachePolicy.Mode != "isolated-historical" {
		t.Fatalf("replay cache policy = %+v", res.Incremental.CachePolicy)
	}

	// Full replay executes every selected datum.
	full := &jobRec{
		ID: "j-full", Pipeline: "p", State: stateSuccess, Version: 1,
		ReplayOf: "j-orig", ReplayMode: client.ReplayModeFull,
		Started: "2026-01-01T00:00:20Z", Finished: "2026-01-01T00:00:21Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess}, Processed: 1,
		DatumResults: map[string]datumState{"a.txt": {Hash: "ha", Outcome: stateSuccess}},
	}
	incrementalTestJob(t, d, full)
	res, err = d.explainJob("j-full")
	if err != nil {
		t.Fatalf("explain full replay: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil || got.ReasonCode != client.IncrementalReasonReplayForceExecute {
		t.Fatalf("full replay datum = %+v", got)
	}
}

func TestIncrementalExplainReprocessAndCacheMissReasons(t *testing.T) {
	d := newExplainTestDaemon(t)
	pl := &pipelineRec{
		Pipeline: client.Pipeline{
			Name: "rp", Transform: &client.Transform{Image: "alpine"},
			Input: explainTestInput("in"), EnableStats: true, Reprocess: true,
		},
		State: stateRunning, Version: 1,
	}
	if err := d.savePipeline(pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	rp := &jobRec{
		ID: "j-rp", Pipeline: "rp", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess}, Processed: 1,
		DatumResults: map[string]datumState{"a.txt": {Hash: "ha", Outcome: stateSuccess}},
	}
	incrementalTestJob(t, d, rp)
	res, err := d.explainJob("j-rp")
	if err != nil {
		t.Fatalf("explain reprocess: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil || got.ReasonCode != client.IncrementalReasonReprocessRequested {
		t.Fatalf("reprocess datum = %+v", got)
	}

	// Prior durable evidence attributes input-change and previous-failure.
	incrementalTestPipeline(t, d, "miss")
	prior := &jobRec{
		ID: "j-prior", Pipeline: "miss", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		DatumIDs:    []string{"a.txt", "b.txt"},
		DatumStates: map[string]string{"a.txt": stateSuccess, "b.txt": stateFailed},
		Processed:   1, Failed: 1,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: "old-hash", Outcome: stateSuccess},
			"b.txt": {Hash: "hb", Outcome: stateFailed},
		},
	}
	incrementalTestJob(t, d, prior)
	cur := &jobRec{
		ID: "j-cur", Pipeline: "miss", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:05Z", Finished: "2026-01-01T00:00:06Z",
		DatumIDs:    []string{"a.txt", "b.txt"},
		DatumStates: map[string]string{"a.txt": stateSuccess, "b.txt": stateSuccess},
		Processed:   2,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: "new-hash", Outcome: stateSuccess},
			"b.txt": {Hash: "hb", Outcome: stateSuccess},
		},
	}
	incrementalTestJob(t, d, cur)
	res, err = d.explainJob("j-cur")
	if err != nil {
		t.Fatalf("explain miss: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil || got.ReasonCode != client.IncrementalReasonCacheMissInputChanged {
		t.Fatalf("input-changed datum = %+v", got)
	}
	if got := incrementalFindDatum(res.Incremental, "b.txt"); got == nil || got.ReasonCode != client.IncrementalReasonCacheMissPrevFailure || got.PreviousOutcome != stateFailed {
		t.Fatalf("previous-failure datum = %+v", got)
	}
	if res.Incremental.Counts.Total != 2 || res.Incremental.Counts.Processed != 2 {
		t.Fatalf("miss counts = %+v", res.Incremental.Counts)
	}
	if len(res.Incremental.Counts.ByReason) != 2 {
		t.Fatalf("miss byReason = %+v", res.Incremental.Counts.ByReason)
	}
}

func TestIncrementalExplainHistoricalIdentityMismatchAndFailClosed(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "hist")

	policy := client.HistoricalSideEffectPolicy("replay-orig")
	prior := &jobRec{
		ID: "j-hist-prior", Pipeline: "hist", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess}, Processed: 1,
		DatumResults: map[string]datumState{
			"a.txt": {
				Hash: "ha", Outcome: stateSuccess,
				PipelineVersion: 1, SpecCommit: "spec-1", TransformHash: "th-1",
				ImageDigest: "sha256:old", ExecConfigHash: "cfg-1",
			},
		},
	}
	incrementalTestJob(t, d, prior)
	cur := &jobRec{
		ID: "j-hist-cur", Pipeline: "hist", State: stateSuccess, Version: 2,
		SpecCommit: "spec-2", BackfillID: "bf-1", SideEffects: &policy,
		Started: "2026-01-01T00:00:05Z", Finished: "2026-01-01T00:00:06Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess}, Processed: 1,
		ExecutionIdentity: &client.ExecutionIdentity{
			PipelineVersion: 2, SpecCommit: "spec-2", TransformHash: "th-2",
			ImageDigest: "sha256:new", ExecutionConfigHash: "cfg-2",
		},
		DatumResults: map[string]datumState{"a.txt": {Hash: "ha", Outcome: stateSuccess}},
	}
	incrementalTestJob(t, d, cur)
	res, err := d.explainJob("j-hist-cur")
	if err != nil {
		t.Fatalf("explain historical: %v", err)
	}
	got := incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonCacheMissIdentityMismatch {
		t.Fatalf("identity mismatch datum = %+v", got)
	}
	wantFields := []string{"pipelineVersion", "specCommit", "transformHash", "imageDigest", "execConfigHash"}
	if len(got.MismatchFields) != len(wantFields) {
		t.Fatalf("mismatchFields = %v, want %v", got.MismatchFields, wantFields)
	}
	for i := range wantFields {
		if got.MismatchFields[i] != wantFields[i] {
			t.Fatalf("mismatchFields = %v, want %v", got.MismatchFields, wantFields)
		}
	}
	if res.Incremental.ExecutionIdentity.Complete != true || res.Incremental.ExecutionIdentity.PipelineVersion != 2 {
		t.Fatalf("execution identity = %+v", res.Incremental.ExecutionIdentity)
	}

	// Legacy job with counters but no per-datum evidence fails closed.
	legacy := &jobRec{
		ID: "j-legacy", Pipeline: "hist", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:10Z", Finished: "2026-01-01T00:00:11Z",
		Processed: 2, Failed: 1,
	}
	incrementalTestJob(t, d, legacy)
	res, err = d.explainJob("j-legacy")
	if err != nil {
		t.Fatalf("explain legacy: %v", err)
	}
	inc := res.Incremental
	if inc.Available || inc.Complete || len(inc.Datums) != 0 {
		t.Fatalf("legacy incremental = %+v", inc)
	}
	if inc.Counts.Total != 3 || inc.Counts.Processed != 2 || inc.Counts.Failed != 1 || len(inc.Counts.ByReason) != 1 ||
		inc.Counts.ByReason[0].Code != client.IncrementalReasonUnknown || inc.Counts.ByReason[0].Count != 3 {
		t.Fatalf("legacy counts = %+v", inc.Counts)
	}
	if len(inc.Gaps) != 1 || inc.Gaps[0].Code != "datum_evidence_unavailable" {
		t.Fatalf("legacy gaps = %+v", inc.Gaps)
	}
}

func TestIncrementalTruncationAndDatumInfo(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "big")
	ids := make([]string, 0, incrementalDatumsLimit+5)
	states := map[string]string{}
	results := map[string]datumState{}
	for i := range incrementalDatumsLimit + 5 {
		id := "d" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		ids = append(ids, id)
		states[id] = stateSuccess
		results[id] = datumState{Hash: "h" + id, Outcome: stateSuccess}
	}
	rec := &jobRec{
		ID: "j-big", Pipeline: "big", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		DatumIDs: ids, DatumStates: states, DatumResults: results, Processed: len(ids),
	}
	inc := d.buildJobIncrementalWithJobs(rec, nil, nil)
	if !inc.DatumsTruncated || len(inc.Datums) != incrementalDatumsLimit {
		t.Fatalf("truncation = %t len=%d", inc.DatumsTruncated, len(inc.Datums))
	}
	if inc.Counts.Total != len(ids) || inc.Counts.Processed != len(ids) {
		t.Fatalf("counts cover all datums: %+v", inc.Counts)
	}
	if inc.Complete || len(inc.Gaps) == 0 || inc.Gaps[len(inc.Gaps)-1].Code != "datums_truncated" {
		t.Fatalf("truncation gap = %+v complete=%t", inc.Gaps, inc.Complete)
	}

	// DatumInfo carries the same per-datum reason and mismatch fields.
	incrementalTestJob(t, d, rec)
	info, err := d.inspectDatum("j-big", ids[0])
	if err != nil {
		t.Fatalf("inspectDatum: %v", err)
	}
	if info.Incremental == nil || info.Incremental.DatumID != ids[0] ||
		info.Incremental.ReasonCode != client.IncrementalReasonNewDatum {
		t.Fatalf("datum info incremental = %+v", info.Incremental)
	}
}
