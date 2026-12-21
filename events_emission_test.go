package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/events"
	"sandman/internal/promotion"
	"sandman/internal/quality"
	"sandman/internal/stateinventory"
)

func openDaemonEvents(t *testing.T, d *daemon) []events.Envelope {
	t.Helper()
	l, err := events.Open(filepath.Join(d.state, stateinventory.RootEvents))
	if err != nil {
		t.Fatalf("open events: %v", err)
	}
	return l.Events()
}

func findDaemonEvent(t *testing.T, all []events.Envelope, typ string, pred func(events.Envelope) bool) events.Envelope {
	t.Helper()
	for _, ev := range all {
		if ev.Type != typ {
			continue
		}
		if pred == nil || pred(ev) {
			return ev
		}
	}
	b, _ := json.MarshalIndent(all, "", "  ")
	t.Fatalf("event %s not found in:\n%s", typ, b)
	return events.Envelope{}
}

func assertEventIdentityAndEnvelope(t *testing.T, ev events.Envelope, typ, subjectKind, subjectID, key string) {
	t.Helper()
	if ev.SchemaVersion != events.SchemaVersion || ev.Type != typ || ev.TypeVersion != 1 {
		t.Fatalf("envelope header = %+v", ev)
	}
	if ev.Subject.Kind != subjectKind || ev.Subject.ID != subjectID {
		t.Fatalf("subject = %+v, want %s/%s", ev.Subject, subjectKind, subjectID)
	}
	wantID := events.ComputeID(typ, 1, ev.Subject, key)
	if ev.ID != wantID {
		t.Fatalf("id = %s, want deterministic %s", ev.ID, wantID)
	}
	if ev.Seq < 1 || ev.OccurredAt == "" || ev.RecordedAt == "" {
		t.Fatalf("sequence/timestamps = %+v", ev)
	}
	if _, err := time.Parse(time.RFC3339Nano, ev.OccurredAt); err != nil {
		t.Fatalf("occurredAt %q: %v", ev.OccurredAt, err)
	}
	if _, err := time.Parse(time.RFC3339Nano, ev.RecordedAt); err != nil {
		t.Fatalf("recordedAt %q: %v", ev.RecordedAt, err)
	}
}

