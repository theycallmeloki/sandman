package main

// Operational benchmark workloads:
//
//   - provenance indexes (status + point lookup after a deterministic build)
//   - deep semantic consistency check (POST /api/v1/check/deep)
//   - source connector control plane (list/inspect/status/run history)
//   - durable event log (bounded pages, filtered page, log diagnostics, types)
//   - dataset explorer (overview/files/changed-files/preview/profile/history/quality)
//   - usage reports (all pipelines + filtered pipeline)
//
// Nothing here runs during a normal `go test .`: every entry point is a
// Benchmark* function. Smoke defaults are bounded and fast; SANDMAN_BENCH_MODE=full
// selects the full target sizes. Each workload can be sized down (never above
// its documented target) with the SANDMAN_BENCH_OPERATIONS_* knobs. Fixtures are
// deterministic, generated into b.TempDir() (or SANDMAN_BENCH_TMPDIR), and all
// assertions verify result counts and bounded-path invariants rather than timing.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/provenance"
	"sandman/internal/quality"
	"sandman/internal/store"
)

const (
	operationsBenchProvenanceTarget = 10_000
	operationsBenchDeepJobsTarget   = 2_000
	operationsBenchConnectorsTarget = 500
	operationsBenchEventsTarget     = 10_000
	operationsBenchExplorerTarget   = 1_000
	operationsBenchUsageJobsTarget  = 5_000

	operationsBenchConnectorRuns  = 32
	operationsBenchPageLimit      = 100
	operationsBenchExplorerLimit  = 100
	operationsBenchProfileFiles   = 10
	operationsBenchPreviewRows    = 5
	operationsBenchChangedLimit   = 50
	operationsBenchQualityJobs    = 10
	operationsBenchUsagePipelines = 8
)

func operationsBenchWriteJSON(path string, v any) (int64, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return 0, err
	}
	return int64(len(b)), nil
}

func operationsBenchPOST(h http.Handler, path, body string, check func(*httptest.ResponseRecorder) error) error {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("POST %s: status %d body=%s", path, rec.Code, rec.Body.String())
	}
	if check != nil {
		if err := check(rec); err != nil {
			return fmt.Errorf("POST %s: %w", path, err)
		}
	}
	return nil
}

// ---- provenance indexes ----

func benchmarkOperationsProvenance(b *testing.B) {
	cfg := newBenchConfig(b)
	n := idxBenchBoundedSize(b, cfg, "OPERATIONS_PROVENANCE_REVISIONS", 200, operationsBenchProvenanceTarget, operationsBenchProvenanceTarget)
	samples := cfg.int(b, "OPERATIONS_PROVENANCE_SAMPLES", 5, 10)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_OPERATIONS_PROVENANCE_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture := idxBenchGenerateRevisions(b, state, n)
	d := newBenchDaemon(state)
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	buildStart := time.Now()
	report, err := d.rebuildProvenanceIndex()
	buildWall := time.Since(buildStart)
	if err != nil {
		b.Fatalf("build provenance index: %v", err)
	}
	if report.Entries != n {
		b.Fatalf("provenance index entries = %d, want %d", report.Entries, n)
	}
	handler := d.apiHandler()
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().provenanceRebuilds.Store(0)
	statusPath := "/api/v1/provenance/status"

	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: 2,
		fixture:          fixture,
		extra: map[string]float64{
			"revisions":             float64(n),
			"provenance_entries":    float64(report.Entries),
			"provenance_bytes":      float64(report.Bytes),
			"provenance_build_ms":   buildWall.Seconds() * 1000,
			"historical_jobs_scans": 0,
			"provenance_rebuilds":   0,
		},
		do: func(sample int) error {
			if err := idxBenchGET(b, handler, statusPath, func(rec *httptest.ResponseRecorder) error {
				var st provenance.StatusResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
					return fmt.Errorf("decode provenance status: %w", err)
				}
				if st.SchemaVersion != provenance.SchemaVersion || !st.Loaded || !st.Valid ||
					st.NeedsRebuild || st.Entries != n || st.FileSize <= 0 {
					return fmt.Errorf("provenance status = %+v; want loaded/valid entries=%d", st, n)
				}
				return nil
			}); err != nil {
				return err
			}
			i := (sample*7919 + 13) % n
			commitID := fmt.Sprintf("%016x", uint64(i+1))
			jobID := fmt.Sprintf("bench-rev-%07d", i)
			path := fmt.Sprintf("/api/v1/repos/bench-rev/commits/%s/provenance", commitID)
			return idxBenchGET(b, handler, path, func(rec *httptest.ResponseRecorder) error {
				var rev provenance.RevisionProvenance
				if err := json.Unmarshal(rec.Body.Bytes(), &rev); err != nil {
					return fmt.Errorf("decode provenance: %w", err)
				}
				if !rev.Found || rev.Repo != "bench-rev" || rev.Commit != commitID ||
					len(rev.Producers) != 1 || rev.Producers[0].JobID != jobID {
					return fmt.Errorf("provenance = found:%t repo:%q commit:%q producers:%d",
						rev.Found, rev.Repo, rev.Commit, len(rev.Producers))
				}
				return nil
			})
		},
		verify: func(extra map[string]float64) error {
			scans := d.runtime().jobHistoryListings.Load()
			rebuilds := d.runtime().provenanceRebuilds.Load()
			extra["historical_jobs_scans"] = float64(scans)
			extra["provenance_rebuilds"] = float64(rebuilds)
			if scans != 0 {
				return fmt.Errorf("provenance lookup scanned historical job records %d time(s)", scans)
			}
			if rebuilds != 0 {
				return fmt.Errorf("steady-state provenance lookup rebuilt the index %d time(s)", rebuilds)
			}
			return nil
		},
	})
}

// ---- deep check ----

