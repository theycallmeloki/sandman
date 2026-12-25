package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/backfill"
)

func runJSONContractCommand(t *testing.T, cmd *cobra.Command, args ...string) (string, string, error) {
	t.Helper()
	var out, errB bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errB)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errB.String(), err
}

func decodeJSONObject(t *testing.T, label, raw string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("%s is not valid JSON: %v\n%s", label, err, raw)
	}
	return m
}

func assertSchemaVersion(t *testing.T, label string, raw map[string]json.RawMessage, want int) {
	t.Helper()
	v, ok := raw["schemaVersion"]
	if !ok {
		t.Fatalf("%s missing schemaVersion", label)
	}
	var got int
	if err := json.Unmarshal(v, &got); err != nil || got != want {
		t.Fatalf("%s schemaVersion = %s (%v), want %d", label, v, err, want)
	}
}

func assertEnvelope(t *testing.T, label, stderr string, code string, exitCode, status int) jsonErrorEnvelope {
	t.Helper()
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(stderr), &env); err != nil {
		t.Fatalf("%s stderr is not a JSON error envelope: %v\n%s", label, err, stderr)
	}
	if env.SchemaVersion != JSONErrorSchemaVersion {
		t.Fatalf("%s envelope schemaVersion = %d, want %d", label, env.SchemaVersion, JSONErrorSchemaVersion)
	}
	if env.Error.Code != code || env.Error.ExitCode != exitCode || env.Error.Status != status {
		t.Fatalf("%s envelope = %+v, want code=%s exit=%d status=%d", label, env.Error, code, exitCode, status)
	}
	if env.Error.Message == "" {
		t.Fatalf("%s envelope message is empty", label)
	}
	return env
}

func runBinaryContract(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running %v: %v", args, err)
		}
		code = ee.ExitCode()
	}
	return outB.String(), errB.String(), code
}

func TestJSONContractExplainShapes(t *testing.T) {
	srv := explainTestServer(t)
	defer srv.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	defer SetAddr(oldAddr)

	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			"pipeline",
			[]string{"pipeline", "demo", "--json"},
			[]string{"name", "state", "reason", "stopped", "version", "versionRef", "specCommit",
				"lastSuccessAt", "ready", "inputs", "placement", "workers", "eligibleWorkers",
				"availableWorkers", "queuedJobs", "runningJobs", "oldestQueueAgeSeconds",
				"waitingReasons", "scanTruncated"},
		},
		{
			"job",
			[]string{"job", "j1", "--json"},
			[]string{"id", "pipeline", "pipelineVersion", "pipelineVersionRef", "state", "outcome",
				"reason", "image", "imageDigest", "worker", "workerKnown", "gpus", "started",
				"executionStarted", "finished", "queueAgeSeconds", "runDurationSeconds",
				"inputBindingVersion", "inputBindings", "inputCommits", "outputCommit",
				"statsCommit", "manual", "terminal", "assessment", "blockers", "dependencies", "attempts",
				"datumResults", "progress", "logs", "links"},
		},
		{
			"commit",
			[]string{"commit", "c1", "--json"},
			[]string{"id", "repo", "branch", "branches", "parent", "parentExists", "description",
				"createdAt", "ageSeconds", "open", "finished", "empty", "assessment", "changes", "publication",
				"deliveries", "downstreamJobs", "downstreamJobCount", "downstreamJobsTruncated",
				"producerJob", "provenance", "provenanceCount", "provenanceTruncated", "orphaned",
				"stale", "staleReasons", "warnings", "scanTruncated"},
		},
		{
			"worker",
			[]string{"worker", "w1", "--json"},
			[]string{"name", "found", "state", "address", "heartbeat", "heartbeatAgeSeconds",
				"version", "dockerVersion", "labels", "capacity", "runningJobs", "queuedJobs",
				"queuedJobsTruncated", "recentFailures", "failuresTruncated", "waitingReasons",
				"scanTruncated"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runJSONContractCommand(t, newExplainCmd(), tc.args...)
			if err != nil {
				t.Fatalf("explain %s: %v (stderr=%s)", tc.name, err, errOut)
			}
			if errOut != "" {
				t.Fatalf("explain %s wrote stderr: %s", tc.name, errOut)
			}
			raw := decodeJSONObject(t, "explain "+tc.name, out)
			assertSchemaVersion(t, "explain "+tc.name, raw, ExplainSchemaVersion)
			want := append([]string{"schemaVersion"}, tc.want...)
			assertKeys(t, "explain "+tc.name, raw, want...)
		})
	}
}

