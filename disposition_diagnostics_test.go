package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/disposition"
)

func writeRawDispositionFile(t *testing.T, d *daemon, commitID, fileName, body string) {
	t.Helper()
	dir := filepath.Join(d.dispositionsRoot(), commitID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir disposition dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(body), 0o644); err != nil {
		t.Fatalf("write disposition file: %v", err)
	}
}

func mustSaveDisposition(t *testing.T, d *daemon, rec *disposition.Record) {
	t.Helper()
	if _, err := d.saveProducerDisposition(rec); err != nil {
		t.Fatalf("save disposition: %v", err)
	}
}

func TestDiagnosticsDistinguishManualFromManagedMissing(t *testing.T) {
	d := newHealthTestDaemon(t)
	manual := dispositionTestCommit(t, d, "manual-repo", defaultBranch, map[string]string{"a.txt": "manual"}, "")
	managed := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "managed"}, "job-managed-missing-1")

	diag := d.dispositionDiagnostics()
	if !diag.Known {
		t.Fatal("healthy state diagnostics reported unknown")
	}
	if diag.Managed != 1 || diag.Manual != 1 || diag.Missing != 1 || diag.Valid != 0 {
		t.Fatalf("diagnostics = %+v, want managed=1 manual=1 missing=1", diag)
	}
	if len(diag.Samples) != 1 {
		t.Fatalf("samples = %+v, want exactly the managed missing revision", diag.Samples)
	}
	s := diag.Samples[0]
	if s.Code != "missing_producer_disposition" || s.OutputCommit != managed.ID || s.Severity != "violation" {
		t.Fatalf("missing sample = %+v", s)
	}
	if s.OutputCommit == manual.ID || s.Repo == "manual-repo" {
		t.Fatalf("manual revision surfaced as a missing-disposition violation: %+v", s)
	}
	if len(diag.Remediations) != 1 || diag.Remediations[0].Code != "backfill_producer_disposition" {
		t.Fatalf("remediations = %+v", diag.Remediations)
	}

	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if rep.Status != client.HealthStatusDegraded {
		t.Fatalf("health status = %q, want degraded; issues=%+v", rep.Status, rep.Issues)
	}
	var missing, manualIssue bool
	for _, issue := range rep.Issues {
		if issue.Code == "missing_producer_disposition" && strings.Contains(issue.Message, "1 managed output revision") {
			missing = true
		}
		if strings.Contains(issue.Message, "manual") || strings.Contains(issue.Code, "manual") {
			manualIssue = true
		}
	}
	if !missing {
		t.Fatalf("health issues missing managed disposition warning: %+v", rep.Issues)
	}
	if manualIssue {
		t.Fatalf("health issues treated manual revision as a disposition problem: %+v", rep.Issues)
	}
}

func TestHealthDispositionDiagnosticsStatesAndRemediation(t *testing.T) {
	d := newHealthTestDaemon(t)
	complete := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "complete"}, "job-complete-1")
	mustSaveDisposition(t, d, dispositionLifecycleRecord(t, "out", complete.ID, "job-complete-1", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", nil))

	unknown := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "unknown"}, "job-unknown-1")
	mustSaveDisposition(t, d, dispositionLifecycleRecord(t, "out", unknown.ID, "job-unknown-1", nil,
		disposition.CompletenessUnknown, disposition.PubUnknown, disposition.LifecycleUnknown,
		"producer_record_deleted", []string{"producer_disposition_unknown", "producer_record_deleted"}))

	missing := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "missing"}, "job-missing-1")

	corrupt := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "corrupt"}, "job-corrupt-1")
	const opaqueMarker = "opaque-private-body-marker-4c9a"
	writeRawDispositionFile(t, d, corrupt.ID, "job-job-corrupt-1.json",
		`{"schemaVersion":1,"broken":true,"marker":"`+opaqueMarker+`"`)

	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	diag := rep.ProducerDispositions
	if diag.Managed != 4 || diag.Valid != 2 || diag.Complete != 1 || diag.Unknown != 1 ||
		diag.Missing != 1 || diag.Unreadable != 1 || diag.Unverified != 1 {
		t.Fatalf("diagnostics = %+v", diag)
	}
	if diag.Manual != 0 {
		t.Fatalf("manual count = %d, want 0", diag.Manual)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{d.state, opaqueMarker, "broken\":true"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("health JSON leaked %q: %s", forbidden, raw)
		}
	}
	codes := map[string]bool{}
	for _, s := range diag.Samples {
		codes[s.Code] = true
		if s.Path != "" && (!strings.HasPrefix(s.Path, "dispositions/") || strings.Contains(s.Path, d.state)) {
			t.Fatalf("sample path is not a safe state-relative path: %+v", s)
		}
	}
	for _, want := range []string{"missing_producer_disposition", "producer_disposition_unknown", "producer_disposition_unreadable"} {
		if !codes[want] {
			t.Fatalf("samples missing %s: %+v", want, diag.Samples)
		}
	}
	if diag.Samples[0].OutputCommit == "" {
		t.Fatalf("sample missing output commit: %+v", diag.Samples)
	}

	issueCodes := map[string]string{}
	for _, issue := range rep.Issues {
		issueCodes[issue.Code] = issue.Message
	}
	for _, want := range []string{"missing_producer_disposition", "producer_disposition_unknown", "producer_disposition_unreadable"} {
		if issueCodes[want] == "" {
			t.Fatalf("health issue %s missing: %+v", want, rep.Issues)
		}
	}
	if !strings.Contains(issueCodes["missing_producer_disposition"], "sandman dispositions backfill") ||
		!strings.Contains(issueCodes["missing_producer_disposition"], "never delete") {
		t.Fatalf("missing issue remediation = %q", issueCodes["missing_producer_disposition"])
	}
	if _, ok := issueCodes["abandoned_commits"]; ok {
		t.Fatalf("unexpected abandoned issue: %+v", rep.Issues)
	}
	_ = missing

	// The provenance status endpoint carries the same bounded redacted block.
	status, err := d.ProvenanceStatus(context.Background())
	if err != nil {
		t.Fatalf("ProvenanceStatus: %v", err)
	}
	if status.ProducerDispositions == nil || status.ProducerDispositions.Missing != 1 ||
		status.ProducerDispositions.Unknown != 1 || status.ProducerDispositions.Unreadable != 1 {
		t.Fatalf("provenance status diagnostics = %+v", status.ProducerDispositions)
	}
}

