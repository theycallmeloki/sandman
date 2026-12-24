package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func incrementalCLIBlock() *client.JobIncremental {
	datums := make([]client.IncrementalDatum, 0, 25)
	for i := range 25 {
		id := fmt.Sprintf("d%02d.txt", i)
		datums = append(datums, client.IncrementalDatum{
			DatumID:              id,
			Outcome:              client.IncrementalOutcomeSkipped,
			ReasonCode:           client.IncrementalReasonLiveDedupHit,
			Source:               "live_dedup",
			Provenance:           client.IncrementalProvenanceObserved,
			InputHash:            "hash-" + id,
			PreviousJobID:        "job-0",
			PreviousOutcome:      client.IncrementalOutcomeProcessed,
			PreviousOutputCommit: "out-1",
			MismatchFields:       []string{},
			Evidence: []client.IncrementalEvidence{
				{Kind: "datum", ID: id, Target: "/api/v1/jobs/job-1/datums/" + id},
				{Kind: "job", ID: "job-1", Target: "/api/v1/explain/job/job-1"},
			},
		})
	}
	gaps := make([]client.DatasetGap, 0, 25)
	for i := range 25 {
		gaps = append(gaps, client.DatasetGap{
			Code:    "cache_reason_unavailable",
			Subject: fmt.Sprintf("d%02d.txt", i),
			Message: "gap",
		})
	}
	hits := uint64(4)
	return &client.JobIncremental{
		SchemaVersion: client.IncrementalSchemaVersion,
		Available:     true,
		CachePolicy:   client.IncrementalCachePolicy{Mode: "live", Namespace: "build"},
		ExecutionIdentity: client.IncrementalExecutionIdentity{
			PipelineVersion: 2, SpecCommit: "spec-1", TransformHash: "trans-1",
			ImageDigest: "sha256:abc", ExecConfigHash: "cfg-1", Complete: true,
		},
		Counts: client.IncrementalCounts{
			Total: 25, Skipped: 25,
			ByReason: []client.IncrementalReasonCount{{Code: client.IncrementalReasonLiveDedupHit, Count: 25}},
		},
		Datums:          datums,
		DatumsTruncated: true,
		TransferCache: client.IncrementalTransferCache{
			Available: false, Known: false, Source: "none", Hits: &hits,
			Gaps: []client.DatasetGap{{
				Code: "worker_cache_evidence_unavailable", Subject: "transferCache",
				Message: "no per-job evidence",
			}},
		},
		Gaps:     gaps,
		Complete: false,
	}
}

