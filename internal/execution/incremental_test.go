package execution

import (
	"reflect"
	"testing"

	"sandman/client"
)

func incTestIdentity(version int, commit, transform, image, config string) client.ExecutionIdentity {
	return client.ExecutionIdentity{
		PipelineVersion:     version,
		SpecCommit:          commit,
		TransformHash:       transform,
		ImageDigest:         image,
		ExecutionConfigHash: config,
	}
}

func incTestCompleteIdentity() client.IncrementalExecutionIdentity {
	id := incTestIdentity(1, "spec", "tr", "sha256:img", "cfg")
	return client.IncrementalExecutionIdentity{
		PipelineVersion: id.PipelineVersion,
		SpecCommit:      id.SpecCommit,
		TransformHash:   id.TransformHash,
		ImageDigest:     id.ImageDigest,
		ExecConfigHash:  id.ExecutionConfigHash,
		Complete:        id.Complete(),
	}
}

func incTestTarget(jobID, kind, id string) string {
	switch kind {
	case "job":
		return "/api/v1/explain/job/" + id
	case "datum":
		return "/api/v1/jobs/" + jobID + "/datums/" + id
	}
	return ""
}

func incTestJob(id, pipeline string, datums ...string) IncrementalJob {
	job := IncrementalJob{
		ID:               id,
		Pipeline:         pipeline,
		State:            "success",
		Version:          1,
		DatumIDs:         append([]string{}, datums...),
		DatumStates:      map[string]string{},
		DatumResults:     map[string]IncrementalDatumState{},
		Started:          "2026-01-01T00:00:00Z",
		ExecutionStarted: "2026-01-01T00:00:00Z",
		Finished:         "2026-01-01T00:00:10Z",
	}
	for _, id := range datums {
		job.DatumStates[id] = "success"
		job.DatumResults[id] = IncrementalDatumState{Hash: "h", Outcome: "success", OutputCommit: "out"}
	}
	return job
}

func incTestInput(job IncrementalJob) IncrementalInput {
	dedup := make(map[string]IncrementalDatumState, len(job.DatumResults))
	for id, st := range job.DatumResults {
		dedup[id] = st
	}
	return IncrementalInput{
		Job:            job,
		Terminal:       true,
		Dedup:          dedup,
		Identity:       incTestCompleteIdentity(),
		EvidenceTarget: incTestTarget,
		EntryAvailable: func([]string) bool { return true },
	}
}

func TestIncrementalDecisionSelectionRecordedObservedWins(t *testing.T) {
	job := incTestJob("job-cur", "p", "a")
	job.DatumResults["a"] = IncrementalDatumState{
		Hash: "h-new", Outcome: "success", OutputCommit: "out",
		CacheDecision: &IncrementalCacheDecision{
			Reason:         client.IncrementalReasonCacheMissIdentityMismatch,
			Source:         "historical_dedup",
			PriorJobID:     "job-old",
			MismatchFields: []string{"imageDigest"},
		},
	}
	in := incTestInput(job)
	scanCalls := 0
	in.Scan = func() ([]IncrementalJob, bool) {
		scanCalls++
		prior := incTestJob("job-old", "p", "a")
		prior.Finished = "2025-12-31T00:00:00Z"
		return []IncrementalJob{prior}, false
	}
	res := BuildIncremental(in)
	if scanCalls != 0 {
		t.Fatalf("complete recorded decision scanned history %d times", scanCalls)
	}
	inc := res.Incremental
	if !inc.Available || !inc.Complete || !inc.HistoryScanNotNeeded || inc.HistoryScanUsed || inc.HistoryScanRecordsRead != 0 {
		t.Fatalf("scan/completeness = %+v", inc)
	}
	got := inc.Datums[0]
	if got.ReasonCode != client.IncrementalReasonCacheMissIdentityMismatch ||
		got.Source != "historical_dedup" || got.Provenance != client.IncrementalProvenanceObserved ||
		got.PreviousJobID != "job-old" || !reflect.DeepEqual(got.MismatchFields, []string{"imageDigest"}) {
		t.Fatalf("datum = %+v", got)
	}
	if got.ObservedDecision == nil || !got.ObservedDecision.Recorded ||
		got.ObservedDecision.PriorJobID != "job-old" ||
		!reflect.DeepEqual(got.ObservedDecision.MismatchFields, []string{"imageDigest"}) {
		t.Fatalf("observed decision = %+v", got.ObservedDecision)
	}
	wantEvidence := []client.IncrementalEvidence{
		{Kind: "datum", ID: "a", Target: "/api/v1/jobs/job-cur/datums/a"},
		{Kind: "job", ID: "job-cur", Target: "/api/v1/explain/job/job-cur"},
		{Kind: "job", ID: "job-old", Target: "/api/v1/explain/job/job-old"},
	}
	if !reflect.DeepEqual(got.Evidence, wantEvidence) {
		t.Fatalf("evidence = %+v, want %+v", got.Evidence, wantEvidence)
	}
	if res.Summary.Recorded != 1 || res.Summary.Inferred != 0 || res.Summary.Unknown != 0 || res.Summary.Gaps != 0 {
		t.Fatalf("summary = %+v", res.Summary)
	}
}

