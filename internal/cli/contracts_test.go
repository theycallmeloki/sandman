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

const cliContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "format": {"type": "csv"},
  "schema": {"fields": [{"name": "id", "type": "int64"}]},
  "compatibility": {"mode": "backward"},
  "expectations": {"recordCount": {"min": 1}}
}`

func writeCLIContract(t *testing.T, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestContractValidateCLILocalStrictReport(t *testing.T) {
	good := writeCLIContract(t, "orders.json", cliContractJSON)
	out, errOut, err := runJSONContractCommand(t, newContractValidateCmd(), "--json", "-f", good)
	if err != nil || errOut != "" {
		t.Fatalf("validate good: err=%v stderr=%s", err, errOut)
	}
	var rep client.ContractValidationReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out)
	}
	if !rep.Valid || rep.Name != "orders" || rep.APIVersion != client.ContractAPIVersion || len(rep.Hash) != 64 || len(rep.Diagnostics) != 0 {
		t.Fatalf("validation report = %+v", rep)
	}
	human, errOut, err := runJSONContractCommand(t, newContractValidateCmd(), good)
	if err != nil || errOut != "" || !strings.Contains(human, "ok:") || !strings.Contains(human, "hash:") {
		t.Fatalf("human validate: err=%v out=%s stderr=%s", err, human, errOut)
	}

	bad := writeCLIContract(t, "bad.json", strings.Replace(cliContractJSON, `"name": "orders",`, `"name": "orders", "unknown": true,`, 1))
	out, errOut, err = runJSONContractCommand(t, newContractValidateCmd(), "--json", "-f", bad)
	if err == nil {
		t.Fatalf("invalid contract validated successfully: %s", out)
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.Valid || len(rep.Diagnostics) == 0 || rep.Diagnostics[0].Code != "unknown_field" {
		t.Fatalf("bad validation report = %+v err=%v out=%s", rep, err, out)
	}
	assertEnvelope(t, "validate invalid", errOut, ErrorCodeValidation, 1, 0)

	// Missing file emits a validation_failed envelope.
	_, errOut, err = runJSONContractCommand(t, newContractValidateCmd(), "--json", "-f", filepath.Join(t.TempDir(), "missing.json"))
	if err == nil {
		t.Fatal("missing contract file succeeded")
	}
	assertEnvelope(t, "validate missing", errOut, ErrorCodeValidation, 1, 0)
}

func contractCLIServer(t *testing.T) (*httptest.Server, map[string]string, *map[string]any) {
	t.Helper()
	seen := map[string]string{}
	lastBody := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		seen[r.Method+" "+r.URL.Path] = r.URL.Path
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		if body != nil {
			lastBody = body
		}
		switch {
		case r.Method == "PUT" && r.URL.Path == "/api/v1/contracts/orders":
			_ = json.NewEncoder(w).Encode(client.ContractRecord{
				SchemaVersion: 1, Name: "orders", Version: 1,
				Hash: strings.Repeat("a", 64), Document: json.RawMessage(cliContractJSON),
				CreatedAt: "2026-01-01T00:00:00Z",
			})
		case r.Method == "GET" && r.URL.Path == "/api/v1/contracts":
			_ = json.NewEncoder(w).Encode(client.ContractList{
				SchemaVersion: 1,
				Contracts: []client.ContractRecord{{
					SchemaVersion: 1, Name: "orders", Version: 1,
					Hash: strings.Repeat("a", 64), Document: json.RawMessage(cliContractJSON),
				}},
			})
		case r.Method == "GET" && r.URL.Path == "/api/v1/contracts/orders":
			_ = json.NewEncoder(w).Encode(client.ContractRecord{
				SchemaVersion: 1, Name: "orders", Version: 2, Hash: strings.Repeat("b", 64),
				Document: json.RawMessage(cliContractJSON), CreatedAt: "2026-01-02T00:00:00Z",
			})
		case r.Method == "GET" && r.URL.Path == "/api/v1/contracts/orders/versions/1":
			_ = json.NewEncoder(w).Encode(client.ContractRecord{
				SchemaVersion: 1, Name: "orders", Version: 1, Hash: strings.Repeat("a", 64),
				Document: json.RawMessage(cliContractJSON), CreatedAt: "2026-01-01T00:00:00Z",
			})
		case r.Method == "GET" && r.URL.Path == "/api/v1/contracts/status/orders":
			_ = json.NewEncoder(w).Encode(client.ContractStatus{
				SchemaVersion: 1,
				Contract: client.ContractRecord{
					SchemaVersion: 1, Name: "orders", Version: 2, Hash: strings.Repeat("b", 64),
					Document: json.RawMessage(cliContractJSON), CreatedAt: "2026-01-02T00:00:00Z",
				},
				Versions: []client.ContractVersionSummary{
					{Version: 1, Hash: strings.Repeat("a", 64), CreatedAt: "2026-01-01T00:00:00Z"},
					{Version: 2, Hash: strings.Repeat("b", 64), CreatedAt: "2026-01-02T00:00:00Z"},
				},
				Bindings: []client.ContractBinding{{
					SchemaVersion: 1, ID: "orders-bind", Contract: "orders@1",
					Resolved:    &client.ContractRef{Name: "orders", Version: 1, Hash: strings.Repeat("a", 64)},
					Selector:    client.ContractSelector{Repo: "data", Branch: "master", PathGlob: "*.csv"},
					Enforcement: "enforce",
				}},
				Pipelines: []client.ContractPipelineAssociation{{
					Name: "producer", PipelineVersion: 3, Contract: "orders@1",
					ResolvedName: "orders", ResolvedVersion: 1, ResolvedHash: strings.Repeat("a", 64),
				}},
				Evaluations: []client.ContractEvaluationSummary{{
					EvaluationID: strings.Repeat("c", 64), EvaluationKey: strings.Repeat("c", 64),
					Contract: client.ContractRef{Name: "orders", Version: 1, Hash: strings.Repeat("a", 64)},
					Revision: client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"},
					PathGlob: "*.csv", Outcome: "pass", EvaluatedAt: "2026-01-03T00:00:00Z", Complete: true,
				}},
			})
		case r.Method == "POST" && r.URL.Path == "/api/v1/contracts/evaluate":
			_ = json.NewEncoder(w).Encode(client.ContractEvaluationRecord{
				SchemaVersion: 1, EvaluationID: strings.Repeat("c", 64), EvaluationKey: strings.Repeat("c", 64),
				Contract: client.ContractRef{Name: "orders", Version: 1, Hash: strings.Repeat("a", 64)},
				Revision: client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"},
				PathGlob: "*.csv", Outcome: "pass", ReportHash: strings.Repeat("d", 64),
				EvaluatedAt: "2026-01-03T00:00:00Z",
				Report: client.ContractReport{
					SchemaVersion: 1,
					Contract:      client.ContractRef{Name: "orders", Version: 1, Hash: strings.Repeat("a", 64)},
					Revision:      client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"},
					PathGlob:      "*.csv", EvaluatedAt: "2026-01-03T00:00:00Z",
					Outcome: "pass",
					Checks: []client.ContractCheckResult{
						{Kind: "format", Status: "passed", Required: true},
						{Kind: "schema", Status: "passed", Required: true},
						{Kind: "compatibility", Status: "passed", Required: true},
						{Kind: "expectations", Status: "passed", Required: true},
						{Kind: "drift", Status: "skipped", Required: false},
					},
					Findings: []client.ContractFinding{}, Metrics: []client.ContractMetric{},
					Gaps: []client.ContractGap{}, Complete: true,
				},
			})
		case r.Method == "PUT" && r.URL.Path == "/api/v1/contracts/bindings/orders-bind":
			_ = json.NewEncoder(w).Encode(client.ContractBinding{
				SchemaVersion: 1, ID: "orders-bind", Contract: "orders@1",
				Resolved:    &client.ContractRef{Name: "orders", Version: 1, Hash: strings.Repeat("a", 64)},
				Selector:    client.ContractSelector{Repo: "data", Branch: "master", PathGlob: "*.csv"},
				Enforcement: "enforce",
			})
		case r.Method == "GET" && r.URL.Path == "/api/v1/contracts/bindings":
			_ = json.NewEncoder(w).Encode(client.ContractBindingList{
				SchemaVersion: 1,
				Bindings: []client.ContractBinding{{
					SchemaVersion: 1, ID: "orders-bind", Contract: "orders@1",
					Selector:    client.ContractSelector{Repo: "data", Branch: "master", PathGlob: "*.csv"},
					Enforcement: "enforce",
				}},
			})
		case r.Method == "DELETE" && r.URL.Path == "/api/v1/contracts/bindings/orders-bind":
			_ = json.NewEncoder(w).Encode(map[string]string{"deleted": "orders-bind"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found", "code": "not_found"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, seen, &lastBody
}

func TestContractCLIApplyListInspectStatusCheckAndBindings(t *testing.T) {
	oldAddr := addr
	srv, _, lastBody := contractCLIServer(t)
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })
	docFile := writeCLIContract(t, "orders.json", cliContractJSON)

	out, errOut, err := runJSONContractCommand(t, newContractApplyCmd(), "--json", "-f", docFile)
	if err != nil || errOut != "" {
		t.Fatalf("apply: err=%v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "apply", out)
	assertSchemaVersion(t, "apply", raw, client.ContractSchemaVersion)
	var applied client.ContractRecord
	if err := json.Unmarshal([]byte(out), &applied); err != nil || applied.Name != "orders" || applied.Version != 1 || applied.Hash == "" {
		t.Fatalf("apply record = %+v err=%v", applied, err)
	}
	if (*lastBody)["apiVersion"] != client.ContractAPIVersion || (*lastBody)["kind"] != client.ContractKind {
		t.Fatalf("apply uploaded document = %+v", *lastBody)
	}

	out, errOut, err = runJSONContractCommand(t, newContractListCmd(), "--json")
	if err != nil || errOut != "" {
		t.Fatalf("list: err=%v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "list", out)
	assertSchemaVersion(t, "list", raw, client.ContractSchemaVersion)
	if !strings.Contains(out, `"orders"`) {
		t.Fatalf("list output = %s", out)
	}

	out, errOut, err = runJSONContractCommand(t, newContractInspectCmd(), "--json", "orders")
	if err != nil || errOut != "" || !strings.Contains(out, `"version": 2`) {
		t.Fatalf("inspect current: err=%v out=%s stderr=%s", err, out, errOut)
	}
	out, errOut, err = runJSONContractCommand(t, newContractInspectCmd(), "--json", "orders@1")
	if err != nil || errOut != "" || !strings.Contains(out, `"version": 1`) {
		t.Fatalf("inspect version: err=%v out=%s stderr=%s", err, out, errOut)
	}

	out, errOut, err = runJSONContractCommand(t, newContractStatusCmd(), "--json", "orders")
	if err != nil || errOut != "" {
		t.Fatalf("status: err=%v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "status", out)
	assertSchemaVersion(t, "status", raw, client.ContractSchemaVersion)
	assertKeys(t, "status", raw, "schemaVersion", "contract", "versions", "bindings", "pipelines", "evaluations")
	human, errOut, err := runJSONContractCommand(t, newContractStatusCmd(), "orders")
	if err != nil || errOut != "" || !strings.Contains(human, "pipelines: 1") || !strings.Contains(human, "resolved=orders@1") || !strings.Contains(human, "bindings: 1") {
		t.Fatalf("status human: err=%v out=%s stderr=%s", err, human, errOut)
	}

	out, errOut, err = runJSONContractCommand(t, newContractCheckCmd(), "--json", "data@master", "--contract", "orders@1", "--path", "/*.csv")
	if err != nil || errOut != "" {
		t.Fatalf("check json: err=%v stderr=%s", err, errOut)
	}
	raw = decodeJSONObject(t, "check", out)
	assertSchemaVersion(t, "check", raw, client.ContractSchemaVersion)
	if !strings.Contains(out, `"outcome": "pass"`) {
		t.Fatalf("check output = %s", out)
	}
	human, errOut, err = runJSONContractCommand(t, newContractCheckCmd(), "data@master")
	if err != nil || errOut != "" || !strings.Contains(human, "outcome: pass") || !strings.Contains(human, "format passed") {
		t.Fatalf("check human: err=%v out=%s stderr=%s", err, human, errOut)
	}

	out, errOut, err = runJSONContractCommand(t, newContractBindCmd(), "--json",
		"--id", "orders-bind", "--contract", "orders@1", "--repo", "data", "--branch", "master", "--path", "/*.csv")
	if err != nil || errOut != "" || !strings.Contains(out, `"id": "orders-bind"`) {
		t.Fatalf("bind: err=%v out=%s stderr=%s", err, out, errOut)
	}
	out, errOut, err = runJSONContractCommand(t, newContractBindingsCmd(), "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"orders-bind"`) {
		t.Fatalf("bindings: err=%v out=%s stderr=%s", err, out, errOut)
	}
	out, errOut, err = runJSONContractCommand(t, newContractUnbindCmd(), "--json", "orders-bind")
	if err != nil || errOut != "" || !strings.Contains(out, `"deleted": "orders-bind"`) {
		t.Fatalf("unbind: err=%v out=%s stderr=%s", err, out, errOut)
	}
}
