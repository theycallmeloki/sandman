package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func newHealthTestDaemon(t *testing.T) *daemon {
	t.Helper()
	state := t.TempDir()
	d := &daemon{
		state:   state,
		name:    "health-test",
		store:   store.New(state),
		hosts:   newHostRegistry(30 * time.Second),
		running: map[string]*runningJob{},
	}
	// Keep health fixtures independent of the host filesystem's free space:
	// CI runners may legitimately have a state filesystem above the warning
	// threshold.
	d.runtime().storageHealthFn = func() client.StorageHealth {
		return client.StorageHealth{
			Known:            true,
			TotalBytes:       1000,
			FreeBytes:        500,
			UsedPercent:      50,
			InodesKnown:      true,
			TotalInodes:      1000,
			FreeInodes:       500,
			UsedInodePercent: 50,
		}
	}
	return d
}

func TestHealthHealthyEmptyState(t *testing.T) {
	d := newHealthTestDaemon(t)
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if rep.SchemaVersion != client.HealthSchemaVersion {
		t.Fatalf("schemaVersion = %d, want %d", rep.SchemaVersion, client.HealthSchemaVersion)
	}
	if rep.Status != client.HealthStatusHealthy {
		t.Fatalf("status = %q, want healthy; issues=%+v", rep.Status, rep.Issues)
	}
	if rep.GeneratedAt == "" {
		t.Fatal("generatedAt is empty")
	}
	if rep.PendingDeliveries != 0 || rep.PendingCommitDeliveries != 0 || rep.PendingTriggerDeliveries != 0 ||
		rep.InterruptedTransactions != 0 || rep.OrphanedCommits != 0 || rep.StaleOpenCommits != 0 ||
		rep.UnavailableWorkers != 0 || rep.FailedMetadataWrites != 0 {
		t.Fatalf("healthy empty report has non-zero indicators: %+v", rep)
	}
	if rep.OldestUndeliveredRevision != nil {
		t.Fatalf("oldestUndeliveredRevision = %+v, want nil", rep.OldestUndeliveredRevision)
	}
	if rep.LastSuccessfulBackup != nil || rep.LastSuccessfulBackupAgeSeconds != nil {
		t.Fatalf("last backup = %v/%v, want nil (never fabricated)", rep.LastSuccessfulBackup, rep.LastSuccessfulBackupAgeSeconds)
	}
	if !rep.ReclaimableStorage.Known || rep.ReclaimableStorage.Bytes != 0 || rep.ReclaimableStorage.Objects != 0 {
		t.Fatalf("reclaimable storage = %+v, want known zero", rep.ReclaimableStorage)
	}
	if len(rep.Issues) != 0 {
		t.Fatalf("issues = %+v, want none", rep.Issues)
	}
	if got := d.runtime().jobHistoryListings.Load(); got != 0 {
		t.Fatalf("health query scanned job history (%d listings)", got)
	}

	// Stable JSON: all documented indicator fields must be present, with
	// arrays serialized as [] and unknown/absent timestamps as null.
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	for _, k := range []string{
		"schemaVersion", "generatedAt", "status", "daemon", "hosts", "pipelines",
		"pendingDeliveries", "pendingCommitDeliveries", "pendingTriggerDeliveries",
		"oldestUndeliveredRevision", "interruptedTransactions", "interruptedTransactionIds",
		"oldestInterruptedTransactionAt", "orphanedCommits", "orphanedCommitReportAt",
		"staleOpenCommits", "oldestOpenCommit", "unavailableWorkers",
		"failedMetadataWrites", "lastMetadataWriteFailureAt",
		"lastSuccessfulBackup", "lastSuccessfulBackupAgeSeconds",
		"reclaimableStorage", "storage", "issues",
	} {
		if _, ok := m[k]; !ok {
			t.Fatalf("health JSON missing field %q: %s", k, b)
		}
	}
	if m["oldestUndeliveredRevision"] != nil {
		t.Fatalf("oldestUndeliveredRevision = %v, want JSON null", m["oldestUndeliveredRevision"])
	}
}

