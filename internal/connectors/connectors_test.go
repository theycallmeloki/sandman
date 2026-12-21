package connectors

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
)

const s3Declaration = `apiVersion: sandman.connectors/v1
kind: Connector
name: documents-objects
description: Mirror the document bucket into documents-raw.
source:
  type: s3
  endpoint: https://minio.internal:9000
  region: us-east-1
  bucket: raw-documents
  prefix: inbox/
  include: ["*.pdf", "*.png"]
  exclude: ["*.tmp"]
  pathStyle: true
  versioning: auto
  onDelete: delete
  maxObjectBytes: 268435456
  credentials:
    accessKeyId:
      secretRef: minio-access-key
    secretAccessKey:
      secretRef: minio-secret-key
target:
  repository: documents-raw
  branch: master
  pathPrefix: docs
schedule:
  mode: interval
  interval: 5m
  jitter: 10s
policy:
  timeout: 30m
  retry:
    maxAttempts: 3
    initialBackoff: 1s
    maxBackoff: 1m
  pauseAfterConsecutiveFailures: 5
limits:
  maxPages: 10000
  maxObjects: 100000
  maxBytes: 10GiB
`

const postgresDeclaration = `apiVersion: sandman.connectors/v1
kind: Connector
name: docs-pg
source:
  type: postgres
  host: db.internal
  port: 5432
  database: analytics
  sslMode: verify-full
  caCertSecretRef: pg-ca
  username: reporter
  password:
    secretRef: pg-password
  extraction:
    mode: cursor
    query: "SELECT id, updated_at, title, body FROM documents"
    orderBy: [updated_at, id]
    primaryKey: [id]
    overlap: 0s
    pageSize: 1000
    maxRowsPerCommit: 10000
    maxBytesPerCommit: 64MiB
    outputFormat: ndjson
target:
  repository: documents-raw
  branch: master
`

func mustParse(t *testing.T, doc string) *client.Connector {
	t.Helper()
	decl, rep := Parse("test.yaml", []byte(doc))
	if !rep.Valid {
		t.Fatalf("parse failed: %+v", rep.Diagnostics)
	}
	return decl
}

func hasDiag(rep *client.ConnectorReport, code, pathPrefix string) bool {
	for _, d := range rep.Diagnostics {
		if d.Code == code && (pathPrefix == "" || strings.HasPrefix(d.Path, pathPrefix)) {
			return true
		}
	}
	return false
}

func TestParseValidDeclarationsAndHashes(t *testing.T) {
	decl := mustParse(t, s3Declaration)
	if decl.Name != "documents-objects" || decl.Source.Type != "s3" || decl.Source.Credentials.AccessKeyID.SecretRef != "minio-access-key" {
		t.Fatalf("unexpected declaration: %+v", decl)
	}
	if decl.Limits.MaxBytes != 10<<30 {
		t.Fatalf("maxBytes = %d, want 10GiB", decl.Limits.MaxBytes)
	}
	if decl.Schedule.Mode != "interval" || decl.Schedule.Interval != "5m" || decl.Schedule.Timezone != "UTC" {
		t.Fatalf("schedule defaults = %+v", decl.Schedule)
	}
	if decl.Target.ManifestPath != ".sandman/connector-manifest.json" {
		t.Fatalf("manifestPath default = %q", decl.Target.ManifestPath)
	}
	spec, identity, err := Hashes(*decl)
	if err != nil || len(spec) != 64 || len(identity) != 64 {
		t.Fatalf("hashes = %q %q %v", spec, identity, err)
	}
	// Description/schedule/policy/limits changes change specHash only.
	decl2 := *decl
	decl2.Description = "changed"
	spec2, identity2, _ := Hashes(decl2)
	if spec2 == spec || identity2 != identity {
		t.Fatalf("description changed hashes: spec %s/%s identity %s/%s", spec, spec2, identity, identity2)
	}
	// Rotating the referenced secret name changes both specHash and sourceIdentityHash.
	pg := mustParse(t, postgresDeclaration)
	if pg.Source.CACertSecretRef != "pg-ca" || pg.Source.Password.SecretRef != "pg-password" {
		t.Fatalf("postgres declaration = %+v", pg.Source)
	}
	if pg.Source.Extraction.MaxBytesPerCommit != 64<<20 || pg.Source.Extraction.OutputFormat != "ndjson" {
		t.Fatalf("postgres extraction defaults = %+v", pg.Source.Extraction)
	}
	pg2 := *pg
	pg2.Source.Password = &client.ConnectorSecretRef{SecretRef: "pg-password-rotated"}
	_, id1, _ := Hashes(*pg)
	_, id2, _ := Hashes(pg2)
	if id1 == id2 {
		t.Fatal("secret reference name change must change sourceIdentityHash")
	}
}

func TestParseStrictSchemaAndValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		code string
		path string
	}{
		{"unknown field", strings.Replace(s3Declaration, "  pathStyle: true", "  unknownField: true", 1), DiagUnknownField, "source.unknownField"},
		{"duplicate key", strings.Replace(s3Declaration, "  bucket: raw-documents", "  bucket: raw-documents\n  bucket: other", 1), DiagDuplicateField, "source.bucket"},
		{"inline credential", strings.Replace(s3Declaration, "    accessKeyId:\n      secretRef: minio-access-key", "    accessKeyId: literal-value", 1), DiagSecretValue, "source.credentials.accessKeyId"},
		{"inline password", strings.Replace(postgresDeclaration, "  password:\n    secretRef: pg-password", "  password: literal-secret", 1), DiagSecretValue, "source.password"},
		{"unsupported source", strings.Replace(s3Declaration, "  type: s3", "  type: kafka", 1), DiagUnsupportedSource, "source.type"},
		{"wrong scalar type", strings.Replace(s3Declaration, "  pathStyle: true", "  pathStyle: notabool", 1), DiagInvalidType, "source.pathStyle"},
		{"wrong field for source", strings.Replace(s3Declaration, "  endpoint: https://minio.internal:9000", "  host: db.internal", 1), DiagUnknownField, "source.host"},
		{"bad interval", strings.Replace(s3Declaration, "  interval: 5m", "  interval: 5s", 1), DiagInvalidValue, "schedule.interval"},
		{"bad cron", strings.Replace(strings.Replace(s3Declaration, "  mode: interval\n  interval: 5m", "  mode: cron\n  cron: \"* * * *\"", 1), "  jitter: 10s\n", "", 1), DiagInvalidValue, "schedule.cron"},
		{"non-UTC timezone", strings.Replace(s3Declaration, "  jitter: 10s", "  timezone: America/New_York", 1), DiagInvalidValue, "schedule.timezone"},
		{"bad limit", strings.Replace(s3Declaration, "  maxPages: 10000", "  maxPages: 0", 1), DiagInvalidValue, "limits.maxPages"},
		{"over hard limit", strings.Replace(s3Declaration, "  maxObjects: 100000", "  maxObjects: 2000000", 1), DiagInvalidValue, "limits.maxObjects"},
		{"bad policy timeout", strings.Replace(s3Declaration, "  timeout: 30m", "  timeout: 48h", 1), DiagInvalidValue, "policy.timeout"},
		{"remote ssl disable", strings.Replace(postgresDeclaration, "  sslMode: verify-full", "  sslMode: disable", 1), DiagInvalidValue, "source.sslMode"},
		{"multi statement query", strings.Replace(postgresDeclaration, `query: "SELECT id, updated_at, title, body FROM documents"`, `query: "SELECT id FROM documents; DROP TABLE documents"`, 1), DiagInvalidValue, "source.extraction.query"},
		{"query not select", strings.Replace(postgresDeclaration, `query: "SELECT id, updated_at, title, body FROM documents"`, `query: "DELETE FROM documents"`, 1), DiagInvalidValue, "source.extraction.query"},
		{"bad target prefix", strings.Replace(s3Declaration, "  pathPrefix: docs", "  pathPrefix: ../escape", 1), DiagInvalidValue, "target.pathPrefix"},
		{"bad manifest path", strings.Replace(s3Declaration, "target:\n  repository: documents-raw", "target:\n  manifestPath: /abs/path\n  repository: documents-raw", 1), DiagInvalidValue, "target.manifestPath"},
		{"endpoint userinfo", strings.Replace(s3Declaration, "endpoint: https://minio.internal:9000", "endpoint: https://user:pass@minio.internal:9000", 1), DiagSecretValue, "source.endpoint"},
		{"endpoint plaintext non-loopback", strings.Replace(s3Declaration, "endpoint: https://minio.internal:9000", "endpoint: http://minio.internal:9000", 1), DiagInvalidValue, "source.endpoint"},
		{"endpoint metadata", strings.Replace(s3Declaration, "endpoint: https://minio.internal:9000", "endpoint: https://169.254.169.254", 1), DiagInvalidValue, "source.endpoint"},
		{"bad secret name", strings.Replace(s3Declaration, "secretRef: minio-access-key", "secretRef: ../bad", 1), DiagInvalidConnector, "source.credentials.accessKeyId.secretRef"},
		{"missing apiVersion", strings.Replace(s3Declaration, "apiVersion: sandman.connectors/v1\n", "", 1), DiagInvalidConnector, "apiVersion"},
		{"size string invalid", strings.Replace(s3Declaration, "  maxBytes: 10GiB", "  maxBytes: lots", 1), DiagInvalidValue, "limits.maxBytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rep := Parse("test.yaml", []byte(tc.doc))
			if rep.Valid {
				t.Fatalf("expected invalid declaration")
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("missing diag %s at %s; got %+v", tc.code, tc.path, rep.Diagnostics)
			}
		})
	}
}