func TestJSONContractDoctorShapeAndCriticalEnvelope(t *testing.T) {
	rep := healthyTestReport()
	out, errOut, code := runDoctorBinary(t, healthHandler(t, rep), nil, "doctor", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("doctor --json exit=%d stderr=%q", code, errOut)
	}
	raw := decodeJSONObject(t, "doctor", out)
	assertSchemaVersion(t, "doctor", raw, client.HealthSchemaVersion)
	assertKeys(t, "doctor", raw,
		"schemaVersion", "generatedAt", "status", "daemon", "hosts", "pipelines",
		"pendingDeliveries", "pendingCommitDeliveries", "pendingTriggerDeliveries",
		"oldestUndeliveredRevision", "interruptedTransactions", "interruptedTransactionIds",
		"oldestInterruptedTransactionAt", "orphanedCommits", "orphanedCommitReportAt",
		"staleOpenCommits", "oldestOpenCommit", "unavailableWorkers", "failedMetadataWrites",
		"lastMetadataWriteFailureAt", "lastSuccessfulBackup", "lastSuccessfulBackupAgeSeconds",
		"reclaimableStorage", "storage", "queue", "producerDispositions", "alerts", "issues",
		"quotaEnabled", "quotaActiveJobs", "quotaWaitingJobs",
		"notificationsEnabled", "notificationPending", "notificationDelivered", "notificationDead",
		"backupScheduleEnabled", "backupScheduleFailures", "backupScheduleArtifacts")

	out, errOut, code = runDoctorBinary(t, healthHandler(t, unhealthyTestReport()), nil, "doctor", "--json", "--fail-on-critical")
	if code != doctorCriticalExitCode {
		t.Fatalf("doctor critical exit=%d, want %d", code, doctorCriticalExitCode)
	}
	raw = decodeJSONObject(t, "doctor critical stdout", out)
	assertSchemaVersion(t, "doctor critical stdout", raw, client.HealthSchemaVersion)
	env := assertEnvelope(t, "doctor critical", errOut, ErrorCodeCritical, doctorCriticalExitCode, 0)
	if !strings.Contains(env.Error.Message, "critical conditions present") {
		t.Fatalf("doctor critical message = %q", env.Error.Message)
	}
}

