package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

const cliConnectorYAML = `apiVersion: sandman.connectors/v1
kind: Connector
name: cli-s3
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
`

func TestConnectorValidateCLILocal(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.yaml")
	if err := os.WriteFile(good, []byte(cliConnectorYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLICommand(t, newConnectorValidateCmd(), "--json", good)
	if err != nil {
		t.Fatalf("validate good: %v out=%s", err, out)
	}
	var rep client.ConnectorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decode report: %v out=%s", err, out)
	}
	if !rep.Valid || rep.Name != "cli-s3" || rep.SourceType != "s3" || rep.SpecHash == "" || rep.SourceIdentityHash == "" {
		t.Fatalf("valid report = %+v", rep)
	}

	badDoc := strings.Replace(cliConnectorYAML, "    accessKeyId:\n      secretRef: s3-access", "    accessKeyId: literal-secret", 1)
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte(badDoc), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runCLICommand(t, newConnectorValidateCmd(), "--json", bad)
	if err == nil {
		t.Fatalf("validate bad succeeded: %s", out)
	}
	if !strings.Contains(out, `"valid": false`) || !strings.Contains(out, `"code": "secret_value"`) {
		t.Fatalf("bad validation report = %s", out)
	}
	if strings.Contains(out, "literal-secret") {
		t.Fatalf("validation report echoed literal secret: %s", out)
	}
	// Human validate reports diagnostics on stderr; runCLICommand captures stdout only, so use the report path.
	if _, err := runCLICommand(t, newConnectorValidateCmd(), bad); err == nil {
		t.Fatal("human validate bad succeeded")
	}
}

func TestConnectorCLICreateListStatusRun(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	dir := t.TempDir()
	file := filepath.Join(dir, "connector.yaml")
	if err := os.WriteFile(file, []byte(cliConnectorYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	info := client.ConnectorInfo{
		SchemaVersion:      1,
		Name:               "cli-s3",
		Version:            1,
		SourceType:         "s3",
		SpecHash:           strings.Repeat("a", 64),
		SourceIdentityHash: strings.Repeat("b", 64),
		Enabled:            true,
		Definition: client.Connector{
			APIVersion: client.ConnectorAPIVersion,
			Kind:       client.ConnectorKind,
			Name:       "cli-s3",
			Source:     client.ConnectorSource{Type: "s3"},
			Target:     client.ConnectorTarget{Repository: "docs", Branch: "master"},
			Schedule:   &client.ConnectorSchedule{Mode: "manual", Timezone: "UTC"},
		},
	}
	status := client.ConnectorStatus{
		SchemaVersion: 1,
		Name:          "cli-s3",
		Enabled:       true,
		State:         "idle",
		Version:       1,
		SourceType:    "s3",
		Target:        client.ConnectorTarget{Repository: "docs", Branch: "master"},
		Secrets: []client.ConnectorSecretStatus{
			{Name: "s3-access", Field: "source.credentials.accessKeyId", Resolved: true, Outcome: "resolved"},
			{Name: "s3-secret", Field: "source.credentials.secretAccessKey", Resolved: true, Outcome: "resolved"},
		},
	}
	run := client.ConnectorRun{
		SchemaVersion: 1, RunID: "run-1", Connector: "cli-s3", Trigger: "manual",
		State: "failed", Error: &client.ConnectorRunError{Code: "secret_missing", Message: "secret \"s3-secret\" is unavailable"},
	}
	var (
		createdBody client.Connector
		paused      bool
		lastPath    string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		lastPath = r.Method + " " + r.URL.Path
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/connectors":
			_ = json.NewDecoder(r.Body).Decode(&createdBody)
			_ = json.NewEncoder(w).Encode(info)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/connectors":
			_ = json.NewEncoder(w).Encode(client.ConnectorList{SchemaVersion: 1, Connectors: []client.ConnectorInfo{info}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/connectors/cli-s3/status":
			_ = json.NewEncoder(w).Encode(status)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/connectors/cli-s3/run":
			_ = json.NewEncoder(w).Encode(run)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/connectors/cli-s3/pause":
			paused = true
			info.Paused = true
			info.Enabled = false
			_ = json.NewEncoder(w).Encode(info)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/connectors/cli-s3":
			_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr = strings.TrimPrefix(srv.URL, "http://")

	out, err := runCLICommand(t, newConnectorCreateCmd(), "--json", file)
	if err != nil {
		t.Fatalf("create: %v out=%s", err, out)
	}
	if createdBody.Name != "cli-s3" || createdBody.Source.Credentials.AccessKeyID.SecretRef != "s3-access" {
		t.Fatalf("create request body = %+v", createdBody)
	}
	if !strings.Contains(out, `"schemaVersion": 1`) || !strings.Contains(out, `"name": "cli-s3"`) {
		t.Fatalf("create output = %s", out)
	}
	out, err = runCLICommand(t, newConnectorListCmd(), "--json")
	if err != nil || !strings.Contains(out, `"connectors"`) || !strings.Contains(out, `"cli-s3"`) {
		t.Fatalf("list: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newConnectorStatusCmd(), "cli-s3")
	if err != nil || !strings.Contains(out, "state=idle") || !strings.Contains(out, "secret s3-secret") {
		t.Fatalf("status: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newConnectorStatusCmd(), "--json", "cli-s3")
	if err != nil || !strings.Contains(out, `"secrets"`) {
		t.Fatalf("status json: %v out=%s", err, out)
	}
	// Failed run prints the run document then reports a nonzero error.
	out, err = runCLICommand(t, newConnectorRunCmd(), "--json", "cli-s3")
	if err == nil || !strings.Contains(out, `"code": "secret_missing"`) {
		t.Fatalf("run failed output: %v out=%s", err, out)
	}
	if _, err := runCLICommand(t, newConnectorResetCheckpointCmd(), "cli-s3"); err == nil {
		t.Fatal("reset without --confirm succeeded")
	}
	out, err = runCLICommand(t, newConnectorPauseCmd(), "--json", "cli-s3")
	if err != nil || !paused || !strings.Contains(out, `"paused": true`) {
		t.Fatalf("pause: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newConnectorDeleteCmd(), "--json", "cli-s3")
	if err != nil || !strings.Contains(out, `"ok": "true"`) || lastPath != "DELETE /api/v1/connectors/cli-s3" {
		t.Fatalf("delete: %v out=%s last=%s", err, out, lastPath)
	}
}