func TestHealthUnhealthyIndicators(t *testing.T) {
	d := newHealthTestDaemon(t)
	state := d.state
	oldTime := time.Now().UTC().Add(-48 * time.Hour)
	old := oldTime.Format(time.RFC3339Nano)

	// Pending commit delivery (oldest undelivered revision) + pending trigger delivery.
	pendingKey := publicationKey("demo", "master", "commit-old")
	if err := d.saveCommitDelivery(commitDelivery{
		Key: pendingKey, CommitID: "commit-old", Repo: "demo", Branch: "master",
		Notify: true, State: deliveryPending, CreatedAt: old,
	}); err != nil {
		t.Fatalf("seed pending delivery: %v", err)
	}
	triggerRec := triggerDelivery{
		ID: "td-1", Pipeline: "p", Position: 0, Repo: "demo", Branch: "master",
		Source: "commit-trigger", SourceBranch: "master", Threshold: 10, Ordinal: 1,
	}
	if err := d.saveTriggerDelivery(triggerRec); err != nil {
		t.Fatalf("seed pending trigger delivery: %v", err)
	}
	pendingTriggerPath := d.triggerPendingPath(triggerRec.Pipeline, triggerRec.Position, triggerRec.ID)
	if err := os.Chtimes(pendingTriggerPath, oldTime, oldTime); err != nil {
		t.Fatalf("age trigger delivery: %v", err)
	}

	// Interrupted transaction: finish journal + applied resume record with no staged dir.
	txJournalDir := filepath.Join(state, "transactions", "tx-journal")
	if err := os.MkdirAll(txJournalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(txJournalDir, txJournalName), []byte(`{"started":"`+old+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.saveOperationJournal(&operationRecord{
		ID: "tx-resume", Kind: opKindTransaction, State: opStateApplied,
		CreatedAt: old, UpdatedAt: old,
	}); err != nil {
		t.Fatalf("seed applied transaction resume: %v", err)
	}

	// Orphaned finished commit report.
	orphanRep := orphanReport{
		GeneratedAt: old,
		Orphans:     []orphanEntry{{Repo: "demo", CommitID: "orphan-1", Reason: "unreachable", DetectedAt: old}},
	}
	orphanBytes, err := json.Marshal(orphanRep)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d.recoveryDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.orphanReportPath(), orphanBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Stale open commit.
	if err := d.store.CreateRepo("demo"); err != nil {
		t.Fatalf("create repo: %v", err)
	}
	cm, err := d.store.StartCommit("demo", "master", "")
	if err != nil {
		t.Fatalf("start open commit: %v", err)
	}
	commitRec, err := d.store.LoadCommit("demo", cm.ID)
	if err != nil {
		t.Fatalf("load commit: %v", err)
	}
	commitRec.CreatedAt = old
	if err := d.store.SaveCommit(commitRec); err != nil {
		t.Fatalf("age open commit: %v", err)
	}

	// Unavailable registered worker (heartbeat older than the registry TTL).
	d.hosts.register("worker-1", "127.0.0.1:9999", nil, nil)
	d.hosts.mu.Lock()
	d.hosts.hosts["worker-1"].Seen = old
	d.hosts.mu.Unlock()

	// Failed metadata write: obstruct the job record rename and call saveJob.
	if err := os.MkdirAll(filepath.Join(state, "jobs", "bad-job", "job.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := d.saveJob(&jobRec{ID: "bad-job", Pipeline: "p", State: stateSuccess}); err == nil {
		t.Fatal("saveJob succeeded over an obstructed job record")
	}

	// Successful backup records its timestamp.
	backupRec := httptest.NewRecorder()
	if err := d.backupH(backupRec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}

	// Reclaimable unreferenced object.
	objectDir := filepath.Join(state, "repos", ".objects", "ab")
	if err := os.MkdirAll(objectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	blob := []byte("orphan-blob-content")
	if err := os.WriteFile(filepath.Join(objectDir, "cdef"), blob, 0o644); err != nil {
		t.Fatal(err)
	}

	// Pipeline state aggregation.
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{Name: "bad-pipe"},
		State:    stateFailure,
		Version:  1,
	}); err != nil {
		t.Fatalf("seed failing pipeline: %v", err)
	}

	// Secret material that must never appear in the health report.
	const secretValue = "unique-secret-value-test"
	if err := store.EnsureSecretDir(filepath.Join(state, "secrets")); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteSecretFile(filepath.Join(state, "secrets"), "s1.json",
		`{"name":"s1","type":"Opaque","data":{"token":"`+secretValue+`"}}`); err != nil {
		t.Fatal(err)
	}

	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if rep.Status != client.HealthStatusCritical {
		t.Fatalf("status = %q, want critical", rep.Status)
	}
	if rep.PendingDeliveries != 2 || rep.PendingCommitDeliveries != 1 || rep.PendingTriggerDeliveries != 1 {
		t.Fatalf("pending deliveries = %d/%d/%d, want 2/1/1: %+v",
			rep.PendingDeliveries, rep.PendingCommitDeliveries, rep.PendingTriggerDeliveries, rep)
	}
	if rep.OldestUndeliveredRevision == nil || rep.OldestUndeliveredRevision.CommitID != "commit-old" ||
		rep.OldestUndeliveredRevision.Kind != "commit" || rep.OldestUndeliveredRevision.CreatedAt != old {
		t.Fatalf("oldest undelivered = %+v, want commit-old at %s", rep.OldestUndeliveredRevision, old)
	}
	if rep.InterruptedTransactions != 2 {
		t.Fatalf("interruptedTransactions = %d, want 2 (ids %v)", rep.InterruptedTransactions, rep.InterruptedTransactionIDs)
	}
	if got := strings.Join(rep.InterruptedTransactionIDs, ","); got != "tx-journal,tx-resume" {
		t.Fatalf("interrupted ids = %q", got)
	}
	if rep.OldestInterruptedTransactionAt == nil || *rep.OldestInterruptedTransactionAt == "" {
		t.Fatal("oldest interrupted transaction timestamp missing")
	}
	if rep.OrphanedCommits != 1 || rep.OrphanedCommitReportAt == nil || *rep.OrphanedCommitReportAt != old {
		t.Fatalf("orphan health = %d reportAt=%v", rep.OrphanedCommits, rep.OrphanedCommitReportAt)
	}
	if rep.StaleOpenCommits != 1 || rep.OldestOpenCommit == nil || rep.OldestOpenCommit.CommitID != cm.ID ||
		rep.OldestOpenCommit.Repo != "demo" || rep.OldestOpenCommit.AgeSeconds < int64(47*3600) {
		t.Fatalf("stale open commit health = %d oldest=%+v", rep.StaleOpenCommits, rep.OldestOpenCommit)
	}
	if rep.Hosts.Registered != 1 || rep.Hosts.Live != 0 || rep.Hosts.Unavailable != 1 || rep.UnavailableWorkers != 1 {
		t.Fatalf("host health = %+v unavailable workers=%d", rep.Hosts, rep.UnavailableWorkers)
	}
	if rep.FailedMetadataWrites != 1 || rep.LastMetadataWriteFailureAt == nil || *rep.LastMetadataWriteFailureAt == "" {
		t.Fatalf("failed metadata writes = %d last=%v", rep.FailedMetadataWrites, rep.LastMetadataWriteFailureAt)
	}
	if rep.LastSuccessfulBackup == nil || rep.LastSuccessfulBackupAgeSeconds == nil {
		t.Fatalf("last successful backup missing: %v age=%v", rep.LastSuccessfulBackup, rep.LastSuccessfulBackupAgeSeconds)
	}
	if !rep.ReclaimableStorage.Known || rep.ReclaimableStorage.Bytes != int64(len(blob)) || rep.ReclaimableStorage.Objects != 1 {
		t.Fatalf("reclaimable storage = %+v, want %d bytes/1 object", rep.ReclaimableStorage, len(blob))
	}
	if rep.Pipelines.Total != 1 || rep.Pipelines.Failed != 1 ||
		len(rep.Pipelines.Failing) != 1 || rep.Pipelines.Failing[0] != "bad-pipe" {
		t.Fatalf("pipeline health = %+v", rep.Pipelines)
	}
	codes := map[string]bool{}
	for _, issue := range rep.Issues {
		codes[issue.Code] = true
	}
	for _, want := range []string{
		"pending_deliveries", "interrupted_transactions", "orphaned_commits",
		"stale_open_commits", "unavailable_workers", "metadata_write_failures",
	} {
		if !codes[want] {
			t.Fatalf("missing issue code %q in %+v", want, rep.Issues)
		}
	}
	reportJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reportJSON), secretValue) {
		t.Fatal("health report leaked a secret value")
	}

	// The tracker is durable: a fresh daemon over the same state sees the
	// recorded backup and failed-write counter.
	d2 := &daemon{state: state, name: "health-test-2"}
	rep2, err := d2.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport after reload: %v", err)
	}
	if rep2.FailedMetadataWrites != 1 || rep2.LastSuccessfulBackup == nil {
		t.Fatalf("durable health tracker = failed %d backup %v", rep2.FailedMetadataWrites, rep2.LastSuccessfulBackup)
	}
}

