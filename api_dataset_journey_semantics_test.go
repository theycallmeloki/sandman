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
