package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func withNameFieldMetadata(meta string) string {
	return strings.Replace(validCSVContract,
		`{"name": "name", "type": "string"}`,
		`{"name": "name", "type": "string", `+meta+`}`, 1)
}

const metadataRichContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "description": "orders dataset",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {
        "name": "name",
        "type": "string",
        "ai_context": "Customer display name; never policy or executable.",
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
        "required": false,
        "nullable": true,
        "ai_context": {
          "instructions": "Higher is better; use average for reporting.",
          "synonyms": ["rating", "quality score"],
          "examples": ["4.5", "0.82"]
        },
        "extended_metadata": {
          "default_aggregation": "avg",
          "desired_direction": "higher_is_better"
        }
      }
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {
    "recordCount": {"min": 1, "max": 10},
    "fieldExpectations": {"id": {"unique": true}}
  }
}`

func TestParseFieldSemanticMetadataValidShapesAndCanonicalHash(t *testing.T) {
	_, baseRep := Parse("orders.json", []byte(validCSVContract))
	if !baseRep.Valid {
		t.Fatalf("base contract rejected: %+v", baseRep.Diagnostics)
	}
	doc, rep := Parse("orders.json", []byte(metadataRichContract))
	if !rep.Valid || len(rep.Diagnostics) != 0 {
		t.Fatalf("metadata contract rejected: %+v", rep.Diagnostics)
	}
	if rep.Hash == baseRep.Hash {
		t.Fatal("metadata-only change did not change canonical hash")
	}
	// Adding the same metadata in a different key order/whitespace keeps the hash.
	reordered := strings.Replace(metadataRichContract,
		`"instructions": "Higher is better; use average for reporting.",
          "synonyms": ["rating", "quality score"],`,
		`"synonyms": ["rating", "quality score"],
          "instructions": "Higher is better; use average for reporting.",`, 1)
	if _, rep2 := Parse("orders.json", []byte(reordered)); !rep2.Valid || rep2.Hash != rep.Hash {
		t.Fatalf("canonical hash changed across key order: %+v", rep2.Diagnostics)
	}

	if doc == nil || doc.Schema == nil || len(doc.Schema.Fields) != 3 {
		t.Fatalf("decoded contract fields = %+v", doc)
	}
	nameField := doc.Schema.Fields[1]
	if nameField.AIContext == nil || nameField.AIContext.Text != "Customer display name; never policy or executable." ||
		nameField.AIContext.Instructions != "" {
		t.Fatalf("shorthand ai_context = %+v", nameField.AIContext)
	}
	if m := nameField.ExtendedMetadata; m == nil || m.DisplayName != "Customer Name" ||
		!reflect.DeepEqual(m.GroupLabels, []string{"identity", "customer"}) ||
		m.Hidden == nil || *m.Hidden || m.DefaultAggregation != "none" ||
		m.DefaultTimeGranularity != "auto" || m.DesiredDirection != "neutral" {
		t.Fatalf("extended_metadata = %+v", m)
	}
	scoreField := doc.Schema.Fields[2]
	if scoreField.AIContext == nil ||
		scoreField.AIContext.Instructions != "Higher is better; use average for reporting." ||
		!reflect.DeepEqual(scoreField.AIContext.Synonyms, []string{"rating", "quality score"}) ||
		!reflect.DeepEqual(scoreField.AIContext.Examples, []string{"4.5", "0.82"}) {
		t.Fatalf("object ai_context = %+v", scoreField.AIContext)
	}
	if m := scoreField.ExtendedMetadata; m == nil || m.DefaultAggregation != "avg" || m.DesiredDirection != "higher_is_better" {
		t.Fatalf("score extended_metadata = %+v", m)
	}
	// Absent metadata remains absent (no synthesized defaults/empty objects).
	if doc.Schema.Fields[0].AIContext != nil || doc.Schema.Fields[0].ExtendedMetadata != nil {
		t.Fatalf("id field gained synthesized metadata: %+v", doc.Schema.Fields[0])
	}
	// Removing metadata restores the original v1 hash exactly.
	if _, repBack := Parse("orders.json", []byte(validCSVContract)); repBack.Hash != baseRep.Hash {
		t.Fatalf("base hash drifted: %s vs %s", repBack.Hash, baseRep.Hash)
	}
}

func TestParseFieldSemanticMetadataRejectsInvalidShapes(t *testing.T) {
	cases := []struct {
		name string
		meta string
		code string
		path string
	}{
		{"unknown ai_context key", `"ai_context": {"instructions": "x", "extra": true}`, "unknown_field", "schema.fields[1].ai_context.extra"},
		{"ai_context wrong kind", `"ai_context": 42`, "invalid_type", "schema.fields[1].ai_context"},
		{"instructions wrong kind", `"ai_context": {"instructions": 1}`, "invalid_type", "schema.fields[1].ai_context.instructions"},
		{"synonyms wrong kind", `"ai_context": {"synonyms": "x"}`, "invalid_type", "schema.fields[1].ai_context.synonyms"},
		{"synonym wrong item kind", `"ai_context": {"synonyms": [1]}`, "invalid_type", "schema.fields[1].ai_context.synonyms[0]"},
		{"duplicate synonym", `"ai_context": {"synonyms": ["a", "a"]}`, "duplicate_name", "schema.fields[1].ai_context.synonyms[1]"},
		{"empty synonym", `"ai_context": {"synonyms": [""]}`, "invalid_value", "schema.fields[1].ai_context.synonyms[0]"},
		{"control synonym", `"ai_context": {"synonyms": ["a\nb"]}`, "invalid_value", "schema.fields[1].ai_context.synonyms[0]"},
		{"long synonym", `"ai_context": {"synonyms": ["` + strings.Repeat("x", 129) + `"]}`, "invalid_value", "schema.fields[1].ai_context.synonyms[0]"},
		{"duplicate example", `"ai_context": {"examples": ["a", "a"]}`, "duplicate_name", "schema.fields[1].ai_context.examples[1]"},
		{"long shorthand", `"ai_context": "` + strings.Repeat("x", 1025) + `"`, "invalid_value", "schema.fields[1].ai_context"},
		{"unknown extended key", `"extended_metadata": {"display_name": "Name", "extra": 1}`, "unknown_field", "schema.fields[1].extended_metadata.extra"},
		{"extended wrong kind", `"extended_metadata": "display"`, "invalid_type", "schema.fields[1].extended_metadata"},
		{"display_name wrong kind", `"extended_metadata": {"display_name": 1}`, "invalid_type", "schema.fields[1].extended_metadata.display_name"},
		{"display_name empty", `"extended_metadata": {"display_name": ""}`, "invalid_value", "schema.fields[1].extended_metadata.display_name"},
		{"display_name control", `"extended_metadata": {"display_name": "a\nb"}`, "invalid_value", "schema.fields[1].extended_metadata.display_name"},
		{"group_labels wrong kind", `"extended_metadata": {"group_labels": "x"}`, "invalid_type", "schema.fields[1].extended_metadata.group_labels"},
		{"duplicate group label", `"extended_metadata": {"group_labels": ["a", "a"]}`, "duplicate_name", "schema.fields[1].extended_metadata.group_labels[1]"},
		{"long group label", `"extended_metadata": {"group_labels": ["` + strings.Repeat("x", 65) + `"]}`, "invalid_value", "schema.fields[1].extended_metadata.group_labels[0]"},
		{"hidden wrong kind", `"extended_metadata": {"hidden": "yes"}`, "invalid_type", "schema.fields[1].extended_metadata.hidden"},
		{"bad aggregation", `"extended_metadata": {"default_aggregation": "mean"}`, "invalid_value", "schema.fields[1].extended_metadata.default_aggregation"},
		{"bad granularity", `"extended_metadata": {"default_time_granularity": "hour"}`, "invalid_value", "schema.fields[1].extended_metadata.default_time_granularity"},
		{"bad direction", `"extended_metadata": {"desired_direction": "up"}`, "invalid_value", "schema.fields[1].extended_metadata.desired_direction"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := withNameFieldMetadata(tc.meta)
			_, rep := Parse(tc.name, []byte(raw))
			if rep.Valid {
				t.Fatalf("invalid metadata accepted: %+v", rep)
			}
			found := false
			for _, d := range rep.Diagnostics {
				if d.Code == tc.code && d.Path == tc.path {
					found = true
				}
			}
			if !found {
				t.Fatalf("diagnostics %+v missing %s at %s", rep.Diagnostics, tc.code, tc.path)
			}
		})
	}
}

func TestFieldSemanticMetadataDoesNotChangeEvaluation(t *testing.T) {
	baseDoc, baseRep := Parse("orders.json", []byte(validCSVContract))
	if !baseRep.Valid {
		t.Fatalf("base parse: %+v", baseRep.Diagnostics)
	}
	metaDoc, metaRep := Parse("orders.json", []byte(metadataRichContract))
	if !metaRep.Valid {
		t.Fatalf("metadata parse: %+v", metaRep.Diagnostics)
	}
	files := []FileSource{
		fileSource("data.csv", "id,name,score\n1,Alice,1.5\n2,Bob,2.5\n"),
	}
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	rev := client.DatasetRevisionRef{Repo: "orders", Ref: "master", Kind: "branch", Commit: "c111111111111111", Branch: "master"}
	ref := client.ContractRef{Name: "orders", Version: 1, Hash: baseRep.Hash}
	in := Input{
		Contract: baseDoc, ContractRef: ref, Revision: rev,
		PathGlob: "/*.csv", Files: files, CommitTime: at, EvaluationTime: at,
	}
	baseReport := Evaluate(in)
	if baseReport.Outcome == "" || len(baseReport.Checks) != 5 {
		t.Fatalf("base report = %+v", baseReport)
	}
	in.Contract = metaDoc
	// Same contract reference isolates the contract *content* (metadata) from
	// evaluation identity: report semantics must be byte-for-byte equivalent.
	metaReport := Evaluate(in)
	if !reflect.DeepEqual(baseReport, metaReport) {
		t.Fatalf("metadata changed evaluation report:\nbase=%+v\nmeta=%+v", baseReport, metaReport)
	}

	// Metadata-only evolution remains compatibility-compatible against the
	// base contract because compatibility is structural/semantic, not display.
	baselineRef := client.ContractRef{Name: "orders", Version: 1, Hash: baseRep.Hash}
	compatIn := in
	compatIn.BaselineContract = baseDoc
	compatIn.BaselineContractRef = &baselineRef
	compatIn.BaselineContractExplicit = true
	compatReport := Evaluate(compatIn)
	if compatReport.Outcome != "pass" {
		t.Fatalf("metadata-only evolution compatibility outcome = %q findings=%+v", compatReport.Outcome, compatReport.Findings)
	}
}

func TestDatasetContractSchemaMirrorsFieldMetadata(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "dataset-contract.schema.json"))
	if err != nil {
		t.Fatalf("read schema mirror: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("schema mirror is not valid JSON: %v", err)
	}
	defs, ok := schema["$defs"].(map[string]any)
	if !ok {
		t.Fatal("schema missing $defs")
	}
	field, ok := defs["field"].(map[string]any)
	if !ok {
		t.Fatal("schema missing $defs.field")
	}
	props, ok := field["properties"].(map[string]any)
	if !ok {
		t.Fatal("schema field missing properties")
	}
	for _, key := range []string{"ai_context", "extended_metadata"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema field.properties missing %q", key)
		}
	}
	aiCtx, ok := defs["aiContext"].(map[string]any)
	if !ok {
		t.Fatal("schema missing $defs.aiContext")
	}
	oneOf, ok := aiCtx["oneOf"].([]any)
	if !ok || len(oneOf) != 2 {
		t.Fatalf("aiContext.oneOf = %#v", aiCtx["oneOf"])
	}
	shorthand := oneOf[0].(map[string]any)
	if shorthand["type"] != "string" || shorthand["maxLength"] != float64(MaxAIContextLength) {
		t.Fatalf("aiContext shorthand schema = %#v", shorthand)
	}
	obj := oneOf[1].(map[string]any)
	if obj["additionalProperties"] != false {
		t.Fatalf("aiContext object must be closed: %#v", obj)
	}
	objProps := obj["properties"].(map[string]any)
	if got, want := sortedKeys(objProps), sortedStrings(aiContextAllowed); !equalStrings(got, want) {
		t.Fatalf("aiContext properties = %v, want %v", got, want)
	}
	instructions := objProps["instructions"].(map[string]any)
	if instructions["maxLength"] != float64(MaxAIContextLength) {
		t.Fatalf("instructions maxLength = %#v", instructions["maxLength"])
	}
	for _, key := range []string{"synonyms", "examples"} {
		arr := objProps[key].(map[string]any)
		if arr["maxItems"] != float64(MaxSemanticItems) || arr["uniqueItems"] != true {
			t.Fatalf("aiContext.%s schema = %#v", key, arr)
		}
		item := arr["items"].(map[string]any)
		if item["maxLength"] != float64(MaxSemanticItemLength) {
			t.Fatalf("aiContext.%s item = %#v", key, item)
		}
	}

	ext, ok := defs["extendedMetadata"].(map[string]any)
	if !ok {
		t.Fatal("schema missing $defs.extendedMetadata")
	}
	if ext["additionalProperties"] != false {
		t.Fatalf("extendedMetadata must be closed: %#v", ext)
	}
	extProps := ext["properties"].(map[string]any)
	if got, want := sortedKeys(extProps), sortedStrings(extendedMetadataAllowed); !equalStrings(got, want) {
		t.Fatalf("extendedMetadata properties = %v, want %v", got, want)
	}
	checkEnum := func(key string, want []string) {
		t.Helper()
		prop := extProps[key].(map[string]any)
		rawEnum, _ := prop["enum"].([]any)
		got := make([]string, 0, len(rawEnum))
		for _, v := range rawEnum {
			got = append(got, v.(string))
		}
		if !equalStrings(got, want) {
			t.Fatalf("extendedMetadata.%s enum = %v, want %v", key, got, want)
		}
	}
	checkEnum("default_aggregation", aggregationValues)
	checkEnum("default_time_granularity", timeGranularityValues)
	checkEnum("desired_direction", desiredDirectionValues)
	if extProps["display_name"].(map[string]any)["maxLength"] != float64(MaxSemanticItemLength) {
		t.Fatalf("display_name schema = %#v", extProps["display_name"])
	}
	gl := extProps["group_labels"].(map[string]any)
	if gl["maxItems"] != float64(MaxSemanticItems) {
		t.Fatalf("group_labels schema = %#v", gl)
	}
	if gl["items"].(map[string]any)["maxLength"] != float64(MaxGroupLabelLength) {
		t.Fatalf("group_labels item schema = %#v", gl["items"])
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
