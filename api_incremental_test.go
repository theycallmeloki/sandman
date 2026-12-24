package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"sandman/client"
	"sandman/internal/store"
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
			"a.txt": {Hash: "ha", Outcome: stateSuccess, OutputCommit: "out-1", CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}},
			"b.txt": {Hash: "hb", Outcome: stateSuccess, OutputCommit: "out-1", CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}},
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
		BackfillID: "bf-1", SideEffects: &policy,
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
		results[id] = datumState{Hash: "h" + id, Outcome: stateSuccess, CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}}
	}
	rec := &jobRec{
		ID: "j-big", Pipeline: "big", State: stateSuccess, Version: 1,
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		DatumIDs: ids, DatumStates: states, DatumResults: results, Processed: len(ids),
	}
	inc := d.buildJobIncrementalWithJobs(rec, nil, nil, false)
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

// TestIncrementalExplainFutureJobDoesNotMutateEarlierJob is the Stream B
// historical-evidence regression: explaining Job A (Jan 1) must not change
// when a later Job B (Jan 2) on the same pipeline is recorded, and Job A
// must never cite Job B's output as its previous output. The test uses
// explicit timestamps only (no wall-clock timing).
func TestIncrementalExplainFutureJobDoesNotMutateEarlierJob(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "future")
	a := &jobRec{
		ID: "job-a", Pipeline: "future", State: stateSuccess, Version: 1, OutputCommit: "out-a",
		Started: "2026-01-01T00:00:00Z", ExecutionStarted: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:10Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess}, Processed: 1,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: "ha", Outcome: stateSuccess, OutputCommit: "out-a"},
		},
	}
	incrementalTestJob(t, d, a)
	before, err := d.explainJob("job-a")
	if err != nil {
		t.Fatalf("explain job-a before: %v", err)
	}
	da := incrementalFindDatum(before.Incremental, "a.txt")
	if da == nil {
		t.Fatal("job-a datum explanation missing before")
	}
	beforeReason := da.ReasonCode
	beforePrevCommit := da.PreviousOutputCommit

	b := &jobRec{
		ID: "job-b", Pipeline: "future", State: stateSuccess, Version: 1, OutputCommit: "out-b",
		Started: "2026-01-02T00:00:00Z", ExecutionStarted: "2026-01-02T00:00:00Z", Finished: "2026-01-02T00:00:10Z",
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess}, Processed: 1,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: "hb", Outcome: stateSuccess, OutputCommit: "out-b"},
		},
	}
	incrementalTestJob(t, d, b)
	after, err := d.explainJob("job-a")
	if err != nil {
		t.Fatalf("explain job-a after: %v", err)
	}
	da = incrementalFindDatum(after.Incremental, "a.txt")
	if da == nil {
		t.Fatal("job-a datum explanation missing after")
	}
	if da.ReasonCode != beforeReason {
		t.Fatalf("job-a reason mutated after later job: before=%q after=%q", beforeReason, da.ReasonCode)
	}
	if da.PreviousOutputCommit != beforePrevCommit || da.PreviousOutputCommit == "out-b" {
		t.Fatalf("job-a previous output mutated after later job: before=%q after=%q", beforePrevCommit, da.PreviousOutputCommit)
	}
}

// incrementalObservedSnapshot returns the observed decision fields of one
// datum (reason, provenance, primary previous fields and recorded decision)
// so deletion-invariance can be asserted independently of supplementary
// inferred related history.
func incrementalObservedSnapshot(t *testing.T, d *daemon, jobID, datumID string) string {
	t.Helper()
	res, err := d.explainJob(jobID)
	if err != nil {
		t.Fatalf("explain %s: %v", jobID, err)
	}
	dt := incrementalFindDatum(res.Incremental, datumID)
	if dt == nil {
		t.Fatalf("datum %s missing from %s", datumID, jobID)
	}
	snap := struct {
		ReasonCode           string                              `json:"reasonCode"`
		Source               string                              `json:"source"`
		Provenance           string                              `json:"provenance"`
		PreviousJobID        string                              `json:"previousJobId"`
		PreviousOutcome      string                              `json:"previousOutcome"`
		PreviousOutputCommit string                              `json:"previousOutputCommit"`
		ObservedDecision     *client.IncrementalObservedDecision `json:"observedDecision"`
	}{
		ReasonCode: dt.ReasonCode, Source: dt.Source, Provenance: dt.Provenance,
		PreviousJobID: dt.PreviousJobID, PreviousOutcome: dt.PreviousOutcome,
		PreviousOutputCommit: dt.PreviousOutputCommit, ObservedDecision: dt.ObservedDecision,
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal observed snapshot: %v", err)
	}
	return string(b)
}

// TestIncrementalRecordedNewDatumDeletionInvariant is the Stream B
// regression for observed decisions acquiring inferred predecessors. A
// recorded new_datum decision intentionally has no predecessor; an
// unrelated retained earlier job must not populate previous fields or
// evidence, and deleting that earlier job must leave the explanation
// byte-identical.
func TestIncrementalRecordedNewDatumDeletionInvariant(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "deletion")

	older := incrementalTestNewJob("job-old", "deletion", "hold", "out-old",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, older)

	cur := incrementalTestNewJob("job-new", "deletion", "hnew", "out-new",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	cur.DatumResults["a.txt"] = datumState{
		Hash: "hnew", Outcome: stateSuccess, OutputCommit: "out-new",
		ProducerJobID: "job-new",
		CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"},
	}
	incrementalTestJob(t, d, cur)

	before := incrementalTestJobJSON(t, d, "job-new")
	if again := incrementalTestJobJSON(t, d, "job-new"); before != again {
		t.Fatal("recorded new_datum explanation is not deterministic")
	}
	res, err := d.explainJob("job-new")
	if err != nil {
		t.Fatalf("explain job-new: %v", err)
	}
	inc := res.Incremental
	if !inc.HistoryScanNotNeeded || inc.HistoryScanUsed || inc.HistoryScanTruncated || inc.HistoryScanRecordsRead != 0 {
		t.Fatalf("recorded new_datum scan status = used:%t notNeeded:%t trunc:%t records:%d",
			inc.HistoryScanUsed, inc.HistoryScanNotNeeded, inc.HistoryScanTruncated, inc.HistoryScanRecordsRead)
	}
	dt := incrementalFindDatum(inc, "a.txt")
	if dt == nil || dt.ReasonCode != client.IncrementalReasonNewDatum ||
		dt.Source != "cache" || dt.Provenance != client.IncrementalProvenanceObserved {
		t.Fatalf("recorded new_datum datum = %+v", dt)
	}
	if dt.PreviousJobID != "" || dt.PreviousOutcome != "" || dt.PreviousOutputCommit != "" || dt.RelatedHistory != nil {
		t.Fatalf("recorded new_datum acquired inferred predecessor: %+v", dt)
	}
	if dt.ObservedDecision == nil || !dt.ObservedDecision.Recorded ||
		dt.ObservedDecision.Reason != client.IncrementalReasonNewDatum || dt.ObservedDecision.Source != "cache" ||
		dt.ObservedDecision.PriorJobID != "" {
		t.Fatalf("recorded new_datum observedDecision = %+v", dt.ObservedDecision)
	}
	for _, ev := range dt.Evidence {
		if ev.ID == "job-old" {
			t.Fatalf("recorded new_datum evidence cited unrelated job-old: %+v", dt.Evidence)
		}
	}
	if !inc.Complete || len(inc.Gaps) != 0 {
		t.Fatalf("recorded new_datum gaps = %+v complete=%t", inc.Gaps, inc.Complete)
	}
	observedBefore := incrementalObservedSnapshot(t, d, "job-new", "a.txt")

	if err := os.RemoveAll(d.jobDir("job-old")); err != nil {
		t.Fatalf("remove older job: %v", err)
	}
	after := incrementalTestJobJSON(t, d, "job-new")
	if after != before {
		t.Fatalf("recorded new_datum explanation changed after deleting unrelated job:\nbefore=%s\nafter=%s", before, after)
	}
	if again := incrementalTestJobJSON(t, d, "job-new"); again != after {
		t.Fatal("post-deletion explanation is not deterministic")
	}
	if observedAfter := incrementalObservedSnapshot(t, d, "job-new", "a.txt"); observedAfter != observedBefore {
		t.Fatalf("observed decision fields mutated after unrelated deletion:\nbefore=%s\nafter=%s", observedBefore, observedAfter)
	}
}

