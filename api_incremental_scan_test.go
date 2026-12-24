package main

import (
	"testing"

	"sandman/client"
	"sandman/internal/execution"
)

// TestIncrementalHistoryScopeParityWithPriorPolicy proves the extracted
// execution-domain history classification and cache-namespace rules produce
// the same scope as the retained historical policy helpers over prior
// fixture shapes.
func TestIncrementalHistoryScopeParityWithPriorPolicy(t *testing.T) {
	historicalPolicy := client.HistoricalSideEffectPolicy("hist-out")
	cases := []struct {
		name string
		rec  *jobRec
	}{
		{name: "live", rec: &jobRec{ID: "live", Pipeline: "p"}},
		{name: "replay-legacy", rec: &jobRec{ID: "r", Pipeline: "p", ReplayOf: "orig"}},
		{name: "failed-only-legacy", rec: &jobRec{ID: "r", Pipeline: "p", ReplayOf: "orig", ReplayMode: client.ReplayModeFailedOnly}},
		{name: "backfill-legacy", rec: &jobRec{ID: "bf", Pipeline: "p", BackfillID: "bf/1"}},
		{name: "side-effects-historical", rec: &jobRec{ID: "h", Pipeline: "p", SideEffects: &historicalPolicy}},
		{name: "plan-replay-isolated-custom", rec: &jobRec{ID: "pr", Pipeline: "p", ReplayOf: "orig",
			ExecutionPlan: &execution.Plan{Mode: execution.ModeReplay, CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyIsolatedHistorical, Namespace: "custom ns"}}}},
		{name: "plan-backfill-live-policy-falls-back", rec: &jobRec{ID: "pb", Pipeline: "p",
			ExecutionPlan: &execution.Plan{Mode: execution.ModeBackfill, CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyLive}}}},
		{name: "plan-replay-isolated-blank-ns", rec: &jobRec{ID: "prb", Pipeline: "p", ReplayOf: "orig",
			ExecutionPlan: &execution.Plan{Mode: execution.ModeReplay, CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyIsolatedHistorical, Namespace: "  "}}}},
		{name: "plan-isolated-nonhistorical-is-not-history", rec: &jobRec{ID: "pi", Pipeline: "p",
			ExecutionPlan: &execution.Plan{Mode: execution.ModeNormal, CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyIsolatedHistorical, Namespace: "weird"}}}},
	}
	for _, tc := range cases {
		scope := execution.IncrementalScopeFor(incrementalJobView(tc.rec, nil))
		wantHistorical := jobIsHistoricalRec(tc.rec)
		if scope.Historical != wantHistorical {
			t.Errorf("%s: historical=%t, want %t", tc.name, scope.Historical, wantHistorical)
		}
		wantNamespace := ""
		if wantHistorical {
			wantNamespace = dedupNamespaceForJob(tc.rec)
			if wantNamespace == "" {
				wantNamespace = historicalDedupNamespace(tc.rec)
			}
		}
		if scope.Namespace != wantNamespace {
			t.Errorf("%s: namespace=%q, want %q", tc.name, scope.Namespace, wantNamespace)
		}
	}

	// Cache policy projection parity over plan/cacheless/historical shapes.
	svcPl := &pipelineRec{Pipeline: client.Pipeline{Name: "svc", Service: &client.Service{}}}
	policyCases := []struct {
		name string
		rec  *jobRec
		pl   *pipelineRec
		want client.IncrementalCachePolicy
	}{
		{name: "plan-policy", rec: &jobRec{ID: "a", ExecutionPlan: &execution.Plan{Mode: execution.ModeNormal,
			CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyLive}}}, want: client.IncrementalCachePolicy{Mode: "live"}},
		{name: "plan-isolated-namespace", rec: &jobRec{ID: "b", ReplayOf: "orig", ExecutionPlan: &execution.Plan{Mode: execution.ModeReplay,
			CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyIsolatedHistorical, Namespace: "custom"}}},
			want: client.IncrementalCachePolicy{Mode: "isolated-historical", Namespace: "custom"}},
		{name: "service-cacheless", rec: &jobRec{ID: "c"}, pl: svcPl, want: client.IncrementalCachePolicy{Mode: "none"}},
		{name: "historical-sideeffects", rec: &jobRec{ID: "d", BackfillID: "bf-1", SideEffects: &historicalPolicy},
			want: client.IncrementalCachePolicy{Mode: "isolated-historical", Namespace: "backfill-bf-1"}},
		{name: "live-default", rec: &jobRec{ID: "e"}, want: client.IncrementalCachePolicy{Mode: "live"}},
	}
	for _, tc := range policyCases {
		got := execution.IncrementalCachePolicyFor(incrementalJobView(tc.rec, tc.pl))
		if got != tc.want {
			t.Errorf("%s: policy=%+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestIncrementalScanCallAssertionsForHistoryStates instruments the bounded
// history scan and asserts early-decision behavior for fully recorded
// (zero scans), partial legacy (exactly one bounded scan, missing piece only)
// and unavailable evidence (zero or explicit one-scan gap, never new_datum).
func TestIncrementalScanCallAssertionsForHistoryStates(t *testing.T) {
	t.Run("fully-recorded-no-scan", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		incrementalTestPipeline(t, d, "scan-complete")
		rec := incrementalTestNewJob("job-complete", "scan-complete", "h", "out",
			"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
		rec.DatumResults["a.txt"] = datumState{
			Hash: "h", Outcome: stateSuccess, OutputCommit: "out",
			CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"},
		}
		incrementalTestJob(t, d, rec)
		calls, records := 0, 0
		d.incrementalScanProbe = func(n int, truncated bool) {
			calls++
			records += n
			if truncated {
				t.Fatalf("unexpected truncated probe")
			}
		}
		defer func() { d.incrementalScanProbe = nil }()
		res, err := d.explainJob("job-complete")
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		if calls != 0 || records != 0 {
			t.Fatalf("fully recorded scan calls=%d records=%d, want 0/0", calls, records)
		}
		if res.Incremental.HistoryScanUsed || !res.Incremental.HistoryScanNotNeeded ||
			res.Incremental.HistoryScanRecordsRead != 0 || !res.Incremental.Complete {
			t.Fatalf("fully recorded explanation = %+v", res.Incremental)
		}
	})

	t.Run("partial-legacy-one-bounded-scan", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		incrementalTestPipeline(t, d, "scan-partial")
		prior := incrementalTestNewJob("job-prior", "scan-partial", "h-old", "out-old",
			"2026-01-01T00:00:00Z", "2026-01-01T00:00:10Z")
		prior.DatumIDs = []string{"a.txt", "b.txt"}
		prior.DatumStates = map[string]string{"a.txt": stateSuccess, "b.txt": stateSuccess}
		prior.DatumResults = map[string]datumState{
			"a.txt": {Hash: "ha-old", Outcome: stateSuccess, OutputCommit: "out-old"},
			"b.txt": {Hash: "hb-old", Outcome: stateSuccess, OutputCommit: "out-old"},
		}
		incrementalTestJob(t, d, prior)
		cur := incrementalTestNewJob("job-partial", "scan-partial", "ha-new", "out-new",
			"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
		cur.DatumIDs = []string{"a.txt", "b.txt"}
		cur.DatumStates = map[string]string{"a.txt": stateSuccess, "b.txt": stateSuccess}
		cur.Processed = 2
		cur.DatumResults = map[string]datumState{
			"a.txt": {Hash: "ha-new", Outcome: stateSuccess, OutputCommit: "out-new",
				CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}},
			"b.txt": {Hash: "hb-new", Outcome: stateSuccess, OutputCommit: "out-new"},
		}
		incrementalTestJob(t, d, cur)
		calls, records := 0, 0
		d.incrementalScanProbe = func(n int, truncated bool) {
			calls++
			records += n
			if truncated {
				t.Fatalf("unexpected truncation at bounded scan")
			}
		}
		defer func() { d.incrementalScanProbe = nil }()
		res, err := d.explainJob("job-partial")
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		if calls != 1 {
			t.Fatalf("partial legacy scan calls=%d, want 1", calls)
		}
		if records <= 0 || records > explainMaxJobScan {
			t.Fatalf("partial legacy scanned records=%d, want (0,%d]", records, explainMaxJobScan)
		}
		inc := res.Incremental
		if !inc.HistoryScanUsed || inc.HistoryScanNotNeeded || inc.HistoryScanTruncated ||
			inc.HistoryScanRecordsRead != 1 || inc.Complete {
			t.Fatalf("partial legacy scan status = %+v", inc)
		}
		a := incrementalFindDatum(inc, "a.txt")
		if a == nil || a.ReasonCode != client.IncrementalReasonNewDatum ||
			a.Provenance != client.IncrementalProvenanceObserved || a.RelatedHistory != nil {
			t.Fatalf("recorded datum in partial legacy = %+v", a)
		}
		b := incrementalFindDatum(inc, "b.txt")
		if b == nil || b.ReasonCode != client.IncrementalReasonCacheMissInputChanged ||
			b.Provenance != client.IncrementalProvenanceInferred || b.PreviousJobID != "job-prior" {
			t.Fatalf("reconstructed missing datum = %+v", b)
		}
		foundReconstructed, foundTruncated := false, false
		for _, g := range inc.Gaps {
			if g.Code == "cache_decision_reconstructed" && g.Subject == "b.txt" {
				foundReconstructed = true
			}
			if g.Code == "history_scan_truncated" {
				foundTruncated = true
			}
		}
		if !foundReconstructed || foundTruncated {
			t.Fatalf("partial legacy gaps = %+v", inc.Gaps)
		}
		if a := incrementalFindDatum(inc, "a.txt"); a != nil && a.RelatedHistory != nil {
			t.Fatalf("recorded datum acquired related history: %+v", a)
		}
	})

	t.Run("terminal-legacy-unavailable-no-scan", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		incrementalTestPipeline(t, d, "scan-unavail-legacy")
		legacy := &jobRec{
			ID: "job-legacy", Pipeline: "scan-unavail-legacy", State: stateSuccess, Version: 1,
			Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
			Processed: 2, Failed: 1,
		}
		incrementalTestJob(t, d, legacy)
		calls, records := 0, 0
		d.incrementalScanProbe = func(n int, truncated bool) { calls++; records += n }
		defer func() { d.incrementalScanProbe = nil }()
		res, err := d.explainJob("job-legacy")
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		if calls != 0 || records != 0 {
			t.Fatalf("terminal legacy scan calls=%d records=%d, want 0/0", calls, records)
		}
		inc := res.Incremental
		if inc.Available || inc.Complete || len(inc.Datums) != 0 ||
			len(inc.Gaps) != 1 || inc.Gaps[0].Code != "datum_evidence_unavailable" ||
			inc.Counts.Total != 3 {
			t.Fatalf("terminal legacy explanation = %+v", inc)
		}
	})

	t.Run("no-predecessor-unavailable-explicit-gap", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		incrementalTestPipeline(t, d, "scan-unavail-no-prior")
		cur := incrementalTestNewJob("job-only", "scan-unavail-no-prior", "h", "out",
			"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
		incrementalTestJob(t, d, cur)
		calls, records := 0, 0
		d.incrementalScanProbe = func(n int, truncated bool) { calls++; records += n }
		defer func() { d.incrementalScanProbe = nil }()
		res, err := d.explainJob("job-only")
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		if calls != 1 {
			t.Fatalf("unavailable history scan calls=%d, want 1", calls)
		}
		if records <= 0 || records > explainMaxJobScan {
			t.Fatalf("unavailable history scanned records=%d", records)
		}
		inc := res.Incremental
		got := incrementalFindDatum(inc, "a.txt")
		if got == nil || got.ReasonCode != client.IncrementalReasonInsufficientHistory ||
			got.Provenance != client.IncrementalProvenanceUnknown {
			t.Fatalf("unavailable history datum = %+v", got)
		}
		if len(inc.Gaps) != 1 || inc.Gaps[0].Code != "cache_reason_unavailable" ||
			inc.Complete || !inc.HistoryScanUsed || inc.HistoryScanRecordsRead != 0 {
			t.Fatalf("unavailable history explanation = %+v", inc)
		}
	})

	t.Run("recorded-incomplete-unavailable-predecessor-explicit-gap", func(t *testing.T) {
		d := newExplainTestDaemon(t)
		incrementalTestPipeline(t, d, "scan-unavail-decision")
		cur := incrementalTestNewJob("job-incomplete", "scan-unavail-decision", "h", "out",
			"2026-01-02T00:00:00Z", "2026-01-02T00:00:10Z")
		cur.DatumResults["a.txt"] = datumState{
			Hash: "h", Outcome: stateSuccess, OutputCommit: "out",
			CacheDecision: &datumCacheDecision{Reason: client.IncrementalReasonLiveDedupHit, Source: "live_dedup"},
		}
		incrementalTestJob(t, d, cur)
		calls, records := 0, 0
		d.incrementalScanProbe = func(n int, truncated bool) { calls++; records += n }
		defer func() { d.incrementalScanProbe = nil }()
		res, err := d.explainJob("job-incomplete")
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		if calls != 1 {
			t.Fatalf("incomplete recorded decision scan calls=%d, want 1", calls)
		}
		if records <= 0 || records > explainMaxJobScan {
			t.Fatalf("incomplete decision scanned records=%d", records)
		}
		inc := res.Incremental
		got := incrementalFindDatum(inc, "a.txt")
		if got == nil || got.ReasonCode != client.IncrementalReasonLiveDedupHit ||
			got.Provenance != client.IncrementalProvenanceObserved ||
			got.PreviousJobID != "" || got.RelatedHistory != nil {
			t.Fatalf("recorded incomplete decision datum = %+v", got)
		}
		if len(inc.Gaps) != 1 || inc.Gaps[0].Code != "cache_decision_incomplete" || inc.Complete {
			t.Fatalf("recorded incomplete decision gaps = %+v", inc.Gaps)
		}
	})
}
