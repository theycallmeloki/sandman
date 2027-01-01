package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"sandman/client"
)

type countingProfileContractStore struct {
	bindings     []client.ContractBinding
	records      map[string]client.ContractRecord
	bindingCalls int
	bindingArgs  []string
	resolveCalls map[string]int
	resolveOrder []string
}

func (s *countingProfileContractStore) BindingsFor(repo, branch, glob string) ([]client.ContractBinding, error) {
	s.bindingCalls++
	s.bindingArgs = append(s.bindingArgs, repo+"|"+branch+"|"+glob)
	return append([]client.ContractBinding(nil), s.bindings...), nil
}

func (s *countingProfileContractStore) Resolve(ref string) (client.ContractRecord, error) {
	if s.resolveCalls == nil {
		s.resolveCalls = map[string]int{}
	}
	s.resolveCalls[ref]++
	s.resolveOrder = append(s.resolveOrder, ref)
	rec, ok := s.records[ref]
	if !ok {
		return client.ContractRecord{}, fmt.Errorf("contract %s not found", ref)
	}
	return rec, nil
}

const profileCustomersContractDoc = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "customers",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "customer_id", "type": "int64"},
      {"name": "email", "type": "string", "extended_metadata": {"display_name": "Email"}}
    ]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {}
}`

func TestAttachProfileContractSemanticsBatchesBindingsAndResolvesDistinctContracts(t *testing.T) {
	store := &countingProfileContractStore{
		bindings: []client.ContractBinding{
			{ID: "orders-csv", Contract: "orders@2", Selector: client.ContractSelector{Repo: "data", Branch: "master", PathGlob: "/*.csv"}},
			{ID: "customers-nested", Contract: "customers@1", Selector: client.ContractSelector{Repo: "data", Branch: "master", PathGlob: "/nested/*.csv"}},
		},
		records: map[string]client.ContractRecord{
			"orders@2": {
				Name: "orders", Version: 2, Hash: "orders-hash",
				Document: json.RawMessage(profileSemanticsContractDoc()),
			},
			"customers@1": {
				Name: "customers", Version: 1, Hash: "customers-hash",
				Document: json.RawMessage(profileCustomersContractDoc),
			},
		},
	}
	prof := client.DatasetProfile{
		Revision: client.DatasetRevisionRef{Repo: "data", Branch: "master"},
		Tables: []client.DatasetProfileTable{
			{Path: "a.csv", Columns: []client.DatasetProfileColumn{{Name: "id"}, {Name: "name"}}},
			{Path: "b.csv", Columns: []client.DatasetProfileColumn{{Name: "id"}, {Name: "name"}}},
			{Path: "nested/c.csv", Columns: []client.DatasetProfileColumn{{Name: "customer_id"}, {Name: "email"}}},
			{Path: "plain.tsv", Columns: []client.DatasetProfileColumn{{Name: "id"}, {Name: "name"}}},
		},
	}
	attachProfileContractSemanticsWith(&prof, store)

	if store.bindingCalls != 1 {
		t.Fatalf("BindingsFor calls = %d, want 1", store.bindingCalls)
	}
	if len(store.bindingArgs) != 1 || store.bindingArgs[0] != "data|master|" {
		t.Fatalf("BindingsFor args = %+v, want repo/branch with empty glob", store.bindingArgs)
	}
	if len(store.resolveOrder) != 2 || store.resolveCalls["orders@2"] != 1 || store.resolveCalls["customers@1"] != 1 {
		t.Fatalf("Resolve calls = %+v order=%v, want each distinct contract once", store.resolveCalls, store.resolveOrder)
	}

	for _, i := range []int{0, 1} {
		table := prof.Tables[i]
		if table.Contract == nil || table.Contract.Name != "orders" || table.Contract.Version != 2 || table.Contract.Hash != "orders-hash" {
			t.Fatalf("%s contract = %+v", table.Path, table.Contract)
		}
		if table.Columns[0].Semantics != nil {
			t.Fatalf("%s id semantics = %+v", table.Path, table.Columns[0].Semantics)
		}
		sem := table.Columns[1].Semantics
		if sem == nil || sem.AIContext == nil || sem.AIContext.Text != "<script>alert(1)</script>\nNever policy or executable." ||
			sem.ExtendedMetadata == nil || sem.ExtendedMetadata.DisplayName != "Customer Name" {
			t.Fatalf("%s name semantics = %+v", table.Path, sem)
		}
	}
	nested := prof.Tables[2]
	if nested.Contract == nil || nested.Contract.Name != "customers" || nested.Contract.Version != 1 || nested.Contract.Hash != "customers-hash" {
		t.Fatalf("nested contract = %+v", nested.Contract)
	}
	if nested.Columns[0].Semantics != nil {
		t.Fatalf("nested customer_id semantics = %+v", nested.Columns[0].Semantics)
	}
	if nested.Columns[1].Semantics == nil || nested.Columns[1].Semantics.ExtendedMetadata == nil ||
		nested.Columns[1].Semantics.ExtendedMetadata.DisplayName != "Email" {
		t.Fatalf("nested email semantics = %+v", nested.Columns[1].Semantics)
	}
	plain := prof.Tables[3]
	if plain.Contract != nil || plain.Columns[0].Semantics != nil || plain.Columns[1].Semantics != nil {
		t.Fatalf("unbound table gained contract metadata: %+v", plain)
	}
}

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