func operationsBenchManifest(jobID, pipeline, outputCommit string) *client.ReproducibilityManifest {
	m := &client.ReproducibilityManifest{
		SchemaVersion:   client.ManifestSchemaVersion,
		JobID:           jobID,
		Pipeline:        pipeline,
		PipelineVersion: 1,
		State:           stateSuccess,
		Inputs:          []client.ManifestInput{},
		InputCommits:    []string{},
		OutputCommit:    outputCommit,
		Image:           "alpine",
		ImageDigest:     nil,
		Worker:          client.ManifestWorker{Identity: "bench-worker", Kind: "worker"},
		Attempts:        []client.ManifestAttempt{},
		Datums:          client.ManifestDatumSummary{},
		Timestamps:      client.ManifestTimestamps{Queued: "2026-01-01T00:00:00Z", ExecutionStarted: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z"},
		CreatedAt:       "2026-01-01T00:00:00Z",
		DatumResults:    []client.ManifestDatumResult{},
		Runtime:         client.ManifestRuntime{},
		Transform:       client.ManifestTransform{},
	}
	cp := *m
	cp.ID = ""
	raw, _ := json.Marshal(&cp)
	sum := sha256.Sum256(raw)
	m.ID = hex.EncodeToString(sum[:])
	return m
}

func operationsBenchGenerateDeepState(b *testing.B, state string, jobs int) fixtureStats {
	b.Helper()
	start := time.Now()
	const pipeline = "bench-deep"
	specCommit := "0ffffffffffffff0"
	pipelineObj := client.Pipeline{Name: pipeline, Transform: &client.Transform{Image: "alpine"}}
	pipelineRec := pipelineRec{
		Pipeline:   pipelineObj,
		State:      stateRunning,
		Version:    1,
		SpecCommit: specCommit,
	}
	var bytesWritten atomic.Int64
	specBody := fmt.Sprintf(`{"id":%q,"repo":"spec","branch":"master","started":true,"finished":true,"createdAt":"2026-01-01T00:00:00Z"}`, specCommit)
	if err := os.MkdirAll(filepath.Join(state, "repos", "spec", "commits"), 0o755); err != nil {
		b.Fatalf("create spec commits dir: %v", err)
	}
	specPath := filepath.Join(state, "repos", "spec", "commits", specCommit+".json")
	if err := os.WriteFile(specPath, []byte(specBody), 0o644); err != nil {
		b.Fatalf("write spec commit: %v", err)
	}
	bytesWritten.Add(int64(len(specBody)))
	if n, err := operationsBenchWriteJSON(filepath.Join(state, "pipelines", pipeline+".json"), pipelineRec); err != nil {
		b.Fatalf("write pipeline: %v", err)
	} else {
		bytesWritten.Add(n)
	}
	if n, err := operationsBenchWriteJSON(filepath.Join(state, "pipelines", "versions", pipeline, "1.json"), pipelineRec); err != nil {
		b.Fatalf("write pipeline version: %v", err)
	} else {
		bytesWritten.Add(n)
	}
	commitsDir := filepath.Join(state, "repos", pipeline, "commits")
	refsDir := filepath.Join(state, "repos", pipeline, "refs")
	jobsDir := filepath.Join(state, "jobs")
	for _, dir := range []string{commitsDir, refsDir, jobsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatalf("create fixture dir %s: %v", dir, err)
		}
	}
	baseCommit := uint64(0x1000000000000000)
	err := runParallel(jobs, benchWorkers(), func(i int) error {
		commitID := fmt.Sprintf("%016x", baseCommit+uint64(i+1))
		parent := ""
		if i > 0 {
			parent = fmt.Sprintf("%016x", baseCommit+uint64(i))
		}
		commit := map[string]any{
			"id": commitID, "repo": pipeline, "branch": "master",
			"started": true, "finished": true, "createdAt": "2026-01-01T00:00:01Z",
		}
		if parent != "" {
			commit["parentId"] = parent
		}
		n, err := operationsBenchWriteJSON(filepath.Join(commitsDir, commitID+".json"), commit)
		if err != nil {
			return err
		}
		bytesWritten.Add(n)
		jobID := fmt.Sprintf("bench-deep-job-%06d", i)
		job := jobRec{
			ID:                  jobID,
			Pipeline:            pipeline,
			State:               stateSuccess,
			Version:             1,
			SpecCommit:          specCommit,
			Started:             "2026-01-01T00:00:00Z",
			ExecutionStarted:    "2026-01-01T00:00:00Z",
			Finished:            "2026-01-01T00:00:01Z",
			OutputCommit:        commitID,
			Image:               "alpine",
			Worker:              "bench-worker",
			WorkerKind:          "worker",
			Manifest:            operationsBenchManifest(jobID, pipeline, commitID),
			InputCommits:        []string{},
			InputBindingVersion: 0,
		}
		n, err = operationsBenchWriteJSON(filepath.Join(jobsDir, jobID, "job.json"), &job)
		if err != nil {
			return err
		}
		bytesWritten.Add(n)
		return nil
	})
	if err != nil {
		b.Fatalf("generate deep-check state: %v", err)
	}
	headID := fmt.Sprintf("%016x", baseCommit+uint64(jobs))
	ref := headID + "\n"
	if err := os.WriteFile(filepath.Join(refsDir, "master"), []byte(ref), 0o644); err != nil {
		b.Fatalf("write ref: %v", err)
	}
	bytesWritten.Add(int64(len(ref)))
	return fixtureStats{
		Files: 1 + 2 + jobs*2 + 1, // spec commit, pipeline + version, commit+job pairs, ref
		Bytes: bytesWritten.Load(),
		Setup: time.Since(start),
	}
}