func TestEventEmissionCommitJobQualityPromotionTypesAndFields(t *testing.T) {
	d := newExplainTestDaemon(t)
	const sentinel = "sk-EVENT-SECRET-sentinel-29x"
	writeNotificationTestSecret(t, d.state, "event-secret", sentinel)

	// ---- commit.finished ----
	open, err := d.store.StartCommit("data", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.OverwriteFile(open.ID, "a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	fin, err := d.finishPublishedCommit(open.ID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	// Re-finishing does not append a duplicate commit event.
	if _, err := d.finishPublishedCommit(open.ID, "", false); err == nil {
		t.Fatal("re-finishing a published commit succeeded")
	}
	ev := findDaemonEvent(t, openDaemonEvents(t, d), "commit.finished", func(e events.Envelope) bool { return e.Subject.ID == fin.ID })
	assertEventIdentityAndEnvelope(t, ev, "commit.finished", "commit", fin.ID, "commit:"+fin.ID+":finished")
	if ev.Data["repo"] != "data" || ev.Data["branch"] != "master" || ev.Data["commit"] != fin.ID ||
		ev.Data["finished"] != true || ev.Data["empty"] != false {
		t.Fatalf("commit.finished data = %+v", ev.Data)
	}
	if _, ok := ev.Data["parent"]; !ok {
		t.Fatalf("commit.finished missing parent field: %+v", ev.Data)
	}

	// ---- job lifecycle: queued, started, success, failure, killed, skipped ----
	jobCases := []struct {
		id     string
		state  string
		typ    string
		key    string
		reason string
	}{
		{"job-q", stateQueued, "job.queued", "job:job-q:queued", ""},
		{"job-s", stateRunning, "job.started", "job:job-s:started", ""},
		{"job-ok", stateSuccess, "job.success", "job:job-ok:success", ""},
		{"job-fail", stateFailure, "job.failure", "job:job-fail:failure", "failed token=abc123 " + sentinel + " at " + d.state},
		{"job-kill", stateKilled, "job.killed", "job:job-kill:killed", "deadline exceeded"},
		{"job-skip", stateSkipped, "job.skipped", "job:job-skip:skipped", ""},
	}
	for _, tc := range jobCases {
		rec := &jobRec{
			ID: tc.id, Pipeline: "pipe-events", State: tc.state,
			InputCommits: []string{"in-a", "in-b"},
			Started:      "2026-12-21T01:00:00Z",
			Reason:       tc.reason,
		}
		if tc.state == stateRunning {
			rec.ExecutionStarted = "2026-12-21T01:00:01Z"
			rec.InputCommits = []string{"in-a", "in-b"}
		}
		if terminalJobState(tc.state) {
			rec.Finished = "2026-12-21T01:00:02Z"
			rec.OutputCommit = "out-" + tc.id
			rec.Processed = 2
			rec.Recovered = 1
			rec.Failed = 0
			rec.Skipped = 0
		}
		if err := d.saveJob(rec); err != nil {
			t.Fatalf("save job %s: %v", tc.id, err)
		}
		// A repeated save of the same state is idempotent for the event log.
		if terminalJobState(tc.state) {
			if err := d.saveJob(rec); err != nil {
				t.Fatalf("re-save terminal job %s: %v", tc.id, err)
			}
		}
	}
	all := openDaemonEvents(t, d)
	for _, tc := range jobCases {
		ev := findDaemonEvent(t, all, tc.typ, func(e events.Envelope) bool { return e.Subject.ID == tc.id })
		assertEventIdentityAndEnvelope(t, ev, tc.typ, "job", tc.id, tc.key)
		if ev.Data["jobId"] != tc.id || ev.Data["pipeline"] != "pipe-events" {
			t.Fatalf("%s identity data = %+v", tc.typ, ev.Data)
		}
		switch tc.typ {
		case "job.queued", "job.started":
			incs, ok := ev.Data["inputCommits"].([]any)
			if !ok || len(incs) != 2 || incs[0] != "in-a" || incs[1] != "in-b" {
				t.Fatalf("%s inputCommits = %#v", tc.typ, ev.Data["inputCommits"])
			}
		default:
			if ev.Data["state"] != tc.state {
				t.Fatalf("%s state = %v", tc.typ, ev.Data["state"])
			}
			if ev.Data["outputCommit"] != "out-"+tc.id {
				t.Fatalf("%s outputCommit = %v", tc.typ, ev.Data["outputCommit"])
			}
			datums, ok := ev.Data["datums"].(map[string]any)
			if !ok || datums["processed"] != float64(2) || datums["recovered"] != float64(1) ||
				datums["failed"] != float64(0) || datums["skipped"] != float64(0) {
				t.Fatalf("%s datums = %#v", tc.typ, ev.Data["datums"])
			}
			if tc.typ == "job.failure" {
				reason, _ := ev.Data["reason"].(string)
				if reason == "" || strings.Contains(reason, sentinel) || strings.Contains(reason, "abc123") ||
					strings.Contains(reason, d.state) || !strings.Contains(reason, "[REDACTED]") {
					t.Fatalf("%s reason not redacted: %q", tc.typ, reason)
				}
			}
			if tc.typ == "job.killed" && ev.Data["reason"] != "deadline exceeded" {
				t.Fatalf("job.killed reason = %v", ev.Data["reason"])
			}
		}
	}
	// Only one event exists for the repeated terminal save.
	count := 0
	for _, e := range all {
		if e.Type == "job.failure" && e.Subject.ID == "job-fail" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("duplicate terminal job events = %d, want 1", count)
	}

	// ---- quality.evaluated (pass and fail) ----
	for _, tc := range []struct {
		jobID    string
		quality  string
		passed   bool
		outcome  string
		writeOut bool
	}{
		{"job-quality-pass", `{"minFiles":1}`, true, quality.OutcomePassed, true},
		{"job-quality-fail", `{"requiredPaths":["missing.txt"],"quarantine":{"enabled":false}}`, false, quality.OutcomeFailed, true},
	} {
		pl := pipelineRec{
			Pipeline: client.Pipeline{Name: "qpipe", Quality: json.RawMessage(tc.quality)},
			Version:  2,
		}
		q, err := decodePipelineQuality(pl.Pipeline.Quality)
		if err != nil {
			t.Fatal(err)
		}
		outDir := t.TempDir()
		if tc.writeOut {
			if err := os.WriteFile(filepath.Join(outDir, "result.txt"), []byte("ok"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		rec := &jobRec{ID: tc.jobID, Pipeline: "qpipe", State: stateSuccess, OutputCommit: "out-" + tc.jobID}
		report, err := d.evaluateJobQuality(context.Background(), pl, rec, outDir, q)
		if err != nil {
			t.Fatalf("evaluate quality %s: %v", tc.jobID, err)
		}
		if report.Passed != tc.passed {
			t.Fatalf("quality %s passed=%v want %v", tc.jobID, report.Passed, tc.passed)
		}
		all = openDaemonEvents(t, d)
		ev := findDaemonEvent(t, all, "quality.evaluated", func(e events.Envelope) bool { return e.Subject.ID == tc.jobID })
		if ev.Subject.Kind != "quality" || ev.Subject.Pipeline != "qpipe" || ev.Subject.Commit != rec.OutputCommit {
			t.Fatalf("quality subject = %+v", ev.Subject)
		}
		if ev.Data["jobId"] != tc.jobID || ev.Data["pipeline"] != "qpipe" || ev.Data["outputCommit"] != rec.OutputCommit ||
			ev.Data["passed"] != tc.passed || ev.Data["quarantined"] != false || ev.Data["outcome"] != tc.outcome {
			t.Fatalf("quality.evaluated data = %+v", ev.Data)
		}
		if ev.Data["reportHash"] == "" || ev.Data["reportHash"] == nil {
			t.Fatalf("quality.evaluated missing reportHash: %+v", ev.Data)
		}
		contract, ok := ev.Data["contract"].(map[string]any)
		if !ok || contract["name"] != "qpipe" || contract["version"] != float64(2) ||
			contract["required"] != true || contract["reportHash"] != ev.Data["reportHash"] {
			t.Fatalf("quality.evaluated contract = %#v", ev.Data["contract"])
		}
	}

	// ---- promotion.completed / promotion.rolled_back ----
	promoteID := promotion.PromotionID("event-promote-key")
	promote := &client.PromotionRecord{
		SchemaVersion:  promotion.SchemaVersion,
		ID:             promoteID,
		Action:         promotion.ActionPromote,
		Status:         promotion.StatusCompleted,
		Source:         client.PromotionRevision{Ref: "data@staging", Repo: "data", Commit: "src-1"},
		Destination:    client.PromotionRecordDestination{Ref: "data@production", Repo: "data", Branch: "production", PriorHead: "base", ResultingHead: "src-1"},
		ResultRevision: "src-1",
		Result:         client.PromotionRecordResult{Applied: true, BranchMoved: true, FromHead: "base", ToHead: "src-1"},
		CompletedAt:    "2026-12-21T02:00:00Z",
	}
	if err := d.savePromotionRecord(promote); err != nil {
		t.Fatalf("save promotion: %v", err)
	}
	// Re-saving the terminal record is idempotent for the event log.
	if err := d.savePromotionRecord(promote); err != nil {
		t.Fatalf("re-save promotion: %v", err)
	}
	rollbackID := promotion.PromotionID("event-rollback-key")
	rollback := &client.PromotionRecord{
		SchemaVersion:  promotion.SchemaVersion,
		ID:             rollbackID,
		Action:         promotion.ActionRollback,
		Status:         promotion.StatusCompleted,
		Destination:    client.PromotionRecordDestination{Ref: "data@production", Repo: "data", Branch: "production", PriorHead: "src-1", ResultingHead: "base"},
		ResultRevision: "base",
		RollbackOf:     promoteID,
		Result:         client.PromotionRecordResult{Applied: true, BranchMoved: true, FromHead: "src-1", ToHead: "base"},
		CompletedAt:    "2026-12-21T03:00:00Z",
	}
	if err := d.savePromotionRecord(rollback); err != nil {
		t.Fatalf("save rollback: %v", err)
	}
	all = openDaemonEvents(t, d)
	ev = findDaemonEvent(t, all, "promotion.completed", func(e events.Envelope) bool { return e.Subject.ID == promoteID })
	assertEventIdentityAndEnvelope(t, ev, "promotion.completed", "promotion", promoteID, "promotion:"+promoteID+":completed")
	if ev.Data["promotionId"] != promoteID || ev.Data["action"] != promotion.ActionPromote ||
		ev.Data["status"] != promotion.StatusCompleted || ev.Data["source"] != "data@staging" ||
		ev.Data["destination"] != "data@production" || ev.Data["resultRevision"] != "src-1" ||
		ev.Data["branchMoved"] != true {
		t.Fatalf("promotion.completed data = %+v", ev.Data)
	}
	ev = findDaemonEvent(t, all, "promotion.rolled_back", func(e events.Envelope) bool { return e.Subject.ID == rollbackID })
	assertEventIdentityAndEnvelope(t, ev, "promotion.rolled_back", "promotion", rollbackID, "promotion:"+rollbackID+":rolled_back")
	if ev.Data["promotionId"] != rollbackID || ev.Data["destination"] != "data@production" ||
		ev.Data["restoredRevision"] != "base" || ev.Data["priorHead"] != "src-1" ||
		ev.Data["rollbackOf"] != promoteID || ev.Data["branchMoved"] != true {
		t.Fatalf("promotion.rolled_back data = %+v", ev.Data)
	}
	count = 0
	for _, e := range all {
		if e.Type == "promotion.completed" && e.Subject.ID == promoteID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("duplicate promotion events = %d, want 1", count)
	}
	// No event field carried configured secret material.
	raw, err := os.ReadFile(filepath.Join(d.state, stateinventory.RootEvents, "segments", "0000000000000001.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), sentinel) {
		t.Fatalf("event segment leaked secret sentinel")
	}
}

func TestEventEmissionBackfillBackupWorkerTypesAndFields(t *testing.T) {
	// ---- backfill: created/completed via acceptance, started/failed/cancelled via manifest transitions ----
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c.ID, To: c.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("startBackfill: %v", err)
	}
	all := openDaemonEvents(t, d)
	created := findDaemonEvent(t, all, "backfill.created", func(e events.Envelope) bool { return e.Subject.ID == rec.ID })
	assertEventIdentityAndEnvelope(t, created, "backfill.created", "backfill", rec.ID, "backfill:"+rec.ID+":created")
	if created.Data["backfillId"] != rec.ID || created.Data["status"] == "" ||
		created.Data["repo"] != "src" || created.Data["destinationBranch"] != "backfill" {
		t.Fatalf("backfill.created data = %+v", created.Data)
	}
	counts, ok := created.Data["counts"].(map[string]any)
	if !ok {
		t.Fatalf("backfill.created counts = %#v", created.Data["counts"])
	}
	for _, field := range []string{"total", "pending", "running", "success", "failure", "killed", "skipped", "runningJobs"} {
		if _, present := counts[field]; !present {
			t.Fatalf("backfill.created counts missing %q: %#v", field, counts)
		}
	}
	// Synthetic manifests exercise the remaining manifest transition emission boundaries.
	for _, tc := range []struct {
		id       string
		state    string
		typ      string
		keyState string
		reason   string
	}{
		{"bf-started", client.BackfillStateRunning, "backfill.started", "started", ""},
		{"bf-completed", client.BackfillStateSucceeded, "backfill.completed", "completed", ""},
		{"bf-failed", client.BackfillStateFailed, "backfill.failed", "failed", "1 item(s) failed"},
		{"bf-cancelled", client.BackfillStateCancelled, "backfill.cancelled", "cancelled", ""},
	} {
		m := &backfill.Manifest{
			SchemaVersion: 2, StorageLayout: backfill.StorageLayoutChunkedV1, Generation: 1,
			ID: tc.id, State: tc.state, Repo: "src", Branches: []string{"master"},
			DestinationBranch: "backfill", FailurePolicy: "continue",
			CreatedAt: "2026-12-21T04:00:00Z", FinishedAt: "2026-12-21T04:00:05Z",
			Plan:   backfill.PlanIndex{Total: 3, ChunkSize: 256, Chunks: 1},
			Counts: backfill.Counts{Pending: 0, Success: 2, Failure: 1, Skipped: 0},
		}
		if err := d.saveManifestLocked(m); err != nil {
			t.Fatalf("save backfill manifest %s: %v", tc.id, err)
		}
		ev := findDaemonEvent(t, openDaemonEvents(t, d), tc.typ, func(e events.Envelope) bool { return e.Subject.ID == tc.id })
		assertEventIdentityAndEnvelope(t, ev, tc.typ, "backfill", tc.id, "backfill:"+tc.id+":"+tc.keyState)
		if ev.Data["backfillId"] != tc.id || ev.Data["status"] != tc.state {
			t.Fatalf("%s data = %+v", tc.typ, ev.Data)
		}
		mc, ok := ev.Data["counts"].(map[string]any)
		if !ok || mc["total"] != float64(3) || mc["success"] != float64(2) || mc["failure"] != float64(1) {
			t.Fatalf("%s counts = %#v", tc.typ, ev.Data["counts"])
		}
		if tc.typ == "backfill.failed" && ev.Data["reason"] != tc.reason {
			t.Fatalf("backfill.failed reason = %v, want %q", ev.Data["reason"], tc.reason)
		}
	}

	// ---- backup.success (manual) and backup.failure/success (scheduled) ----
	bd := newExplainTestDaemon(t)
	recorder := httptest.NewRecorder()
	if err := bd.backupH(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)); err != nil {
		t.Fatalf("manual backup: %v", err)
	}
	all = openDaemonEvents(t, bd)
	ev := findDaemonEvent(t, all, "backup.success", nil)
	if ev.Subject.Kind != "backup" || ev.Data["status"] != backupRunStatusSuccess ||
		ev.Data["trigger"] != backupRunTriggerManual || ev.Data["startedAt"] == "" ||
		ev.Data["verification"] == nil || ev.Data["durationMs"] == nil {
		t.Fatalf("backup.success data = %+v subject=%+v", ev.Data, ev.Subject)
	}
	failedRun := client.BackupScheduleRun{
		StartedAt: "2026-12-21T05:00:00Z", FinishedAt: "2026-12-21T05:00:01Z",
		Trigger: backupRunTriggerScheduled, Status: backupRunStatusFailed,
		Verification: backupVerifyFailed, FailureCode: "write_failed",
		Error: "disk full token=secret-123", DurationMS: 1000,
	}
	bd.completeBackupScheduleRun(failedRun, false, time.Date(2026, 12, 21, 5, 0, 1, 0, time.UTC))
	succeededRun := client.BackupScheduleRun{
		StartedAt: "2026-12-21T06:00:00Z", FinishedAt: "2026-12-21T06:00:01Z",
		Trigger: backupRunTriggerScheduled, Status: backupRunStatusSuccess,
		Verification: backupVerifyPassed, Artifact: "backup-1.tar.gz", ArtifactBytes: 123, DurationMS: 500,
	}
	bd.completeBackupScheduleRun(succeededRun, true, time.Date(2026, 12, 21, 6, 0, 1, 0, time.UTC))
	all = openDaemonEvents(t, bd)
	failEv := findDaemonEvent(t, all, "backup.failure", func(e events.Envelope) bool { return e.Subject.ID == failedRun.StartedAt })
	if failEv.Data["status"] != backupRunStatusFailed || failEv.Data["startedAt"] != failedRun.StartedAt ||
		failEv.Data["trigger"] != backupRunTriggerScheduled || failEv.Data["verification"] != backupVerifyFailed ||
		failEv.Data["failureCode"] != "write_failed" || failEv.Data["durationMs"] != float64(1000) {
		t.Fatalf("backup.failure data = %+v", failEv.Data)
	}
	if reason, _ := failEv.Data["reason"].(string); reason == "" || strings.Contains(reason, "secret-123") || !strings.Contains(reason, "[REDACTED]") {
		t.Fatalf("backup.failure reason not redacted: %q", reason)
	}
	okEv := findDaemonEvent(t, all, "backup.success", func(e events.Envelope) bool { return e.Subject.ID == succeededRun.StartedAt })
	if okEv.Data["status"] != backupRunStatusSuccess || okEv.Data["artifact"] != "backup-1.tar.gz" ||
		okEv.Data["trigger"] != backupRunTriggerScheduled || okEv.Data["verification"] != backupVerifyPassed {
		t.Fatalf("scheduled backup.success data = %+v", okEv.Data)
	}
	// Re-completing the same run collapses onto the deterministic event id.
	bd.completeBackupScheduleRun(succeededRun, true, time.Date(2026, 12, 21, 6, 0, 1, 0, time.UTC))
	dupCount := 0
	for _, e := range openDaemonEvents(t, bd) {
		if e.Type == "backup.success" && e.Subject.ID == succeededRun.StartedAt {
			dupCount++
		}
	}
	if dupCount != 1 {
		t.Fatalf("duplicate backup events = %d, want 1", dupCount)
	}

	// ---- worker.registered / drained / undrained / deregistered ----
	wd := newWorkerDrainTestDaemon(t)
	const wSecret = "sk-WORKER-SECRET-29x"
	writeNotificationTestSecret(t, wd.state, "worker-secret", wSecret)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/hosts", hErr(wd.registerHostH))
	mux.HandleFunc("DELETE /api/v1/hosts/{name}", hErr(wd.deleteHostH))
	wd.registerWorkerDrainRoutes(mux)
	post := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr
	}
	rr := post(http.MethodPost, "/api/v1/hosts", `{"name":"worker-events","addr":"10.1.2.3:9595","labels":["batch"],"gpus":[{"index":0,"name":"gpu","memoryMiB":1024}]}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("register host = %d %s", rr.Code, rr.Body.String())
	}
	// A heartbeat refresh of a known host is not a new registration event.
	rr = post(http.MethodPost, "/api/v1/hosts", `{"name":"worker-events","addr":"10.1.2.3:9595","labels":["batch"]}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh host = %d %s", rr.Code, rr.Body.String())
	}
	all = openDaemonEvents(t, wd)
	regEv := findDaemonEvent(t, all, "worker.registered", func(e events.Envelope) bool { return e.Subject.ID == "worker-events" })
	if regEv.Subject.Kind != "worker" || regEv.Data["worker"] != "worker-events" ||
		regEv.Data["status"] != "registered" || regEv.Data["gpuCount"] != float64(1) ||
		regEv.Data["streamInputs"] != false {
		t.Fatalf("worker.registered data=%+v subject=%+v", regEv.Data, regEv.Subject)
	}
	if labels, ok := regEv.Data["labels"].([]any); !ok || len(labels) != 1 || labels[0] != "batch" {
		t.Fatalf("worker.registered labels = %#v", regEv.Data["labels"])
	}
	regCount := 0
	for _, e := range all {
		if e.Type == "worker.registered" && e.Subject.ID == "worker-events" {
			regCount++
		}
	}
	if regCount != 1 {
		t.Fatalf("heartbeat refresh emitted %d registration events, want 1", regCount)
	}
	rr = post(http.MethodPost, "/api/v1/hosts/worker-events/drain", `{"reason":"maintenance `+wSecret+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("drain = %d %s", rr.Code, rr.Body.String())
	}
	rr = post(http.MethodPost, "/api/v1/hosts/worker-events/undrain", `{}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("undrain = %d %s", rr.Code, rr.Body.String())
	}
	rr = post(http.MethodDelete, "/api/v1/hosts/worker-events", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("deregister = %d %s", rr.Code, rr.Body.String())
	}
	all = openDaemonEvents(t, wd)
	drainEv := findDaemonEvent(t, all, "worker.drained", func(e events.Envelope) bool { return e.Subject.ID == "worker-events" })
	if drainEv.Data["worker"] != "worker-events" || drainEv.Data["status"] != "drained" ||
		drainEv.Data["cancelPolicy"] != client.WorkerDrainPolicyWait ||
		drainEv.Data["inFlight"] != float64(0) || drainEv.Data["leases"] != float64(0) {
		t.Fatalf("worker.drained data = %+v", drainEv.Data)
	}
	if reason, _ := drainEv.Data["reason"].(string); reason == "" || strings.Contains(reason, wSecret) || !strings.Contains(reason, "[REDACTED]") {
		t.Fatalf("worker.drained reason not redacted: %q", reason)
	}
	undrainEv := findDaemonEvent(t, all, "worker.undrained", func(e events.Envelope) bool { return e.Subject.ID == "worker-events" })
	if undrainEv.Data["worker"] != "worker-events" || undrainEv.Data["status"] != "active" ||
		undrainEv.Data["schedulable"] != true {
		t.Fatalf("worker.undrained data = %+v", undrainEv.Data)
	}
	deregEv := findDaemonEvent(t, all, "worker.deregistered", func(e events.Envelope) bool { return e.Subject.ID == "worker-events" })
	if deregEv.Data["worker"] != "worker-events" || deregEv.Data["status"] != "deregistered" {
		t.Fatalf("worker.deregistered data = %+v", deregEv.Data)
	}
	raw, err := os.ReadFile(filepath.Join(wd.state, stateinventory.RootEvents, "segments", "0000000000000001.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), wSecret) {
		t.Fatalf("worker event segment leaked secret sentinel")
	}
}
