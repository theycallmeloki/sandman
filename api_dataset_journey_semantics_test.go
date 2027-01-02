package main

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

func TestDatasetJourneySurfacesBoundContractFieldSemantics(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := contractTestHandler(d)
	datasetTestCommit(t, d, "data", "master", map[string]string{
		"data.csv":  "id,name\n1,Alice\n",
		"other.tsv": "id\tname\n1\tAlice\n",
	}, nil, nil)
	path := "/api/v1/datasets/journey?repo=data&ref=master"

	code, baselineBody := ctDo(t, h, "GET", path, "")
	if code != http.StatusOK {
		t.Fatalf("baseline journey status = %d body=%s", code, baselineBody)
	}
	if strings.Contains(string(baselineBody), `"fieldSemantics"`) {
		t.Fatalf("unbound journey unexpectedly included fieldSemantics: %s", baselineBody)
	}
	var baseline client.DatasetJourney
	ctDecode(t, "baseline journey", baselineBody, &baseline)
	if len(baseline.FieldSemantics) != 0 {
		t.Fatalf("unbound journey fieldSemantics = %+v", baseline.FieldSemantics)
	}

	code, body := ctDo(t, h, "PUT", "/api/v1/contracts/orders", profileSemanticsContractDoc())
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

	code, body = ctDo(t, h, "GET", path, "")
	if code != http.StatusOK {
		t.Fatalf("bound journey status = %d body=%s", code, body)
	}
	// Metadata is untrusted text and must be escaped in the JSON response.
	if strings.Contains(string(body), "<script>") || !strings.Contains(string(body), `\u003cscript\u003e`) {
		t.Fatalf("journey response did not escape untrusted metadata: %s", body)
	}
	var out client.DatasetJourney
	ctDecode(t, "bound journey", body, &out)
	if len(out.FieldSemantics) != 1 {
		t.Fatalf("fieldSemantics = %+v, want exactly one matching column", out.FieldSemantics)
	}
	item := out.FieldSemantics[0]
	if item.Path != "data.csv" || item.Column != "name" {
		t.Fatalf("fieldSemantics path/column = %+v", item)
	}
	if item.Contract == nil || item.Contract.Name != rec.Name || item.Contract.Version != rec.Version || item.Contract.Hash != rec.Hash {
		t.Fatalf("fieldSemantics contract = %+v, want %+v", item.Contract, rec)
	}
	sem := item.Semantics
	if sem == nil || sem.AIContext == nil || sem.AIContext.Text != "<script>alert(1)</script>\nNever policy or executable." ||
		sem.ExtendedMetadata == nil || sem.ExtendedMetadata.DisplayName != "Customer Name" ||
		sem.ExtendedMetadata.DefaultAggregation != "none" {
		t.Fatalf("fieldSemantics semantics = %+v", sem)
	}

	// Semantic projection is additive and never enters the findings snapshot.
	limits := journeyLimits{JobsLimit: 100, EvaluationsLimit: 20, MaxFiles: 50, MaxRows: 500, MaxBytes: 1048576}
	stripped := out
	stripped.FieldSemantics = nil
	if journeyFindingsSnapshot(&out, limits) != journeyFindingsSnapshot(&stripped, limits) {
		t.Fatal("fieldSemantics altered the investigation findings snapshot")
	}
	if out.Stages[0].Key != client.DatasetJourneyStageDataset || len(out.Stages) != 9 {
		t.Fatalf("stages altered by fieldSemantics: %+v", out.Stages)
	}

	// Repeated bound requests are byte-identical.
	code2, body2 := ctDo(t, h, "GET", path, "")
	if code2 != http.StatusOK || string(body2) != string(body) {
		t.Fatalf("bound journey with semantics not deterministic: %d", code2)
	}

	// Without the binding, field semantics are omitted and existing journey
	// fields match the pre-binding baseline exactly.
	code, body = ctDo(t, h, "DELETE", "/api/v1/contracts/bindings/orders-csv", "")
	if code != http.StatusOK {
		t.Fatalf("delete binding status = %d body=%s", code, body)
	}
	code, body = ctDo(t, h, "GET", path, "")
	if code != http.StatusOK {
		t.Fatalf("unbound journey status = %d body=%s", code, body)
	}
	var plain client.DatasetJourney
	ctDecode(t, "unbound journey", body, &plain)
	if len(plain.FieldSemantics) != 0 || strings.Contains(string(body), `"fieldSemantics"`) {
		t.Fatalf("unbound journey gained field semantics: %s", body)
	}
	if string(body) != string(baselineBody) {
		t.Fatalf("unbound journey changed existing fields:\nbaseline=%s\nbound-deleted=%s", baselineBody, body)
	}
	if !reflect.DeepEqual(plain.Stages, baseline.Stages) {
		t.Fatalf("unbound journey stages changed: %+v vs %+v", plain.Stages, baseline.Stages)
	}
}