// TestIncrementalDecisionPrecedenceAndMixedProvenance covers the
// decision-first precedence matrix: recorded decisions win and never absorb
// reconstructed history into observed fields; supplementary inferred
// related history stays separately labelled; incomplete legacy decisions
// reconstruct only missing pieces with explicit gaps; missing or truncated
// history stays honest and never becomes new_datum.
func TestIncrementalDecisionPrecedenceAndMixedProvenance(t *testing.T) {
	d := newExplainTestDaemon(t)

	// Recorded new_datum with an earlier job for the same datum: the
	// recorded decision wins, the predecessor stays absent, and the scan is
	// skipped even when a truncated flag is supplied by a caller.
	incrementalTestPipeline(t, d, "matrix-new")
	old := incrementalTestNewJob("job-matrix-old", "matrix-new", "h-old", "out-old",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, old)
	newRec := incrementalTestNewJob("job-matrix-new", "matrix-new", "h-new", "out-new",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	newRec.DatumResults["a.txt"] = datumState{
		Hash: "h-new", Outcome: stateSuccess, OutputCommit: "out-new",
		CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"},
	}
	incrementalTestJob(t, d, newRec)
	res, err := d.explainJob("job-matrix-new")
	if err != nil {
		t.Fatalf("explain matrix-new: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil ||
		got.ReasonCode != client.IncrementalReasonNewDatum || got.Provenance != client.IncrementalProvenanceObserved ||
		got.PreviousJobID != "" || got.PreviousOutputCommit != "" || got.RelatedHistory != nil {
		t.Fatalf("recorded new_datum precedence datum = %+v", got)
	}
	if !res.Incremental.HistoryScanNotNeeded || res.Incremental.HistoryScanUsed || res.Incremental.HistoryScanTruncated || !res.Incremental.Complete {
		t.Fatalf("recorded new_datum scan status = %+v", res.Incremental)
	}
	plNew, err := d.loadPipeline("matrix-new")
	if err != nil {
		t.Fatalf("load matrix-new pipeline: %v", err)
	}
	truncated := d.buildJobIncrementalWithJobs(newRec, plNew, []jobRec{*old, *newRec}, true)
	if !truncated.HistoryScanNotNeeded || truncated.HistoryScanUsed || truncated.HistoryScanTruncated || truncated.HistoryScanRecordsRead != 0 {
		t.Fatalf("complete decision used supplied truncated history: %+v", truncated)
	}
	if got := incrementalFindDatum(truncated, "a.txt"); got == nil ||
		got.ReasonCode != client.IncrementalReasonNewDatum || got.PreviousJobID != "" || got.RelatedHistory != nil {
		t.Fatalf("complete decision with supplied history = %+v", got)
	}

	// Complete recorded cache-miss decision: observed fields come only from
	// the recorded decision; deleting the referenced job leaves the full
	// explanation byte-identical because no scan is needed.
	incrementalTestPipeline(t, d, "matrix-complete")
	prior := incrementalTestNewJob("job-matrix-p", "matrix-complete", "h1", "out-p",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, prior)
	completeRec := incrementalTestNewJob("job-matrix-c", "matrix-complete", "h2", "out-c",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	completeRec.DatumResults["a.txt"] = datumState{
		Hash: "h2", Outcome: stateSuccess, OutputCommit: "out-c",
		CacheDecision: &datumCacheDecision{
			Reason: client.IncrementalReasonCacheMissInputChanged, Source: "cache",
			PreviousOutcome: stateSuccess, PreviousOutputCommit: "out-p", PriorJobID: "job-matrix-p",
			MismatchFields: []string{"transformHash"},
		},
	}
	incrementalTestJob(t, d, completeRec)
	completeBefore := incrementalTestJobJSON(t, d, "job-matrix-c")
	res, err = d.explainJob("job-matrix-c")
	if err != nil {
		t.Fatalf("explain matrix-complete: %v", err)
	}
	got := incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Provenance != client.IncrementalProvenanceObserved ||
		got.PreviousJobID != "job-matrix-p" || got.PreviousOutputCommit != "out-p" ||
		got.RelatedHistory != nil {
		t.Fatalf("complete recorded decision datum = %+v", got)
	}
	if got.ObservedDecision == nil || !got.ObservedDecision.Recorded ||
		got.ObservedDecision.PriorJobID != "job-matrix-p" ||
		len(got.ObservedDecision.MismatchFields) != 1 || got.ObservedDecision.MismatchFields[0] != "transformHash" {
		t.Fatalf("complete recorded observedDecision = %+v", got.ObservedDecision)
	}
	if !res.Incremental.HistoryScanNotNeeded || res.Incremental.HistoryScanUsed || !res.Incremental.Complete {
		t.Fatalf("complete recorded scan status = %+v", res.Incremental)
	}
	if err := os.RemoveAll(d.jobDir("job-matrix-p")); err != nil {
		t.Fatalf("remove matrix-complete prior: %v", err)
	}
	if after := incrementalTestJobJSON(t, d, "job-matrix-c"); after != completeBefore {
		t.Fatalf("complete recorded decision changed after deleting referenced job:\nbefore=%s\nafter=%s", completeBefore, after)
	}

	// Incomplete recorded decision (missing prior identity): observed fields
	// stay exactly as recorded, supplementary related history is labelled
	// inferred separately, and a gap marks the missing decision field.
	// Deleting the earlier job may change only supplementary history/gaps;
	// observed fields remain byte-identical.
	incrementalTestPipeline(t, d, "matrix-mixed")
	mixedPrior := incrementalTestNewJob("job-mix-old", "matrix-mixed", "h-old", "out-old",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, mixedPrior)
	mixedCur := incrementalTestNewJob("job-mix-cur", "matrix-mixed", "h-cur", "out-cur",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	mixedCur.DatumResults["a.txt"] = datumState{
		Hash: "h-cur", Outcome: stateSuccess, OutputCommit: "out-cur",
		CacheDecision: &datumCacheDecision{
			Reason: client.IncrementalReasonCacheMissInputChanged, Source: "cache",
			PreviousOutcome: stateSuccess, PreviousOutputCommit: "out-old",
		},
	}
	incrementalTestJob(t, d, mixedCur)
	res, err = d.explainJob("job-mix-cur")
	if err != nil {
		t.Fatalf("explain matrix-mixed: %v", err)
	}
	got = incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Source != "cache" || got.Provenance != client.IncrementalProvenanceObserved ||
		got.PreviousJobID != "" || got.PreviousOutcome != stateSuccess || got.PreviousOutputCommit != "out-old" {
		t.Fatalf("incomplete recorded decision primary fields = %+v", got)
	}
	if got.ObservedDecision == nil || !got.ObservedDecision.Recorded || got.ObservedDecision.PriorJobID != "" {
		t.Fatalf("incomplete recorded observedDecision = %+v", got.ObservedDecision)
	}
	if got.RelatedHistory == nil || got.RelatedHistory.Provenance != client.IncrementalProvenanceInferred ||
		got.RelatedHistory.JobID != "job-mix-old" || got.RelatedHistory.Outcome != stateSuccess ||
		got.RelatedHistory.OutputCommit != "out-old" {
		t.Fatalf("incomplete recorded relatedHistory = %+v", got.RelatedHistory)
	}
	if !res.Incremental.HistoryScanUsed || res.Incremental.HistoryScanNotNeeded ||
		res.Incremental.HistoryScanRecordsRead != 1 || res.Incremental.Complete {
		t.Fatalf("incomplete recorded scan status = used:%t notNeeded:%t records:%d complete:%t",
			res.Incremental.HistoryScanUsed, res.Incremental.HistoryScanNotNeeded,
			res.Incremental.HistoryScanRecordsRead, res.Incremental.Complete)
	}
	foundIncompleteGap := false
	for _, g := range res.Incremental.Gaps {
		if g.Code == "cache_decision_incomplete" && g.Subject == "a.txt" {
			foundIncompleteGap = true
		}
	}
	if !foundIncompleteGap {
		t.Fatalf("incomplete recorded gaps = %+v", res.Incremental.Gaps)
	}
	mixedObserved := incrementalObservedSnapshot(t, d, "job-mix-cur", "a.txt")
	if err := os.RemoveAll(d.jobDir("job-mix-old")); err != nil {
		t.Fatalf("remove mixed prior: %v", err)
	}
	if after := incrementalObservedSnapshot(t, d, "job-mix-cur", "a.txt"); after != mixedObserved {
		t.Fatalf("observed fields mutated after deleting earlier job:\nbefore=%s\nafter=%s", mixedObserved, after)
	}
	res, err = d.explainJob("job-mix-cur")
	if err != nil {
		t.Fatalf("explain matrix-mixed after delete: %v", err)
	}
	got = incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.RelatedHistory != nil || got.PreviousJobID != "" ||
		got.Provenance != client.IncrementalProvenanceObserved {
		t.Fatalf("incomplete recorded decision after delete = %+v", got)
	}
	foundIncompleteGap = false
	for _, g := range res.Incremental.Gaps {
		if g.Code == "cache_decision_incomplete" && g.Subject == "a.txt" {
			foundIncompleteGap = true
		}
	}
	if !foundIncompleteGap {
		t.Fatalf("incomplete recorded gaps after delete = %+v", res.Incremental.Gaps)
	}

	// Legacy inferred explanation: missing decision reconstructed with
	// inferred provenance, explicit reconstructed gap, and separated related
	// history; truncation adds the history_scan_truncated gap.
	incrementalTestPipeline(t, d, "matrix-legacy")
	legacyPrior := incrementalTestNewJob("job-lge-old", "matrix-legacy", "h1", "out-lge",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, legacyPrior)
	legacyCur := incrementalTestNewJob("job-lge-cur", "matrix-legacy", "h2", "out-lge-cur",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	incrementalTestJob(t, d, legacyCur)
	res, err = d.explainJob("job-lge-cur")
	if err != nil {
		t.Fatalf("explain matrix-legacy: %v", err)
	}
	got = incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Provenance != client.IncrementalProvenanceInferred ||
		got.PreviousJobID != "job-lge-old" || got.PreviousOutputCommit != "out-lge" ||
		got.ObservedDecision != nil ||
		got.RelatedHistory == nil || got.RelatedHistory.Provenance != client.IncrementalProvenanceInferred ||
		got.RelatedHistory.JobID != "job-lge-old" {
		t.Fatalf("legacy inferred datum = %+v", got)
	}
	if !res.Incremental.HistoryScanUsed || res.Incremental.HistoryScanNotNeeded ||
		res.Incremental.HistoryScanRecordsRead != 1 || res.Incremental.Complete {
		t.Fatalf("legacy inferred scan status = %+v", res.Incremental)
	}
	foundReconstructedGap := false
	for _, g := range res.Incremental.Gaps {
		if g.Code == "cache_decision_reconstructed" && g.Subject == "a.txt" {
			foundReconstructedGap = true
		}
	}
	if !foundReconstructedGap {
		t.Fatalf("legacy inferred gaps = %+v", res.Incremental.Gaps)
	}
	plLegacy, err := d.loadPipeline("matrix-legacy")
	if err != nil {
		t.Fatalf("load matrix-legacy pipeline: %v", err)
	}
	truncLegacy := d.buildJobIncrementalWithJobs(legacyCur, plLegacy, []jobRec{*legacyPrior, *legacyCur}, true)
	if !truncLegacy.HistoryScanTruncated || truncLegacy.HistoryScanRecordsRead != 1 || truncLegacy.Complete {
		t.Fatalf("legacy truncated status = %+v", truncLegacy)
	}
	gapCodes := map[string]bool{}
	for _, g := range truncLegacy.Gaps {
		gapCodes[g.Code] = true
	}
	if !gapCodes["history_scan_truncated"] || !gapCodes["cache_decision_reconstructed"] {
		t.Fatalf("legacy truncated gaps = %+v", truncLegacy.Gaps)
	}

	// Legacy with no eligible predecessor: honest insufficient_history and
	// never new_datum.
	incrementalTestPipeline(t, d, "matrix-none")
	noneCur := incrementalTestNewJob("job-none-cur", "matrix-none", "h-none", "out-none",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	incrementalTestJob(t, d, noneCur)
	res, err = d.explainJob("job-none-cur")
	if err != nil {
		t.Fatalf("explain matrix-none: %v", err)
	}
	got = incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonInsufficientHistory ||
		got.Provenance != client.IncrementalProvenanceUnknown || got.RelatedHistory != nil ||
		got.ReasonCode == client.IncrementalReasonNewDatum || res.Incremental.Complete {
		t.Fatalf("legacy missing-history datum = %+v complete=%t", got, res.Incremental.Complete)
	}

	// Recorded unknown decision: observed unknown with its gap, complete
	// evidence so no scan is needed.
	incrementalTestPipeline(t, d, "matrix-unknown")
	unknownCur := incrementalTestNewJob("job-unk-cur", "matrix-unknown", "h-unk", "out-unk",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	unknownCur.DatumResults["a.txt"] = datumState{
		Hash: "h-unk", Outcome: stateSuccess, OutputCommit: "out-unk",
		CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonUnknown, Source: "none"},
	}
	incrementalTestJob(t, d, unknownCur)
	res, err = d.explainJob("job-unk-cur")
	if err != nil {
		t.Fatalf("explain matrix-unknown: %v", err)
	}
	got = incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonUnknown ||
		got.Provenance != client.IncrementalProvenanceObserved ||
		got.ObservedDecision == nil || !got.ObservedDecision.Recorded {
		t.Fatalf("recorded unknown datum = %+v", got)
	}
	if !res.Incremental.HistoryScanNotNeeded || res.Incremental.HistoryScanUsed || res.Incremental.Complete {
		t.Fatalf("recorded unknown scan/complete = %+v", res.Incremental)
	}
	foundReasonGap := false
	for _, g := range res.Incremental.Gaps {
		if g.Code == "cache_reason_unavailable" && g.Subject == "a.txt" {
			foundReasonGap = true
		}
	}
	if !foundReasonGap {
		t.Fatalf("recorded unknown gaps = %+v", res.Incremental.Gaps)
	}
}

// TestIncrementalPlannerPredecessorIdentityRoundTrip verifies the planner
// records the actual predecessor job identity when the cache table carries
// one, keeps absent values compatible, and that the recorded decision
// round-trips through durable evidence into the explain contract.
func TestIncrementalPlannerPredecessorIdentityRoundTrip(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "planner-id")
	pl, err := d.loadPipeline("planner-id")
	if err != nil {
		t.Fatalf("load pipeline: %v", err)
	}
	if err := d.saveDedup("planner-id", map[string]datumState{
		"a.txt": {Hash: "h-old", Outcome: stateSuccess, OutputCommit: "out-old", ProducerJobID: "job-prev"},
	}); err != nil {
		t.Fatalf("save dedup: %v", err)
	}
	rec := &jobRec{
		ID: "job-now", Pipeline: "planner-id", State: stateSuccess, Version: 1,
		Started: "2026-01-02T00:00:00Z", ExecutionStarted: "2026-01-02T00:00:00Z",
	}
	plan := daemonJobDedupPlanner{d: d}.Plan(*pl, rec, &preparedJobInputs{
		Sides:  []client.Input{{Name: "in"}},
		Views:  map[string]map[string]store.ViewEntry{},
		Datums: []datum{{ID: "a.txt", Hash: "h-new"}},
	})
	if plan.Err != nil {
		t.Fatalf("plan: %v", plan.Err)
	}
	dec := plan.Decisions["a.txt"]
	if dec.Reason != client.IncrementalReasonCacheMissInputChanged || dec.PriorJobID != "job-prev" ||
		dec.PreviousOutcome != stateSuccess || dec.PreviousOutputCommit != "out-old" {
		t.Fatalf("planned decision with predecessor = %+v", dec)
	}
	// Absent producer identity stays compatible: no invented prior job id.
	if err := d.saveDedup("planner-id", map[string]datumState{
		"a.txt": {Hash: "h-old", Outcome: stateSuccess, OutputCommit: "out-old"},
	}); err != nil {
		t.Fatalf("save legacy dedup: %v", err)
	}
	legacyRec := &jobRec{
		ID: "job-now-legacy", Pipeline: "planner-id", State: stateSuccess, Version: 1,
		Started: "2026-01-02T00:00:00Z", ExecutionStarted: "2026-01-02T00:00:00Z",
	}
	legacyPlan := daemonJobDedupPlanner{d: d}.Plan(*pl, legacyRec, &preparedJobInputs{
		Sides:  []client.Input{{Name: "in"}},
		Views:  map[string]map[string]store.ViewEntry{},
		Datums: []datum{{ID: "a.txt", Hash: "h-new"}},
	})
	if legacyPlan.Err != nil {
		t.Fatalf("legacy plan: %v", legacyPlan.Err)
	}
	if legacyDec := legacyPlan.Decisions["a.txt"]; legacyDec.PriorJobID != "" ||
		legacyDec.Reason != client.IncrementalReasonCacheMissInputChanged {
		t.Fatalf("legacy cache entry decision = %+v", legacyDec)
	}

	// Round-trip the recorded decision through durable datum evidence.
	stored := incrementalTestNewJob("job-now", "planner-id", "h-new", "out-new",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	decCopy := dec
	decCopy.MismatchFields = append([]string{}, dec.MismatchFields...)
	stored.DatumResults["a.txt"] = datumState{
		Hash: "h-new", Outcome: stateSuccess, OutputCommit: "out-new",
		CacheDecision: &decCopy,
	}
	incrementalTestJob(t, d, stored)
	res, err := d.explainJob("job-now")
	if err != nil {
		t.Fatalf("explain job-now: %v", err)
	}
	got := incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Provenance != client.IncrementalProvenanceObserved ||
		got.PreviousJobID != "job-prev" || got.PreviousOutcome != stateSuccess ||
		got.PreviousOutputCommit != "out-old" ||
		got.ObservedDecision == nil || got.ObservedDecision.PriorJobID != "job-prev" {
		t.Fatalf("round-tripped planned decision = %+v", got)
	}
	if !res.Incremental.HistoryScanNotNeeded || res.Incremental.HistoryScanUsed || !res.Incremental.Complete {
		t.Fatalf("round-tripped complete scan status = %+v", res.Incremental)
	}
}

// TestIncrementalScanAvoidanceMeasured instruments the bounded scan entry
// point: fully recorded decisions never invoke it (zero calls, zero
// records), while missing legacy fields invoke one bounded scan and read at
// most the scanner cap without any new index subsystem.
func TestIncrementalScanAvoidanceMeasured(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "measure")
	prior := incrementalTestNewJob("job-measure-old", "measure", "h-old", "out-old",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, prior)
	recorded := incrementalTestNewJob("job-measure-rec", "measure", "h-rec", "out-rec",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	recorded.DatumResults["a.txt"] = datumState{
		Hash: "h-rec", Outcome: stateSuccess, OutputCommit: "out-rec",
		CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"},
	}
	incrementalTestJob(t, d, recorded)
	legacy := incrementalTestNewJob("job-measure-legacy", "measure", "h-legacy", "out-legacy",
		"2026-01-03T00:00:00Z", "2026-01-03T00:00:10Z")
	incrementalTestJob(t, d, legacy)

	calls := 0
	records := 0
	truncatedSeen := false
	d.incrementalScanProbe = func(n int, truncated bool) {
		calls++
		records += n
		if truncated {
			truncatedSeen = true
		}
	}
	defer func() { d.incrementalScanProbe = nil }()

	res, err := d.explainJob("job-measure-rec")
	if err != nil {
		t.Fatalf("explain recorded: %v", err)
	}
	if calls != 0 || records != 0 {
		t.Fatalf("fully recorded explanation scanned history: calls=%d records=%d", calls, records)
	}
	if !res.Incremental.HistoryScanNotNeeded || res.Incremental.HistoryScanUsed ||
		res.Incremental.HistoryScanRecordsRead != 0 || res.Incremental.HistoryScanTruncated || !res.Incremental.Complete {
		t.Fatalf("fully recorded scan status = %+v", res.Incremental)
	}
	pl, err := d.loadPipeline("measure")
	if err != nil {
		t.Fatalf("load measure pipeline: %v", err)
	}
	direct := d.buildJobIncremental(recorded, pl)
	if calls != 0 || records != 0 || !direct.HistoryScanNotNeeded {
		t.Fatalf("direct fully recorded build scanned history: calls=%d records=%d status=%+v", calls, records, direct)
	}

	// Missing legacy fields invoke exactly one bounded scan.
	inc := d.buildJobIncremental(legacy, pl)
	if calls != 1 {
		t.Fatalf("legacy explanation scan calls = %d, want 1", calls)
	}
	if records <= 0 || records > explainMaxJobScan || truncatedSeen {
		t.Fatalf("legacy bounded scan records=%d truncated=%t", records, truncatedSeen)
	}
	if !inc.HistoryScanUsed || inc.HistoryScanNotNeeded || inc.HistoryScanTruncated ||
		inc.HistoryScanRecordsRead != 2 || inc.Complete {
		t.Fatalf("legacy scan status = %+v", inc)
	}
	got := incrementalFindDatum(inc, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Provenance != client.IncrementalProvenanceInferred ||
		got.RelatedHistory == nil || got.RelatedHistory.JobID != "job-measure-rec" {
		t.Fatalf("legacy measured datum = %+v", got)
	}
}

func incrementalTestNewJob(id, pipeline, hash, output, started, finished string) *jobRec {
	return &jobRec{
		ID: id, Pipeline: pipeline, State: stateSuccess, Version: 1, OutputCommit: output,
		Started: started, ExecutionStarted: started, Finished: finished,
		DatumIDs: []string{"a.txt"}, DatumStates: map[string]string{"a.txt": stateSuccess}, Processed: 1,
		DatumResults: map[string]datumState{
			"a.txt": {Hash: hash, Outcome: stateSuccess, OutputCommit: output},
		},
	}
}

func incrementalTestJobJSON(t *testing.T, d *daemon, id string) string {
	t.Helper()
	out, err := d.explainJob(id)
	if err != nil {
		t.Fatalf("explain %s: %v", id, err)
	}
	b, err := json.Marshal(out.Incremental)
	if err != nil {
		t.Fatalf("marshal incremental %s: %v", id, err)
	}
	return string(b)
}

func TestIncrementalHistoricalExplanationImmutability(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "immutable")

	recorded := incrementalTestNewJob("job-a", "immutable", "ha", "out-a",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	recorded.DatumResults["a.txt"] = datumState{
		Hash: "ha", Outcome: stateSuccess, OutputCommit: "out-a",
		CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"},
	}
	incrementalTestJob(t, d, recorded)

	before := incrementalTestJobJSON(t, d, "job-a")
	beforeAgain := incrementalTestJobJSON(t, d, "job-a")
	if before != beforeAgain {
		t.Fatal("explaining job-a is not deterministic")
	}

	// A later job on the same pipeline with a changed hash must not rewrite
	// job-a's reason, previous output, or evidence.
	b := incrementalTestNewJob("job-b", "immutable", "hb", "out-b",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	incrementalTestJob(t, d, b)

	after := incrementalTestJobJSON(t, d, "job-a")
	if after != before {
		t.Fatalf("job-a incremental explanation mutated after job-b:\nbefore=%s\nafter=%s", before, after)
	}
	res, err := d.explainJob("job-a")
	if err != nil {
		t.Fatalf("explain job-a: %v", err)
	}
	da := incrementalFindDatum(res.Incremental, "a.txt")
	if da == nil || da.ReasonCode != client.IncrementalReasonNewDatum ||
		da.Provenance != client.IncrementalProvenanceObserved ||
		da.PreviousOutputCommit != "" || da.PreviousJobID != "" {
		t.Fatalf("job-a datum = %+v", da)
	}
	for _, ev := range da.Evidence {
		if ev.ID == "job-b" {
			t.Fatalf("job-a evidence cites future job-b: %+v", da.Evidence)
		}
	}

	// An unrecorded legacy job similarly must not change after a future
	// job appears; absence of evidence stays honest rather than becoming a
	// future-derived cache miss.
	legacy := incrementalTestNewJob("job-legacy-a", "immutable", "hl", "out-la",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, legacy)
	legacyBefore := incrementalTestJobJSON(t, d, "job-legacy-a")
	future := incrementalTestNewJob("job-legacy-b", "immutable", "hl2", "out-lb",
		"2026-01-03T00:00:00Z", "2026-01-03T00:00:10Z")
	incrementalTestJob(t, d, future)
	legacyAfter := incrementalTestJobJSON(t, d, "job-legacy-a")
	if legacyAfter != legacyBefore {
		t.Fatalf("legacy job explanation mutated after future job:\nbefore=%s\nafter=%s", legacyBefore, legacyAfter)
	}
	res, err = d.explainJob("job-legacy-a")
	if err != nil {
		t.Fatalf("explain legacy: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil ||
		got.ReasonCode != client.IncrementalReasonInsufficientHistory ||
		got.Provenance != client.IncrementalProvenanceUnknown || got.PreviousOutputCommit != "" {
		t.Fatalf("legacy datum = %+v", got)
	}
}

func TestIncrementalConcurrentAndEqualTimestampNonAttribution(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "conc")

	// Overlapping executions: neither may become the other's predecessor.
	a := incrementalTestNewJob("job-a", "conc", "ha", "out-a",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	b := incrementalTestNewJob("job-b", "conc", "hb", "out-b",
		"2026-01-01T00:00:05Z", "2026-01-01T00:00:15Z")
	incrementalTestJob(t, d, a)
	incrementalTestJob(t, d, b)
	for _, id := range []string{"job-a", "job-b"} {
		other := "job-b"
		if id == "job-b" {
			other = "job-a"
		}
		res, err := d.explainJob(id)
		if err != nil {
			t.Fatalf("explain %s: %v", id, err)
		}
		got := incrementalFindDatum(res.Incremental, "a.txt")
		if got == nil || got.PreviousJobID == other || got.PreviousOutputCommit == "out-a" || got.PreviousOutputCommit == "out-b" {
			t.Fatalf("%s attributed concurrent %s as predecessor: %+v", id, other, got)
		}
		if got.ReasonCode == client.IncrementalReasonCacheMissInputChanged {
			t.Fatalf("%s derived cache miss from concurrent job: %+v", id, got)
		}
	}

	// Equal timestamp boundaries are also non-predecessors.
	eqA := incrementalTestNewJob("job-ega", "conc", "h1", "out-eqa",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	eqB := incrementalTestNewJob("job-egb", "conc", "h2", "out-egb",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	incrementalTestJob(t, d, eqA)
	incrementalTestJob(t, d, eqB)
	res, err := d.explainJob("job-egb")
	if err != nil {
		t.Fatalf("explain equal boundary: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil ||
		got.PreviousOutputCommit == "out-eqa" || got.PreviousJobID == "job-ega" {
		t.Fatalf("equal-timestamp job attributed predecessor: %+v", got)
	}

	// Deterministic tie handling among two eligible predecessors: both
	// finish at the same instant; ordering is finish, start, then id, so
	// the lexicographically later id wins deterministically.
	c1 := incrementalTestNewJob("job-c1", "conc", "hc1", "out-c1",
		"2026-01-03T00:00:00Z", "2026-01-03T00:00:01Z")
	c2 := incrementalTestNewJob("job-c2", "conc", "hc2", "out-c2",
		"2026-01-03T00:00:00Z", "2026-01-03T00:00:01Z")
	cur := incrementalTestNewJob("job-cur", "conc", "hcur", "out-cur",
		"2026-01-04T00:00:00Z", "2026-01-04T00:00:01Z")
	incrementalTestJob(t, d, c1)
	incrementalTestJob(t, d, c2)
	incrementalTestJob(t, d, cur)
	first := incrementalTestJobJSON(t, d, "job-cur")
	second := incrementalTestJobJSON(t, d, "job-cur")
	if first != second {
		t.Fatal("tie-broken predecessor selection is not deterministic")
	}
	res, err = d.explainJob("job-cur")
	if err != nil {
		t.Fatalf("explain tie: %v", err)
	}
	got := incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.PreviousJobID != "job-c2" || got.PreviousOutputCommit != "out-c2" ||
		got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Provenance != client.IncrementalProvenanceInferred {
		t.Fatalf("deterministic tie predecessor = %+v", got)
	}
}

func TestIncrementalReplayBackfillNamespaceIsolation(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "iso")

	live := incrementalTestNewJob("job-live", "iso", "h1", "out-live",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, live)

	policy := client.HistoricalSideEffectPolicy("replay-job-live")
	replay := incrementalTestNewJob("job-replay", "iso", "h2", "out-replay",
		"2026-01-01T12:00:00Z", "2026-01-01T12:00:10Z")
	replay.ReplayOf = "job-live"
	replay.ReplayMode = client.ReplayModeFull
	replay.SideEffects = &policy
	incrementalTestJob(t, d, replay)

	bfPolicy := client.HistoricalSideEffectPolicy("backfill-dest")
	backfill := incrementalTestNewJob("job-bf-live", "iso", "h3", "out-bf",
		"2026-01-01T18:00:00Z", "2026-01-01T18:00:10Z")
	backfill.BackfillID = "bf-1"
	backfill.SideEffects = &bfPolicy
	incrementalTestJob(t, d, backfill)

	cur := incrementalTestNewJob("job-live-cur", "iso", "h4", "out-cur",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	incrementalTestJob(t, d, cur)

	res, err := d.explainJob("job-live-cur")
	if err != nil {
		t.Fatalf("explain live current: %v", err)
	}
	got := incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.PreviousJobID != "job-live" || got.PreviousOutputCommit != "out-live" ||
		got.ReasonCode != client.IncrementalReasonCacheMissInputChanged {
		t.Fatalf("live predecessor distorted by replay/backfill: %+v", got)
	}

	// Replay explanation is owned by replay selection, never by live history.
	replayRes, err := d.explainJob("job-replay")
	if err != nil {
		t.Fatalf("explain replay: %v", err)
	}
	if got := incrementalFindDatum(replayRes.Incremental, "a.txt"); got == nil ||
		got.ReasonCode != client.IncrementalReasonReplayForceExecute ||
		got.Provenance != client.IncrementalProvenanceObserved || got.PreviousJobID == "job-live" {
		t.Fatalf("replay datum = %+v", got)
	}

	// A historical backfill uses its own namespace and never the live table.
	bf1 := incrementalTestNewJob("job-bf-1", "iso", "hb1", "out-bf1",
		"2026-01-03T00:00:00Z", "2026-01-03T00:00:10Z")
	bf1.BackfillID = "bf-2"
	bf1.SideEffects = &bfPolicy
	incrementalTestJob(t, d, bf1)
	bf2 := incrementalTestNewJob("job-bf-2", "iso", "hb2", "out-bf2",
		"2026-01-04T00:00:00Z", "2026-01-04T00:00:10Z")
	bf2.BackfillID = "bf-2"
	bf2.SideEffects = &bfPolicy
	incrementalTestJob(t, d, bf2)
	bfRes, err := d.explainJob("job-bf-2")
	if err != nil {
		t.Fatalf("explain backfill: %v", err)
	}
	if got := incrementalFindDatum(bfRes.Incremental, "a.txt"); got == nil ||
		got.PreviousJobID != "job-bf-1" || got.PreviousOutputCommit != "out-bf1" {
		t.Fatalf("backfill namespace predecessor = %+v", got)
	}

	// A different backfill id is a different namespace and must not leak in.
	otherBF := incrementalTestNewJob("job-bf-other", "iso", "hother", "out-other",
		"2026-01-03T12:00:00Z", "2026-01-03T12:00:10Z")
	otherBF.BackfillID = "bf-other"
	otherBF.SideEffects = &bfPolicy
	incrementalTestJob(t, d, otherBF)
	bf3 := incrementalTestNewJob("job-bf-3", "iso", "hb3", "out-bf3",
		"2026-01-05T00:00:00Z", "2026-01-05T00:00:10Z")
	bf3.BackfillID = "bf-2"
	bf3.SideEffects = &bfPolicy
	incrementalTestJob(t, d, bf3)
	bfRes, err = d.explainJob("job-bf-3")
	if err != nil {
		t.Fatalf("explain backfill 3: %v", err)
	}
	if got := incrementalFindDatum(bfRes.Incremental, "a.txt"); got == nil ||
		got.PreviousJobID != "job-bf-2" || got.PreviousOutputCommit != "out-bf2" {
		t.Fatalf("backfill cross-namespace predecessor = %+v", got)
	}
}

func TestIncrementalRecordedEvidenceWinsAndProvenance(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "prov")

	prior := incrementalTestNewJob("job-p", "prov", "hp", "out-p",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	incrementalTestJob(t, d, prior)

	cur := incrementalTestNewJob("job-c", "prov", "hc", "out-c",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	cur.DatumIDs = []string{"a.txt", "b.txt"}
	cur.DatumStates = map[string]string{"a.txt": stateSuccess, "b.txt": stateSuccess}
	cur.Processed = 2
	cur.DatumResults = map[string]datumState{
		"a.txt": {Hash: "hc", Outcome: stateSuccess, OutputCommit: "out-c",
			CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonCacheMissInputChanged, Source: "cache",
				PreviousOutcome: stateSuccess, PreviousOutputCommit: "out-p", PriorJobID: "job-p"}},
		// Recorded new_datum wins even though a predecessor exists in history.
		"b.txt": {Hash: "hb", Outcome: stateSuccess, OutputCommit: "out-c",
			CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}},
	}
	incrementalTestJob(t, d, cur)
	res, err := d.explainJob("job-c")
	if err != nil {
		t.Fatalf("explain recorded: %v", err)
	}
	a := incrementalFindDatum(res.Incremental, "a.txt")
	if a == nil || a.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		a.Provenance != client.IncrementalProvenanceObserved ||
		a.PreviousJobID != "job-p" || a.PreviousOutputCommit != "out-p" {
		t.Fatalf("recorded datum a = %+v", a)
	}
	b := incrementalFindDatum(res.Incremental, "b.txt")
	if b == nil || b.ReasonCode != client.IncrementalReasonNewDatum ||
		b.Provenance != client.IncrementalProvenanceObserved || b.PreviousJobID != "" {
		t.Fatalf("recorded datum b = %+v", b)
	}
	if !res.Incremental.Complete || len(res.Incremental.Gaps) != 0 {
		t.Fatalf("recorded explanation gaps = %+v complete=%t", res.Incremental.Gaps, res.Incremental.Complete)
	}

	// Reconstruction from durable history keeps explicit inferred provenance.
	legacyCur := incrementalTestNewJob("job-legacy-c", "prov", "hc2", "out-lc",
		"2026-01-03T00:00:00Z", "2026-01-03T00:00:10Z")
	incrementalTestJob(t, d, legacyCur)
	res, err = d.explainJob("job-legacy-c")
	if err != nil {
		t.Fatalf("explain inferred: %v", err)
	}
	got := incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Provenance != client.IncrementalProvenanceInferred || got.PreviousJobID != "job-c" {
		t.Fatalf("inferred datum = %+v", got)
	}

	// Unknown/insufficient history is explicit with unknown provenance.
	legacySkipped := &jobRec{
		ID: "job-skip", Pipeline: "prov", State: stateSuccess, Version: 1,
		Started: "2026-01-04T00:00:00Z", Finished: "2026-01-04T00:00:10Z",
		DatumIDs: []string{"s.txt"}, DatumStates: map[string]string{"s.txt": stateSkipped}, Skipped: 1,
		DatumResults: map[string]datumState{"s.txt": {Hash: "", Outcome: stateSkipped}},
	}
	incrementalTestJob(t, d, legacySkipped)
	res, err = d.explainJob("job-skip")
	if err != nil {
		t.Fatalf("explain skipped unknown: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "s.txt"); got == nil ||
		got.ReasonCode != client.IncrementalReasonUnknown ||
		got.Provenance != client.IncrementalProvenanceUnknown || res.Incremental.Complete {
		t.Fatalf("unknown skipped datum = %+v complete=%t", got, res.Incremental.Complete)
	}
}

func TestIncrementalPrunedAndTruncatedHistoryGaps(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "gaps")

	prior := incrementalTestNewJob("job-prior", "gaps", "h1", "out-p",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	cur := incrementalTestNewJob("job-cur", "gaps", "h2", "out-c",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	incrementalTestJob(t, d, prior)
	incrementalTestJob(t, d, cur)

	res, err := d.explainJob("job-cur")
	if err != nil {
		t.Fatalf("explain before prune: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil ||
		got.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
		got.Provenance != client.IncrementalProvenanceInferred {
		t.Fatalf("pre-prune datum = %+v", got)
	}

	// Prune the predecessor record. Unrecorded absence must not become new_datum.
	if err := os.RemoveAll(d.jobDir("job-prior")); err != nil {
		t.Fatalf("remove prior job: %v", err)
	}
	first := incrementalTestJobJSON(t, d, "job-cur")
	second := incrementalTestJobJSON(t, d, "job-cur")
	if first != second {
		t.Fatal("pruned-history explanation is not deterministic")
	}
	res, err = d.explainJob("job-cur")
	if err != nil {
		t.Fatalf("explain after prune: %v", err)
	}
	got := incrementalFindDatum(res.Incremental, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonInsufficientHistory ||
		got.Provenance != client.IncrementalProvenanceUnknown || res.Incremental.Complete {
		t.Fatalf("pruned-history datum = %+v complete=%t", got, res.Incremental.Complete)
	}
	if len(res.Incremental.Gaps) == 0 {
		t.Fatal("pruned history produced no explicit gap")
	}
	foundGap := false
	for _, g := range res.Incremental.Gaps {
		if g.Code == "cache_reason_unavailable" && g.Subject == "a.txt" {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("pruned history gaps = %+v", res.Incremental.Gaps)
	}

	// Scanner truncation indicator propagates into explicit gaps and never
	// yields new_datum from missing scan coverage.
	inc := d.buildJobIncrementalWithJobs(cur, nil, []jobRec{*cur}, true)
	if !inc.HistoryScanTruncated {
		t.Fatal("historyScanTruncated was not propagated")
	}
	got = incrementalFindDatum(inc, "a.txt")
	if got == nil || got.ReasonCode != client.IncrementalReasonInsufficientHistory ||
		got.Provenance != client.IncrementalProvenanceUnknown || inc.Complete {
		t.Fatalf("truncated-history datum = %+v complete=%t", got, inc.Complete)
	}
	gapCodes := map[string]bool{}
	for _, g := range inc.Gaps {
		gapCodes[g.Code] = true
	}
	if !gapCodes["history_scan_truncated"] || !gapCodes["cache_reason_unavailable"] {
		t.Fatalf("truncated-history gaps = %+v", inc.Gaps)
	}

	// Truncated history with a scanned prior still exposes the job gap and
	// marks reconstruction incomplete.
	inc = d.buildJobIncrementalWithJobs(cur, nil, []jobRec{*prior, *cur}, true)
	if !inc.HistoryScanTruncated || inc.Complete {
		t.Fatalf("truncated history with prior: trunc=%t complete=%t gaps=%+v", inc.HistoryScanTruncated, inc.Complete, inc.Gaps)
	}
	gapCodes = map[string]bool{}
	for _, g := range inc.Gaps {
		gapCodes[g.Code] = true
	}
	if !gapCodes["history_scan_truncated"] {
		t.Fatalf("truncated-history-with-prior gaps = %+v", inc.Gaps)
	}
	if got := incrementalFindDatum(inc, "a.txt"); got == nil ||
		got.Provenance != client.IncrementalProvenanceInferred {
		t.Fatalf("truncated-history-with-prior datum = %+v", got)
	}

	// Missing current execution timestamps cannot order history honestly.
	untimed := incrementalTestNewJob("job-untimed", "gaps", "h3", "out-u", "", "")
	incrementalTestJob(t, d, untimed)
	res, err = d.explainJob("job-untimed")
	if err != nil {
		t.Fatalf("explain untimed: %v", err)
	}
	if got := incrementalFindDatum(res.Incremental, "a.txt"); got == nil ||
		got.ReasonCode != client.IncrementalReasonInsufficientHistory ||
		got.Provenance != client.IncrementalProvenanceUnknown {
		t.Fatalf("untimed datum = %+v", got)
	}
}

func TestIncrementalExplainScanTruncationBoundary(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "boundary")
	prior := incrementalTestNewJob("job-prior", "boundary", "h1", "out-p",
		"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
	cur := incrementalTestNewJob("job-cur", "boundary", "h2", "out-c",
		"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
	incrementalTestJob(t, d, prior)
	incrementalTestJob(t, d, cur)

	// Fill the job directory past the bounded scan cap with unrelated jobs.
	for i := 0; i <= explainMaxJobScan; i++ {
		id := "filler-" + string(rune('a'+i%26)) + "-" + itoaForTest(i)
		dir := filepath.Join(d.state, "jobs", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(&jobRec{ID: id, Pipeline: "other", State: stateSuccess,
			Started: "2025-01-01T00:00:00Z", Finished: "2025-01-01T00:00:01Z"})
		if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	first := incrementalTestJobJSON(t, d, "job-cur")
	second := incrementalTestJobJSON(t, d, "job-cur")
	if first != second {
		t.Fatal("scan-boundary explanation is not deterministic")
	}
	res, err := d.explainJob("job-cur")
	if err != nil {
		t.Fatalf("explain boundary: %v", err)
	}
	inc := res.Incremental
	if !inc.HistoryScanTruncated {
		t.Fatal("bounded scan truncation indicator was not propagated to explain")
	}
	got := incrementalFindDatum(inc, "a.txt")
	if got == nil || got.ReasonCode == client.IncrementalReasonNewDatum {
		t.Fatalf("truncated scan inferred new_datum: %+v", got)
	}
	if got.ReasonCode != client.IncrementalReasonInsufficientHistory &&
		got.ReasonCode != client.IncrementalReasonCacheMissInputChanged {
		t.Fatalf("truncated scan datum = %+v", got)
	}
	foundGap := false
	for _, g := range inc.Gaps {
		if g.Code == "history_scan_truncated" {
			foundGap = true
		}
	}
	if !foundGap || inc.Complete {
		t.Fatalf("truncated scan gaps = %+v complete=%t", inc.Gaps, inc.Complete)
	}
}

func itoaForTest(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func TestIncrementalPlannerRecordsExecutionTimeDecisions(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "planner")
	pl, err := d.loadPipeline("planner")
	if err != nil {
		t.Fatalf("load pipeline: %v", err)
	}
	if err := d.saveDedup("planner", map[string]datumState{
		"d1": {Hash: "h1", Outcome: stateSuccess, OutputCommit: "out-old", ProducerJobID: "job-old"},
	}); err != nil {
		t.Fatalf("save dedup: %v", err)
	}
	rec := &jobRec{
		ID: "plan-cur", Pipeline: "planner", State: stateSuccess, Version: 1,
		Started: "2026-01-02T00:00:00Z", ExecutionStarted: "2026-01-02T00:00:00Z",
	}
	inputs := &preparedJobInputs{
		Sides:  []client.Input{{Name: "in"}},
		Views:  map[string]map[string]store.ViewEntry{},
		Datums: []datum{{ID: "d1", Hash: "h2"}, {ID: "d2", Hash: "h3"}},
	}
	plan := daemonJobDedupPlanner{d: d}.Plan(*pl, rec, inputs)
	if plan.Err != nil {
		t.Fatalf("plan: %v", plan.Err)
	}
	dec := plan.Decisions["d1"]
	if dec.Reason != client.IncrementalReasonCacheMissInputChanged || dec.Source != "cache" ||
		dec.PreviousOutcome != stateSuccess || dec.PreviousOutputCommit != "out-old" ||
		dec.PriorJobID != "job-old" {
		t.Fatalf("d1 recorded decision = %+v", dec)
	}
	if dec := plan.Decisions["d2"]; dec.Reason != client.IncrementalReasonNewDatum || dec.Source != "cache" {
		t.Fatalf("d2 recorded decision = %+v", dec)
	}

	// A matching successful cache entry records the skip decision.
	if err := d.saveDedup("planner", map[string]datumState{
		"d1": {Hash: "h1", Outcome: stateSuccess, OutputCommit: "out-old"},
	}); err != nil {
		t.Fatalf("save dedup skip: %v", err)
	}
	rec2 := &jobRec{
		ID: "plan-skip", Pipeline: "planner", State: stateSuccess, Version: 1,
		Started: "2026-01-03T00:00:00Z", ExecutionStarted: "2026-01-03T00:00:00Z",
	}
	plan = daemonJobDedupPlanner{d: d}.Plan(*pl, rec2, &preparedJobInputs{
		Sides:  []client.Input{{Name: "in"}},
		Views:  map[string]map[string]store.ViewEntry{},
		Datums: []datum{{ID: "d1", Hash: "h1"}},
	})
	if plan.Err != nil {
		t.Fatalf("plan skip: %v", plan.Err)
	}
	dec = plan.Decisions["d1"]
	if dec.Reason != client.IncrementalReasonLiveDedupHit || dec.Source != "live_dedup" ||
		dec.PreviousOutputCommit != "out-old" {
		t.Fatalf("d1 skip decision = %+v", dec)
	}
}