func TestIncrementalDecisionSelectionRecordedNewDatumCompleteWithoutPredecessor(t *testing.T) {
	job := incTestJob("job-cur", "p", "a")
	job.DatumResults["a"] = IncrementalDatumState{
		Hash: "h", Outcome: "success", OutputCommit: "out",
		CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"},
	}
	scanCalls := 0
	in := incTestInput(job)
	in.Scan = func() ([]IncrementalJob, bool) { scanCalls++; return nil, false }
	res := BuildIncremental(in)
	if scanCalls != 0 {
		t.Fatalf("new_datum scanned history")
	}
	got := res.Incremental.Datums[0]
	if got.ReasonCode != client.IncrementalReasonNewDatum || got.Provenance != client.IncrementalProvenanceObserved ||
		got.PreviousJobID != "" || got.RelatedHistory != nil || len(res.Incremental.Gaps) != 0 {
		t.Fatalf("new_datum datum = %+v gaps=%+v", got, res.Incremental.Gaps)
	}
}

func TestIncrementalDecisionSelectionRecordedIncompleteKeepsObservedAndNotesGap(t *testing.T) {
	job := incTestJob("job-cur", "p", "a")
	job.DatumResults["a"] = IncrementalDatumState{
		Hash: "h", Outcome: "success", OutputCommit: "out",
		CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonLiveDedupHit, Source: "live_dedup"},
	}
	prior := incTestJob("job-old", "p", "a")
	prior.Finished = "2025-12-31T00:00:00Z"
	prior.DatumResults["a"] = IncrementalDatumState{Hash: "h-old", Outcome: "success", OutputCommit: "out-old"}
	scanCalls := 0
	in := incTestInput(job)
	in.Scan = func() ([]IncrementalJob, bool) { scanCalls++; return []IncrementalJob{prior}, false }
	res := BuildIncremental(in)
	if scanCalls != 1 {
		t.Fatalf("incomplete recorded decision scan calls = %d, want 1", scanCalls)
	}
	got := res.Incremental.Datums[0]
	if got.ReasonCode != client.IncrementalReasonLiveDedupHit || got.Provenance != client.IncrementalProvenanceObserved ||
		got.PreviousJobID != "" {
		t.Fatalf("observed primary fields = %+v", got)
	}
	if got.RelatedHistory == nil || got.RelatedHistory.Provenance != client.IncrementalProvenanceInferred ||
		got.RelatedHistory.JobID != "job-old" {
		t.Fatalf("related history = %+v", got.RelatedHistory)
	}
	if len(res.Incremental.Gaps) != 1 || res.Incremental.Gaps[0].Code != "cache_decision_incomplete" ||
		!res.Incremental.HistoryScanUsed || res.Incremental.Complete {
		t.Fatalf("gaps/scan = %+v", res.Incremental)
	}
}

