package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sandman/internal/publication"
)

func scrapeOperationalMetrics(t *testing.T, d *daemon) string {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := d.metricsH(rec, httptest.NewRequest(http.MethodGet, "/api/v1/metrics", nil)); err != nil {
		t.Fatalf("metricsH: %v", err)
	}
	return rec.Body.String()
}

func requireMetricLines(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("metrics missing %q", w)
		}
	}
}

func TestRecoveryMetricsHealthyAndPopulated(t *testing.T) {
	d := newHealthTestDaemon(t)
	body := scrapeOperationalMetrics(t, d)
	requireMetricLines(t, body,
		"sandman_pending_deliveries 0",
		"sandman_pending_commit_deliveries 0",
		"sandman_pending_trigger_deliveries 0",
		"sandman_oldest_undelivered_age_seconds 0",
		"sandman_interrupted_transactions 0",
		"sandman_orphaned_commits 0",
		"sandman_stale_open_commits 0",
		"sandman_failed_metadata_writes 0",
		"sandman_last_metadata_write_failure_timestamp_seconds 0",
		"sandman_reclaimable_known 1",
		"sandman_reclaimable_bytes 0",
		"sandman_reclaimable_objects 0",
		"sandman_workers_unavailable 0",
		"sandman_backup_last_success_timestamp_seconds 0",
	)

	old := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	if err := d.runtime().deliveryStore.Save(publication.Record{
		Key: "pending-metrics", Repo: "r", Branch: "master", CommitID: "c",
		State: publication.StatePending, CreatedAt: old,
	}); err != nil {
		t.Fatalf("seed pending delivery: %v", err)
	}
	d.recordMetadataWriteFailure()
	backupAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	d.recordBackupSuccess(backupAt)

	body = scrapeOperationalMetrics(t, d)
	requireMetricLines(t, body,
		"sandman_pending_deliveries 1",
		"sandman_pending_commit_deliveries 1",
		"sandman_pending_trigger_deliveries 0",
		"sandman_failed_metadata_writes 1",
		"sandman_backup_known 1",
	)
	if strings.Contains(body, "pending-metrics") || strings.Contains(body, `jobId=`) || strings.Contains(body, `commitId=`) {
		t.Fatal("metrics leaked a high-cardinality job/commit identifier")
	}
	if !strings.Contains(body, "sandman_oldest_undelivered_age_seconds ") || strings.Contains(body, "sandman_oldest_undelivered_age_seconds 0\n") {
		t.Fatalf("oldest undelivered age did not reflect pending delivery:\n%s", body)
	}
}
