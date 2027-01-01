package dataset

import (
	"encoding/json"
	"testing"

	"sandman/client"
)

func TestProfileContractBindingSelection(t *testing.T) {
	bindings := []client.ContractBinding{
		{ID: "csv", Contract: "orders@1", Selector: client.ContractSelector{PathGlob: "/*.csv"}},
		{ID: "nested", Contract: "nested@1", Selector: client.ContractSelector{PathGlob: "/nested/*.csv"}},
	}
	if got := ProfileContractBinding(bindings, "data.csv"); got == nil || got.ID != "csv" {
		t.Fatalf("data.csv binding = %+v", got)
	}
	if got := ProfileContractBinding(bindings, "nested/data.csv"); got == nil || got.ID != "nested" {
		t.Fatalf("nested/data.csv binding = %+v", got)
	}
	if got := ProfileContractBinding(bindings, "data.tsv"); got != nil {
		t.Fatalf("data.tsv binding = %+v", got)
	}
	if got := ProfileContractBinding(bindings, ""); got != nil {
		t.Fatalf("empty path binding = %+v", got)
	}
	// First matching binding in list order wins.
	overlap := []client.ContractBinding{
		{ID: "first", Contract: "first@1", Selector: client.ContractSelector{PathGlob: "/*"}},
		{ID: "second", Contract: "second@1", Selector: client.ContractSelector{PathGlob: "/*.csv"}},
	}
	if got := ProfileContractBinding(overlap, "data.csv"); got == nil || got.ID != "first" {
		t.Fatalf("overlapping binding = %+v", got)
	}
}

func TestApplyProfileContractSemanticsMetadataParity(t *testing.T) {
	table := client.DatasetProfileTable{
		Path:      "data.csv",
		Size:      12,
		BytesRead: 8,
		RowsRead:  1,
		Columns: []client.DatasetProfileColumn{
			{Name: "id", Type: "integer", MissingCount: 0, Distinct: 1},
			{Name: "name", Type: "string", MissingCount: 0, Distinct: 1},
			{Name: "plain", Type: "string", MissingCount: 0, Distinct: 1},
			{Name: "notes", Type: "string", MissingCount: 0, Distinct: 1},
		},
	}
	rec := client.ContractRecord{Name: "orders", Version: 2, Hash: "abc123"}
	doc := &client.DatasetContract{
		Name: "orders",
		Schema: &client.ContractSchema{Fields: []client.ContractField{
			{Name: "id", Type: client.ContractFieldType{Type: "int64"}},
			{
				Name: "name",
				Type: client.ContractFieldType{Type: "string"},
				AIContext: &client.ContractAIContext{
					Text: "Customer name",
				},
				ExtendedMetadata: &client.ContractExtendedMetadata{
					DisplayName:        "Customer Name",
					GroupLabels:        []string{"identity"},
					DefaultAggregation: "none",
				},
			},
			{Name: "plain", Type: client.ContractFieldType{Type: "string"}},
		}},
	}
	ApplyProfileContractSemantics(&table, rec, doc)
	body, err := json.Marshal(table)
	if err != nil {
		t.Fatalf("marshal table: %v", err)
	}
	const want = `{"path":"data.csv","size":12,"bytesRead":8,"rowsRead":1,"truncated":false,"contract":{"name":"orders","version":2,"hash":"abc123"},"columns":[{"name":"id","type":"integer","missingCount":0,"distinctCount":1},{"name":"name","type":"string","missingCount":0,"distinctCount":1,"semantics":{"aiContext":"Customer name","extendedMetadata":{"display_name":"Customer Name","group_labels":["identity"],"default_aggregation":"none"}}},{"name":"plain","type":"string","missingCount":0,"distinctCount":1},{"name":"notes","type":"string","missingCount":0,"distinctCount":1}]}`
	if string(body) != want {
		t.Fatalf("projected table JSON mismatch:\n got %s\nwant %s", body, want)
	}
}