func TestIncrementalReasonSelectionAggregateCountsAndEvidenceCompleteness(t *testing.T) {
	job := incTestJob("job-cur", "p", "a", "b", "c", "d", "e", "f")
	job.State = "running"
	job.DatumStates = map[string]string{
		"a": "success", "b": "skipped", "c": "skipped", "d": "skipped", "e": "success", "f": "",
	}
	job.DatumResults = map[string]IncrementalDatumState{
		"a": {Hash: "ha", Outcome: "success", OutputCommit: "out",
			CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}},
		"b": {Hash: "hb", Outcome: "skipped", CarriedFromJob: "orig", CarriedFromOutputCommit: "out-orig",
			CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonCarriedReplayResult, Source: "carried_replay", PriorJobID: "orig"}},
		"c": {Hash: "hc", Outcome: "skipped",
			CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonLiveDedupHit, Source: "live_dedup", PriorJobID: "prev"}},
		"d": {Hash: "", Outcome: "skipped",
			CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonUnknown, Source: "none"}},
		"e": {Hash: "he", Outcome: "success", OutputCommit: "out"},
	}
	in := incTestInput(job)
	in.Terminal = false
	res := BuildIncremental(in)
	inc := res.Incremental
	if inc.Counts.Total != 6 || inc.Counts.Processed != 2 || inc.Counts.Skipped != 3 || inc.Counts.Remaining != 1 {
		t.Fatalf("counts = %+v", inc.Counts)
	}
	if inc.Counts.Processed+inc.Counts.Recovered+inc.Counts.Failed+inc.Counts.Skipped+inc.Counts.Remaining != inc.Counts.Total {
		t.Fatalf("counts conservation violated: %+v", inc.Counts)
	}
	sumByReason := 0
	for _, rc := range inc.Counts.ByReason {
		sumByReason += rc.Count
	}
	if sumByReason != inc.Counts.Total {
		t.Fatalf("byReason sum %d != total %d: %+v", sumByReason, inc.Counts.Total, inc.Counts.ByReason)
	}
	if len(inc.Counts.ByReason) != 6 { // not_dispatched, new_datum, carried, live_hit, unknown, insufficient_history
		t.Fatalf("byReason = %+v", inc.Counts.ByReason)
	}
	if res.Summary.Unknown != 1 || res.Summary.Recorded != 5 || res.Summary.Complete {
		t.Fatalf("summary = %+v", res.Summary)
	}
	if len(inc.Gaps) != 2 {
		t.Fatalf("gaps = %+v", inc.Gaps)
	}
	for _, d := range inc.Datums {
		if len(d.Evidence) == 0 || d.Evidence[0].Kind != "datum" || d.Evidence[0].Target == "" {
			t.Fatalf("datum %s missing deterministic evidence: %+v", d.DatumID, d.Evidence)
		}
	}
	if inc.Datums[4].ReasonCode != client.IncrementalReasonInsufficientHistory ||
		inc.Datums[4].Provenance != client.IncrementalProvenanceUnknown {
		t.Fatalf("unavailable datum = %+v", inc.Datums[4])
	}
	if inc.Datums[5].ReasonCode != client.IncrementalReasonNotDispatched ||
		inc.Datums[5].Provenance != client.IncrementalProvenanceObserved {
		t.Fatalf("remaining datum = %+v", inc.Datums[5])
	}
}

func TestIncrementalReasonSelectionHistoricalIdentityAndEntryUnavailable(t *testing.T) {
	job := incTestJob("job-replay", "p", "a", "b", "c")
	job.ReplayOf = "orig"
	job.PlanMode = string(ModeReplay)
	job.HasPlan = true
	job.PlanCachePolicyMode = CachePolicyIsolatedHistorical
	job.PlanCachePolicyNamespace = "replay-orig"
	job.Version = 1
	job.DatumStates = map[string]string{"a": "skipped", "b": "skipped", "c": "skipped"}
	goodIdentity := incTestIdentity(1, "spec", "tr", "sha256:img", "cfg")
	badIdentity := incTestIdentity(1, "spec", "tr", "sha256:other", "cfg")
	job.DatumResults = map[string]IncrementalDatumState{
		"a": {Hash: "h", Outcome: "success", ExecutionIdentity: goodIdentity},
		"b": {Hash: "h", Outcome: "success", ExecutionIdentity: goodIdentity, BlobHashes: []string{"missing"}},
		"c": {Hash: "h", Outcome: "success", ExecutionIdentity: badIdentity},
	}
	in := incTestInput(job)
	in.Identity = incTestCompleteIdentity()
	in.EntryAvailable = func(hashes []string) bool { return len(hashes) == 0 || hashes[0] != "missing" }
	res := BuildIncremental(in)
	if res.Incremental.CachePolicy.Mode != CachePolicyIsolatedHistorical ||
		res.Incremental.CachePolicy.Namespace != "replay-orig" {
		t.Fatalf("policy = %+v", res.Incremental.CachePolicy)
	}
	if res.Incremental.Datums[0].ReasonCode != client.IncrementalReasonHistoricalDedupHit ||
		res.Incremental.Datums[0].Provenance != client.IncrementalProvenanceObserved {
		t.Fatalf("available historical datum = %+v", res.Incremental.Datums[0])
	}
	if res.Incremental.Datums[1].ReasonCode != client.IncrementalReasonUnknown ||
		res.Incremental.Datums[2].ReasonCode != client.IncrementalReasonUnknown {
		t.Fatalf("unavailable/mismatch datums = %+v", res.Incremental.Datums[1:])
	}
	if len(res.Incremental.Gaps) != 2 {
		t.Fatalf("gaps = %+v", res.Incremental.Gaps)
	}
	if res.Summary.Recorded != 1 || res.Summary.Unknown != 2 {
		t.Fatalf("summary = %+v", res.Summary)
	}
}

