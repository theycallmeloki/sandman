package quality

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/project"
)

func TestReportStructuredSerializationAndPersistence(t *testing.T) {
	rep := eval(t, &project.Quality{
		MinFiles:      new(2),
		RequiredPaths: []string{"missing.bin"},
		Checks: []project.QualityCheck{{
			Name:    "custom",
			Command: []string{"sh", "-c", "exit 0"},
			Timeout: "2s",
		}},
	}, map[string]string{"a.txt": "x"}, nil, nil)
	if rep.Passed {
		t.Fatalf("expected failed report")
	}

	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["schemaVersion"] != float64(SchemaVersion) || doc["passed"] != false || doc["quarantined"] != false {
		t.Fatalf("report header = %v", doc)
	}
	checks, ok := doc["checks"].([]any)
	if !ok || len(checks) != 3 {
		t.Fatalf("checks = %v", doc["checks"])
	}
	for _, item := range checks {
		ch := item.(map[string]any)
		for _, key := range []string{"name", "type", "status", "passed", "observed", "limit", "duration", "durationMs"} {
			if _, ok := ch[key]; !ok {
				t.Fatalf("check %v missing structured field %q", ch["name"], key)
			}
		}
		if ch["status"] != "failed" && ch["status"] != "passed" {
			t.Fatalf("bad status: %v", ch["status"])
		}
	}
	// requiredPaths failure carries details.missingPaths.
	var foundMissing bool
	for _, item := range checks {
		ch := item.(map[string]any)
		if ch["name"] != "requiredPaths" {
			continue
		}
		foundMissing = true
		details, _ := ch["details"].(map[string]any)
		missing, _ := details["missingPaths"].([]any)
		if len(missing) != 1 || missing[0] != "missing.bin" {
			t.Fatalf("missingPaths evidence = %v", details)
		}
	}
	if !foundMissing {
		t.Fatalf("requiredPaths check missing from report")
	}

	dir := t.TempDir()
	if err := SaveReport(dir, rep); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ReportPath(dir)); err != nil {
		t.Fatalf("quality.json not written: %v", err)
	}
	loaded, err := LoadReport(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SchemaVersion != SchemaVersion || loaded.JobID != rep.JobID || loaded.Passed != rep.Passed || len(loaded.Checks) != len(rep.Checks) {
		t.Fatalf("loaded report mismatch: %+v", loaded)
	}
	if loaded.Quarantined || loaded.Checks[0].Status != StatusFailed {
		t.Fatalf("loaded report fields: %+v", loaded)
	}
	if failed := loaded.FailedChecks(); len(failed) != 2 { // minFiles and requiredPaths
		t.Fatalf("failed checks = %+v", failed)
	}
}

func TestReportPassedEmptyChecksSerializeArray(t *testing.T) {
	rep := Report{JobID: "j", Pipeline: "p", Passed: true}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"checks":[]`) {
		t.Fatalf("empty checks should serialize as []: %s", b)
	}
	dir := t.TempDir()
	if err := SaveReport(dir, rep); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ReportPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"schemaVersion": 1`) || !strings.Contains(string(raw), `"checks": []`) {
		t.Fatalf("saved report JSON = %s", raw)
	}
}