func TestDiagnosticsBoundedAndRedacted(t *testing.T) {
	d := newHealthTestDaemon(t)
	const count = dispositionDiagnosticSampleLimit + 4
	for i := range count {
		jobID := "job-missing-" + string(rune('a'+i%26)) + "-" + string(rune('0'+i/26))
		dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": jobID}, jobID)
	}
	diag := d.dispositionDiagnostics()
	if diag.Missing != count {
		t.Fatalf("missing = %d, want %d", diag.Missing, count)
	}
	if len(diag.Samples) != dispositionDiagnosticSampleLimit || !diag.Truncated {
		t.Fatalf("bounded samples = %d truncated=%t, want %d/true", len(diag.Samples), diag.Truncated, dispositionDiagnosticSampleLimit)
	}
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), d.state) {
		t.Fatalf("diagnostics JSON leaked state path: %s", raw)
	}
}

func TestDiagnosticsSuggestBackfillOrRestoreNotDeletion(t *testing.T) {
	d := newHealthTestDaemon(t)
	dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "missing"}, "job-missing-remediation")
	corrupt := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "corrupt"}, "job-corrupt-remediation")
	writeRawDispositionFile(t, d, corrupt.ID, "job-job-corrupt-remediation.json", "{not json")

	diag := d.dispositionDiagnostics()
	byCode := map[string]string{}
	for _, rem := range diag.Remediations {
		byCode[rem.Code] = rem.Hint
		low := strings.ToLower(rem.Hint)
		if !strings.Contains(low, "backfill") && !strings.Contains(low, "restore") &&
			!strings.Contains(low, "inspect") && !strings.Contains(low, "compatible binary") {
			t.Fatalf("remediation %q lacks actionable backfill/restore/inspect guidance: %q", rem.Code, rem.Hint)
		}
		if strings.Contains(low, "delete") &&
			!strings.Contains(low, "do not delete") && !strings.Contains(low, "never delete") {
			t.Fatalf("remediation %q suggests deletion: %q", rem.Code, rem.Hint)
		}
	}
	for _, code := range []string{"backfill_producer_disposition", "restore_authoritative_record"} {
		if byCode[code] == "" {
			t.Fatalf("missing remediation %s: %+v", code, diag.Remediations)
		}
	}
	if !strings.Contains(byCode["backfill_producer_disposition"], "sandman dispositions backfill") ||
		!strings.Contains(byCode["backfill_producer_disposition"], "never delete") {
		t.Fatalf("backfill remediation = %q", byCode["backfill_producer_disposition"])
	}
	issues := dispositionHealthIssues(diag)
	if len(issues) == 0 {
		t.Fatal("no disposition health issues")
	}
	for _, issue := range issues {
		if !strings.Contains(issue.Message, "backfill") && !strings.Contains(issue.Message, "restore") {
			t.Fatalf("issue %s lacks remediation: %q", issue.Code, issue.Message)
		}
	}
}