func benchmarkOperationsDeepCheck(b *testing.B) {
	cfg := newBenchConfig(b)
	jobs := idxBenchBoundedSize(b, cfg, "OPERATIONS_DEEP_JOBS", 100, operationsBenchDeepJobsTarget, operationsBenchDeepJobsTarget)
	samples := cfg.int(b, "OPERATIONS_DEEP_SAMPLES", 3, 3)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_OPERATIONS_DEEP_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture := operationsBenchGenerateDeepState(b, state, jobs)
	d := newBenchDaemon(state)
	handler := d.apiHandler()
	var lastReport client.DeepCheckReport
	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: 1,
		fixture:          fixture,
		extra: map[string]float64{
			"deep_jobs":       float64(jobs),
			"deep_commits":    float64(jobs + 1),
			"deep_pipelines":  1,
			"deep_checks_run": 0,
			"deep_nodes":      0,
			"deep_edges":      0,
			"deep_files_read": 0,
			"violations":      0,
			"warnings":        0,
			"complete":        0,
			"truncated":       0,
			"status_passed":   0,
		},
		do: func(sample int) error {
			return operationsBenchPOST(handler, "/api/v1/check/deep", `{}`, func(rec *httptest.ResponseRecorder) error {
				var rep client.DeepCheckReport
				if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
					return fmt.Errorf("decode deep check report: %w", err)
				}
				if rep.SchemaVersion != client.DeepCheckSchemaVersion || rep.Mode != "full" ||
					rep.Status != "passed" || rep.Summary.Violations != 0 ||
					!rep.Complete || rep.Truncated || len(rep.Checks) == 0 {
					return fmt.Errorf("deep check report status=%s mode=%s complete=%t truncated=%t violations=%d warnings=%d findings=%d checks=%d",
						rep.Status, rep.Mode, rep.Complete, rep.Truncated, rep.Summary.Violations,
						rep.Summary.Warnings, len(rep.Findings), len(rep.Checks))
				}
				for _, f := range rep.Findings {
					if f.Severity == "violation" {
						return fmt.Errorf("deep check reported violation %s: %s", f.Code, f.Message)
					}
				}
				if rep.Summary.FilesRead <= 0 || rep.Summary.Nodes <= 0 {
					return fmt.Errorf("deep check summary = %+v", rep.Summary)
				}
				lastReport = rep
				return nil
			})
		},
		verify: func(extra map[string]float64) error {
			extra["deep_checks_run"] = float64(lastReport.Summary.ChecksRun)
			extra["deep_nodes"] = float64(lastReport.Summary.Nodes)
			extra["deep_edges"] = float64(lastReport.Summary.Edges)
			extra["deep_files_read"] = float64(lastReport.Summary.FilesRead)
			extra["violations"] = float64(lastReport.Summary.Violations)
			extra["warnings"] = float64(lastReport.Summary.Warnings)
			extra["complete"] = boolMetric(lastReport.Complete)
			extra["truncated"] = boolMetric(lastReport.Truncated)
			extra["status_passed"] = boolMetric(lastReport.Status == "passed")
			return nil
		},
	})
}

func boolMetric(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

// ---- connectors ----

func operationsBenchGenerateConnectors(b *testing.B, state string, n int) (fixtureStats, string) {
	b.Helper()
	start := time.Now()
	d := newBenchDaemon(state)
	svc := d.connectorService()
	d.stopConnectorScheduler()
	b.Cleanup(d.stopConnectorScheduler)
	var bytesWritten atomic.Int64
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("bench-connector-%04d", i)
		decl := client.Connector{
			APIVersion:  client.ConnectorAPIVersion,
			Kind:        client.ConnectorKind,
			Name:        name,
			Description: "benchmark connector",
			Source: client.ConnectorSource{
				Type:   "parquet",
				Path:   filepath.Join(state, "source.parquet"),
				Format: "parquet",
			},
			Target: client.ConnectorTarget{
				Repository: "bench-connectors",
				Branch:     "master",
				PathPrefix: "data",
			},
			Schedule: &client.ConnectorSchedule{Mode: "manual"},
		}
		info, err := svc.Create(decl)
		if err != nil {
			b.Fatalf("create connector %s: %v", name, err)
		}
		_ = info
	}
	// Bounded run history for the inspected connector.
	first := "bench-connector-0000"
	runsDir := filepath.Join(state, "connectors", first, "runs")
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		b.Fatalf("create connector runs dir: %v", err)
	}
	for i := 0; i < operationsBenchConnectorRuns; i++ {
		runID := fmt.Sprintf("run-%08d", i)
		created := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		finished := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Second + 500*time.Millisecond).Format(time.RFC3339Nano)
		run := client.ConnectorRun{
			SchemaVersion:     client.ConnectorSchemaVersion,
			RunID:             runID,
			Connector:         first,
			Trigger:           "manual",
			DefinitionVersion: 1,
			State:             "succeeded",
			Counts:            client.ConnectorRunCounts{Listed: 1, Added: 1},
			CreatedAt:         created,
			StartedAt:         created,
			UpdatedAt:         finished,
			FinishedAt:        finished,
		}
		nb, err := operationsBenchWriteJSON(filepath.Join(runsDir, runID+".json"), &run)
		if err != nil {
			b.Fatalf("write connector run %s: %v", runID, err)
		}
		bytesWritten.Add(nb)
	}
	return fixtureStats{
		Files: n*2 + operationsBenchConnectorRuns,
		Bytes: bytesWritten.Load(),
		Setup: time.Since(start),
	}, first
}