func TestLoadReportErrors(t *testing.T) {
	if _, err := LoadReport(t.TempDir()); err == nil {
		t.Fatalf("missing report should error")
	}
	dir := t.TempDir()
	if err := os.WriteFile(ReportPath(dir), []byte(`{"schemaVersion":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadReport(dir); err == nil || !strings.Contains(err.Error(), "schemaVersion") {
		t.Fatalf("newer schema version should error: %v", err)
	}
	if err := os.WriteFile(ReportPath(dir), []byte(`{`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadReport(dir); err == nil {
		t.Fatalf("corrupt report should error")
	}
}

func TestEvaluateNilQualityPassesWithoutChecks(t *testing.T) {
	rep := Evaluate(context.Background(), Evaluation{JobID: "j", Pipeline: "p"})
	if !rep.Passed || rep.Checks == nil || len(rep.Checks) != 0 {
		t.Fatalf("nil quality report = %+v", rep)
	}
	if rep.JobID != "j" || rep.Pipeline != "p" || rep.SchemaVersion != SchemaVersion {
		t.Fatalf("report identity = %+v", rep)
	}
}

func TestJSONSchemaValidatorKeywords(t *testing.T) {
	schema := map[string]any{
		"type":                 "object",
		"required":             []any{"id", "kind"},
		"additionalProperties": false,
		"properties": map[string]any{
			"id":   map[string]any{"type": "integer", "minimum": 1},
			"kind": map[string]any{"enum": []any{"a", "b"}},
			"name": map[string]any{"type": "string", "pattern": "^[a-z]+$", "maxLength": 4},
			"tags": map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{"type": "string"}},
			"mode": map[string]any{"oneOf": []any{map[string]any{"const": "x"}, map[string]any{"const": "y"}}},
			"any":  map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
			"not":  map[string]any{"not": map[string]any{"type": "boolean"}},
			"cond": map[string]any{"if": map[string]any{"type": "string"}, "then": map[string]any{"minLength": 2}, "else": map[string]any{"type": "integer"}},
		},
	}
	value, err := decodeJSON([]byte(`{
		"id": 2, "kind": "a", "name": "abc", "tags": ["x","y"],
		"mode": "x", "any": null, "not": 5, "cond": "ok"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if errs := validateJSONSchema(schema, value, "$"); len(errs) != 0 {
		t.Fatalf("valid document errors: %v", errs)
	}

	bad, err := decodeJSON([]byte(`{
		"id": 0, "kind": "c", "name": "ABCDE", "tags": ["x","x"],
		"mode": "z", "any": 4, "not": true, "cond": "x", "extra": 1
	}`))
	if err != nil {
		t.Fatal(err)
	}
	errs := validateJSONSchema(schema, bad, "$")
	if len(errs) < 8 {
		t.Fatalf("expected many schema errors, got %d: %v", len(errs), errs)
	}
	joined := ""
	for _, e := range errs {
		joined += e.message + "\n"
	}
	for _, want := range []string{"minimum", "enum", "pattern", "maxLength", "duplicate", "oneOf", "anyOf", "not", "additional property", "minLength"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected error mentioning %q in:\n%s", want, joined)
		}
	}
}

func TestEvaluateSchemaUsesReadSchemaHook(t *testing.T) {
	ev := Evaluation{
		JobID:    "j",
		Pipeline: "p",
		OutDir:   writeFiles(t, map[string]string{"data.json": `{"n":1}`}),
		Quality: &project.Quality{Checks: []project.QualityCheck{{
			Name: "schema", Builtin: project.QualityBuiltinSchema, SchemaPath: "nested/schema.json", Pattern: "*",
		}}},
		ReadSchema: func(rel string) ([]byte, error) {
			if rel != "nested/schema.json" {
				t.Fatalf("rel = %q", rel)
			}
			return []byte(`{"type":"object","required":["n"],"properties":{"n":{"type":"integer"}}}`), nil
		},
	}
	rep := Evaluate(context.Background(), ev)
	if !rep.Passed {
		t.Fatalf("ReadSchema hook valid eval failed: %+v", rep)
	}
}

func TestSnapshotAndReportPath(t *testing.T) {
	dir := writeFiles(t, map[string]string{"b.txt": "bb", "a/x.txt": "x"})
	if filepath.Base(ReportPath(dir)) != ReportFileName {
		t.Fatalf("ReportPath = %q", ReportPath(dir))
	}
	files, err := Snapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "a/x.txt" || files[1].Path != "b.txt" {
		t.Fatalf("snapshot = %+v", files)
	}
	if files[0].Size != 1 || files[1].Size != 2 {
		t.Fatalf("snapshot sizes = %+v", files)
	}
}