func TestJSONContractStorageShapes(t *testing.T) {
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/storage":
			_ = json.NewEncoder(w).Encode(client.StorageReport{
				GeneratedAt: "2026-01-01T00:00:00Z",
				Repositories: client.StorageRepositories{
					Repos: 1, LogicalBytes: 20, UniqueBlobBytes: 10, DedupSavingsBytes: 10, Blobs: 2,
				},
				JobScratchBytes:    3,
				LogsBytes:          4,
				MetadataBytes:      5,
				PendingDeliveries:  client.StoragePendingDeliveries{Count: 1, Bytes: 2},
				ReclaimableKnown:   true,
				ReclaimableBytes:   6,
				ReclaimableObjects: 1,
				Capacity:           client.StorageCapacity{Known: true, TotalBytes: 100, FreeBytes: 50, UsedPercent: 50, InodesKnown: true, TotalInodes: 10, FreeInodes: 5, UsedInodePercent: 50},
				Attribution: client.StorageAttribution{
					ByRepository: client.StorageAttributionBreakdown{
						Entries: []client.StorageAttributionEntry{{Name: "repo", Commits: 1, LogicalBytes: 20}},
						Totals:  client.StorageAttributionTotals{Commits: 1, LogicalBytes: 20},
					},
					ByPipeline: client.StorageAttributionBreakdown{
						Entries: []client.StorageAttributionEntry{{Name: "p", Pipeline: "p"}},
						Totals:  client.StorageAttributionTotals{},
					},
				},
			})
		case "/api/v1/retention/plan":
			_ = json.NewEncoder(w).Encode(client.RetentionPlan{
				GeneratedAt: "2026-01-01T00:00:00Z",
				Policies:    client.RetentionPolicies{JobScratch: "7d", JobViews: "7d", Logs: "7d", TerminalDeliveries: "24h"},
				Categories:  []client.RetentionCategory{{Name: "logs", Retained: 1, Remove: 2, Protected: 1, RemoveBytes: 4, Detail: "old"}},
				TotalRemove: 2, TotalRemoveBytes: 4, ActiveJobs: 1, PendingDeliveries: 1,
				Notes: []string{"dry-run"},
			})
		case "/api/v1/retention/apply":
			_ = json.NewEncoder(w).Encode(client.RetentionApplyResult{
				Applied:         true,
				Categories:      []client.RetentionCategory{{Name: "logs", Remove: 2, RemoveBytes: 4}},
				TotalRemoved:    2,
				ReclaimedBytes:  4,
				Skipped:         []string{"none"},
				PlanGeneratedAt: "2026-01-01T00:00:00Z",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	out, errOut, err := runJSONContractCommand(t, newStorageCmd(), "--json")
	if err != nil || errOut != "" {
		t.Fatalf("storage --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "storage", out)
	assertSchemaVersion(t, "storage", raw, StorageSchemaVersion)
	assertKeys(t, "storage", raw,
		"schemaVersion", "generatedAt", "repositories", "jobScratchBytes", "logsBytes",
		"metadataBytes", "pendingDeliveries", "dispositions", "reclaimableKnown", "reclaimableBytes",
		"reclaimableObjects", "capacity", "attribution")

	out, errOut, err = runJSONContractCommand(t, newRetentionPlanCmd(), "--json")
	if err != nil || errOut != "" {
		t.Fatalf("retention plan --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "retention plan", out)
	assertSchemaVersion(t, "retention plan", raw, RetentionPlanSchemaVersion)
	assertKeys(t, "retention plan", raw,
		"schemaVersion", "generatedAt", "policies", "categories", "totalRemove",
		"totalRemoveBytes", "activeJobs", "pendingDeliveries", "notes")

	out, errOut, err = runJSONContractCommand(t, newRetentionApplyCmd(), "--yes", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("retention apply --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "retention apply", out)
	assertSchemaVersion(t, "retention apply", raw, RetentionApplySchemaVersion)
	assertKeys(t, "retention apply", raw,
		"schemaVersion", "applied", "categories", "totalRemoved", "reclaimedBytes",
		"skipped", "planGeneratedAt")
}

func TestJSONContractReproReplayShapes(t *testing.T) {
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()
	export := client.ReproduceManifest{
		SchemaVersion: client.ReproduceSchemaVersion,
		ExportedAt:    "2026-12-16T00:00:00Z",
		Manifest:      client.ReproducibilityManifest{SchemaVersion: client.ManifestSchemaVersion, ID: "mid", JobID: "j1"},
		MissingFields: []string{},
	}
	replay := client.ReplayResult{
		JobID: "r1", Pipeline: "p", State: "queued", Reason: "queued", ReplayOf: "j1", Mode: client.ReplayModeFull,
		Deduplicated: false, OutputBranch: "replay-j1", Attempt: 2,
		Replayed: 1, Skipped: 1, Unreplayable: 0,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/j1/reproduce":
			_ = json.NewEncoder(w).Encode(export)
		case r.Method == "POST" && r.URL.Path == "/api/v1/jobs/j1/replay":
			_ = json.NewEncoder(w).Encode(replay)
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/r1/wait":
			_ = json.NewEncoder(w).Encode(client.Job{ID: "r1", Pipeline: "p", State: "success", Reason: "done", OutputCommit: "rout"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	out, errOut, err := runJSONContractCommand(t, newJobReproduceCmd(), "j1")
	if err != nil || errOut != "" {
		t.Fatalf("reproduce: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "reproduce", out)
	assertSchemaVersion(t, "reproduce", raw, client.ReproduceSchemaVersion)
	assertKeys(t, "reproduce", raw, "schemaVersion", "exportedAt", "manifest", "missingFields")

	out, errOut, err = runJSONContractCommand(t, newJobReplayCmd(), "j1", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("replay --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "replay", out)
	assertSchemaVersion(t, "replay", raw, ReplayResultSchemaVersion)
	assertKeys(t, "replay", raw,
		"schemaVersion", "jobId", "pipeline", "state", "reason", "replayOf", "mode",
		"deduplicated", "outputCommit", "outputBranch", "attempt", "replayed", "skipped",
		"unreplayable")
	var got client.ReplayResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("replay result decode: %v", err)
	}
	if got.JobID != "r1" || got.State != "success" || got.OutputCommit != "rout" || got.Replayed != 1 {
		t.Fatalf("replay result = %+v", got)
	}
}

func TestJSONContractArtifactsFetchShapes(t *testing.T) {
	_, srv := setupArtifactFake(t)
	oldAddr := addr
	addr = strings.TrimPrefix(srv.URL, "http://")
	defer func() { addr = oldAddr }()

	out, errOut, err := runJSONContractCommand(t, newArtifactsCmd(), "job1", "--json", "--limit", "2")
	if err != nil || errOut != "" {
		t.Fatalf("artifacts --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "artifacts", out)
	assertSchemaVersion(t, "artifacts", raw, client.ArtifactSchemaVersion)
	assertKeys(t, "artifacts", raw,
		"schemaVersion", "jobId", "pipeline", "outputCommit", "artifacts",
		"total", "offset", "limit", "hasMore", "nextOffset")

	dest := filepath.Join(t.TempDir(), "fetched.txt")
	out, errOut, err = runJSONContractCommand(t, newFetchCmd(), "job1:/nested/b.txt", "--output", dest, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("fetch --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "fetch", out)
	assertSchemaVersion(t, "fetch", raw, FetchMetadataSchemaVersion)
	assertKeys(t, "fetch", raw,
		"schemaVersion", "requestedRef", "ref", "path", "output", "size", "digest",
		"contentType", "verified", "jobId", "pipeline", "outputCommit", "manifestSchemaVersion")
	var meta FetchMetadata
	if err := json.Unmarshal([]byte(out), &meta); err != nil {
		t.Fatalf("fetch metadata decode: %v", err)
	}
	if meta.RequestedRef != "job1:/nested/b.txt" || meta.Ref != "job1" || meta.Path != "nested/b.txt" ||
		meta.Output != dest || meta.Size != 4 || !meta.Verified || meta.JobID != "job1" ||
		meta.ContentType != "text/plain" || meta.Digest == "" {
		t.Fatalf("fetch metadata = %+v", meta)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "beta" {
		t.Fatalf("fetched content = %q, %v", got, err)
	}

	// Human output remains the terse confirmation.
	dest2 := filepath.Join(t.TempDir(), "human.txt")
	human, errOut, err := runJSONContractCommand(t, newFetchCmd(), "job1:/a.txt", "--output", dest2)
	if err != nil || errOut != "" || !strings.Contains(human, "wrote "+dest2) {
		t.Fatalf("fetch human = %q, %v, stderr=%s", human, err, errOut)
	}
}

func TestJSONContractProjectShapes(t *testing.T) {
	oldAddr := addr
	SetAddr("")
	SetAuth("", "")
	defer SetAddr(oldAddr)

	validPath := validExamplePath(t)
	out, errOut, err := runJSONContractCommand(t, newValidateCmd(), validPath, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("validate --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "validate", out)
	assertSchemaVersion(t, "validate", raw, ProjectReportSchemaVersion)
	assertKeys(t, "validate", raw, "schemaVersion", "file", "apiVersion", "project", "valid", "summary", "diagnostics")

	// Plan against a live fake control plane.
	srvState := newCLIFakeServer()
	ts := httptest.NewServer(srvState.handler())
	defer ts.Close()
	SetAddr(strings.TrimPrefix(ts.URL, "http://"))
	path := writeCLIProject(t, cliProjectYAML("python train.py"))
	out, errOut, err = runJSONContractCommand(t, newPlanCmd(), path, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("plan --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "plan", out)
	assertSchemaVersion(t, "plan", raw, ProjectPlanSchemaVersion)
	assertKeys(t, "plan", raw,
		"schemaVersion", "file", "project", "noChanges", "newRepos", "repoChanges",
		"pipelines", "missingSecrets", "resources", "affectedDownstreamPipelines",
		"likelyReprocessing")

	// Project status against its read-only fake.
	statusSrv := newStatusHTTPServer()
	statusSrv.health = client.HealthReport{SchemaVersion: client.HealthSchemaVersion, Status: client.HealthStatusHealthy}
	statusTS := httptest.NewServer(statusSrv)
	defer statusTS.Close()
	SetAddr(strings.TrimPrefix(statusTS.URL, "http://"))
	out, errOut, err = runJSONContractCommand(t, newProjectStatusCmd(), path, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("status --json: %v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "status", out)
	assertSchemaVersion(t, "status", raw, ProjectStatusSchemaVersion)
	assertKeys(t, "status", raw,
		"schemaVersion", "file", "project", "status", "operational", "repos", "pipelines", "drift",
		"jobs", "transactions")
}

func TestJSONContractBackfillShapes(t *testing.T) {
	st, srv := newBackfillTestServer(t)
	withBackfillServer(t, st, srv)

	out, errOut, err := runBackfillCommandContract(t, "plan", "src", "--from", "c2", "--to", "c3", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("backfill plan --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "backfill plan", out)
	assertSchemaVersion(t, "backfill plan", raw, backfill.SchemaVersion)
	assertKeys(t, "backfill plan", raw,
		"schemaVersion", "dryRun", "repo", "branches", "from", "to", "failedOnly",
		"maxConcurrency", "downstreamPolicy", "destinationBranch", "failurePolicy",
		"revisions", "skippedRevisions", "excludedRevisionCount", "affectedPipelines",
		"plannedJobs", "estimatedJobCount", "warnings")

	record := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-1", State: client.BackfillStateSucceeded,
		Repo: "src", Branches: []string{"master"}, From: "c2", To: "c2",
		MaxConcurrency: 1, DownstreamPolicy: backfill.PolicyNone,
		DestinationBranch: backfill.DefaultDestinationBranch, FailurePolicy: backfill.FailureContinue,
		CreatedAt: "2026-01-01T00:00:00Z", StartedAt: "2026-01-01T00:00:01Z", FinishedAt: "2026-01-01T00:00:02Z",
		Items:    []client.BackfillItem{{Pipeline: "proc", Revision: "c2", Branch: "master", DestinationBranch: "backfill", State: client.BackfillItemSuccess, Provenance: []string{"c2"}}},
		Progress: client.BackfillProgress{Total: 1, Success: 1, RunningJobs: []string{}},
		Warnings: []string{},
	}
	recSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/backfills":
			_ = json.NewEncoder(w).Encode(record)
		case r.Method == "GET" && r.URL.Path == "/api/v1/backfills/bf-1":
			_ = json.NewEncoder(w).Encode(record)
		case r.Method == "POST" && r.URL.Path == "/api/v1/backfills/bf-1/cancel":
			r2 := record
			r2.CancelRequested = true
			_ = json.NewEncoder(w).Encode(r2)
		default:
			http.NotFound(w, r)
		}
	}))
	defer recSrv.Close()
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	SetAddr(strings.TrimPrefix(recSrv.URL, "http://"))
	SetAuth("", "")
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()

	wantRecordKeys := []string{
		"schemaVersion", "id", "state", "repo", "branches", "from", "to", "failedOnly",
		"maxConcurrency", "downstreamPolicy", "destinationBranch", "failurePolicy",
		"createdAt", "startedAt", "finishedAt", "cancelRequested", "items", "progress", "warnings",
	}
	for _, sub := range [][]string{
		{"execute", "src", "--wait=false", "--json"},
		{"status", "bf-1", "--json"},
		{"cancel", "bf-1", "--json"},
	} {
		out, errOut, err := runBackfillCommandContract(t, sub...)
		if err != nil || errOut != "" {
			t.Fatalf("backfill %v: %v stderr=%s", sub, err, errOut)
		}
		raw := decodeJSONObject(t, "backfill "+sub[0], out)
		assertSchemaVersion(t, "backfill "+sub[0], raw, client.BackfillSchemaVersion)
		assertKeys(t, "backfill "+sub[0], raw, wantRecordKeys...)
	}
}

func runBackfillCommandContract(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	return runJSONContractCommand(t, newBackfillCmd(), args...)
}

func TestJSONErrorEnvelopeUsageAndExitCodes(t *testing.T) {
	// Cobra positional validation in JSON mode: structured envelope on
	// stderr, exit 2, no human "Error:" prefix.
	out, errOut, code := runBinaryContract(t, "explain", "job", "--json")
	if code != 2 {
		t.Fatalf("explain missing arg exit=%d, want 2 (stderr=%s)", code, errOut)
	}
	if out != "" {
		t.Fatalf("explain missing arg stdout=%q, want empty", out)
	}
	assertEnvelope(t, "explain missing arg", errOut, ErrorCodeUsage, 2, 0)

	// Unknown subcommand on a command group still yields a structured
	// usage error when JSON mode was requested.
	out, errOut, code = runBinaryContract(t, "explain", "bogus", "--json")
	if code != 2 || out != "" {
		t.Fatalf("explain unknown subcommand exit=%d stdout=%q stderr=%s", code, out, errOut)
	}
	assertEnvelope(t, "explain unknown subcommand", errOut, ErrorCodeUsage, 2, 0)

	// Unknown flag in JSON mode, whether --json appears before or after
	// the unknown flag.
	for _, args := range [][]string{
		{"storage", "--json", "--bogus"},
		{"storage", "--bogus", "--json"},
	} {
		out, errOut, code = runBinaryContract(t, args...)
		if code != 2 || out != "" {
			t.Fatalf("%v exit=%d stdout=%q stderr=%s", args, code, out, errOut)
		}
		assertEnvelope(t, strings.Join(args, " "), errOut, ErrorCodeUsage, 2, 0)
	}

	// Missing --yes is a usage error in JSON mode.
	out, errOut, code = runBinaryContract(t, "retention", "apply", "--json")
	if code != 2 || out != "" {
		t.Fatalf("retention apply --json exit=%d stdout=%q stderr=%s", code, out, errOut)
	}
	assertEnvelope(t, "retention apply missing yes", errOut, ErrorCodeUsage, 2, 0)

	// Backfill subcommand positional validation.
	out, errOut, code = runBinaryContract(t, "backfill", "status", "--json")
	if code != 2 || out != "" {
		t.Fatalf("backfill status missing id exit=%d stdout=%q stderr=%s", code, out, errOut)
	}
	assertEnvelope(t, "backfill status missing id", errOut, ErrorCodeUsage, 2, 0)

	// Reproduce always emits JSON, including its usage errors.
	out, errOut, code = runBinaryContract(t, "job", "reproduce")
	if code != 2 || out != "" {
		t.Fatalf("reproduce missing arg exit=%d stdout=%q stderr=%s", code, out, errOut)
	}
	assertEnvelope(t, "reproduce missing arg", errOut, ErrorCodeUsage, 2, 0)

	// Unreachable control plane: structured daemon_unreachable envelope.
	ts := httptest.NewServer(http.NotFoundHandler())
	dead := strings.TrimPrefix(ts.URL, "http://")
	ts.Close()
	out, errOut, code = runBinaryContract(t, "-addr", dead, "storage", "--json")
	if code != 1 || out != "" {
		t.Fatalf("storage unreachable exit=%d stdout=%q stderr=%s", code, out, errOut)
	}
	assertEnvelope(t, "storage unreachable", errOut, ErrorCodeUnreachable, 1, 0)

	// Replay failure emits the result on stdout and the error envelope on
	// stderr, with exit 1.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/jobs/jfail/replay":
			_ = json.NewEncoder(w).Encode(client.ReplayResult{
				JobID: "rf", Pipeline: "p", State: "queued", ReplayOf: "jfail", Mode: client.ReplayModeFull,
			})
		case r.Method == "GET" && r.URL.Path == "/api/v1/jobs/rf/wait":
			_ = json.NewEncoder(w).Encode(client.Job{ID: "rf", Pipeline: "p", State: "failure", Reason: "exit 1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	out, errOut, code = runDoctorBinary(t, srv.Config.Handler, nil, "job", "replay", "jfail", "--json")
	if code != 1 {
		t.Fatalf("failed replay --json exit=%d, want 1 (stderr=%s)", code, errOut)
	}
	raw := decodeJSONObject(t, "failed replay stdout", out)
	assertSchemaVersion(t, "failed replay stdout", raw, ReplayResultSchemaVersion)
	if raw["state"] == nil {
		t.Fatalf("failed replay result missing state: %s", out)
	}
	env := assertEnvelope(t, "failed replay", errOut, ErrorCodeOperation, 1, 0)
	if !strings.Contains(env.Error.Message, "rf") || !strings.Contains(env.Error.Message, "failure") {
		t.Fatalf("failed replay message = %q", env.Error.Message)
	}
}

func TestJSONErrorsNeverLeakSentinelSecrets(t *testing.T) {
	const sentinel = "sentinel-secret-value-9f3a2b"
	const user = "audit-user"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != user || p != sentinel {
			w.Header().Set("WWW-Authenticate", `Basic realm="sandman"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		// A misbehaving server echoes credential material in its error;
		// the CLI must still redact it from JSON and human errors.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `{"error":"boom password=%s secret: %s"}`, sentinel, sentinel)
	})
	env := []string{"SANDMAN_AUTH_USER=" + user, "SANDMAN_AUTH_PASSWORD=" + sentinel}

	for _, args := range [][]string{
		{"doctor", "--json"},
		{"explain", "job", "j1", "--json"},
		{"storage", "--json"},
	} {
		out, errOut, code := runDoctorBinary(t, handler, env, args...)
		if code != 1 {
			t.Fatalf("%v exit=%d, want 1 (stderr=%s)", args, code, errOut)
		}
		if out != "" {
			t.Fatalf("%v stdout=%q, want empty", args, out)
		}
		if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
			t.Fatalf("%v leaked sentinel: stdout=%q stderr=%q", args, out, errOut)
		}
		if !strings.Contains(errOut, "[REDACTED]") {
			t.Fatalf("%v did not redact echoed secret: %q", args, errOut)
		}
		assertEnvelope(t, strings.Join(args, " "), errOut, ErrorCodeAPI, 1, http.StatusInternalServerError)
	}

	// Successful JSON reports redact configured credentials even if a
	// misbehaving daemon echoes them in a field value.
	rep := healthyTestReport()
	rep.Status = client.HealthStatusDegraded
	rep.Issues = []client.HealthIssue{{Severity: "warning", Code: "echo", Message: "server echoed " + sentinel}}
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != user || p != sentinel {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rep)
	})
	out, errOut, code := runDoctorBinary(t, okHandler, env, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor success redaction exit=%d stderr=%q", code, errOut)
	}
	if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
		t.Fatalf("doctor success JSON leaked sentinel: stdout=%q stderr=%q", out, errOut)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("doctor success JSON did not redact echoed secret: %s", out)
	}
	decodeJSONObject(t, "doctor success redaction", out)

	// A project definition with a literal secret value must never echo the
	// value in the JSON report or error envelope.
	badPath := filepath.Join(t.TempDir(), "sandman.yaml")
	body := `apiVersion: sandman/v1
kind: Project
name: bad
repos:
  - name: src
images:
  - name: img
    image: alpine:3.21
inputs:
  - name: in
    repo: src
    glob: "/*"
pipelines:
  - name: run
    image: img
    input: in
    secrets:
      - name: tok
        value: ` + sentinel + `
        envVar: TOKEN
        key: token
`
	if err := os.WriteFile(badPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code = runBinaryContract(t, "validate", badPath, "--json")
	if code != 1 {
		t.Fatalf("validate sentinel exit=%d, want 1 (stderr=%s)", code, errOut)
	}
	if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
		t.Fatalf("validate leaked sentinel: stdout=%q stderr=%q", out, errOut)
	}
	raw := decodeJSONObject(t, "validate sentinel stdout", out)
	assertSchemaVersion(t, "validate sentinel stdout", raw, ProjectReportSchemaVersion)
	assertEnvelope(t, "validate sentinel", errOut, ErrorCodeValidation, 1, 0)

	// Plan on the same invalid file must emit only the error envelope.
	out, errOut, code = runBinaryContract(t, "plan", badPath, "--json")
	if code != 1 {
		t.Fatalf("plan sentinel exit=%d, want 1 (stderr=%s)", code, errOut)
	}
	if out != "" || strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
		t.Fatalf("plan leaked sentinel: stdout=%q stderr=%q", out, errOut)
	}
	assertEnvelope(t, "plan sentinel", errOut, ErrorCodeValidation, 1, 0)

}