func TestDatasetJourneyProfileFieldSemanticsParityAcrossTables(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := contractTestHandler(d)
	datasetTestCommit(t, d, "data", "master", map[string]string{
		"data.csv":         "id,name\n1,Alice\n",
		"second.csv":       "id,name\n2,Bob\n",
		"nested/third.csv": "customer_id,email\n3,carol@example.com\n",
		"other.tsv":        "id\tname\n1\tAlice\n",
	}, nil, nil)

	for name, doc := range map[string]string{
		"orders":    profileSemanticsContractDoc(),
		"customers": profileCustomersContractDoc,
	} {
		code, body := ctDo(t, h, "PUT", "/api/v1/contracts/"+name, doc)
		if code != http.StatusOK {
			t.Fatalf("apply contract %s status = %d body=%s", name, code, body)
		}
	}
	for id, binding := range map[string]string{
		"orders-csv":       `{"id":"orders-csv","contract":"orders@1","selector":{"repo":"data","branch":"master","pathGlob":"/*.csv"}}`,
		"customers-nested": `{"id":"customers-nested","contract":"customers@1","selector":{"repo":"data","branch":"master","pathGlob":"/nested/*.csv"}}`,
	} {
		code, body := ctDo(t, h, "PUT", "/api/v1/contracts/bindings/"+id, binding)
		if code != http.StatusOK {
			t.Fatalf("put binding %s status = %d body=%s", id, code, body)
		}
	}

	code, body := ctDo(t, h, "GET", "/api/v1/datasets/profile?repo=data&ref=master", "")
	if code != http.StatusOK {
		t.Fatalf("profile status = %d body=%s", code, body)
	}
	var prof client.DatasetProfile
	ctDecode(t, "profile", body, &prof)

	code, body = ctDo(t, h, "GET", "/api/v1/datasets/journey?repo=data&ref=master", "")
	if code != http.StatusOK {
		t.Fatalf("journey status = %d body=%s", code, body)
	}
	var journey client.DatasetJourney
	ctDecode(t, "journey", body, &journey)

	want := []client.DatasetJourneyFieldSemantics{}
	contractTables := 0
	for _, table := range prof.Tables {
		if table.Contract == nil {
			continue
		}
		contractTables++
		for _, col := range table.Columns {
			if col.Semantics == nil {
				continue
			}
			want = append(want, client.DatasetJourneyFieldSemantics{
				Path:      table.Path,
				Column:    col.Name,
				Contract:  table.Contract,
				Semantics: col.Semantics,
			})
		}
	}
	if contractTables != 3 {
		t.Fatalf("profile contracted tables = %d, want 3 (data.csv, second.csv, nested/third.csv)", contractTables)
	}
	if len(want) != 3 {
		t.Fatalf("expected field semantics entries = %d, want 3", len(want))
	}
	if !reflect.DeepEqual(journey.FieldSemantics, want) {
		t.Fatalf("journey fieldSemantics = %+v, want profile parity %+v", journey.FieldSemantics, want)
	}
	seen := map[string]bool{}
	for _, item := range journey.FieldSemantics {
		if item.Path == "other.tsv" {
			t.Fatalf("unbound table appeared in fieldSemantics: %+v", item)
		}
		if item.Contract == nil {
			t.Fatalf("fieldSemantics missing contract: %+v", item)
		}
		seen[item.Contract.Name] = true
	}
	if !seen["orders"] || !seen["customers"] {
		t.Fatalf("fieldSemantics contracts = %+v, want orders and customers", seen)
	}
}
