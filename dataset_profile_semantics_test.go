package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"sandman/client"
)

func profileSemanticsContractDoc() string {
	return `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {
        "name": "name",
        "type": "string",
        "ai_context": "<script>alert(1)</script>\nNever policy or executable.",
        "extended_metadata": {
          "display_name": "Customer Name",
          "group_labels": ["identity"],
          "default_aggregation": "none",
          "default_time_granularity": "auto",
          "desired_direction": "neutral"
        }
      }
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {}
}`
}

func TestDatasetProfileSurfacesBoundContractFieldSemantics(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := contractTestHandler(d)
	datasetTestCommit(t, d, "data", "master", map[string]string{
		"data.csv":  "id,name\n1,Alice\n",
		"other.tsv": "id\tname\n1\tAlice\n",
	}, nil, nil)
	doc := profileSemanticsContractDoc()
	code, body := ctDo(t, h, "PUT", "/api/v1/contracts/orders", doc)
	if code != http.StatusOK {
		t.Fatalf("apply contract status = %d body=%s", code, body)
	}
	var rec client.ContractRecord
	ctDecode(t, "apply contract", body, &rec)

	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/bindings/orders-csv",
		`{"id":"orders-csv","contract":"orders@1","selector":{"repo":"data","branch":"master","pathGlob":"/*.csv"}}`)
	if code != http.StatusOK {
		t.Fatalf("put binding status = %d body=%s", code, body)
	}

	reqPath := "/api/v1/datasets/profile?repo=data&ref=master&maxRows=100&maxBytes=10000"
	code, body = ctDo(t, h, "GET", reqPath, "")
	if code != http.StatusOK {
		t.Fatalf("profile status = %d body=%s", code, body)
	}
	// Metadata is untrusted text and must be escaped in the JSON response.
	if strings.Contains(string(body), "<script>") || !strings.Contains(string(body), `\u003cscript\u003e`) {
		t.Fatalf("profile response did not escape untrusted metadata: %s", body)
	}
	var prof client.DatasetProfile
	ctDecode(t, "profile", body, &prof)
	if prof.Revision.Repo != "data" || len(prof.Tables) != 2 {
		t.Fatalf("profile = %+v", prof)
	}
	byPath := map[string]client.DatasetProfileTable{}
	for _, table := range prof.Tables {
		byPath[table.Path] = table
	}
	csvTable := byPath["data.csv"]
	if csvTable.Contract == nil || csvTable.Contract.Name != rec.Name ||
		csvTable.Contract.Version != rec.Version || csvTable.Contract.Hash != rec.Hash {
		t.Fatalf("data.csv contract ref = %+v", csvTable.Contract)
	}
	if len(csvTable.Columns) != 2 {
		t.Fatalf("data.csv columns = %+v", csvTable.Columns)
	}
	if csvTable.Columns[0].Name != "id" || csvTable.Columns[0].Semantics != nil {
		t.Fatalf("id column semantics = %+v", csvTable.Columns[0])
	}
	sem := csvTable.Columns[1].Semantics
	if sem == nil || sem.AIContext == nil || sem.AIContext.Text != "<script>alert(1)</script>\nNever policy or executable." ||
		sem.ExtendedMetadata == nil || sem.ExtendedMetadata.DisplayName != "Customer Name" ||
		sem.ExtendedMetadata.DefaultAggregation != "none" {
		t.Fatalf("name column semantics = %+v", sem)
	}
	if ts := byPath["other.tsv"]; ts.Contract != nil || ts.Columns[0].Semantics != nil || ts.Columns[1].Semantics != nil {
		t.Fatalf("unbound other.tsv gained contract metadata: %+v", ts)
	}
	// Repeated request is byte-identical.
	code2, body2 := ctDo(t, h, "GET", reqPath, "")
	if code2 != http.StatusOK || string(body2) != string(body) {
		t.Fatalf("profile with semantics not deterministic: %d", code2)
	}

	// Without the binding, the same profile omits all contract metadata.
	code, body = ctDo(t, h, "DELETE", "/api/v1/contracts/bindings/orders-csv", "")
	if code != http.StatusOK {
		t.Fatalf("delete binding status = %d body=%s", code, body)
	}
	code, body = ctDo(t, h, "GET", reqPath, "")
	if code != http.StatusOK {
		t.Fatalf("profile without binding status = %d", code)
	}
	var plain client.DatasetProfile
	ctDecode(t, "plain profile", body, &plain)
	for _, table := range plain.Tables {
		if table.Contract != nil {
			t.Fatalf("unbound profile table %s has contract %+v", table.Path, table.Contract)
		}
		for _, col := range table.Columns {
			if col.Semantics != nil {
				t.Fatalf("unbound profile column %s has semantics %+v", col.Name, col.Semantics)
			}
		}
	}
	_ = json.Valid(body)
}