func TestIncrementalPriorIndexEligibilityAndStrictOrdering(t *testing.T) {
	cur := incTestJob("job-cur", "p", "a")
	cur.Started = "2026-01-02T00:00:00Z"
	cur.ExecutionStarted = "2026-01-02T00:00:00Z"
	cur.Finished = "2026-01-02T00:00:10Z"

	older := incTestJob("job-old", "p", "a")
	older.Finished = "2026-01-01T00:00:00Z"
	older.DatumResults["a"] = IncrementalDatumState{Hash: "old", Outcome: "success"}

	newer := incTestJob("job-new", "p", "a")
	newer.Started = "2026-01-01T12:00:00Z"
	newer.ExecutionStarted = "2026-01-01T12:00:00Z"
	newer.Finished = "2026-01-01T12:00:10Z"
	newer.DatumResults["a"] = IncrementalDatumState{Hash: "new", Outcome: "success"}

	equal := incTestJob("job-eq", "p", "a")
	equal.Finished = cur.ExecutionStarted // equal boundary tie: excluded
	equal.DatumResults["a"] = IncrementalDatumState{Hash: "eq", Outcome: "success"}

	concurrent := incTestJob("job-conc", "p", "a")
	concurrent.Finished = "2026-01-02T00:00:05Z"
	concurrent.DatumResults["a"] = IncrementalDatumState{Hash: "conc", Outcome: "success"}

	otherPipeline := incTestJob("job-other-p", "q", "a")
	otherPipeline.Finished = "2026-01-01T18:00:00Z"
	otherPipeline.DatumResults["a"] = IncrementalDatumState{Hash: "otherp", Outcome: "success"}

	otherClass := incTestJob("job-hist", "p", "a")
	otherClass.ReplayOf = "orig"
	otherClass.Finished = "2026-01-01T19:00:00Z"
	otherClass.DatumResults["a"] = IncrementalDatumState{Hash: "hist", Outcome: "success"}

	hist := IncrementalPriorIndex(cur, []IncrementalJob{older, newer, equal, concurrent, otherPipeline, otherClass}, false)
	if hist.RecordsRead != 2 {
		t.Fatalf("eligible records = %d, want 2", hist.RecordsRead)
	}
	got := hist.Prior["a"]
	if got.JobID != "job-new" || got.State.Hash != "new" {
		t.Fatalf("latest eligible predecessor = %+v, want job-new", got)
	}
	if hist.ScanTruncated || hist.Ambiguous || hist.CurrentUntimed {
		t.Fatalf("flags = %+v", hist)
	}

	// Deterministic tie-breaking: same finish -> smaller start -> id; latest
	// in sort order wins.
	tieEarly := incTestJob("job-tie-a", "p", "a")
	tieEarly.ExecutionStarted = "2026-01-01T01:00:00Z"
	tieEarly.Finished = "2026-01-01T02:00:00Z"
	tieEarly.DatumResults["a"] = IncrementalDatumState{Hash: "tie-a", Outcome: "success"}
	tieLate := incTestJob("job-tie-b", "p", "a")
	tieLate.ExecutionStarted = "2026-01-01T01:30:00Z"
	tieLate.Finished = "2026-01-01T02:00:00Z"
	tieLate.DatumResults["a"] = IncrementalDatumState{Hash: "tie-b", Outcome: "success"}
	tieID := incTestJob("job-tie-c", "p", "a")
	tieID.ExecutionStarted = "2026-01-01T01:30:00Z"
	tieID.Finished = "2026-01-01T02:00:00Z"
	tieID.DatumResults["a"] = IncrementalDatumState{Hash: "tie-c", Outcome: "success"}
	tie := IncrementalPriorIndex(cur, []IncrementalJob{tieID, tieLate, tieEarly}, false)
	if got := tie.Prior["a"]; got.JobID != "job-tie-c" || got.State.Hash != "tie-c" {
		t.Fatalf("tie predecessor = %+v, want job-tie-c", got)
	}
}