func benchmarkOperationsConnectors(b *testing.B) {
	cfg := newBenchConfig(b)
	n := idxBenchBoundedSize(b, cfg, "OPERATIONS_CONNECTORS", 25, operationsBenchConnectorsTarget, operationsBenchConnectorsTarget)
	samples := cfg.int(b, "OPERATIONS_CONNECTORS_SAMPLES", 3, 5)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_OPERATIONS_CONNECTORS_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture, first := operationsBenchGenerateConnectors(b, state, n)
	d := newBenchDaemon(state)
	// Re-warm the service after fixture generation (recovery loads the durable
	// records); stop its scheduler so it cannot interfere with timing.
	svc := d.connectorService()
	d.stopConnectorScheduler()
	if svc == nil {
		b.Fatal("connector service unavailable")
	}
	handler := d.apiHandler()
	listPath := "/api/v1/connectors"
	inspectPath := "/api/v1/connectors/" + first
	statusPath := "/api/v1/connectors/" + first + "/status"
	runsPath := "/api/v1/connectors/" + first + "/runs?limit=20"
	runLimit := 20
	if operationsBenchConnectorRuns < runLimit {
		runLimit = operationsBenchConnectorRuns
	}

	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: 4,
		fixture:          fixture,
		extra: map[string]float64{
			"connectors":      float64(n),
			"run_history":     operationsBenchConnectorRuns,
			"runs_returned":   float64(runLimit),
			"secret_warnings": 0,
		},
		do: func(sample int) error {
			if err := idxBenchGET(b, handler, listPath, func(rec *httptest.ResponseRecorder) error {
				var out client.ConnectorList
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					return fmt.Errorf("decode connectors: %w", err)
				}
				if out.SchemaVersion != client.ConnectorSchemaVersion || len(out.Connectors) != n {
					return fmt.Errorf("connectors schema=%d count=%d; want %d", out.SchemaVersion, len(out.Connectors), n)
				}
				return nil
			}); err != nil {
				return err
			}
			if err := idxBenchGET(b, handler, inspectPath, func(rec *httptest.ResponseRecorder) error {
				var out client.ConnectorInfo
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					return fmt.Errorf("decode connector: %w", err)
				}
				if out.Name != first || out.SourceType != "parquet" || out.Definition.Target.Repository != "bench-connectors" {
					return fmt.Errorf("connector info = %+v", out)
				}
				return nil
			}); err != nil {
				return err
			}
			if err := idxBenchGET(b, handler, statusPath, func(rec *httptest.ResponseRecorder) error {
				var out client.ConnectorStatus
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					return fmt.Errorf("decode connector status: %w", err)
				}
				if out.Name != first || out.State != "idle" || out.SourceType != "parquet" || len(out.Warnings) != 0 {
					return fmt.Errorf("connector status = %+v", out)
				}
				return nil
			}); err != nil {
				return err
			}
			return idxBenchGET(b, handler, runsPath, func(rec *httptest.ResponseRecorder) error {
				var out client.ConnectorRunList
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					return fmt.Errorf("decode connector runs: %w", err)
				}
				if out.SchemaVersion != client.ConnectorSchemaVersion || len(out.Runs) != runLimit {
					return fmt.Errorf("connector runs schema=%d count=%d; want %d", out.SchemaVersion, len(out.Runs), runLimit)
				}
				return nil
			})
		},
	})
}

// ---- events ----

func operationsBenchGenerateEvents(b *testing.B, state string, n int) fixtureStats {
	b.Helper()
	start := time.Now()
	eventsDir := filepath.Join(state, "events")
	segDir := filepath.Join(eventsDir, "segments")
	if err := os.MkdirAll(segDir, 0o755); err != nil {
		b.Fatalf("create events segments dir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(eventsDir, "dedupe"), 0o755); err != nil {
		b.Fatalf("create events dedupe dir: %v", err)
	}
	var buf bytes.Buffer
	buf.Grow(n * 320)
	for i := 0; i < n; i++ {
		jobID := fmt.Sprintf("bench-event-job-%07d", i)
		key := "job:" + jobID + ":failure"
		subject := events.Subject{Kind: "job", ID: jobID, Pipeline: "bench-events", JobID: jobID}
		env := events.Envelope{
			SchemaVersion: events.SchemaVersion,
			ID:            events.ComputeID("job.failure", 1, subject, key),
			Seq:           int64(i + 1),
			Type:          "job.failure",
			TypeVersion:   1,
			OccurredAt:    "2026-12-21T00:00:00Z",
			RecordedAt:    "2026-12-21T00:00:00Z",
			Subject:       subject,
			Data: map[string]any{
				"jobId": jobID, "pipeline": "bench-events", "state": "failure",
				"reason": "benchmark", "datums": map[string]any{"total": 1, "processed": 0, "failed": 1},
			},
		}
		line, err := json.Marshal(&env)
		if err != nil {
			b.Fatalf("marshal benchmark event %d: %v", i, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	segPath := filepath.Join(segDir, "0000000000000001.jsonl")
	if err := os.WriteFile(segPath, buf.Bytes(), 0o644); err != nil {
		b.Fatalf("write events segment: %v", err)
	}
	meta := map[string]any{
		"schemaVersion": events.SchemaVersion,
		"logId":         "bench-event-log-0001",
		"epoch":         1,
		"formatVersion": 1,
		"headSeq":       n,
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		b.Fatalf("marshal event meta: %v", err)
	}
	if err := os.WriteFile(filepath.Join(eventsDir, "meta.json"), metaBytes, 0o644); err != nil {
		b.Fatalf("write event meta: %v", err)
	}
	return fixtureStats{
		Files: 2,
		Bytes: int64(buf.Len() + len(metaBytes)),
		Setup: time.Since(start),
	}
}

func benchmarkOperationsEvents(b *testing.B) {
	cfg := newBenchConfig(b)
	n := idxBenchBoundedSize(b, cfg, "OPERATIONS_EVENTS", 500, operationsBenchEventsTarget, operationsBenchEventsTarget)
	samples := cfg.int(b, "OPERATIONS_EVENTS_SAMPLES", 5, 5)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_OPERATIONS_EVENTS_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture := operationsBenchGenerateEvents(b, state, n)
	d := newBenchDaemon(state)
	if _, err := d.eventLog(); err != nil {
		b.Fatalf("open event log: %v", err)
	}
	if _, err := d.eventSubscriptionManager(); err != nil {
		b.Fatalf("open event subscriptions: %v", err)
	}
	handler := d.apiHandler()
	pagePath := fmt.Sprintf("/api/v1/events?from=beginning&limit=%d", operationsBenchPageLimit)
	filterPath := fmt.Sprintf("/api/v1/events?from=beginning&limit=%d&types=job.failure", operationsBenchPageLimit)
	pageEvents := min(operationsBenchPageLimit, n)

	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: 4,
		fixture:          fixture,
		extra: map[string]float64{
			"events":               float64(n),
			"page_limit":           operationsBenchPageLimit,
			"page_events":          float64(pageEvents),
			"filtered_page_events": float64(pageEvents),
			"head_seq":             float64(n),
			"segment_count":        1,
			"subscription_count":   0,
		},
		do: func(sample int) error {
			checkPage := func(want int) func(*httptest.ResponseRecorder) error {
				return func(rec *httptest.ResponseRecorder) error {
					var p client.EventPage
					if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
						return fmt.Errorf("decode event page: %w", err)
					}
					if p.SchemaVersion != events.SchemaVersion || p.HeadSeq != int64(n) ||
						len(p.Events) != want || p.HasMore != (n > operationsBenchPageLimit) ||
						p.Retention.OldestSeq != 1 || p.NextCursor == "" || p.TruncatedReplay {
						return fmt.Errorf("event page headSeq=%d events=%d hasMore=%t next=%q",
							p.HeadSeq, len(p.Events), p.HasMore, p.NextCursor)
					}
					if want > 0 && p.Events[0].Seq != 1 {
						return fmt.Errorf("first event seq=%d want 1", p.Events[0].Seq)
					}
					return nil
				}
			}
			if err := idxBenchGET(b, handler, pagePath, checkPage(pageEvents)); err != nil {
				return err
			}
			if err := idxBenchGET(b, handler, filterPath, checkPage(pageEvents)); err != nil {
				return err
			}
			if err := idxBenchGET(b, handler, "/api/v1/events/log", func(rec *httptest.ResponseRecorder) error {
				var info client.EventLogInfo
				if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
					return fmt.Errorf("decode event log info: %w", err)
				}
				if info.SchemaVersion != events.SchemaVersion || info.HeadSeq != int64(n) ||
					info.SegmentCount != 1 || info.SubscriptionCount != 0 || info.LogBytes <= 0 {
					return fmt.Errorf("event log info = %+v", info)
				}
				return nil
			}); err != nil {
				return err
			}
			return idxBenchGET(b, handler, "/api/v1/events/types", func(rec *httptest.ResponseRecorder) error {
				var reg client.EventTypeRegistry
				if err := json.Unmarshal(rec.Body.Bytes(), &reg); err != nil {
					return fmt.Errorf("decode event types: %w", err)
				}
				if reg.SchemaVersion != events.SchemaVersion || len(reg.Types) == 0 {
					return fmt.Errorf("event registry schema=%d types=%d", reg.SchemaVersion, len(reg.Types))
				}
				return nil
			})
		},
	})
}