func TestParseJSONDeclarationAndSizeFields(t *testing.T) {
	doc := `{
  "apiVersion": "sandman.connectors/v1",
  "kind": "Connector",
  "name": "json-connector",
  "source": {
    "type": "s3",
    "bucket": "b",
    "prefix": "p/",
    "credentials": {
      "accessKeyId": {"secretRef": "ak"},
      "secretAccessKey": {"secretRef": "sk"}
    }
  },
  "target": {"repository": "r", "branch": "master"},
  "limits": {"maxBytes": "1MiB"}
}`
	decl, rep := Parse("test.json", []byte(doc))
	if !rep.Valid {
		t.Fatalf("JSON parse failed: %+v", rep.Diagnostics)
	}
	if decl.Limits.MaxBytes != 1<<20 {
		t.Fatalf("maxBytes = %d, want 1MiB", decl.Limits.MaxBytes)
	}
}

func TestSecretResolutionFailClosedAndRedaction(t *testing.T) {
	decl := mustParse(t, s3Declaration)
	const sentinel = "sentinel-secret-value-0001"
	secrets := map[string]map[string]string{
		"minio-access-key": {"accessKeyId": "AK" + sentinel},
		"minio-secret-key": {"secretAccessKey": "SK" + sentinel},
	}
	lookup := func(name string) (map[string]string, error) {
		if v, ok := secrets[name]; ok {
			return v, nil
		}
		return nil, os.ErrNotExist
	}
	creds, statuses, rerr := ResolveSecrets(*decl, lookup)
	if rerr != nil {
		t.Fatalf("resolve failed: %+v", rerr)
	}
	if len(statuses) != 2 || !statuses[0].Resolved || !statuses[1].Resolved {
		t.Fatalf("statuses = %+v", statuses)
	}
	if creds.S3AccessKeyID != "AK"+sentinel || creds.S3SecretAccessKey != "SK"+sentinel {
		t.Fatalf("resolved credentials mismatch")
	}
	// Missing secret fails closed with secret_missing before any adapter call.
	delete(secrets, "minio-secret-key")
	_, _, rerr = ResolveSecrets(*decl, lookup)
	if rerr == nil || rerr.Code != "secret_missing" || !strings.Contains(rerr.Message, "minio-secret-key") {
		t.Fatalf("missing secret result = %+v", rerr)
	}
	if strings.Contains(rerr.Message, sentinel) {
		t.Fatalf("secret value leaked in error: %q", rerr.Message)
	}
	st := CheckSecretStatuses(*decl, lookup)
	if len(st) != 2 || st[1].Resolved || st[1].Outcome != "secret_missing" {
		t.Fatalf("statuses = %+v", st)
	}
	// Empty secret is credentials_unavailable.
	secrets["minio-secret-key"] = map[string]string{}
	_, _, rerr = ResolveSecrets(*decl, lookup)
	if rerr == nil || rerr.Code != "credentials_unavailable" {
		t.Fatalf("empty secret result = %+v", rerr)
	}
	// Redaction removes resolved values, URL userinfo, and credential assignments.
	secrets["minio-secret-key"] = map[string]string{"secretAccessKey": "SK" + sentinel}
	creds, _, rerr = ResolveSecrets(*decl, lookup)
	if rerr != nil {
		t.Fatal(rerr)
	}
	msg := creds.Redact("failed " + creds.S3AccessKeyID + " " + creds.S3SecretAccessKey + " https://user:pass@example.test/x password=hunter2 token=" + creds.S3AccessKeyID)
	if strings.Contains(msg, creds.S3AccessKeyID) || strings.Contains(msg, creds.S3SecretAccessKey) || strings.Contains(msg, "user:pass") || strings.Contains(msg, "hunter2") || strings.Contains(msg, sentinel) {
		t.Fatalf("redaction leaked: %q", msg)
	}
}

