package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

const cliSemanticContractJSON = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {
        "name": "name",
        "type": "string",
        "ai_context": "Line one\nLine two <b>",
        "extended_metadata": {
          "display_name": "Customer Name",
          "group_labels": ["identity", "customer"],
          "hidden": false,
          "default_aggregation": "none",
          "default_time_granularity": "auto",
          "desired_direction": "neutral"
        }
      },
      {
        "name": "score",
        "type": "float64",
        "ai_context": {
          "instructions": "Use average.",
          "synonyms": ["rating"],
          "examples": ["4.5"]
        },
        "extended_metadata": {"default_aggregation": "avg", "desired_direction": "higher_is_better"}
      }
    ]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {}
}`

func TestContractInspectHumanSurfacesEscapedFieldSemantics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" && r.URL.Path == "/api/v1/contracts/orders" {
			_ = json.NewEncoder(w).Encode(client.ContractRecord{
				SchemaVersion: 1, Name: "orders", Version: 1,
				Hash: strings.Repeat("a", 64), Document: json.RawMessage(cliSemanticContractJSON),
				CreatedAt: "2026-01-01T00:00:00Z",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found", "code": "not_found"})
	}))
	t.Cleanup(srv.Close)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() { SetAddr(oldAddr) })

	out, errOut, err := runJSONContractCommand(t, newContractInspectCmd(), "orders")
	if err != nil || errOut != "" {
		t.Fatalf("inspect human: err=%v stderr=%s", err, errOut)
	}
	for _, want := range []string{
		"field semantics:",
		`"name":`,
		`ai_context: "Line one\nLine two \u003cb\u003e"`,
		`display_name: "Customer Name"`,
		`group_labels: ["identity","customer"]`,
		`hidden: false`,
		`default_aggregation: "none"`,
		`default_time_granularity: "auto"`,
		`desired_direction: "neutral"`,
		`instructions: "Use average."`,
		`synonyms: ["rating"]`,
		`examples: ["4.5"]`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("inspect human output missing %q:\n%s", want, out)
		}
	}
	// JSON inspect still returns the raw record document including metadata.
	jsonOut, errOut, err := runJSONContractCommand(t, newContractInspectCmd(), "--json", "orders")
	if err != nil || errOut != "" {
		t.Fatalf("inspect json: err=%v stderr=%s", err, errOut)
	}
	if !strings.Contains(jsonOut, `"ai_context"`) || !strings.Contains(jsonOut, `"extended_metadata"`) {
		t.Fatalf("inspect JSON output missing metadata: %s", jsonOut)
	}
}
