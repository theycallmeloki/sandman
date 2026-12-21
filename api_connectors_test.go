package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

const connectorTestS3 = `apiVersion: sandman.connectors/v1
kind: Connector
name: docs-s3
source:
  type: s3
  bucket: raw
  prefix: inbox/
  credentials:
    accessKeyId:
      secretRef: s3-access
    secretAccessKey:
      secretRef: s3-secret
target:
  repository: docs
  branch: master
  pathPrefix: data
schedule:
  mode: interval
  interval: 5m
`

func TestConnectorAPICreateListStatusRunAndSecretRedaction(t *testing.T) {
	state := t.TempDir()
	d := newQuotaTestDaemon(state)
	h := d.apiHandler()

	const accessSentinel = "secret-access-sentinel-1001"
	const opaqueSentinel = "secret-key-sentinel-1002"
	// Store referenced secrets through the existing secret API.
	for name, data := range map[string]map[string]string{
		"s3-access": {"accessKeyId": "AK" + accessSentinel},
		"s3-secret": {"secretAccessKey": "SK" + opaqueSentinel},
	} {
		body, _ := json.Marshal(map[string]any{"name": name, "data": data})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/secrets", strings.NewReader(string(body)))
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("create secret %s = %d %s", name, rec.Code, rec.Body.String())
		}
	}

	// Invalid declaration (inline credential) is rejected with secret_value.
	bad := strings.Replace(connectorTestS3, "    accessKeyId:\n      secretRef: s3-access", "    accessKeyId: literal-secret", 1)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/connectors", strings.NewReader(bad))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "secret_value") {
		t.Fatalf("inline credential create = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "literal-secret") {
		t.Fatalf("validation error echoed literal secret: %s", rec.Body.String())
	}

	// Unknown fields and wrong source type are rejected.
	for _, body := range []string{
		strings.Replace(connectorTestS3, "  prefix: inbox/", "  prefix: inbox/\n  unknown: 1", 1),
		strings.Replace(connectorTestS3, "  type: s3", "  type: kafka", 1),
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/connectors", strings.NewReader(body))
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid declaration accepted: %d %s", rec.Code, rec.Body.String())
		}
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))

	// Create via client; unknown field decode is strict.
	decl := client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       "docs-s3",
		Source: client.ConnectorSource{
			Type:              "s3",
			Endpoint:          "http://127.0.0.1:1",
			PathStyle:         true,
			AllowInsecureHTTP: true,
			Bucket:            "raw",
			Prefix:            "inbox/",
			Credentials: &client.ConnectorS3Credentials{
				AccessKeyID:     &client.ConnectorSecretRef{SecretRef: "s3-access"},
				SecretAccessKey: &client.ConnectorSecretRef{SecretRef: "s3-secret"},
			},
		},
		Target:   client.ConnectorTarget{Repository: "docs", Branch: "master", PathPrefix: "data"},
		Schedule: &client.ConnectorSchedule{Mode: "interval", Interval: "5m"},
	}
	info, err := c.CreateConnector(decl)
	if err != nil {
		t.Fatalf("create connector: %v", err)
	}
	if info.Name != "docs-s3" || info.Version != 1 || info.SourceType != "s3" || !info.Enabled || info.Paused {
		t.Fatalf("created info = %+v", info)
	}
	if info.Definition.Target.ManifestPath != ".sandman/connector-manifest.json" {
		t.Fatalf("manifestPath default = %q", info.Definition.Target.ManifestPath)
	}

	list, err := c.ListConnectors()
	if err != nil || list.SchemaVersion != 1 || len(list.Connectors) != 1 {
		t.Fatalf("list connectors = %+v err=%v", list, err)
	}
	inspect, err := c.InspectConnector("docs-s3")
	if err != nil || inspect.SpecHash != info.SpecHash || inspect.Definition.Source.Type != "s3" {
		t.Fatalf("inspect = %+v err=%v", inspect, err)
	}

	// Status reports secret resolution outcomes without values.
	st, err := c.ConnectorStatus("docs-s3")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if st.State != "idle" || st.Enabled != true || len(st.Secrets) != 2 {
		t.Fatalf("status = %+v", st)
	}
	for _, sec := range st.Secrets {
		if !sec.Resolved || sec.Outcome != "resolved" {
			t.Fatalf("secret status = %+v", sec)
		}
	}
	rawStatus, _ := json.Marshal(st)
	if strings.Contains(string(rawStatus), accessSentinel) || strings.Contains(string(rawStatus), opaqueSentinel) {
		t.Fatalf("status leaked secret material: %s", rawStatus)
	}

	// Run without adapter fails cleanly and records durable history (no secret values).
	run, err := c.RunConnector("docs-s3", client.ConnectorRunRequest{IdempotencyKey: "manual-1"})
	if err != nil {
		t.Fatalf("run connector: %v", err)
	}
	if run.SchemaVersion != 1 || run.Connector != "docs-s3" || run.State != "failed" || run.Error == nil {
		t.Fatalf("run = %+v", run)
	}
	if run.Error.Code != "source_unreachable" {
		t.Fatalf("run error code = %q (%s)", run.Error.Code, run.Error.Message)
	}
	rawRun, _ := json.Marshal(run)
	if strings.Contains(string(rawRun), accessSentinel) || strings.Contains(string(rawRun), opaqueSentinel) {
		t.Fatalf("run leaked secret material: %s", rawRun)
	}
	again, err := c.RunConnector("docs-s3", client.ConnectorRunRequest{IdempotencyKey: "manual-1"})
	if err != nil || again.RunID != run.RunID {
		t.Fatalf("idempotent run = %+v err=%v", again, err)
	}
	runs, err := c.ConnectorRuns("docs-s3", 10)
	if err != nil || len(runs.Runs) != 1 || runs.Runs[0].RunID != run.RunID {
		t.Fatalf("runs = %+v err=%v", runs, err)
	}
	oneRun, err := c.ConnectorRun("docs-s3", run.RunID)
	if err != nil || oneRun.RunID != run.RunID {
		t.Fatalf("run record = %+v err=%v", oneRun, err)
	}
	st, _ = c.ConnectorStatus("docs-s3")
	if st.State != "error" || st.LastError == nil || st.LastError.Code != "source_unreachable" || st.LastFailureRunID != run.RunID {
		t.Fatalf("status after failed run = %+v", st)
	}

	// Delete one referenced secret: status reports missing secret, run fails secret_missing.
	if err := c.DeleteSecret("s3-secret"); err != nil {
		t.Fatalf("delete secret: %v", err)
	}
	st, _ = c.ConnectorStatus("docs-s3")
	if len(st.Secrets) != 2 || st.Secrets[1].Resolved || st.Secrets[1].Outcome != "secret_missing" {
		t.Fatalf("status after secret delete = %+v", st.Secrets)
	}
	rawStatus, _ = json.Marshal(st)
	if strings.Contains(string(rawStatus), accessSentinel) || strings.Contains(string(rawStatus), opaqueSentinel) {
		t.Fatalf("status leaked secret material after delete")
	}
	run2, err := c.RunConnector("docs-s3", client.ConnectorRunRequest{})
	if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "secret_missing" {
		t.Fatalf("run with missing secret = %+v err=%v", run2, err)
	}

	// Update archives version 2; idempotency key replay returns it and conflicts refuse.
	decl.Description = "updated"
	info2, err := c.UpdateConnector("docs-s3", decl, "upd-1")
	if err != nil || info2.Version != 2 || info2.Description != "updated" {
		t.Fatalf("update = %+v err=%v", info2, err)
	}
	info2b, err := c.UpdateConnector("docs-s3", decl, "upd-1")
	if err != nil || info2b.Version != 2 {
		t.Fatalf("idempotent update = %+v err=%v", info2b, err)
	}
	decl.Description = "changed again"
	_, err = c.UpdateConnector("docs-s3", decl, "upd-1")
	var apiErr *client.Error
	if !errorsAs(err, &apiErr) || apiErr.Status != http.StatusConflict || !strings.Contains(apiErr.Message, "idempotency_conflict") {
		t.Fatalf("conflicting update err = %v", err)
	}

	// Pause/resume and reset confirmation/success.
	if _, err := c.PauseConnector("docs-s3"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	st, _ = c.ConnectorStatus("docs-s3")
	if st.State != "paused" || !st.Paused {
		t.Fatalf("paused status = %+v", st)
	}
	if _, err := c.RunConnector("docs-s3", client.ConnectorRunRequest{}); err == nil || !strings.Contains(err.Error(), "connector_paused") {
		t.Fatalf("run while paused err = %v", err)
	}
	if _, err := c.ResumeConnector("docs-s3"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if _, err := c.ResetConnectorCheckpoint("docs-s3", false); err == nil || !strings.Contains(err.Error(), "invalid_request") {
		t.Fatalf("reset without confirm err = %v", err)
	}
	if st, err := c.ResetConnectorCheckpoint("docs-s3", true); err != nil || st.Checkpoint.CommittedHead != "" {
		t.Fatalf("reset = %+v err=%v", st, err)
	}
	if err := c.DeleteConnector("docs-s3"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := c.InspectConnector("docs-s3"); err == nil {
		t.Fatal("inspect after delete succeeded")
	} else if apiErr == nil || !errorsAs(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("inspect after delete err = %v", err)
	}

	// Audit trail recorded mutations without bodies or secret values.
	auditPath := filepath.Join(state, "audit", "mutations.jsonl")
	auditBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	audit := string(auditBytes)
	if !strings.Contains(audit, "connectors.create") || !strings.Contains(audit, "connectors.run") || !strings.Contains(audit, "connectors.delete") {
		t.Fatalf("audit missing connector mutations: %s", audit)
	}
	if strings.Contains(audit, accessSentinel) || strings.Contains(audit, opaqueSentinel) {
		t.Fatalf("audit leaked secret material")
	}
}

func errorsAs(err error, target any) bool {
	if err == nil {
		return false
	}
	return errors.As(err, target)
}
