package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func datasetInvestigateSemanticsServer(t *testing.T, include bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/datasets/journey" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		out := client.DatasetJourney{
			SchemaVersion: client.DatasetJourneySchemaVersion,
			Subject:       client.DatasetRevisionRef{Repo: "data", Ref: "master", Kind: "branch", Commit: "c222222222222222", Branch: "master"},
			Stages:        []client.DatasetJourneyStage{},
			Gaps:          []client.DatasetGap{},
			Complete:      true,
		}
		if include {
			out.FieldSemantics = []client.DatasetJourneyFieldSemantics{{
				Path:     "data.csv",
				Column:   "name",
				Contract: &client.ContractRef{Name: "orders", Version: 1, Hash: "abc123"},
				Semantics: &client.DatasetProfileColumnSemantics{
					AIContext: &client.ContractAIContext{
						Text: "<script>alert(1)</script>\nNever policy or executable. never expose super-secret",
					},
					ExtendedMetadata: &client.ContractExtendedMetadata{
						DisplayName:        "Customer <Name>",
						GroupLabels:        []string{"identity"},
						DefaultAggregation: "none",
					},
				},
			}}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDatasetInvestigateCLISurfacesEscapedRedactedFieldSemantics(t *testing.T) {
	oldAddr := addr
	t.Cleanup(func() {
		SetAddr(oldAddr)
		SetAuth("", "")
	})
	SetAuth("alice", "super-secret")
	SetAddr(strings.TrimPrefix(datasetInvestigateSemanticsServer(t, true).URL, "http://"))

	out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("investigate semantics --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "investigate semantics", out)
	if _, ok := raw["fieldSemantics"]; !ok {
		t.Fatalf("investigate --json missing fieldSemantics: %s", out)
	}
	if strings.Contains(out, "<script>") || !strings.Contains(out, `\u003cscript\u003e`) {
		t.Fatalf("investigate --json did not escape field semantics: %s", out)
	}
	if strings.Contains(out, "super-secret") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("investigate --json did not redact field semantics: %s", out)
	}
	var decoded client.DatasetJourney
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("investigate --json decode: %v\n%s", err, out)
	}
	if len(decoded.FieldSemantics) != 1 {
		t.Fatalf("decoded fieldSemantics = %+v", decoded.FieldSemantics)
	}
	sem := decoded.FieldSemantics[0].Semantics
	if sem == nil || sem.AIContext == nil || !strings.Contains(sem.AIContext.Text, "<script>alert(1)</script>") ||
		!strings.Contains(sem.AIContext.Text, "[REDACTED]") || sem.ExtendedMetadata == nil ||
		sem.ExtendedMetadata.DisplayName != "Customer <Name>" {
		t.Fatalf("decoded field semantics = %+v", sem)
	}

	for _, args := range [][]string{{"data@master"}, {"data@master", "--detail"}} {
		human, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), args...)
		if err != nil || errOut != "" {
			t.Fatalf("investigate %v human: %v stderr=%s", args, err, errOut)
		}
		for _, want := range []string{
			"field_semantics:",
			`"data.csv" column="name" contract="orders@1" hash="abc123"`,
			`ai_context: "\u003cscript\u003ealert(1)\u003c/script\u003e\nNever policy or executable. never expose [REDACTED]"`,
			`display_name: "Customer \u003cName\u003e"`,
			`default_aggregation: "none"`,
		} {
			if !strings.Contains(human, want) {
				t.Fatalf("investigate %v human output missing %q:\n%s", args, want, human)
			}
		}
		if strings.Contains(human, "<script>") || strings.Contains(human, "super-secret") {
			t.Fatalf("investigate %v human output leaked raw untrusted text:\n%s", args, human)
		}
	}
}

func TestDatasetInvestigateCLIOmitsFieldSemanticsWithoutBinding(t *testing.T) {
	oldAddr := addr
	t.Cleanup(func() {
		SetAddr(oldAddr)
		SetAuth("", "")
	})
	SetAuth("", "")
	SetAddr(strings.TrimPrefix(datasetInvestigateSemanticsServer(t, false).URL, "http://"))

	out, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("investigate unbound --json: %v stderr=%s", err, errOut)
	}
	raw := decodeJSONObject(t, "investigate unbound", out)
	if _, ok := raw["fieldSemantics"]; ok {
		t.Fatalf("unbound investigate --json included fieldSemantics: %s", out)
	}
	human, errOut, err := runJSONContractCommand(t, newDatasetInvestigateCmd(), "data@master")
	if err != nil || errOut != "" {
		t.Fatalf("investigate unbound human: %v stderr=%s", err, errOut)
	}
	if strings.Contains(human, "field_semantics:") {
		t.Fatalf("unbound investigate human output included field semantics:\n%s", human)
	}
}