func TestHealthQueryDoesNotScanJobHistory(t *testing.T) {
	d := newHealthTestDaemon(t)
	jobsDir := filepath.Join(d.state, "jobs")
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Plant a large historical job set: a health query must derive its
	// counts from indexes/metadata and never walk these records.
	for i := range 300 {
		id := fmt.Sprintf("hist-job-%04d", i)
		dir := filepath.Join(jobsDir, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"id":%q,"pipeline":"p","state":"success","started":"2026-01-01T00:00:00Z"}`, id)
		if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if rep.Status != client.HealthStatusHealthy {
		t.Fatalf("status = %q, want healthy with only historical jobs: %+v", rep.Status, rep.Issues)
	}
	if got := d.runtime().jobHistoryListings.Load(); got != 0 {
		t.Fatalf("health query performed %d full job-history listing(s)", got)
	}
}

func TestHealthEndpointAndCheckCompatibility(t *testing.T) {
	d := newHealthTestDaemon(t)
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/v1/check", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /check: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":"true"`) {
		t.Fatalf("POST /check = %d %s, want 200 {\"ok\":\"true\"}", resp.StatusCode, body)
	}

	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	rep, err := c.Health()
	if err != nil {
		t.Fatalf("client.Health: %v", err)
	}
	if rep.SchemaVersion != client.HealthSchemaVersion || rep.Status != client.HealthStatusHealthy {
		t.Fatalf("health endpoint report = %+v", rep)
	}
	if rep.PendingDeliveries != 0 || rep.ReclaimableStorage.Known != true {
		t.Fatalf("health endpoint indicators = %+v", rep)
	}
	// Unknown paths keep the uniform JSON 404.
	resp, err = http.Get(srv.URL + "/api/v1/nope")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), `"error"`) {
		t.Fatalf("unknown path = %d %s", resp.StatusCode, body)
	}
}

