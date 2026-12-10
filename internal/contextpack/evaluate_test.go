package contextpack

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testPack(reqs ...Requirement) *Pack {
	return &Pack{
		SchemaVersion: SchemaVersion,
		Grades: []Grade{
			{ID: "unknown", Rank: 0},
			{ID: "estimated", Rank: 1},
			{ID: "observed", Rank: 2},
			{ID: "verified", Rank: 3},
		},
		SubjectTypes: []string{"dataset", "table"},
		Thresholds:   &Thresholds{Answerable: new(0.75)},
		Requirements: reqs,
	}
}

func baseSubject() *Subject {
	return &Subject{
		ID:   "demo",
		Type: "dataset",
		Record: map[string]any{
			"profile": map[string]any{
				"row_count": map[string]any{
					"value":    float64(100),
					"unit":     "rows",
					"evidence": "observed",
					"source":   "profiler",
					"as_of":    "2026-12-01",
					"note":     "",
				},
				"stale_count": map[string]any{
					"value":    float64(5),
					"evidence": "observed",
					"as_of":    "2025-01-01",
				},
				"unknown_evidence": map[string]any{
					"value":    float64(1),
					"evidence": "unknown",
					"as_of":    "2026-12-01",
					"note":     "profiler skipped",
				},
				"nil_value": map[string]any{
					"value":    nil,
					"evidence": "observed",
					"as_of":    "2026-12-01",
					"note":     "not measured",
				},
				"no_as_of": map[string]any{
					"value":    float64(1),
					"evidence": "observed",
				},
				"bad_as_of": map[string]any{
					"value":    float64(1),
					"evidence": "observed",
					"as_of":    "not-a-date",
				},
				"low_grade": map[string]any{
					"value":    float64(1),
					"evidence": "estimated",
					"as_of":    "2026-12-01",
				},
				"no_grade": map[string]any{
					"value": float64(1),
					"as_of": "2026-12-01",
				},
				"future": map[string]any{
					"value":    float64(1),
					"evidence": "observed",
					"as_of":    "2027-01-01",
				},
				"scalar": float64(17),
			},
		},
		Claims: []Claim{
			{Predicate: "quality.grade", Value: 0.82, Grade: "observed", Status: "current", AsOf: "2026-12-01", Source: "metrics"},
			{Predicate: "quality.stale", Value: 0.1, Grade: "observed", Status: "stale", AsOf: "2024-01-01", Source: "old"},
			{Predicate: "quality.low", Value: 0.5, Grade: "estimated", Status: "current", AsOf: "2026-12-01"},
			{Predicate: "quality.null", Value: nil, Grade: "observed", Status: "current", AsOf: "2026-12-01", Note: "not measured yet"},
			{Predicate: "quality.nograde", Value: 0.3, Status: "current", AsOf: "2026-12-01"},
		},
		Artifacts: []Artifact{
			{Name: "schema.contract.json", Commit: "abc", Digest: "sha256:1"},
			{Name: "snapshot.parquet", Commit: "def"},
		},
		Relations: map[string][]map[string]any{
			"owned_by": {{"id": "team-data"}},
		},
	}
}