// ---- dataset explorer ----

func operationsBenchCSV(i int, modified bool) []byte {
	var b bytes.Buffer
	if modified {
		b.WriteString("id,value,active\n")
		for r := 0; r < 8; r++ {
			fmt.Fprintf(&b, "%d,%d,%t\n", r+1, (i+1)*10+r, r%2 == 0)
		}
	} else {
		b.WriteString("id,value\n")
		for r := 0; r < 8; r++ {
			fmt.Fprintf(&b, "%d,%d\n", r+1, (i+1)*10+r)
		}
	}
	return b.Bytes()
}

func operationsBenchGenerateDatasetExplorer(b *testing.B, state string, files int) (fixtureStats, string, string) {
	b.Helper()
	start := time.Now()
	const repo = "bench-explore"
	const pipeline = "bench-explore"
	st := store.New(state)
	blobs := make([]string, files)
	baseSizes := make([]uint64, files)
	headBlobs := make([]string, files)
	headSizes := make([]uint64, files)
	modifiedCount := min(10, files)
	modified := make([]bool, files)
	for i := range modified {
		modified[i] = true
	}
	var bytesWritten atomic.Int64
	err := runParallel(files, benchWorkers(), func(i int) error {
		base := operationsBenchCSV(i, false)
		sha, err := st.WriteBlob(base)
		if err != nil {
			return err
		}
		blobs[i] = sha
		baseSizes[i] = uint64(len(base))
		if modified[i] {
			head := operationsBenchCSV(i, true)
			hsha, herr := st.WriteBlob(head)
			if herr != nil {
				return herr
			}
			headBlobs[i] = hsha
			headSizes[i] = uint64(len(head))
		}
		return nil
	})
	if err != nil {
		b.Fatalf("generate dataset explorer blobs: %v", err)
	}
	commitsDir := filepath.Join(state, "repos", repo, "commits")
	refsDir := filepath.Join(state, "repos", repo, "refs")
	for _, dir := range []string{commitsDir, refsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatalf("create dataset explorer dir %s: %v", dir, err)
		}
	}
	baseID := "4000000000000000"
	headID := "4000000000000001"
	type op struct {
		Path      string `json:"path"`
		SHA       string `json:"sha"`
		Size      uint64 `json:"size"`
		Overwrite bool   `json:"overwrite,omitempty"`
	}
	baseOps := make([]op, 0, files)
	for i := 0; i < files; i++ {
		baseOps = append(baseOps, op{Path: fmt.Sprintf("table-%04d.csv", i), SHA: blobs[i], Size: baseSizes[i], Overwrite: true})
	}
	headOps := make([]op, 0, modifiedCount)
	for i := 0; i < modifiedCount; i++ {
		headOps = append(headOps, op{
			Path: fmt.Sprintf("table-%04d.csv", i), SHA: headBlobs[i],
			Size: headSizes[i], Overwrite: true,
		})
	}
	baseRec := map[string]any{
		"id": baseID, "repo": repo, "branch": "master",
		"started": true, "finished": true, "createdAt": "2026-01-01T00:00:00Z",
		"ops": baseOps,
	}
	headRec := map[string]any{
		"id": headID, "repo": repo, "branch": "master", "parentId": baseID,
		"started": true, "finished": true, "createdAt": "2026-01-01T00:00:01Z",
		"ops": headOps, "provenance": []string{baseID},
		"managedJobId": "bench-explore-job", "managedPipeline": pipeline,
	}
	if n, err := operationsBenchWriteJSON(filepath.Join(commitsDir, baseID+".json"), baseRec); err != nil {
		b.Fatalf("write base commit: %v", err)
	} else {
		bytesWritten.Add(n)
	}
	if n, err := operationsBenchWriteJSON(filepath.Join(commitsDir, headID+".json"), headRec); err != nil {
		b.Fatalf("write head commit: %v", err)
	} else {
		bytesWritten.Add(n)
	}
	if err := os.WriteFile(filepath.Join(refsDir, "master"), []byte(headID+"\n"), 0o644); err != nil {
		b.Fatalf("write dataset ref: %v", err)
	}
	bytesWritten.Add(int64(len(headID) + 1))
	// Pipeline/spec/version + producer job + passing quality report exercise the
	// overview/quality/consumer resolution path.
	const specCommit = "0ffffffffffffff2"
	if err := os.MkdirAll(filepath.Join(state, "repos", "spec", "commits"), 0o755); err != nil {
		b.Fatalf("create spec dir: %v", err)
	}
	specBody := fmt.Sprintf(`{"id":%q,"repo":"spec","branch":"master","started":true,"finished":true,"createdAt":"2026-01-01T00:00:00Z"}`, specCommit)
	if err := os.WriteFile(filepath.Join(state, "repos", "spec", "commits", specCommit+".json"), []byte(specBody), 0o644); err != nil {
		b.Fatalf("write spec commit: %v", err)
	}
	bytesWritten.Add(int64(len(specBody)))
	pl := pipelineRec{
		Pipeline: client.Pipeline{Name: pipeline, Transform: &client.Transform{Image: "alpine"}},
		State:    stateRunning, Version: 1, SpecCommit: specCommit,
	}
	if n, err := operationsBenchWriteJSON(filepath.Join(state, "pipelines", pipeline+".json"), pl); err != nil {
		b.Fatalf("write dataset pipeline: %v", err)
	} else {
		bytesWritten.Add(n)
	}
	if n, err := operationsBenchWriteJSON(filepath.Join(state, "pipelines", "versions", pipeline, "1.json"), pl); err != nil {
		b.Fatalf("write dataset pipeline version: %v", err)
	} else {
		bytesWritten.Add(n)
	}
	jobID := "bench-explore-job"
	job := jobRec{
		ID: jobID, Pipeline: pipeline, State: stateSuccess, Version: 1,
		SpecCommit: specCommit, OutputCommit: headID,
		Started: "2026-01-01T00:00:00Z", ExecutionStarted: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z",
		Image: "alpine", Worker: "bench-worker", WorkerKind: "worker",
		Manifest:     operationsBenchManifest(jobID, pipeline, headID),
		InputCommits: []string{},
		Quality: &client.JobQuality{
			State: client.QualityStatePassed, Passed: true, ReportAvailable: true,
		},
	}
	if n, err := operationsBenchWriteJSON(filepath.Join(state, "jobs", jobID, "job.json"), &job); err != nil {
		b.Fatalf("write dataset job: %v", err)
	} else {
		bytesWritten.Add(n)
	}
	report := quality.Report{
		SchemaVersion: quality.SchemaVersion,
		JobID:         jobID,
		Pipeline:      pipeline,
		OutputCommit:  headID,
		Passed:        true,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusPassed,
			Passed: true, Reason: "ok",
		}},
	}
	if err := quality.SaveReport(filepath.Dir(filepath.Join(state, "jobs", jobID, "job.json")), report); err != nil {
		b.Fatalf("write dataset quality report: %v", err)
	}
	return fixtureStats{
		Files: files + 1 /*spec*/ + 2 /*pipeline+version*/ + 1 /*job*/ + 1 /*quality*/ + 3, // commits + ref
		Bytes: bytesWritten.Load(),
		Setup: time.Since(start),
	}, baseID, headID
}