func TestPrintJobIncrementalBoundedAndExplicit(t *testing.T) {
	block := incrementalCLIBlock()
	var buf bytes.Buffer
	printJobIncremental(&buf, block)
	out := buf.String()
	for _, want := range []string{
		"incremental:", "available: true complete: false datumsTruncated: true",
		"history: scanTruncated=false",
		"cache policy: mode=live namespace=build",
		"execution identity: pipelineVersion=2 specCommit=spec-1 transformHash=trans-1 imageDigest=sha256:abc execConfigHash=cfg-1 complete=true",
		"counts: total=25 processed=0 recovered=0 failed=0 skipped=25 remaining=0",
		"by reason: live_dedup_hit=25",
		"transfer cache: available=false known=false source=none hits=4 misses=null bytesSaved=null corruptions=null evictions=null",
		"worker_cache_evidence_unavailable transferCache: no per-job evidence",
		"gaps: 25", "note: showing first 20 of 25 gaps; use --json for all",
		"datum explanations: showing 20 of 25",
		"datum d00.txt outcome=skipped reason=live_dedup_hit source=live_dedup provenance=observed inputHash=hash-d00.txt previousJob=job-0 previousOutcome=processed previousOutputCommit=out-1 evidence=datum:d00.txt@/api/v1/jobs/job-1/datums/d00.txt, job:job-1@/api/v1/explain/job/job-1",
		"note: showing first 20 of 25 datum explanations; use --json for all",
		"note: datum explanations were truncated by the daemon; counts cover all datums",
		"note: incremental explanation is incomplete; see gaps above",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("incremental human output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "d24.txt") {
		t.Fatalf("incremental human output exceeded datum bound:\n%s", out)
	}
}

func TestPrintJobIncrementalUnavailableAndUnsupportedSchema(t *testing.T) {
	var buf bytes.Buffer
	printJobIncremental(&buf, &client.JobIncremental{
		SchemaVersion: client.IncrementalSchemaVersion,
		Available:     false,
		Complete:      false,
		Counts:        client.IncrementalCounts{Total: 3, Processed: 2, Failed: 1, ByReason: []client.IncrementalReasonCount{{Code: client.IncrementalReasonUnknown, Count: 3}}},
		Datums:        []client.IncrementalDatum{},
		Gaps:          []client.DatasetGap{{Code: "datum_evidence_unavailable", Subject: "j1", Message: "no per-datum evidence"}},
		TransferCache: client.IncrementalTransferCache{Available: false, Source: "none"},
	})
	out := buf.String()
	for _, want := range []string{
		"available: false complete: false",
		"unavailable: no per-datum incremental evidence; reasons are not guessed",
		"gaps: 1", "datum_evidence_unavailable j1: no per-datum evidence",
		"datum explanations: (none)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("unavailable incremental output missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	printJobIncremental(&buf, &client.JobIncremental{SchemaVersion: 2, Available: true})
	if buf.Len() != 0 {
		t.Fatalf("unsupported incremental schema rendered output: %q", buf.String())
	}
}

func TestIncrementalCLIExplainJobAndDatumInspect(t *testing.T) {
	block := incrementalCLIBlock()
	block.Datums = block.Datums[:2]
	block.Gaps = nil
	block.DatumsTruncated = false
	block.Complete = true
	job := client.ExplainJob{
		ID: "job-1", Pipeline: "demo", PipelineVersion: 2, State: "success", Outcome: "succeeded",
		InputBindings: []client.ExplainInputBinding{}, Dependencies: []client.ExplainDependency{},
		Blockers: []string{}, GPUs: []int{}, DatumResults: []client.ManifestDatumResult{},
		Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}},
		Logs:     client.ExplainLogTail{Lines: []string{}}, Links: client.ExplainJobLinks{InputCommits: []string{}},
		Incremental: block,
	}
	datumInc := block.Datums[0]
	datum := client.DatumInfo{
		ID: "d00.txt", State: "skipped", Reason: "cached", Incremental: &datumInc,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/explain/job/job-1":
			_ = json.NewEncoder(w).Encode(job)
		case "/api/v1/jobs/job-1/datums/d00.txt":
			_ = json.NewEncoder(w).Encode(datum)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	oldExplainJSON := explainJSON
	defer func() { explainJSON = oldExplainJSON }()
	raw := runExplainCommand(t, "job", "job-1", "--json")
	var doc struct {
		Incremental *client.JobIncremental `json:"incremental"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("explain job --json: %v\n%s", err, raw)
	}
	if doc.Incremental == nil || doc.Incremental.Counts.Total != 25 ||
		len(doc.Incremental.Datums) != 2 || doc.Incremental.Datums[0].ReasonCode != client.IncrementalReasonLiveDedupHit {
		t.Fatalf("explain job incremental JSON = %+v", doc.Incremental)
	}
	human := runExplainCommand(t, "job", "job-1")
	for _, want := range []string{
		"incremental:", "counts: total=25", "datum explanations: showing 2 of 2",
		"reason=live_dedup_hit", "evidence=datum:d00.txt@/api/v1/jobs/job-1/datums/d00.txt",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("explain job human output missing %q:\n%s", want, human)
		}
	}

	oldJSONOut := jsonOut
	defer func() { jsonOut = oldJSONOut }()
	runDatum := func(args ...string) string {
		t.Helper()
		jsonOut = false
		var out bytes.Buffer
		cmd := newDatumCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("datum %v: %v", args, err)
		}
		return out.String()
	}
	datumRaw := runDatum("inspect", "job-1", "d00.txt", "--json")
	var datumDoc struct {
		ID          string                   `json:"id"`
		Incremental *client.IncrementalDatum `json:"incremental"`
	}
	if err := json.Unmarshal([]byte(datumRaw), &datumDoc); err != nil {
		t.Fatalf("datum inspect --json: %v\n%s", err, datumRaw)
	}
	if datumDoc.ID != "d00.txt" || datumDoc.Incremental == nil ||
		datumDoc.Incremental.ReasonCode != client.IncrementalReasonLiveDedupHit ||
		len(datumDoc.Incremental.Evidence) != 2 {
		t.Fatalf("datum inspect incremental JSON = %+v", datumDoc)
	}
	datumHuman := runDatum("inspect", "job-1", "d00.txt")
	for _, want := range []string{
		"state    : skipped",
		"incremental: outcome=skipped reason=live_dedup_hit source=live_dedup",
		"evidence: datum:d00.txt@/api/v1/jobs/job-1/datums/d00.txt",
	} {
		if !strings.Contains(datumHuman, want) {
			t.Fatalf("datum inspect human output missing %q:\n%s", want, datumHuman)
		}
	}
}

func TestIncrementalCLIUnknownHistoryAndProvenance(t *testing.T) {
	block := &client.JobIncremental{
		SchemaVersion:        client.IncrementalSchemaVersion,
		Available:            true,
		HistoryScanTruncated: true,
		Counts: client.IncrementalCounts{
			Total: 1, Processed: 1,
			ByReason: []client.IncrementalReasonCount{{Code: client.IncrementalReasonInsufficientHistory, Count: 1}},
		},
		Datums: []client.IncrementalDatum{{
			DatumID: "a.txt", Outcome: client.IncrementalOutcomeProcessed,
			ReasonCode: client.IncrementalReasonInsufficientHistory, Source: "history",
			Provenance: client.IncrementalProvenanceUnknown,
			Evidence: []client.IncrementalEvidence{
				{Kind: "datum", ID: "a.txt", Target: "/api/v1/jobs/j/datums/a.txt"},
			},
		}},
		Gaps: []client.DatasetGap{{
			Code: "history_scan_truncated", Subject: "history",
			Message: "bounded job history scan was truncated; absence is not new_datum",
		}},
		Complete: false,
	}
	var buf bytes.Buffer
	printJobIncremental(&buf, block)
	out := buf.String()
	for _, want := range []string{
		"history: scanTruncated=true",
		"by reason: insufficient_history=1",
		"reason=insufficient_history source=history provenance=unknown",
		"history_scan_truncated history:",
		"note: incremental explanation is incomplete; see gaps above",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("unknown-history CLI output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "reason=new_datum") || strings.Contains(out, "provenance=observed") {
		t.Fatalf("unknown-history CLI output overclaimed provenance:\n%s", out)
	}

	var datumBuf bytes.Buffer
	printDatumIncremental(&datumBuf, &block.Datums[0])
	if got := datumBuf.String(); !strings.Contains(got, "provenance=unknown") {
		t.Fatalf("datum inspect incremental missing provenance: %q", got)
	}
}

func TestIncrementalCLIRendersObservedDecisionAndInferredHistorySeparately(t *testing.T) {
	block := incrementalCLIBlock()
	block.Datums = block.Datums[:3]
	block.Gaps = nil
	block.DatumsTruncated = false
	block.Complete = true
	block.HistoryScanUsed = true
	block.HistoryScanNotNeeded = false
	block.HistoryScanRecordsRead = 2
	block.Datums[0].ObservedDecision = &client.IncrementalObservedDecision{
		Recorded: true, Reason: client.IncrementalReasonNewDatum, Source: "cache",
		MismatchFields: []string{},
	}
	block.Datums[1].ObservedDecision = &client.IncrementalObservedDecision{
		Recorded: true, Reason: client.IncrementalReasonCacheMissInputChanged, Source: "cache",
		PriorJobID: "job-prev", PreviousOutcome: "success", PreviousOutputCommit: "out-prev",
		MismatchFields: []string{"transformHash"},
	}
	block.Datums[2].PreviousJobID = ""
	block.Datums[2].Provenance = client.IncrementalProvenanceInferred
	block.Datums[2].RelatedHistory = &client.IncrementalRelatedHistory{
		Provenance: client.IncrementalProvenanceInferred, JobID: "job-prev",
		Outcome: "success", OutputCommit: "out-prev",
	}
	var buf bytes.Buffer
	printJobIncremental(&buf, block)
	out := buf.String()
	for _, want := range []string{
		"history: scanTruncated=false scanUsed=true scanNotNeeded=false recordsRead=2",
		"decision=observed(recorded=true reason=new_datum source=cache)",
		"decision=observed(recorded=true reason=cache_miss_input_changed source=cache priorJob=job-prev previousOutcome=success previousOutputCommit=out-prev mismatch=transformHash)",
		"decision=not_recorded relatedHistory=inferred(job=job-prev outcome=success outputCommit=out-prev)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("incremental CLI output missing %q:\n%s", want, out)
		}
	}
	var datumBuf bytes.Buffer
	printDatumIncremental(&datumBuf, &block.Datums[2])
	if got := datumBuf.String(); !strings.Contains(got, "decision=not_recorded relatedHistory=inferred(job=job-prev") {
		t.Fatalf("datum inspect output missing separated history label: %q", got)
	}
}