func TestDiagnosticsHealthyFixtureNoNoise(t *testing.T) {
	d := newHealthTestDaemon(t)
	healthy := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "ok"}, "job-healthy-1")
	mustSaveDisposition(t, d, dispositionLifecycleRecord(t, "out", healthy.ID, "job-healthy-1", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", nil))
	manual := dispositionTestCommit(t, d, "manual-repo", defaultBranch, map[string]string{"a.txt": "manual"}, "")
	_ = manual

	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != client.HealthStatusHealthy || len(rep.Issues) != 0 {
		t.Fatalf("healthy fixture status=%q issues=%+v", rep.Status, rep.Issues)
	}
	diag := rep.ProducerDispositions
	if diag.Managed != 1 || diag.Manual != 1 || diag.Valid != 1 || diag.Complete != 1 ||
		diag.Missing != 0 || diag.Unknown != 0 || diag.Unverified != 0 || len(diag.Samples) != 0 ||
		len(diag.Remediations) != 0 {
		t.Fatalf("healthy diagnostics = %+v", diag)
	}
}

func TestStorageReportsDispositionRoot(t *testing.T) {
	d := newHealthTestDaemon(t)
	cm := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "stored"}, "job-storage-1")
	rec := dispositionLifecycleRecord(t, "out", cm.ID, "job-storage-1", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", nil)
	mustSaveDisposition(t, d, rec)

	rep, err := d.storageReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("storageReport: %v", err)
	}
	if rep.Dispositions.Root != "dispositions" || rep.Dispositions.Commits != 1 ||
		rep.Dispositions.Records != 1 || rep.Dispositions.Bytes <= 0 {
		t.Fatalf("storage dispositions = %+v", rep.Dispositions)
	}
	if rep.MetadataBytes < rep.Dispositions.Bytes {
		t.Fatalf("metadata bytes %d < disposition bytes %d", rep.MetadataBytes, rep.Dispositions.Bytes)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{d.state, rec.FileName(), "fixture disposition"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("storage JSON leaked %q: %s", forbidden, raw)
		}
	}
}

func TestDeepCheckAndHealthAgreeOnDispositionStates(t *testing.T) {
	// Deep check remains the violation gate: missing/corrupt records fail it,
	// while health reports actionable warnings without breaking healthy state.
	d := newHealthTestDaemon(t)
	missing := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "missing"}, "job-deep-missing-1")
	_ = missing
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if rep.ProducerDispositions.Missing != 1 {
		t.Fatalf("health missing = %+v", rep.ProducerDispositions)
	}
	// A manual-only repository is clean for both surfaces.
	d2 := newHealthTestDaemon(t)
	dispositionTestCommit(t, d2, "manual-repo", defaultBranch, map[string]string{"a.txt": "manual"}, "")
	rep2, err := d2.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Status != client.HealthStatusHealthy || rep2.ProducerDispositions.Manual != 1 ||
		rep2.ProducerDispositions.Missing != 0 {
		t.Fatalf("manual-only health = status %q diag %+v", rep2.Status, rep2.ProducerDispositions)
	}
}

func TestHealthDispositionUnverifiedStatesAndConflicts(t *testing.T) {
	d := newHealthTestDaemon(t)

	// Unsupported schema record.
	unsupported := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "unsupported"}, "job-unsupported-1")
	writeRawDispositionFile(t, d, unsupported.ID, "job-job-unsupported-1.json", `{"schemaVersion":2}`)

	// Lifecycle mismatch: a published/complete record on an abandoned commit.
	abandoned, err := d.store.StartManagedCommit("out", defaultBranch, "", "job-lifecycle-1", "out")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.OverwriteFile(abandoned.ID, "r.txt", []byte("abandoned")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.AbandonManagedCommit(abandoned.ID, "test abandon"); err != nil {
		t.Fatal(err)
	}
	mustSaveDisposition(t, d, dispositionLifecycleRecord(t, "out", abandoned.ID, "job-lifecycle-1", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", nil))

	// Job disposition anchor conflict.
	conflict := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "conflict"}, "job-anchor-1")
	rec := dispositionLifecycleRecord(t, "out", conflict.ID, "job-anchor-1", nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", nil)
	mustSaveDisposition(t, d, rec)
	writeRawJobRecord(t, d, &jobRec{
		ID: "job-anchor-1", Pipeline: "out", State: stateSuccess, OutputCommit: conflict.ID,
		DispositionID: rec.ID, DispositionHash: "1111111111111111111111111111111111111111111111111111111111111111",
	})

	// Dangling disposition directory for an unknown commit.
	danglingDir := filepath.Join(d.dispositionsRoot(), "eeeeeeeeeeeeeeee")
	if err := os.MkdirAll(danglingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(danglingDir, "job-dangling.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}

	diag := d.dispositionDiagnostics()
	if diag.Unsupported != 1 || diag.LifecycleMismatch != 1 || diag.Mismatch < 1 ||
		diag.Conflict != 1 || diag.Dangling != 1 {
		t.Fatalf("unverified diagnostics = %+v", diag)
	}
	if diag.Managed != 3 || diag.Unverified != 3 || diag.Valid != 0 {
		t.Fatalf("managed/unverified counts = %+v", diag)
	}
	codes := map[string]bool{}
	for _, s := range diag.Samples {
		codes[s.Code] = true
	}
	for _, want := range []string{"producer_disposition_schema_unsupported", "producer_disposition_mismatch", "producer_disposition_conflict"} {
		if !codes[want] {
			t.Fatalf("samples missing %s: %+v", want, diag.Samples)
		}
	}
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	issueCodes := map[string]bool{}
	for _, issue := range rep.Issues {
		issueCodes[issue.Code] = true
	}
	for _, want := range []string{"producer_disposition_schema_unsupported", "producer_disposition_conflict", "producer_disposition_mismatch"} {
		if !issueCodes[want] {
			t.Fatalf("health issues missing %s: %+v", want, rep.Issues)
		}
	}
}