func TestClassifyHealthStoragePressure(t *testing.T) {
	for _, tc := range []struct {
		used       float64
		wantStatus string
		wantSev    string
	}{
		{used: 50, wantStatus: client.HealthStatusHealthy},
		{used: 86, wantStatus: client.HealthStatusDegraded, wantSev: "warning"},
		{used: 96, wantStatus: client.HealthStatusCritical, wantSev: "critical"},
	} {
		rep := client.HealthReport{
			Storage: client.StorageHealth{Known: true, UsedPercent: tc.used},
		}
		classifyHealth(&rep, time.Now().UTC())
		if rep.Status != tc.wantStatus {
			t.Fatalf("used %.0f%% status = %q, want %q", tc.used, rep.Status, tc.wantStatus)
		}
		if tc.wantSev == "" {
			if len(rep.Issues) != 0 {
				t.Fatalf("used %.0f%% issues = %+v, want none", tc.used, rep.Issues)
			}
			continue
		}
		if len(rep.Issues) != 1 || rep.Issues[0].Code != "storage_pressure" || rep.Issues[0].Severity != tc.wantSev {
			t.Fatalf("used %.0f%% issues = %+v, want %s storage_pressure", tc.used, rep.Issues, tc.wantSev)
		}
	}
}

func TestHealthReportDegradedForStaleBackupAndReclaimable(t *testing.T) {
	d := newHealthTestDaemon(t)
	oldBackup := time.Now().UTC().Add(-10 * 24 * time.Hour).Format(time.RFC3339Nano)
	d.recordBackupSuccess(oldBackup)
	objectDir := filepath.Join(d.state, "repos", ".objects", "cd")
	if err := os.MkdirAll(objectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Above the 64 MiB reclaimable warning threshold, as a sparse-ish file
	// would be: write a small header then Truncate to the threshold.
	f, err := os.Create(filepath.Join(objectDir, "ef"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(reclaimableWarningBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if rep.Status != client.HealthStatusDegraded {
		t.Fatalf("status = %q, want degraded", rep.Status)
	}
	codes := map[string]bool{}
	for _, issue := range rep.Issues {
		codes[issue.Code] = true
	}
	if !codes["stale_backup"] || !codes["reclaimable_storage"] {
		t.Fatalf("issues = %+v, want stale_backup and reclaimable_storage", rep.Issues)
	}
}