func TestIncrementalPriorIndexNamespaceIsolationAndAmbiguity(t *testing.T) {
	cur := incTestJob("job-replay-a", "p", "a")
	cur.ReplayOf = "orig-a"
	cur.HasPlan = true
	cur.PlanMode = string(ModeReplay)
	cur.PlanCachePolicyMode = CachePolicyIsolatedHistorical
	cur.PlanCachePolicyNamespace = "replay-orig-a"
	cur.ExecutionStarted = "2026-01-02T00:00:00Z"
	cur.Started = cur.ExecutionStarted
	cur.Finished = "2026-01-02T00:00:10Z"

	replayA := incTestJob("job-replay-a-old", "p", "a")
	replayA.ReplayOf = "orig-a"
	replayA.HasPlan = true
	replayA.PlanMode = string(ModeReplay)
	replayA.PlanCachePolicyMode = CachePolicyIsolatedHistorical
	replayA.PlanCachePolicyNamespace = "replay-orig-a"
	replayA.Finished = "2026-01-01T00:00:00Z"
	replayA.DatumResults["a"] = IncrementalDatumState{Hash: "same-ns", Outcome: "success"}

	replayB := incTestJob("job-replay-b-old", "p", "a")
	replayB.ReplayOf = "orig-b"
	replayB.HasPlan = true
	replayB.PlanMode = string(ModeReplay)
	replayB.PlanCachePolicyMode = CachePolicyIsolatedHistorical
	replayB.PlanCachePolicyNamespace = "replay-orig-b"
	replayB.Finished = "2026-01-01T12:00:00Z"
	replayB.DatumResults["a"] = IncrementalDatumState{Hash: "other-ns", Outcome: "success"}

	live := incTestJob("job-live-old", "p", "a")
	live.Finished = "2026-01-01T18:00:00Z"
	live.DatumResults["a"] = IncrementalDatumState{Hash: "live", Outcome: "success"}

	hist := IncrementalPriorIndex(cur, []IncrementalJob{replayA, replayB, live}, false)
	if got := hist.Prior["a"]; got.JobID != "job-replay-a-old" || got.State.Hash != "same-ns" {
		t.Fatalf("namespace-isolated predecessor = %+v", got)
	}

	untimed := incTestJob("job-untimed", "p", "a")
	untimed.ReplayOf = "orig-a"
	untimed.HasPlan = true
	untimed.PlanMode = string(ModeReplay)
	untimed.PlanCachePolicyMode = CachePolicyIsolatedHistorical
	untimed.PlanCachePolicyNamespace = "replay-orig-a"
	untimed.Started = ""
	untimed.ExecutionStarted = ""
	untimed.Finished = ""
	untimed.DatumResults["a"] = IncrementalDatumState{Hash: "untimed", Outcome: "success"}
	hist = IncrementalPriorIndex(cur, []IncrementalJob{untimed}, false)
	if !hist.Ambiguous || len(hist.Prior) != 0 {
		t.Fatalf("untimed same-scope handling = %+v", hist)
	}

	curUntimed := cur
	curUntimed.Started = ""
	curUntimed.ExecutionStarted = ""
	hist = IncrementalPriorIndex(curUntimed, []IncrementalJob{replayA}, false)
	if !hist.CurrentUntimed || !hist.Ambiguous || len(hist.Prior) != 0 {
		t.Fatalf("untimed current handling = %+v", hist)
	}

	scopes := []struct {
		name string
		job  IncrementalJob
		want IncrementalScope
	}{
		{"live", incTestJob("live", "p"), IncrementalScope{}},
		{"replay-legacy", IncrementalJob{ID: "r", ReplayOf: "orig"}, IncrementalScope{Historical: true, Namespace: "replay-orig"}},
		{"backfill-legacy", IncrementalJob{ID: "b", BackfillID: "bf/1"}, IncrementalScope{Historical: true, Namespace: "backfill-bf-1"}},
		{"replay-plan-ns", IncrementalJob{ID: "r", ReplayOf: "orig", HasPlan: true, PlanMode: string(ModeReplay), PlanCachePolicyMode: CachePolicyIsolatedHistorical, PlanCachePolicyNamespace: "custom ns"}, IncrementalScope{Historical: true, Namespace: "custom-ns"}},
		{"historical-plan-no-ns", IncrementalJob{ID: "x", HasPlan: true, PlanMode: string(ModeBackfill), PlanCachePolicyMode: CachePolicyLive}, IncrementalScope{Historical: true, Namespace: "job-x"}},
	}
	for _, tc := range scopes {
		if got := IncrementalScopeFor(tc.job); got != tc.want {
			t.Errorf("scope %s = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestIncrementalEarlyDecisionCompletePartialUnavailable(t *testing.T) {
	// Complete: every dispatched datum has complete recorded evidence.
	complete := incTestJob("job-complete", "p", "a", "b")
	complete.DatumResults = map[string]IncrementalDatumState{
		"a": {Hash: "ha", Outcome: "success", CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}},
		"b": {Hash: "hb", Outcome: "skipped", CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonLiveDedupHit, Source: "live_dedup", PriorJobID: "job-prev"}},
	}
	scanCalls := 0
	in := incTestInput(complete)
	in.Scan = func() ([]IncrementalJob, bool) {
		scanCalls++
		return nil, true
	}
	in.HistoryTruncated = true // ignored when no history is needed
	res := BuildIncremental(in)
	if scanCalls != 0 {
		t.Fatalf("complete evidence scan calls = %d, want 0", scanCalls)
	}
	if !res.Summary.HistoryScanNotNeeded || res.Summary.HistoryScanUsed || res.Summary.HistoryScanTruncated ||
		res.Summary.HistoryScanRecordsRead != 0 || res.Summary.Recorded != 2 || res.Summary.Complete != true {
		t.Fatalf("complete summary = %+v", res.Summary)
	}
	if res.Incremental.HistoryScanTruncated {
		t.Fatalf("complete decision propagated caller truncation: %+v", res.Incremental)
	}

	// Partial legacy: one recorded datum, one missing decision. Scan once;
	// recorded datum stays observed, missing datum reconstructs missing piece.
	partial := incTestJob("job-partial", "p", "a", "b")
	partial.DatumResults = map[string]IncrementalDatumState{
		"a": {Hash: "ha", Outcome: "success", CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}},
		"b": {Hash: "hb-new", Outcome: "success"},
	}
	prior := incTestJob("job-prior", "p", "a", "b")
	prior.ExecutionStarted = "2025-12-31T00:00:00Z"
	prior.Started = prior.ExecutionStarted
	prior.Finished = "2025-12-31T00:00:10Z"
	prior.DatumResults = map[string]IncrementalDatumState{
		"a": {Hash: "ha", Outcome: "success", OutputCommit: "out-a"},
		"b": {Hash: "hb-old", Outcome: "success", OutputCommit: "out-b"},
	}
	scanCalls = 0
	in = incTestInput(partial)
	in.Scan = func() ([]IncrementalJob, bool) { scanCalls++; return []IncrementalJob{prior}, false }
	in.HistoryTruncated = true
	res = BuildIncremental(in)
	if scanCalls != 1 {
		t.Fatalf("partial legacy scan calls = %d, want 1", scanCalls)
	}
	if res.Summary.Recorded != 1 || res.Summary.Inferred != 1 || res.Summary.Unknown != 0 ||
		!res.Summary.ReconstructionUsed || !res.Summary.HistoryScanTruncated || res.Summary.Complete {
		t.Fatalf("partial summary = %+v", res.Summary)
	}
	if got := res.Incremental.Datums[0]; got.ReasonCode != client.IncrementalReasonNewDatum || got.Provenance != client.IncrementalProvenanceObserved {
		t.Fatalf("recorded datum changed in partial legacy job: %+v", got)
	}
	gotB := res.Incremental.Datums[1]
	if gotB.ReasonCode != client.IncrementalReasonCacheMissInputChanged || gotB.Provenance != client.IncrementalProvenanceInferred ||
		gotB.PreviousJobID != "job-prior" || gotB.RelatedHistory == nil {
		t.Fatalf("reconstructed datum = %+v", gotB)
	}
	if len(res.Incremental.Gaps) != 2 { // history_scan_truncated + cache_decision_reconstructed
		t.Fatalf("partial gaps = %+v", res.Incremental.Gaps)
	}

	// Unavailable: terminal legacy counters-only record is explicit, no scan.
	legacy := incTestJob("job-legacy", "p")
	legacy.DatumStates = nil
	legacy.DatumResults = nil
	legacy.Processed = 2
	scanCalls = 0
	in = incTestInput(legacy)
	in.Dedup = nil
	in.Scan = func() ([]IncrementalJob, bool) { scanCalls++; return nil, false }
	res = BuildIncremental(in)
	if scanCalls != 0 {
		t.Fatalf("terminal legacy scan calls = %d, want 0", scanCalls)
	}
	if res.Summary.Available || res.Incremental.Available || res.Summary.Complete ||
		len(res.Incremental.Gaps) != 1 || res.Incremental.Gaps[0].Code != "datum_evidence_unavailable" ||
		len(res.Incremental.Datums) != 0 || res.Incremental.Counts.Total != 2 {
		t.Fatalf("unavailable legacy result = %+v", res.Incremental)
	}

	// Unavailable predecessor evidence: legacy dispatched datum, empty
	// history after one bounded scan -> explicit insufficient_history gap,
	// never new_datum.
	legacyDispatched := incTestJob("job-legacy-datum", "p", "a")
	legacyDispatched.DatumResults = map[string]IncrementalDatumState{
		"a": {Hash: "ha", Outcome: "success"},
	}
	scanCalls = 0
	in = incTestInput(legacyDispatched)
	in.Scan = func() ([]IncrementalJob, bool) { scanCalls++; return nil, false }
	res = BuildIncremental(in)
	if scanCalls != 1 {
		t.Fatalf("unavailable legacy history scan calls = %d, want 1", scanCalls)
	}
	got := res.Incremental.Datums[0]
	if got.ReasonCode != client.IncrementalReasonInsufficientHistory ||
		got.Provenance != client.IncrementalProvenanceUnknown ||
		len(res.Incremental.Gaps) != 1 || res.Incremental.Gaps[0].Code != "cache_reason_unavailable" {
		t.Fatalf("unavailable history datum = %+v gaps=%+v", got, res.Incremental.Gaps)
	}
}