func benchmarkOperationsDatasetExplorer(b *testing.B) {
	cfg := newBenchConfig(b)
	files := idxBenchBoundedSize(b, cfg, "OPERATIONS_EXPLORER_FILES", 100, operationsBenchExplorerTarget, operationsBenchExplorerTarget)
	samples := cfg.int(b, "OPERATIONS_EXPLORER_SAMPLES", 3, 3)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_OPERATIONS_EXPLORER_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture, baseID, headID := operationsBenchGenerateDatasetExplorer(b, state, files)
	d := newBenchDaemon(state)
	if err := d.rebuildPipelineInputIndex(); err != nil {
		b.Fatalf("build pipeline input index: %v", err)
	}
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	if _, err := d.rebuildProvenanceIndex(); err != nil {
		b.Fatalf("build provenance index: %v", err)
	}
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().pipelineInputRebuilds.Store(0)
	d.runtime().provenanceRebuilds.Store(0)
	handler := d.apiHandler()
	modified := min(10, files)
	pageFiles := min(operationsBenchExplorerLimit, files)
	changedPage := min(operationsBenchChangedLimit, modified)
	paths := []string{
		"/api/v1/datasets/overview?repo=bench-explore&ref=master",
		fmt.Sprintf("/api/v1/datasets/files?repo=bench-explore&ref=master&limit=%d&sort=path", operationsBenchExplorerLimit),
		fmt.Sprintf("/api/v1/datasets/changed-files?repo=bench-explore&ref=master&limit=%d", operationsBenchChangedLimit),
		fmt.Sprintf("/api/v1/datasets/file?repo=bench-explore&ref=master&path=table-0000.csv&maxRows=%d&maxBytes=4096", operationsBenchPreviewRows),
		fmt.Sprintf("/api/v1/datasets/profile?repo=bench-explore&ref=master&maxFiles=%d&maxRows=20&maxBytes=65536", operationsBenchProfileFiles),
		"/api/v1/datasets/history?repo=bench-explore&ref=master&limit=20",
		fmt.Sprintf("/api/v1/datasets/quality?repo=bench-explore&ref=master&jobsLimit=%d&evaluationsLimit=%d", operationsBenchQualityJobs, operationsBenchQualityJobs),
	}
	checks := []func(*httptest.ResponseRecorder) error{
		func(rec *httptest.ResponseRecorder) error {
			var out client.DatasetOverview
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				return fmt.Errorf("decode overview: %w", err)
			}
			if out.Revision.Commit != headID || out.Files.Count != files ||
				out.Files.TotalBytes == 0 || out.ChangedFiles.Summary.TotalChanges != modified ||
				out.Quality.ProducerJobs != 1 || out.Quality.State != "passed" ||
				out.Consumers.Total != 0 {
				return fmt.Errorf("overview revision=%s files=%d changed=%d quality=%+v consumers=%+v",
					out.Revision.Commit, out.Files.Count, out.ChangedFiles.Summary.TotalChanges, out.Quality, out.Consumers)
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var out client.DatasetFiles
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				return fmt.Errorf("decode files: %w", err)
			}
			if out.Revision.Commit != headID || out.Total != files || len(out.Files) != pageFiles ||
				out.HasMore != (files > pageFiles) || out.Files[0].Path != "table-0000.csv" {
				return fmt.Errorf("files total=%d returned=%d hasMore=%t", out.Total, len(out.Files), out.HasMore)
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var out client.DatasetChangedFiles
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				return fmt.Errorf("decode changed-files: %w", err)
			}
			if !out.HasBase || out.Base == nil || out.Base.Commit != baseID ||
				out.Summary.Modified != modified || out.Total != modified ||
				len(out.Changes) != changedPage || out.HasMore != (modified > changedPage) {
				return fmt.Errorf("changed-files total=%d changes=%d modified=%d base=%+v", out.Total, len(out.Changes), out.Summary.Modified, out.Base)
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var out client.DatasetFilePreview
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				return fmt.Errorf("decode preview: %w", err)
			}
			if out.Path != "table-0000.csv" || !out.PreviewAvailable || out.Preview == nil ||
				out.Preview.Kind != "table" || len(out.Preview.Columns) != 3 ||
				len(out.Preview.Rows) != operationsBenchPreviewRows || !out.Preview.Truncated ||
				out.Preview.Truncation != "rows" {
				return fmt.Errorf("preview path=%s available=%t preview=%+v", out.Path, out.PreviewAvailable, out.Preview)
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var out client.DatasetProfile
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				return fmt.Errorf("decode profile: %w", err)
			}
			if out.Revision.Commit != headID || out.Summary.TotalFiles != files ||
				out.Summary.FilesProfiled != operationsBenchProfileFiles ||
				out.Summary.SchemaChanges != modified || !out.Truncated || len(out.Gaps) == 0 {
				return fmt.Errorf("profile revision=%s files=%d profiled=%d schemaChanges=%d truncated=%t gaps=%d",
					out.Revision.Commit, out.Summary.TotalFiles, out.Summary.FilesProfiled,
					out.Summary.SchemaChanges, out.Truncated, len(out.Gaps))
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var out client.DatasetHistory
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				return fmt.Errorf("decode history: %w", err)
			}
			if out.Head != headID || len(out.Commits) != 2 || out.Total == nil || *out.Total != 2 ||
				out.Commits[0].ID != headID || out.Commits[1].ID != baseID || out.Truncated {
				return fmt.Errorf("history head=%s commits=%d total=%v truncated=%t", out.Head, len(out.Commits), out.Total, out.Truncated)
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var out client.DatasetQuality
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				return fmt.Errorf("decode quality: %w", err)
			}
			if len(out.ProducerJobs) != 1 || out.ProducerJobs[0].JobID != "bench-explore-job" ||
				out.ProducerJobs[0].Quality.State != "passed" || !out.ProducerJobs[0].Quality.ReportAvailable ||
				out.Outcome != "passed" || !out.Complete || out.Truncated {
				return fmt.Errorf("quality outcome=%s complete=%t truncated=%t jobs=%+v gaps=%+v",
					out.Outcome, out.Complete, out.Truncated, out.ProducerJobs, out.Gaps)
			}
			return nil
		},
	}

	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: len(paths),
		fixture:          fixture,
		extra: map[string]float64{
			"dataset_files":          float64(files),
			"modified_files":         float64(modified),
			"files_page":             float64(pageFiles),
			"changed_page":           float64(changedPage),
			"profile_max_files":      operationsBenchProfileFiles,
			"profile_files_profiled": operationsBenchProfileFiles,
			"profile_schema_changes": float64(modified),
			"profile_truncated":      1,
			"preview_rows":           operationsBenchPreviewRows,
			"preview_truncated":      1,
			"history_commits":        2,
			"producer_jobs":          1,
			"quality_outcome_passed": 1,
			"page_queries":           7,
		},
		do: func(sample int) error {
			for i := range paths {
				if err := idxBenchGET(b, handler, paths[i], checks[i]); err != nil {
					return err
				}
			}
			return nil
		},
		verify: func(extra map[string]float64) error {
			if n := d.runtime().jobHistoryListings.Load(); n != 0 {
				return fmt.Errorf("dataset explorer scanned historical job records %d time(s)", n)
			}
			if n := d.runtime().pipelineInputRebuilds.Load(); n != 0 {
				return fmt.Errorf("dataset explorer rebuilt pipeline input index %d time(s)", n)
			}
			if n := d.runtime().provenanceRebuilds.Load(); n != 0 {
				return fmt.Errorf("dataset explorer rebuilt provenance index %d time(s)", n)
			}
			return nil
		},
	})
}