type fakeAdapter struct {
	mu      sync.Mutex
	calls   int
	delay   time.Duration
	block   bool
	result  SyncResult
	err     error
	lastReq SyncRequest
}

func (a *fakeAdapter) Type() string { return "s3" }
func (a *fakeAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	a.mu.Lock()
	a.calls++
	a.lastReq = req
	delay := a.delay
	block := a.block
	a.mu.Unlock()
	if block {
		<-ctx.Done()
		return SyncResult{}, ctx.Err()
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return SyncResult{}, ctx.Err()
		}
	}
	return a.result, a.err
}

func secretLookupFromMap(m map[string]map[string]string) SecretLookup {
	return func(name string) (map[string]string, error) {
		if v, ok := m[name]; ok {
			return v, nil
		}
		return nil, os.ErrNotExist
	}
}

func TestServiceLifecycleSecretRunStatusAndReset(t *testing.T) {
	state := t.TempDir()
	const sentinel = "sentinel-connector-secret-0002"
	secrets := map[string]map[string]string{
		"minio-access-key": {"accessKeyId": "AK" + sentinel},
		"minio-secret-key": {"secretAccessKey": "SK" + sentinel},
	}
	lookup := secretLookupFromMap(secrets)
	svc := NewService(state, lookup)
	adapter := &fakeAdapter{result: SyncResult{
		Counts:                  client.ConnectorRunCounts{Listed: 3, Added: 2, Unchanged: 1, Files: 2, Bytes: 42},
		TargetCommit:            "c0000000000000001",
		BranchHeadBefore:        "",
		BranchHeadAfter:         "c0000000000000001",
		SourceCheckpoint:        map[string]string{"watermark": "2026-12-21T00:00:00Z", "manifestDigest": "abc123", "count": "2"},
		CommittedManifestDigest: strings.Repeat("a", 64),
		Manifest:                []byte(`{"items":[]}`),
	}}
	svc.RegisterAdapter(adapter)
	decl := mustParse(t, s3Declaration)
	info, err := svc.Create(*decl)
	if err != nil || info.Version != 1 || info.SpecHash == "" || info.SourceIdentityHash == "" {
		t.Fatalf("create = %+v err=%v", info, err)
	}
	list, err := svc.List()
	if err != nil || len(list.Connectors) != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	// Case-insensitive name collision is refused.
	if _, err := svc.Create(*decl); err == nil {
		t.Fatal("duplicate connector accepted")
	}

	// Status before any run: idle, secrets resolved, no values in JSON.
	st, err := svc.Status("documents-objects")
	if err != nil || st.State != "idle" || len(st.Secrets) != 2 || !st.Secrets[0].Resolved {
		t.Fatalf("status before run = %+v err=%v", st, err)
	}
	rawStatus, _ := json.Marshal(st)
	if strings.Contains(string(rawStatus), sentinel) {
		t.Fatalf("status leaked sentinel: %s", rawStatus)
	}

	// Missing secret fails the run closed with secret_missing, before adapter call.
	delete(secrets, "minio-secret-key")
	run, err := svc.Run(context.Background(), "documents-objects", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run error: %v", err)
	}
	if run.State != "failed" || run.Error == nil || run.Error.Code != "secret_missing" || adapter.calls != 0 {
		t.Fatalf("missing secret run = %+v adapter calls=%d", run, adapter.calls)
	}
	rawRun, _ := json.Marshal(run)
	if strings.Contains(string(rawRun), sentinel) {
		t.Fatalf("run leaked sentinel: %s", rawRun)
	}
	st, _ = svc.Status("documents-objects")
	if st.State != "error" || st.LastError == nil || st.LastError.Code != "secret_missing" || st.ConsecutiveFailures != 1 {
		t.Fatalf("status after missing secret = %+v", st)
	}
	if len(st.Secrets) != 2 || st.Secrets[1].Outcome != "secret_missing" || st.Secrets[1].Resolved {
		t.Fatalf("secret statuses = %+v", st.Secrets)
	}
	rawStatus, _ = json.Marshal(st)
	if strings.Contains(string(rawStatus), sentinel) {
		t.Fatalf("status leaked sentinel: %s", rawStatus)
	}

	// Restore secret; successful run updates checkpoint/status.
	secrets["minio-secret-key"] = map[string]string{"secretAccessKey": "SK" + sentinel}
	run, err = svc.Run(context.Background(), "documents-objects", client.ConnectorRunRequest{IdempotencyKey: "key-1"})
	if err != nil {
		t.Fatalf("run error: %v", err)
	}
	if run.State != "succeeded" || run.TargetCommit != "c0000000000000001" || run.Counts.Added != 2 || adapter.calls != 1 {
		t.Fatalf("successful run = %+v calls=%d", run, adapter.calls)
	}
	if adapter.lastReq.Credentials.S3AccessKeyID != "AK"+sentinel {
		t.Fatalf("adapter did not receive resolved credentials")
	}
	// Idempotency: same key + same request returns existing run without calling adapter again.
	again, err := svc.Run(context.Background(), "documents-objects", client.ConnectorRunRequest{IdempotencyKey: "key-1"})
	if err != nil || again.RunID != run.RunID || adapter.calls != 1 {
		t.Fatalf("idempotent run = %+v err=%v calls=%d", again, err, adapter.calls)
	}
	st, err = svc.Status("documents-objects")
	if err != nil || st.State != "idle" || st.LastSuccessRunID != run.RunID || st.ConsecutiveFailures != 0 {
		t.Fatalf("status after success = %+v err=%v", st, err)
	}
	if st.Checkpoint.CommittedHead != "c0000000000000001" || st.Checkpoint.CommittedManifestDigest != strings.Repeat("a", 64) {
		t.Fatalf("checkpoint status = %+v", st.Checkpoint)
	}
	if st.Checkpoint.CursorMetadata["watermark"] != "timestamp" || st.Checkpoint.CursorMetadata["count"] != "number" {
		t.Fatalf("cursor metadata = %+v", st.Checkpoint.CursorMetadata)
	}
	if st.Checkpoint.LastChangeCounts == nil || st.Checkpoint.LastChangeCounts.Added != 2 {
		t.Fatalf("last change counts = %+v", st.Checkpoint.LastChangeCounts)
	}
	if strings.Contains(string(rawStatus), sentinel) {
		t.Fatalf("status leaked sentinel")
	}

	// Update changing source identity with a checkpoint is refused until reset.
	changed := *decl
	changed.Source.Bucket = "other-bucket"
	if _, err := svc.Update("documents-objects", changed, ""); err == nil || !strings.Contains(err.Error(), "needs_reset") {
		t.Fatalf("identity-changing update err = %v, want needs_reset", err)
	}
	// Update changing only description/policy archives a new version.
	desc := *decl
	desc.Description = "updated description"
	info2, err := svc.Update("documents-objects", desc, "upd-1")
	if err != nil || info2.Version != 2 || info2.Description != "updated description" {
		t.Fatalf("update = %+v err=%v", info2, err)
	}
	if info2.SourceIdentityHash != info.SourceIdentityHash || info2.SpecHash == info.SpecHash {
		t.Fatalf("update hashes: old spec=%s new spec=%s old id=%s new id=%s", info.SpecHash, info2.SpecHash, info.SourceIdentityHash, info2.SourceIdentityHash)
	}
	if _, err := svc.Update("documents-objects", desc, "upd-1"); err != nil {
		t.Fatalf("idempotent update err = %v", err)
	}
	if info3, err := svc.Update("documents-objects", *decl, "upd-1"); err == nil || !strings.Contains(err.Error(), "idempotency_conflict") {
		t.Fatalf("conflicting update err = %v", err)
	} else {
		_ = info3
	}

	// Explicit reset requires confirm, clears checkpoint/manifests, records history.
	if _, err := svc.ResetCheckpoint("documents-objects", false); err == nil {
		t.Fatal("reset without confirm accepted")
	}
	st, err = svc.ResetCheckpoint("documents-objects", true)
	if err != nil {
		t.Fatalf("reset err = %v", err)
	}
	if st.Checkpoint.CommittedHead != "" || st.Checkpoint.CommittedManifestDigest != "" {
		t.Fatalf("reset left checkpoint: %+v", st.Checkpoint)
	}
	hist, err := svc.Store().readResetHistory("documents-objects")
	if err != nil || len(hist) != 1 || hist[0].PreviousCommittedHead != "c0000000000000001" {
		t.Fatalf("reset history = %+v err=%v", hist, err)
	}
	// After reset the identity-changing update is accepted as version 3.
	changed.Description = "bucket moved"
	info3, err := svc.Update("documents-objects", changed, "")
	if err != nil || info3.Version != 3 || info3.Definition.Source.Bucket != "other-bucket" {
		t.Fatalf("post-reset update = %+v err=%v", info3, err)
	}

	// Pause blocks manual admission; resume restores it.
	if _, err := svc.Pause("documents-objects"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Run(context.Background(), "documents-objects", client.ConnectorRunRequest{}); err == nil || !strings.Contains(err.Error(), "connector_paused") {
		t.Fatalf("run while paused err = %v", err)
	}
	st, _ = svc.Status("documents-objects")
	if st.State != "paused" || !st.Paused || st.Enabled {
		t.Fatalf("paused status = %+v", st)
	}
	if _, err := svc.Resume("documents-objects"); err != nil {
		t.Fatal(err)
	}
	st, _ = svc.Status("documents-objects")
	if st.State != "idle" || st.Paused {
		t.Fatalf("resumed status = %+v", st)
	}

	// Unknown connector surfaces not_found.
	if _, err := svc.Status("missing"); err == nil || !strings.Contains(err.Error(), "not_found") {
		t.Fatalf("missing status err = %v", err)
	}
	// Delete removes state.
	if err := svc.Delete("documents-objects"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Inspect("documents-objects"); err == nil || !strings.Contains(err.Error(), "not_found") {
		t.Fatalf("inspect after delete err = %v", err)
	}
}

func TestServiceBusyCancelAndAutoPause(t *testing.T) {
	state := t.TempDir()
	secrets := map[string]map[string]string{
		"minio-access-key": {"accessKeyId": "AK"},
		"minio-secret-key": {"secretAccessKey": "SK"},
	}
	svc := NewService(state, secretLookupFromMap(secrets))
	adapter := &fakeAdapter{block: true}
	svc.RegisterAdapter(adapter)
	decl := mustParse(t, strings.Replace(s3Declaration, "name: documents-objects", "name: blocking", 1))
	if _, err := svc.Create(*decl); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var run client.ConnectorRun
	var runErr error
	go func() {
		defer close(done)
		run, runErr = svc.Run(context.Background(), "blocking", client.ConnectorRunRequest{})
	}()
	// Wait until the run is active.
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, err := svc.Status("blocking")
		if err == nil && st.ActiveRunID != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run never became active: %+v err=%v", st, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := svc.Run(context.Background(), "blocking", client.ConnectorRunRequest{}); err == nil || !strings.Contains(err.Error(), "connector_busy") {
		t.Fatalf("concurrent run err = %v", err)
	}
	if _, err := svc.Update("blocking", *decl, ""); err == nil || !strings.Contains(err.Error(), "connector_busy") {
		t.Fatalf("update during active run err = %v", err)
	}
	if err := svc.Delete("blocking"); err == nil || !strings.Contains(err.Error(), "connector_busy") {
		t.Fatalf("delete during active run err = %v", err)
	}
	// Cancel interrupts the adapter and settles cancelled; checkpoint unchanged.
	cancelled, err := svc.Cancel("blocking")
	if err != nil {
		t.Fatalf("cancel err = %v", err)
	}
	<-done
	if runErr != nil {
		t.Fatalf("run err = %v", runErr)
	}
	if run.State != "cancelled" || cancelled.State != "cancelled" {
		t.Fatalf("cancelled run = %+v cancel result=%+v", run, cancelled)
	}
	st, _ := svc.Status("blocking")
	if st.Checkpoint.CommittedHead != "" || st.ConsecutiveFailures != 0 {
		t.Fatalf("cancelled status = %+v", st)
	}

	// Auto-pause after consecutive failures threshold.
	failing := *decl
	failing.Name = "failing"
	failing.Policy = &client.ConnectorPolicy{Timeout: "1m", Retry: client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1s", MaxBackoff: "2s"}, PauseAfterConsecutiveFailures: 2}
	if _, err := svc.Create(failing); err != nil {
		t.Fatal(err)
	}
	svc.RegisterAdapter(&errAdapter{typ: "s3"})
	for i := 0; i < 2; i++ {
		r, err := svc.Run(context.Background(), "failing", client.ConnectorRunRequest{IdempotencyKey: "fail-" + string(rune('a'+i))})
		if err != nil {
			t.Fatalf("failing run %d err = %v", i, err)
		}
		if r.State != "failed" || r.Error == nil || r.Error.Code != "source_unreachable" {
			t.Fatalf("failing run %d = %+v", i, r)
		}
	}
	st, _ = svc.Status("failing")
	if st.State != "blocked" || st.BlockedReason == nil || st.BlockedReason.Code != "consecutive_failures" || !st.Paused || st.ConsecutiveFailures != 2 {
		t.Fatalf("auto-paused status = %+v", st)
	}
}

type errAdapter struct{ typ string }

func (a *errAdapter) Type() string { return a.typ }
func (a *errAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	return SyncResult{}, &AdapterError{Code: "source_unreachable", Message: "boom " + req.Credentials.S3AccessKeyID, Retryable: true}
}

func TestStoreCheckpointVersionRefusal(t *testing.T) {
	state := t.TempDir()
	st := NewStore(state)
	if err := os.MkdirAll(filepathDir(st.checkpointPath("x")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.checkpointPath("x"), []byte(`{"schemaVersion":99,"connector":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.loadCheckpoint("x"); err == nil || !strings.Contains(err.Error(), "checkpoint_incompatible") {
		t.Fatalf("newer checkpoint err = %v", err)
	}
}

func filepathDir(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "."
	}
	return p[:i]
}

func TestNextRunAtIntervalAndCron(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 30, 15, 0, time.UTC)
	decl := mustParse(t, s3Declaration)
	if got := nextRunAtFor(*decl, now); got != "2026-12-21T10:35:15Z" {
		t.Fatalf("interval nextRunAt = %q", got)
	}
	cron := *decl
	cron.Schedule = &client.ConnectorSchedule{Mode: "cron", Cron: "*/5 * * * *", Timezone: "UTC"}
	if got := nextRunAtFor(cron, now); got != "2026-12-21T10:35:00Z" {
		t.Fatalf("cron nextRunAt = %q", got)
	}
	every := *decl
	every.Schedule = &client.ConnectorSchedule{Mode: "cron", Cron: "@every 2m", Timezone: "UTC"}
	if got := nextRunAtFor(every, now); got != "2026-12-21T10:32:15Z" {
		t.Fatalf("@every nextRunAt = %q", got)
	}
	manual := *decl
	manual.Schedule = &client.ConnectorSchedule{Mode: "manual", Timezone: "UTC"}
	if got := nextRunAtFor(manual, now); got != "" {
		t.Fatalf("manual nextRunAt = %q", got)
	}
}