func TestIncrementalAssembledDatumsTruncationAndDeterminism(t *testing.T) {
	ids := make([]string, 0, IncrementalDatumsLimit+3)
	for i := range IncrementalDatumsLimit + 3 {
		ids = append(ids, "d-"+itoa(i))
	}
	job := incTestJob("job-big", "p", ids...)
	for _, id := range ids {
		job.DatumResults[id] = IncrementalDatumState{
			Hash: "h", Outcome: "success", OutputCommit: "out",
			CacheDecision: &IncrementalCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"},
		}
	}
	in := incTestInput(job)
	first := BuildIncremental(in).Incremental
	second := BuildIncremental(in).Incremental
	if !reflect.DeepEqual(first, second) {
		t.Fatal("domain result is not deterministic")
	}
	if !first.DatumsTruncated || len(first.Datums) != IncrementalDatumsLimit ||
		first.Counts.Total != len(ids) || first.Counts.Processed != len(ids) || first.Complete {
		t.Fatalf("truncation result = truncated:%t datums:%d counts:%+v complete:%t",
			first.DatumsTruncated, len(first.Datums), first.Counts, first.Complete)
	}
	found := false
	for _, g := range first.Gaps {
		if g.Code == "datums_truncated" {
			found = true
		}
	}
	if !found {
		t.Fatalf("truncated result missing explicit gap: %+v", first.Gaps)
	}
}

func itoa(n int) string {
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