func TestEvaluateRequirements(t *testing.T) {
	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	subject := baseSubject()

	tests := []struct {
		name       string
		req        Requirement
		wantStatus string
		wantGrade  string
		wantAsOf   string
		wantSource string
		wantReason string
	}{
		{
			name:       "fact satisfied",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.row_count", MinGrade: "observed", MaxAgeDays: 30, Weight: 2},
			wantStatus: StatusSatisfied,
			wantGrade:  "observed",
			wantAsOf:   "2026-12-01",
			wantSource: "profiler",
		},
		{
			name:       "fact missing path",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.absent", Weight: 1},
			wantStatus: StatusMissing,
			wantReason: "is missing",
		},
		{
			name:       "fact unknown evidence uses note",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.unknown_evidence", MinGrade: "observed", Weight: 1},
			wantStatus: StatusUnknown,
			wantGrade:  "unknown",
			wantAsOf:   "2026-12-01",
			wantReason: "profiler skipped",
		},
		{
			name:       "fact null value uses note",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.nil_value", MinGrade: "observed", Weight: 1},
			wantStatus: StatusUnknown,
			wantGrade:  "observed",
			wantAsOf:   "2026-12-01",
			wantReason: "not measured",
		},
		{
			name:       "fact below minimum grade",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.low_grade", MinGrade: "observed", Weight: 1},
			wantStatus: StatusMissing,
			wantGrade:  "estimated",
			wantAsOf:   "2026-12-01",
			wantReason: "below required",
		},
		{
			name:       "fact stale age",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.stale_count", MinGrade: "observed", MaxAgeDays: 30, Weight: 1},
			wantStatus: StatusStale,
			wantGrade:  "observed",
			wantAsOf:   "2025-01-01",
			wantReason: "older than 30 days",
		},
		{
			name:       "fact missing as_of",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.no_as_of", MinGrade: "observed", MaxAgeDays: 30, Weight: 1},
			wantStatus: StatusStale,
			wantGrade:  "observed",
			wantReason: "as_of is missing",
		},
		{
			name:       "fact invalid as_of",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.bad_as_of", MinGrade: "observed", MaxAgeDays: 30, Weight: 1},
			wantStatus: StatusStale,
			wantGrade:  "observed",
			wantAsOf:   "not-a-date",
			wantReason: "not a valid date",
		},
		{
			name:       "fact age ignored when maxAgeDays zero",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.stale_count", MinGrade: "observed", Weight: 1},
			wantStatus: StatusSatisfied,
			wantGrade:  "observed",
			wantAsOf:   "2025-01-01",
		},
		{
			name:       "fact non-estimate leaf",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.scalar", Weight: 1},
			wantStatus: StatusUnknown,
			wantReason: "not an estimate",
		},
		{
			name:       "fact missing grade is unknown",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.no_grade", MinGrade: "observed", Weight: 1},
			wantStatus: StatusUnknown,
			wantAsOf:   "2026-12-01",
			wantReason: "evidence grade is missing",
		},
		{
			name:       "fact future as_of is stale",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.future", MinGrade: "observed", MaxAgeDays: 30, Weight: 1},
			wantStatus: StatusStale,
			wantGrade:  "observed",
			wantAsOf:   "2027-01-01",
			wantReason: "in the future",
		},
		{
			name:       "claim satisfied",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindClaim, Predicate: "quality.grade", MinGrade: "observed", Weight: 1},
			wantStatus: StatusSatisfied,
			wantGrade:  "observed",
			wantAsOf:   "2026-12-01",
			wantSource: "metrics",
		},
		{
			name:       "claim stale",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindClaim, Predicate: "quality.stale", Weight: 1},
			wantStatus: StatusStale,
			wantGrade:  "observed",
			wantAsOf:   "2024-01-01",
			wantSource: "old",
			wantReason: "is stale",
		},
		{
			name:       "claim missing",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindClaim, Predicate: "quality.absent", Weight: 1},
			wantStatus: StatusMissing,
			wantReason: "no claim",
		},
		{
			name:       "claim below minimum grade",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindClaim, Predicate: "quality.low", MinGrade: "observed", Weight: 1},
			wantStatus: StatusMissing,
			wantGrade:  "estimated",
			wantAsOf:   "2026-12-01",
			wantReason: "below required",
		},
		{
			name:       "claim null value is unknown",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindClaim, Predicate: "quality.null", Weight: 1},
			wantStatus: StatusUnknown,
			wantGrade:  "observed",
			wantAsOf:   "2026-12-01",
			wantReason: "not measured yet",
		},
		{
			name:       "claim missing grade is unknown",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindClaim, Predicate: "quality.nograde", Weight: 1},
			wantStatus: StatusUnknown,
			wantAsOf:   "2026-12-01",
			wantReason: "claim grade is missing",
		},
		{
			name:       "artifact satisfied",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindArtifact, Artifact: "schema.contract.json", Digest: true, Weight: 1},
			wantStatus: StatusSatisfied,
			wantSource: "abc",
		},
		{
			name:       "artifact missing",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindArtifact, Artifact: "absent.json", Digest: true, Weight: 1},
			wantStatus: StatusMissing,
			wantReason: "no artifact",
		},
		{
			name:       "artifact requires digest",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindArtifact, Artifact: "snapshot.parquet", Digest: true, Weight: 1},
			wantStatus: StatusMissing,
			wantSource: "def",
			wantReason: "has no digest",
		},
		{
			name:       "artifact digest optional",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindArtifact, Artifact: "snapshot.parquet", Weight: 1},
			wantStatus: StatusSatisfied,
			wantSource: "def",
		},
		{
			name:       "relation satisfied with default minCount",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindRelation, Predicate: "owned_by", Weight: 1},
			wantStatus: StatusSatisfied,
		},
		{
			name:       "relation below minCount",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindRelation, Predicate: "owned_by", MinCount: 2, Weight: 1},
			wantStatus: StatusMissing,
			wantReason: "need at least 2",
		},
		{
			name:       "relation missing",
			req:        Requirement{ID: "r", AppliesTo: "dataset", Kind: KindRelation, Predicate: "produced_by", Weight: 1},
			wantStatus: StatusMissing,
			wantReason: "0 entries",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Evaluate(testPack(tt.req), subject, asOf)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Items) != 1 {
				t.Fatalf("items = %d, want 1", len(got.Items))
			}
			item := got.Items[0]
			if item.Status != tt.wantStatus {
				t.Fatalf("status = %q, want %q (reason %q)", item.Status, tt.wantStatus, item.Reason)
			}
			if item.Grade != tt.wantGrade {
				t.Fatalf("grade = %q, want %q", item.Grade, tt.wantGrade)
			}
			if item.AsOf != tt.wantAsOf {
				t.Fatalf("asOf = %q, want %q", item.AsOf, tt.wantAsOf)
			}
			if item.Source != tt.wantSource {
				t.Fatalf("source = %q, want %q", item.Source, tt.wantSource)
			}
			if item.Kind != tt.req.Kind {
				t.Fatalf("kind = %q, want %q", item.Kind, tt.req.Kind)
			}
			if tt.wantStatus == StatusSatisfied {
				if item.Reason != "" {
					t.Fatalf("reason = %q, want empty", item.Reason)
				}
			} else if !strings.Contains(item.Reason, tt.wantReason) {
				t.Fatalf("reason = %q, want substring %q", item.Reason, tt.wantReason)
			}
		})
	}
}