// ---- usage queries ----

func operationsBenchGenerateUsage(b *testing.B, state string, jobs int) (fixtureStats, int) {
	b.Helper()
	start := time.Now()
	d := newBenchDaemon(state)
	const pipelines = operationsBenchUsagePipelines
	missing := 0
	missingEvery := 10
	var bytesWritten atomic.Int64
	err := runParallel(jobs, benchWorkers(), func(i int) error {
		pipeline := fmt.Sprintf("usage-pipe-%02d", i%pipelines)
		started := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		finished := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Second + time.Second).Format(time.RFC3339Nano)
		rec := jobRec{
			ID:       fmt.Sprintf("usage-job-%07d", i),
			Pipeline: pipeline,
			State:    stateSuccess,
			Version:  1,
			Started:  started,
			Finished: finished,
		}
		if i%missingEvery != 0 {
			cpu := 0.5 + float64(i%5)*0.1
			gpuSeconds := 0.0
			gpuRequest := 0
			if i%7 == 0 {
				gpuSeconds = 10
				gpuRequest = 1
			}
			rec.Usage = &client.JobUsage{
				SchemaVersion: client.UsageSchemaVersion,
				Provenance:    client.UsageProvenance{Measured: true, Sources: []string{"job_timestamps"}},
				CPU: client.UsageCPU{
					Seconds: &cpu, ProcessSeconds: 2, Measured: true, Source: "runner_process_cpu_time",
				},
				GPU: client.UsageGPU{
					GPURequestPerDatum: gpuRequest, Devices: gpuRequest, Seconds: gpuSeconds,
					Measured: gpuRequest > 0, Source: "allocated_gpu_wall_from_placement_request",
				},
				ExecutionSeconds:        10,
				WallSeconds:             11,
				ProcessSeconds:          2,
				InputTransferredBytes:   100,
				IncrementalStorageBytes: 50,
				Hardware:                client.UsageHardware{Worker: "bench-worker", WorkerLabels: []string{}},
			}
		}
		n, werr := operationsBenchWriteJSON(filepath.Join(state, "jobs", rec.ID, "job.json"), &rec)
		if werr != nil {
			return werr
		}
		bytesWritten.Add(n)
		return nil
	})
	if err != nil {
		b.Fatalf("generate usage jobs: %v", err)
	}
	for i := 0; i < jobs; i++ {
		if i%missingEvery == 0 {
			missing++
		}
	}
	for p := 0; p < pipelines; p++ {
		name := fmt.Sprintf("usage-pipe-%02d", p)
		if err := d.savePipelineUsage(name, &client.PipelineUsage{
			SchemaVersion:    client.UsageSchemaVersion,
			Jobs:             1,
			ExecutionSeconds: 10, WallSeconds: 11, ProcessSeconds: 2,
			CPUSeconds: 0.5, CPUKnownJobs: 1,
			InputTransferredBytes: 100, IncrementalStorageBytes: 50,
		}); err != nil {
			b.Fatalf("write pipeline usage %s: %v", name, err)
		}
	}
	return fixtureStats{
		Files: jobs + pipelines,
		Bytes: bytesWritten.Load(),
		Setup: time.Since(start),
	}, missing
}

