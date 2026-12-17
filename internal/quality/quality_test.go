package quality

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/project"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func eval(t *testing.T, q *project.Quality, files map[string]string, datums []Datum, prev *Output) Report {
	t.Helper()
	ev := Evaluation{
		JobID:    "job-1",
		Pipeline: "train",
		Quality:  q,
		OutDir:   writeFiles(t, files),
		Datums:   datums,
		Previous: prev,
	}
	return Evaluate(context.Background(), ev)
}

func onlyCheck(t *testing.T, rep Report) CheckResult {
	t.Helper()
	if len(rep.Checks) != 1 {
		t.Fatalf("expected 1 check, got %d: %+v", len(rep.Checks), rep.Checks)
	}
	c := rep.Checks[0]
	if c.Duration == "" || c.DurationMs < 0 {
		t.Fatalf("check duration evidence missing: %+v", c)
	}
	if len(c.Observed) == 0 || len(c.Limit) == 0 {
		t.Fatalf("check structured evidence missing observed/limit: %+v", c)
	}
	return c
}

func TestBuiltinNonEmpty(t *testing.T) {
	q := func() *project.Quality {
		return &project.Quality{Checks: []project.QualityCheck{{Name: "has-output", Builtin: project.QualityBuiltinNonEmpty}}}
	}
	rep := eval(t, q(), map[string]string{"a.txt": "x"}, nil, nil)
	if !rep.Passed {
		t.Fatalf("nonempty should pass: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Name != "has-output" || c.Type != TypeBuiltin || c.Builtin != "nonempty" || !c.Passed || c.Status != StatusPassed {
		t.Fatalf("unexpected nonempty evidence: %+v", c)
	}
	if got := c.Observed["files"]; got != 1 {
		t.Fatalf("observed files = %v, want 1", got)
	}
	if got := c.Limit["minFiles"]; got != 1 {
		t.Fatalf("limit minFiles = %v, want 1", got)
	}

	rep = eval(t, q(), map[string]string{}, nil, nil)
	if rep.Passed {
		t.Fatalf("empty output should fail nonempty: %+v", rep)
	}
	c = onlyCheck(t, rep)
	if c.Passed || c.Status != StatusFailed || !strings.Contains(c.Reason, "no files") {
		t.Fatalf("unexpected failure evidence: %+v", c)
	}
}

func TestBuiltinMinFiles(t *testing.T) {
	q := &project.Quality{Checks: []project.QualityCheck{{Name: "two-files", Builtin: project.QualityBuiltinMinFiles, MinFiles: new(2)}}}
	rep := eval(t, q, map[string]string{"a.txt": "x", "b.txt": "y"}, nil, nil)
	if !rep.Passed {
		t.Fatalf("minFiles should pass: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Observed["files"] != 2 || c.Limit["minFiles"] != 2 {
		t.Fatalf("evidence = %+v", c)
	}

	rep = eval(t, q, map[string]string{"a.txt": "x"}, nil, nil)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, "at least 2") {
		t.Fatalf("minFiles should fail: %+v", c)
	}

	// Default minFiles for a built-in check is 1.
	def := &project.Quality{Checks: []project.QualityCheck{{Name: "one", Builtin: project.QualityBuiltinMinFiles}}}
	if rep := eval(t, def, map[string]string{}, nil, nil); rep.Passed {
		t.Fatalf("default builtin minFiles should fail empty output")
	}
	if rep := eval(t, def, map[string]string{"a": "x"}, nil, nil); !rep.Passed {
		t.Fatalf("default builtin minFiles should pass one file: %+v", rep)
	}
}

func TestBuiltinMinDatums(t *testing.T) {
	q := &project.Quality{MinDatums: new(3)}
	datums := []Datum{{ID: "d1", Outcome: "success"}, {ID: "d2", Outcome: "recovered"}, {ID: "d3", Outcome: "skipped"}}
	rep := eval(t, q, map[string]string{}, datums, nil)
	if !rep.Passed {
		t.Fatalf("minDatums should pass: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Name != "minDatums" || c.Observed["datums"] != 3 || c.Limit["minDatums"] != 3 {
		t.Fatalf("evidence = %+v", c)
	}

	rep = eval(t, q, map[string]string{}, datums[:2], nil)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, "at least 3") {
		t.Fatalf("minDatums should fail: %+v", c)
	}

	// Shorthand minDatums 0 disables the expectation entirely.
	disabled := &project.Quality{MinDatums: new(0), MinFiles: new(1)}
	rep = eval(t, disabled, map[string]string{"a": "x"}, nil, nil)
	if !rep.Passed || len(rep.Checks) != 1 || rep.Checks[0].Name != "minFiles" {
		t.Fatalf("disabled shorthand should not create a check: %+v", rep)
	}
}

func TestBuiltinMaxFailureRatio(t *testing.T) {
	datums20 := make([]Datum, 20)
	for i := range datums20 {
		outcome := "success"
		if i == 0 {
			outcome = "failed"
		}
		datums20[i] = Datum{ID: fmt.Sprintf("d%d", i), Outcome: outcome}
	}
	q := &project.Quality{MaxFailureRatio: new(0.05)}
	rep := eval(t, q, map[string]string{}, datums20, nil)
	if !rep.Passed {
		t.Fatalf("1/20 failed should pass 0.05 ratio: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Observed["failedDatums"] != 1 || c.Observed["datums"] != 20 {
		t.Fatalf("evidence = %+v", c)
	}

	twoFailed := append([]Datum(nil), datums20...)
	twoFailed[1].Outcome = "failed"
	rep = eval(t, q, map[string]string{}, twoFailed, nil)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, "failed datum ratio") {
		t.Fatalf("2/20 failed should fail 0.05 ratio: %+v", c)
	}

	// Default builtin maxFailureRatio is zero: any failed datum fails.
	def := &project.Quality{Checks: []project.QualityCheck{{Name: "no-failures", Builtin: project.QualityBuiltinMaxFailureRatio}}}
	if rep := eval(t, def, map[string]string{}, []Datum{{ID: "d", Outcome: "success"}}, nil); !rep.Passed {
		t.Fatalf("no failed datums should pass default: %+v", rep)
	}
	if rep := eval(t, def, map[string]string{}, []Datum{{ID: "d", Outcome: "failed"}}, nil); rep.Passed {
		t.Fatalf("any failed datum should fail default ratio 0")
	}
}

func TestBuiltinRequiredPaths(t *testing.T) {
	q := &project.Quality{RequiredPaths: []string{"model.bin", "metrics/*.json", "parts/file-[0-9].parquet"}}
	rep := eval(t, q, map[string]string{
		"model.bin":            "model",
		"metrics/a.json":       "{}",
		"parts/file-3.parquet": "p",
	}, nil, nil)
	if !rep.Passed {
		t.Fatalf("requiredPaths should pass: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Name != "requiredPaths" || c.Observed["matched"] != 3 {
		t.Fatalf("evidence = %+v", c)
	}

	rep = eval(t, q, map[string]string{"model.bin": "model", "metrics/a.txt": "x"}, nil, nil)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, "missing") {
		t.Fatalf("requiredPaths should fail: %+v", c)
	}
	missing, _ := c.Details["missingPaths"].([]string)
	if len(missing) != 2 {
		t.Fatalf("missingPaths = %v", c.Details["missingPaths"])
	}
}

func TestBuiltinExpectedExtensions(t *testing.T) {
	q := &project.Quality{Checks: []project.QualityCheck{{Name: "types", Builtin: project.QualityBuiltinExpectedExtensions, Extensions: []string{".json", ".parquet"}}}}
	rep := eval(t, q, map[string]string{"a.json": "{}", "sub/b.PARQUET": "p"}, nil, nil)
	if !rep.Passed {
		t.Fatalf("expectedExtensions should pass: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Builtin != "expectedExtensions" || c.Limit["extensions"] == nil {
		t.Fatalf("evidence = %+v", c)
	}

	rep = eval(t, q, map[string]string{"a.json": "{}"}, nil, nil)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, ".parquet") {
		t.Fatalf("missing expected extension should fail: %+v", c)
	}
	missing, _ := c.Details["missingExtensions"].([]string)
	if len(missing) != 1 || missing[0] != ".parquet" {
		t.Fatalf("missingExtensions = %v", c.Details["missingExtensions"])
	}
}

func TestBuiltinSchema(t *testing.T) {
	schema := `{
	  "$schema": "https://json-schema.org/draft/2020-12/schema",
	  "$defs": {
	    "metric": {
	      "type": "object",
	      "required": ["value", "name"],
	      "properties": {
	        "value": {"type": "number", "minimum": 0},
	        "name": {"type": "string", "minLength": 1}
	      },
	      "additionalProperties": false
	    }
	  },
	  "type": "object",
	  "required": ["metrics"],
	  "properties": {
	    "metrics": {"type": "array", "minItems": 1, "items": {"$ref": "#/$defs/metric"}}
	  },
	  "additionalProperties": false
	}`
	q := &project.Quality{Checks: []project.QualityCheck{{
		Name: "metrics-schema", Builtin: project.QualityBuiltinSchema,
		SchemaPath: "schema/metrics.json", Pattern: "metrics/*.json",
	}}}
	valid := map[string]string{
		"schema/metrics.json": schema,
		"metrics/a.json":      `{"metrics":[{"name":"acc","value":0.9}]}`,
	}
	rep := eval(t, q, valid, nil, nil)
	if !rep.Passed {
		t.Fatalf("schema should pass: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Observed["matchedFiles"] != 1 || c.Limit["pattern"] != "metrics/*.json" {
		t.Fatalf("evidence = %+v", c)
	}

	invalid := map[string]string{
		"schema/metrics.json": schema,
		"metrics/a.json":      `{"metrics":[{"name":"","value":-1,"extra":true}]}`,
	}
	rep = eval(t, q, invalid, nil, nil)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, "schema validation failed") {
		t.Fatalf("invalid schema data should fail: %+v", c)
	}
	errs, _ := c.Details["errors"].([]map[string]any)
	if len(errs) != 1 {
		t.Fatalf("errors = %v", c.Details["errors"])
	}

	// Invalid JSON content fails the schema check.
	badJSON := map[string]string{"schema/metrics.json": schema, "metrics/a.json": `{"metrics":`}
	if rep := eval(t, q, badJSON, nil, nil); rep.Passed {
		t.Fatalf("invalid JSON should fail schema check")
	}

	// No matched files fails.
	noMatch := map[string]string{"schema/metrics.json": schema, "other/a.json": `{}`}
	if rep := eval(t, q, noMatch, nil, nil); rep.Passed {
		t.Fatalf("no matched files should fail schema check")
	}

	// Default pattern "*" matches root files; the schema file itself is
	// resolved from SchemaDir so it is not part of the output snapshot.
	rootQ := &project.Quality{Checks: []project.QualityCheck{{
		Name: "root-schema", Builtin: project.QualityBuiltinSchema, SchemaPath: "schema.json",
	}}}
	schemaDir := writeFiles(t, map[string]string{"schema.json": `{"type":"object","required":["ok"]}`})
	rootRep := Evaluate(context.Background(), Evaluation{
		JobID:     "job-1",
		Pipeline:  "train",
		Quality:   rootQ,
		OutDir:    writeFiles(t, map[string]string{"data.json": `{"ok":true}`}),
		SchemaDir: schemaDir,
	})
	if !rootRep.Passed {
		t.Fatalf("default pattern should validate root file: %+v", rootRep)
	}
}

func TestBuiltinMaxSizeReduction(t *testing.T) {
	q := &project.Quality{Checks: []project.QualityCheck{{Name: "no-shrink", Builtin: project.QualityBuiltinMaxSizeReduction}}}
	prev := &Output{Commit: "prev", Files: []File{{Path: "data", Size: 100}}}

	rep := eval(t, q, map[string]string{"data": strings.Repeat("x", 80)}, nil, prev)
	if !rep.Passed {
		t.Fatalf("20%% reduction should pass default 0.5: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Details["previousAvailable"] != true {
		t.Fatalf("details = %+v", c.Details)
	}

	rep = eval(t, q, map[string]string{"data": strings.Repeat("x", 40)}, nil, prev)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, "shrank") {
		t.Fatalf("60%% reduction should fail default 0.5: %+v", c)
	}

	strict := &project.Quality{Checks: []project.QualityCheck{{Name: "no-shrink", Builtin: project.QualityBuiltinMaxSizeReduction, MaxReductionRatio: new(0.1)}}}
	if rep := eval(t, strict, map[string]string{"data": strings.Repeat("x", 80)}, nil, prev); rep.Passed {
		t.Fatalf("20%% reduction should fail 0.1 limit")
	}

	// No previous successful output passes with explicit evidence.
	rep = eval(t, q, map[string]string{"data": strings.Repeat("x", 10)}, nil, nil)
	if !rep.Passed {
		t.Fatalf("no previous output should not fail gate: %+v", rep)
	}
	c = onlyCheck(t, rep)
	if c.Details["previousAvailable"] != false || c.Reason == "" {
		t.Fatalf("details = %+v", c)
	}
}

func TestBuiltinPreviousOutput(t *testing.T) {
	q := &project.Quality{Checks: []project.QualityCheck{{Name: "retain", Builtin: project.QualityBuiltinPreviousOutput}}}
	prev := &Output{Files: []File{{Path: "data", Size: 100}}}

	rep := eval(t, q, map[string]string{"data": strings.Repeat("x", 90)}, nil, prev)
	if !rep.Passed {
		t.Fatalf("90%% retained should pass 0.8: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if retained, _ := c.Observed["retainedRatio"].(float64); retained != 0.9 {
		t.Fatalf("retainedRatio = %v, want 0.9", c.Observed["retainedRatio"])
	}

	rep = eval(t, q, map[string]string{"data": strings.Repeat("x", 50)}, nil, prev)
	c = onlyCheck(t, rep)
	if rep.Passed || !strings.Contains(c.Reason, "retained") {
		t.Fatalf("50%% retained should fail 0.8: %+v", c)
	}

	strict := &project.Quality{Checks: []project.QualityCheck{{Name: "retain", Builtin: project.QualityBuiltinPreviousOutput, MinRetainedRatio: new(0.95)}}}
	if rep := eval(t, strict, map[string]string{"data": strings.Repeat("x", 90)}, nil, prev); rep.Passed {
		t.Fatalf("90%% retained should fail 0.95 limit")
	}

	// Previous output directory is snapshotted when Files is unset.
	prevDir := writeFiles(t, map[string]string{"data": strings.Repeat("x", 100)})
	rep = eval(t, q, map[string]string{"data": strings.Repeat("x", 85)}, nil, &Output{Dir: prevDir})
	if !rep.Passed {
		t.Fatalf("previous directory snapshot should pass: %+v", rep)
	}

	if rep := eval(t, q, map[string]string{"data": strings.Repeat("x", 10)}, nil, nil); !rep.Passed {
		t.Fatalf("no previous output should pass: %+v", rep)
	}
}

func TestShorthandAndReportOrder(t *testing.T) {
	q := &project.Quality{
		MinFiles:        new(2),
		MinDatums:       new(1),
		MaxFailureRatio: new(0.5),
		RequiredPaths:   []string{"missing.txt"},
		Checks: []project.QualityCheck{
			{Name: "custom-none", Builtin: project.QualityBuiltinNonEmpty},
		},
	}
	rep := eval(t, q, map[string]string{"a.txt": "x"}, []Datum{{ID: "d1", Outcome: "failed"}}, nil)
	wantNames := []string{"minFiles", "minDatums", "maxFailureRatio", "requiredPaths", "custom-none"}
	if len(rep.Checks) != len(wantNames) {
		t.Fatalf("checks = %+v", rep.Checks)
	}
	for i, want := range wantNames {
		if rep.Checks[i].Name != want {
			t.Fatalf("checks[%d].Name = %q, want %q", i, rep.Checks[i].Name, want)
		}
		if rep.Checks[i].Type != TypeBuiltin {
			t.Fatalf("checks[%d].Type = %q", i, rep.Checks[i].Type)
		}
	}
	if rep.Passed {
		t.Fatalf("report with missing required path must fail")
	}
	if failed := rep.FailedChecks(); len(failed) != 3 { // minFiles, maxFailureRatio, requiredPaths
		t.Fatalf("failed checks = %+v", failed)
	}
}