func TestEvaluateCoverageAndNext(t *testing.T) {
	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	subject := baseSubject()
	reqs := []Requirement{
		{ID: "b.stale", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.stale_count", MaxAgeDays: 30, Weight: 2, Settle: Settle{Action: "refresh b"}},
		{ID: "a.satisfied", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.row_count", Weight: 2, Settle: Settle{Action: "refresh a"}},
		{ID: "e.missing", AppliesTo: "dataset", Kind: KindArtifact, Artifact: "absent.json", Weight: 5, Settle: Settle{Action: "create e"}},
		{ID: "c.missing", AppliesTo: "dataset", Kind: KindRelation, Predicate: "absent_relation", Weight: 5, Settle: Settle{Action: "create c"}},
		{ID: "d.unknown", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.scalar", Weight: 1, Settle: Settle{Action: "measure d"}},
	}
	report, err := Evaluate(testPack(reqs...), subject, asOf)
	if err != nil {
		t.Fatal(err)
	}

	if report.Required != 5 || report.Satisfied != 1 || report.Missing != 2 || report.Unknown != 1 || report.Stale != 1 {
		t.Fatalf("counts = required %d satisfied %d missing %d unknown %d stale %d",
			report.Required, report.Satisfied, report.Missing, report.Unknown, report.Stale)
	}
	if want := 2.0 / 15.0; report.Coverage != want {
		t.Fatalf("coverage = %v, want %v", report.Coverage, want)
	}
	if report.Answerable {
		t.Fatal("answerable = true, want false")
	}

	var itemIDs []string
	for _, item := range report.Items {
		itemIDs = append(itemIDs, item.ID)
	}
	wantItems := []string{"b.stale", "a.satisfied", "e.missing", "c.missing", "d.unknown"}
	if strings.Join(itemIDs, ",") != strings.Join(wantItems, ",") {
		t.Fatalf("items = %v, want %v", itemIDs, wantItems)
	}

	var nextActions []string
	for _, n := range report.Next {
		nextActions = append(nextActions, n.Action)
	}
	wantNext := []string{"create c", "create e", "refresh b", "measure d"}
	if strings.Join(nextActions, ",") != strings.Join(wantNext, ",") {
		t.Fatalf("next = %v, want %v", nextActions, wantNext)
	}
}

func TestEvaluateNoRequirements(t *testing.T) {
	report, err := Evaluate(testPack(), baseSubject(), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if report.Coverage != 1 || !report.Answerable {
		t.Fatalf("coverage = %v, answerable = %v, want 1, true", report.Coverage, report.Answerable)
	}
	if report.Required != 0 || report.Items == nil || len(report.Items) != 0 {
		t.Fatalf("required = %d, items = %#v", report.Required, report.Items)
	}
	if report.Next == nil || len(report.Next) != 0 {
		t.Fatalf("next = %#v, want empty non-nil", report.Next)
	}
}

func TestEvaluateAnswerableThreshold(t *testing.T) {
	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	satisfied := Requirement{ID: "sat", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.row_count", Weight: 1}
	missing := Requirement{ID: "miss", AppliesTo: "dataset", Kind: KindFact, Selector: "profile.absent", Weight: 1}

	tests := []struct {
		name       string
		thresholds *Thresholds
		reqs       []Requirement
		wantCover  float64
		wantAnswer bool
	}{
		{name: "threshold met exactly", thresholds: &Thresholds{Answerable: new(0.5)}, reqs: []Requirement{satisfied, missing}, wantCover: 0.5, wantAnswer: true},
		{name: "threshold not met", thresholds: &Thresholds{Answerable: new(0.6)}, reqs: []Requirement{satisfied, missing}, wantCover: 0.5, wantAnswer: false},
		{name: "no threshold full coverage", thresholds: nil, reqs: []Requirement{satisfied}, wantCover: 1, wantAnswer: true},
		{name: "no threshold partial coverage", thresholds: nil, reqs: []Requirement{satisfied, missing}, wantCover: 0.5, wantAnswer: false},
		{name: "threshold without value falls back", thresholds: &Thresholds{}, reqs: []Requirement{satisfied, missing}, wantCover: 0.5, wantAnswer: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testPack(tt.reqs...)
			p.Thresholds = tt.thresholds
			report, err := Evaluate(p, baseSubject(), asOf)
			if err != nil {
				t.Fatal(err)
			}
			if report.Coverage != tt.wantCover {
				t.Fatalf("coverage = %v, want %v", report.Coverage, tt.wantCover)
			}
			if report.Answerable != tt.wantAnswer {
				t.Fatalf("answerable = %v, want %v", report.Answerable, tt.wantAnswer)
			}
		})
	}
}

func TestEvaluateFiltersBySubjectType(t *testing.T) {
	req := Requirement{ID: "table.only", AppliesTo: "table", Kind: KindFact, Selector: "profile.row_count", Weight: 1}
	report, err := Evaluate(testPack(req), baseSubject(), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if report.Required != 0 || len(report.Items) != 0 {
		t.Fatalf("required = %d items = %d, want 0", report.Required, len(report.Items))
	}
	if report.Coverage != 1 || !report.Answerable {
		t.Fatalf("coverage = %v answerable = %v", report.Coverage, report.Answerable)
	}
}

func TestEvaluateDeterministic(t *testing.T) {
	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	p, err := LoadDir("testdata/example")
	if err != nil {
		t.Fatal(err)
	}
	s, err := LoadSubject("testdata/example/subject.json")
	if err != nil {
		t.Fatal(err)
	}
	first, err := Evaluate(p, s, asOf)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Evaluate(p, s, asOf)
	if err != nil {
		t.Fatal(err)
	}
	b1, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatalf("reports differ:\n%s\n%s", b1, b2)
	}
}

func TestEvaluateRejectsInvalidPack(t *testing.T) {
	p := testPack()
	p.SchemaVersion = "context/v2"
	if _, err := Evaluate(p, baseSubject(), time.Now()); err == nil {
		t.Fatal("Evaluate succeeded with invalid pack")
	}
}

func TestEvaluateNilInputs(t *testing.T) {
	if _, err := Evaluate(nil, baseSubject(), time.Now()); err == nil {
		t.Fatal("Evaluate(nil pack) succeeded")
	}
	if _, err := Evaluate(testPack(), nil, time.Now()); err == nil {
		t.Fatal("Evaluate(nil subject) succeeded")
	}
}

func TestEvaluateRejectsUndeclaredSubjectType(t *testing.T) {
	s := baseSubject()
	s.Type = "typo"
	if _, err := Evaluate(testPack(), s, time.Now()); err == nil {
		t.Fatal("Evaluate succeeded with an undeclared subject type")
	}
	s.Type = ""
	if _, err := Evaluate(testPack(), s, time.Now()); err == nil {
		t.Fatal("Evaluate succeeded with an empty subject type")
	}
}
