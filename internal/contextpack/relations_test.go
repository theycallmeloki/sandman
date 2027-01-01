package contextpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func constraintPack(t *testing.T, relations []RelationDecl, reqs ...Requirement) *Pack {
	t.Helper()
	if len(reqs) == 0 {
		reqs = []Requirement{{
			ID:        "model.owner",
			AppliesTo: "model",
			Kind:      KindRelation,
			Predicate: "owned_by",
			Weight:    1,
		}}
	}
	return &Pack{
		SchemaVersion: SchemaVersion,
		Grades:        []Grade{{ID: "unknown", Rank: 0}, {ID: "observed", Rank: 2}},
		SubjectTypes:  []string{"model", "team"},
		Requirements:  reqs,
		Relations:     relations,
		Dir:           t.TempDir(),
	}
}

func writeConstraintSubject(t *testing.T, p *Pack, id, typ, relations string) {
	t.Helper()
	dir := filepath.Join(p.Dir, "subjects")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"id":` + quoteJSON(id) + `,"type":` + quoteJSON(typ) + `,"record":{},"relations":` + relations + `}`
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func quoteJSON(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

const (
	constrainedOwnedBy = `{
  "from": "model", "predicate": "owned_by", "to": "team",
  "cardinality": "one", "inverse": "owns"
}`
	constrainedOwns = `{
  "from": "team", "predicate": "owns", "to": "model",
  "cardinality": "many", "inverse": "owned_by"
}`
)

func TestLoadDirRelationConstraintValidation(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "invalid cardinality",
			body: `{"relations":[{"from":"dataset","predicate":"owned_by","to":"team","cardinality":"zero"}]}`,
			want: "invalid cardinality",
		},
		{
			name: "undeclared inverse",
			body: `{"relations":[{"from":"dataset","predicate":"owned_by","to":"team","inverse":"owns"}]}`,
			want: "inverse",
		},
		{
			name: "inverse wrong endpoints",
			body: `{"relations":[
				{"from":"dataset","predicate":"owned_by","to":"team","inverse":"owns"},
				{"from":"team","predicate":"owns","to":"dataset","inverse":"owned_by"},
				{"from":"dataset","predicate":"owned_by","to":"team","inverse":"biogus"}
			]}`,
			want: "must name a declared relation",
		},
		{
			name: "inverse reciprocal mismatch",
			body: `{"relations":[
				{"from":"dataset","predicate":"owned_by","to":"team","inverse":"owns"},
				{"from":"team","predicate":"owns","to":"dataset","inverse":"managed_by"}
			]}`,
			want: "declares inverse",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := validPackFiles()
			files["relations.json"] = tt.body
			_, err := LoadDir(writePackDir(t, files))
			if err == nil {
				t.Fatal("LoadDir succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want substring %q", err, tt.want)
			}
		})
	}
}

func TestLoadDirAcceptsValidRelationConstraints(t *testing.T) {
	files := validPackFiles()
	files["relations.json"] = `{"relations":[
		{"from":"dataset","predicate":"owned_by","to":"team","cardinality":"one","inverse":"owns"},
		{"from":"team","predicate":"owns","to":"dataset","cardinality":"many","inverse":"owned_by"}
	]}`
	p, err := LoadDir(writePackDir(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if p.Relations[0].Cardinality != CardinalityOne || p.Relations[0].Inverse != "owns" {
		t.Fatalf("relations = %#v", p.Relations)
	}
}

func TestEvaluateRelationConstraintFailures(t *testing.T) {
	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	subject := func(relations map[string][]map[string]any) *Subject {
		return &Subject{ID: "m1", Type: "model", Relations: relations}
	}

	t.Run("cardinality one rejects multiple entries", func(t *testing.T) {
		p := constraintPack(t, []RelationDecl{
			{From: "model", Predicate: "owned_by", To: "team", Cardinality: CardinalityOne},
		})
		got, err := Evaluate(p, subject(map[string][]map[string]any{
			"owned_by": {{"id": "team-a", "type": "team"}, {"id": "team-b", "type": "team"}},
		}), asOf)
		if err != nil {
			t.Fatal(err)
		}
		item := got.Items[0]
		if item.Status != StatusInvalid || !strings.Contains(item.Reason, "cardinality") {
			t.Fatalf("item = %#v, want invalid cardinality", item)
		}
		if got.Invalid != 1 || got.Missing != 0 || got.Satisfied != 0 {
			t.Fatalf("counts = invalid %d missing %d satisfied %d", got.Invalid, got.Missing, got.Satisfied)
		}
	})

	t.Run("entry target type mismatch", func(t *testing.T) {
		p := constraintPack(t, []RelationDecl{
			{From: "model", Predicate: "owned_by", To: "team"},
		})
		got, err := Evaluate(p, subject(map[string][]map[string]any{
			"owned_by": {{"id": "team-a", "type": "model"}},
		}), asOf)
		if err != nil {
			t.Fatal(err)
		}
		item := got.Items[0]
		if item.Status != StatusInvalid || !strings.Contains(item.Reason, `has type "model"; want "team"`) {
			t.Fatalf("item = %#v, want target type mismatch", item)
		}
	})

	t.Run("target subject record type mismatch", func(t *testing.T) {
		p := constraintPack(t, []RelationDecl{
			{From: "model", Predicate: "owned_by", To: "team"},
		})
		writeConstraintSubject(t, p, "team-a", "model", `{}`)
		got, err := Evaluate(p, subject(map[string][]map[string]any{
			"owned_by": {{"id": "team-a"}},
		}), asOf)
		if err != nil {
			t.Fatal(err)
		}
		item := got.Items[0]
		if item.Status != StatusInvalid || !strings.Contains(item.Reason, "record type") {
			t.Fatalf("item = %#v, want record type mismatch", item)
		}
	})

	t.Run("inverse missing", func(t *testing.T) {
		p := constraintPack(t, []RelationDecl{
			{From: "model", Predicate: "owned_by", To: "team", Cardinality: CardinalityOne, Inverse: "owns"},
			{From: "team", Predicate: "owns", To: "model", Cardinality: CardinalityMany, Inverse: "owned_by"},
		})
		writeConstraintSubject(t, p, "team-a", "team", `{}`)
		got, err := Evaluate(p, subject(map[string][]map[string]any{
			"owned_by": {{"id": "team-a", "type": "team"}},
		}), asOf)
		if err != nil {
			t.Fatal(err)
		}
		item := got.Items[0]
		if item.Status != StatusInvalid || !strings.Contains(item.Reason, "inverse relation") {
			t.Fatalf("item = %#v, want missing inverse", item)
		}
	})

	t.Run("inverse satisfied", func(t *testing.T) {
		p := constraintPack(t, []RelationDecl{
			{From: "model", Predicate: "owned_by", To: "team", Cardinality: CardinalityOne, Inverse: "owns"},
			{From: "team", Predicate: "owns", To: "model", Cardinality: CardinalityMany, Inverse: "owned_by"},
		})
		writeConstraintSubject(t, p, "team-a", "team", `{"owns":[{"id":"m1","type":"model"}]}`)
		got, err := Evaluate(p, subject(map[string][]map[string]any{
			"owned_by": {{"id": "team-a", "type": "team"}},
		}), asOf)
		if err != nil {
			t.Fatal(err)
		}
		item := got.Items[0]
		if item.Status != StatusSatisfied || item.Reason != "" {
			t.Fatalf("item = %#v, want satisfied", item)
		}
	})

	t.Run("unconstrained legacy entry stays satisfied", func(t *testing.T) {
		p := constraintPack(t, []RelationDecl{
			{From: "model", Predicate: "owned_by", To: "team"},
		})
		got, err := Evaluate(p, subject(map[string][]map[string]any{
			"owned_by": {{"id": "external-team"}},
		}), asOf)
		if err != nil {
			t.Fatal(err)
		}
		if got.Items[0].Status != StatusSatisfied {
			t.Fatalf("item = %#v, want satisfied", got.Items[0])
		}
	})
}

func TestValidateSubjectsReportsDeterministicDiagnostics(t *testing.T) {
	p := constraintPack(t, []RelationDecl{
		{From: "model", Predicate: "owned_by", To: "team", Cardinality: CardinalityOne, Inverse: "owns"},
		{From: "team", Predicate: "owns", To: "model", Cardinality: CardinalityMany, Inverse: "owned_by"},
	}, Requirement{
		ID: "model.owner", AppliesTo: "model", Kind: KindRelation, Predicate: "owned_by", Weight: 1,
	})
	writeConstraintSubject(t, p, "a-model", "model", `{"owned_by":[{"id":"team-a","type":"team"},{"id":"team-b","type":"model"}]}`)
	writeConstraintSubject(t, p, "team-a", "team", `{}`)
	writeConstraintSubject(t, p, "z-good", "model", `{"owned_by":[{"id":"team-b","type":"team"}]}`)
	writeConstraintSubject(t, p, "team-b", "team", `{"owns":[{"id":"z-good","type":"model"}]}`)

	diags := p.ValidateSubjects()
	if len(diags) == 0 {
		t.Fatal("ValidateSubjects returned no diagnostics")
	}
	var codes []string
	for _, d := range diags {
		if d.Path == "" || d.Message == "" || d.Code == "" {
			t.Fatalf("incomplete diagnostic: %#v", d)
		}
		codes = append(codes, d.Path+":"+d.Code)
	}
	first := codes[0]
	if !strings.HasPrefix(first, "subjects/a-model.json:") {
		t.Fatalf("diagnostics not sorted by subject file: %v", codes)
	}
	joined := strings.Join(codes, " ")
	for _, want := range []string{CodeRelationCardinality, CodeRelationTargetType, CodeRelationInverse} {
		if !strings.Contains(joined, want) {
			t.Fatalf("diagnostics %v missing code %q", codes, want)
		}
	}
	for _, bad := range codes {
		if strings.HasPrefix(bad, "subjects/z-good.json") || strings.HasPrefix(bad, "subjects/team-b.json") {
			t.Fatalf("valid subject reported diagnostic: %v", codes)
		}
	}
	// Deterministic across calls.
	again := p.ValidateSubjects()
	if len(again) != len(diags) {
		t.Fatalf("diagnostic count changed: %d vs %d", len(again), len(diags))
	}
	for i := range diags {
		if again[i] != diags[i] {
			t.Fatalf("diagnostics not deterministic at %d: %#v vs %#v", i, diags[i], again[i])
		}
	}
}

func TestValidateSubjectsMissingDirectory(t *testing.T) {
	p := constraintPack(t, nil)
	if diags := p.ValidateSubjects(); len(diags) != 0 {
		t.Fatalf("diagnostics = %#v, want none", diags)
	}
}
