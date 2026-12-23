package quality

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestUnresolvedPairingSides(t *testing.T) {
	if got := UnresolvedPairingSides(nil); got != nil {
		t.Fatalf("single/no binding unresolved sides = %v", got)
	}
	if got := UnresolvedPairingSides([]ZeroDatumBinding{{Label: "only", Commit: ""}}); got != nil {
		t.Fatalf("single binding unresolved sides = %v", got)
	}
	got := UnresolvedPairingSides([]ZeroDatumBinding{
		{Label: "a", Commit: "c1"},
		{Label: "b", Commit: ""},
		{Label: "", Commit: ""},
	})
	if want := []string{"b", "input"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unresolved sides = %v, want %v", got, want)
	}
}

func TestClassifyZeroDatumCategories(t *testing.T) {
	base := ZeroDatumInput{JobID: "j1", Pipeline: "p1"}
	failed := Report{Checks: []CheckResult{{Name: "minDatums", Reason: "too few"}}}
	passed := Report{Passed: true}

	cases := []struct {
		name string
		in   ZeroDatumInput
		want ZeroDatumOutcome
	}{
		{
			name: "legitimate_empty",
			in:   base,
			want: ZeroDatumOutcome{SchemaVersion: 1, JobID: "j1", Pipeline: "p1", Category: ZeroDatumCategoryLegitimateEmpty, Reason: "resolved inputs produced no datums"},
		},
		{
			name: "configured_empty",
			in: func() ZeroDatumInput {
				x := base
				x.QualityDeclared = true
				x.Report = passed
				return x
			}(),
			want: ZeroDatumOutcome{SchemaVersion: 1, JobID: "j1", Pipeline: "p1", Category: ZeroDatumCategoryConfiguredEmpty, Reason: "declared quality contract accepts an empty dataset", QualityDeclared: true, QualityPassed: boolPtr(true)},
		},
		{
			name: "violating",
			in: func() ZeroDatumInput {
				x := base
				x.QualityDeclared = true
				x.Report = failed
				return x
			}(),
			want: ZeroDatumOutcome{SchemaVersion: 1, JobID: "j1", Pipeline: "p1", Category: ZeroDatumCategoryViolating, Reason: "quality requirements rejected the empty result: minDatums (too few)", QualityDeclared: true, QualityPassed: boolPtr(false)},
		},
		{
			name: "unresolved_pairing",
			in: func() ZeroDatumInput {
				x := base
				x.UnresolvedSides = []string{"b"}
				return x
			}(),
			want: ZeroDatumOutcome{SchemaVersion: 1, JobID: "j1", Pipeline: "p1", Category: ZeroDatumCategoryUnresolvedPairing, Reason: "multi-input pairing has unresolved side(s): b", UnresolvedSides: []string{"b"}},
		},
		{
			name: "quality error wins over unresolved",
			in: func() ZeroDatumInput {
				x := base
				x.UnresolvedSides = []string{"b"}
				x.QualityDeclared = true
				x.QualityErr = errors.New("boom")
				return x
			}(),
			want: ZeroDatumOutcome{SchemaVersion: 1, JobID: "j1", Pipeline: "p1", Category: ZeroDatumCategoryViolating, Reason: "quality evaluation failed: boom; unresolved input side(s): b", UnresolvedSides: []string{"b"}, QualityDeclared: true, QualityPassed: boolPtr(false)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyZeroDatum(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ClassifyZeroDatum = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func boolPtr(b bool) *bool { return &b }

func TestAnnotateZeroDatumQualityReason(t *testing.T) {
	out := ZeroDatumOutcome{Category: ZeroDatumCategoryViolating, Reason: "quality requirements rejected the empty result"}
	if got := AnnotateZeroDatumQualityReason("quality gate failed: minDatums", out); got != "quality gate failed: minDatums; zero-datum outcome: violating: quality requirements rejected the empty result" {
		t.Fatalf("annotated reason = %q", got)
	}
	already := "quality gate failed; zero-datum outcome: violating: x"
	if got := AnnotateZeroDatumQualityReason(already, out); got != already {
		t.Fatalf("annotated duplicate = %q", got)
	}
	if got := AnnotateZeroDatumQualityReason("  ", out); got != out.Description() {
		t.Fatalf("empty reason = %q", got)
	}
	long := strings.Repeat("x", MaxReasonLength)
	if got := AnnotateZeroDatumQualityReason(long, out); len(got) != MaxReasonLength {
		t.Fatalf("long reason length = %d, want %d", len(got), MaxReasonLength)
	}
}

func TestZeroDatumOutcomePersistenceSchema(t *testing.T) {
	dir := t.TempDir()
	passed := false
	in := ZeroDatumOutcome{
		JobID:           "job-1",
		Pipeline:        "pipe",
		Category:        ZeroDatumCategoryViolating,
		Reason:          "quality requirements rejected the empty result",
		UnresolvedSides: []string{"b"},
		QualityDeclared: true,
		QualityPassed:   &passed,
	}
	if err := SaveZeroDatumOutcome(dir, in); err != nil {
		t.Fatalf("SaveZeroDatumOutcome: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ZeroDatumOutcomeFileName))
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `{
  "schemaVersion": 1,
  "jobId": "job-1",
  "pipeline": "pipe",
  "category": "violating",
  "reason": "quality requirements rejected the empty result",
  "unresolvedSides": [
    "b"
  ],
  "qualityDeclared": true,
  "qualityPassed": false
}
`
	if string(raw) != wantJSON {
		t.Fatalf("persisted zero-datum JSON =\n%s\nwant:\n%s", raw, wantJSON)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	got, err := LoadZeroDatumOutcome(dir)
	if err != nil {
		t.Fatalf("LoadZeroDatumOutcome: %v", err)
	}
	got.SchemaVersion = 0
	if !reflect.DeepEqual(got, ZeroDatumOutcome{JobID: "job-1", Pipeline: "pipe", Category: ZeroDatumCategoryViolating, Reason: "quality requirements rejected the empty result", UnresolvedSides: []string{"b"}, QualityDeclared: true, QualityPassed: &passed}) {
		t.Fatalf("loaded outcome = %+v", got)
	}
	if err := SaveZeroDatumOutcome("", in); err == nil {
		t.Fatal("SaveZeroDatumOutcome accepted empty job directory")
	}
	if _, err := LoadZeroDatumOutcome(""); err == nil {
		t.Fatal("LoadZeroDatumOutcome accepted empty job directory")
	}
	if err := os.WriteFile(filepath.Join(dir, ZeroDatumOutcomeFileName), []byte(`{"schemaVersion":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadZeroDatumOutcome(dir); err == nil || !strings.Contains(err.Error(), "unsupported schemaVersion 2") {
		t.Fatalf("unsupported schema error = %v", err)
	}
}