func benchmarkOperationsUsage(b *testing.B) {
	cfg := newBenchConfig(b)
	jobs := idxBenchBoundedSize(b, cfg, "OPERATIONS_USAGE_JOBS", 200, operationsBenchUsageJobsTarget, operationsBenchUsageJobsTarget)
	samples := cfg.int(b, "OPERATIONS_USAGE_SAMPLES", 3, 3)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_OPERATIONS_USAGE_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture, missing := operationsBenchGenerateUsage(b, state, jobs)
	d := newBenchDaemon(state)
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	handler := d.apiHandler()
	filterPipeline := "usage-pipe-00"
	filteredJobs := (jobs + operationsBenchUsagePipelines - 1) / operationsBenchUsagePipelines
	// The filtered pipeline has i%pipelines==0, so every 10th job is missing
	// usage. Count exactly for the metric.
	filteredMissing := 0
	for i := 0; i < jobs; i++ {
		if i%operationsBenchUsagePipelines == 0 && i%10 == 0 {
			filteredMissing++
		}
	}
	allPath := "/api/v1/usage"
	filterPath := "/api/v1/usage?pipeline=" + filterPipeline
	jobsReturned := min(jobs, usageReportMaxJobs)
	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: 2,
		fixture:          fixture,
		extra: map[string]float64{
			"usage_jobs":         float64(jobs),
			"usage_pipelines":    operationsBenchUsagePipelines,
			"missing_usage":      float64(missing),
			"jobs_returned":      float64(jobsReturned),
			"truncated":          boolMetric(jobs > usageReportMaxJobs),
			"filtered_jobs":      float64(filteredJobs),
			"filtered_missing":   float64(filteredMissing),
			"filtered_pipelines": 1,
		},
		do: func(sample int) error {
			if err := idxBenchGET(b, handler, allPath, func(rec *httptest.ResponseRecorder) error {
				var rep client.UsageReport
				if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
					return fmt.Errorf("decode usage report: %w", err)
				}
				if rep.JobsCount != jobs || rep.JobsReturned != jobsReturned ||
					rep.MissingUsageCount != missing || rep.Truncated != (jobs > usageReportMaxJobs) ||
					len(rep.Pipelines) != operationsBenchUsagePipelines ||
					len(rep.Jobs) != jobsReturned || rep.Totals.UsageJobs != jobs-missing {
					return fmt.Errorf("usage report jobs=%d returned=%d missing=%d pipelines=%d truncated=%t",
						rep.JobsCount, rep.JobsReturned, rep.MissingUsageCount, len(rep.Pipelines), rep.Truncated)
				}
				return nil
			}); err != nil {
				return err
			}
			return idxBenchGET(b, handler, filterPath, func(rec *httptest.ResponseRecorder) error {
				var rep client.UsageReport
				if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
					return fmt.Errorf("decode filtered usage report: %w", err)
				}
				if rep.Filters.Pipeline != filterPipeline || rep.JobsCount != filteredJobs ||
					rep.MissingUsageCount != filteredMissing || len(rep.Pipelines) != 1 ||
					rep.Pipelines[0].Pipeline != filterPipeline ||
					rep.Pipelines[0].LiveUsage == nil {
					return fmt.Errorf("filtered usage report pipeline=%q jobs=%d missing=%d pipelines=%d",
						rep.Filters.Pipeline, rep.JobsCount, rep.MissingUsageCount, len(rep.Pipelines))
				}
				return nil
			})
		},
	})
}

// BenchmarkOperationsMatrix runs the operation workload matrix as bounded
// sub-benchmarks. Use -benchtime=1x, as with the other one-shot
// fixtures in scripts/benchmarks.sh.
func BenchmarkOperationsMatrix(b *testing.B) {
	b.Run("provenance_indexes", benchmarkOperationsProvenance)
	b.Run("deep_check", benchmarkOperationsDeepCheck)
	b.Run("connectors", benchmarkOperationsConnectors)
	b.Run("events", benchmarkOperationsEvents)
	b.Run("dataset_explorer", benchmarkOperationsDatasetExplorer)
	b.Run("usage_queries", benchmarkOperationsUsage)
}
