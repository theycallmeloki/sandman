package contextpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validPackJSON = `{
  "schemaVersion": "context/v1",
  "grades": [{"id":"unknown","rank":0},{"id":"observed","rank":2}],
  "subjectTypes": ["dataset"],
  "thresholds": {"answerable": 0.75}
}`

const validTermsJSON = `{"terms":[{"id":"coverage","name":"Coverage"}]}`

const validRelationsJSON = `{"relations":[{"from":"dataset","predicate":"owned_by","to":"team"}]}`

const validRequirementsJSON = `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"fact","selector":"a.b","weight":1,"settle":{"action":"fix"}}]}`

func validPackFiles() map[string]string {
	return map[string]string{
		"pack.json":         validPackJSON,
		"terms.json":        validTermsJSON,
		"relations.json":    validRelationsJSON,
		"requirements.json": validRequirementsJSON,
	}
}

func writePackDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadDirExample(t *testing.T) {
	p, err := LoadDir(filepath.Join("testdata", "example"))
	if err != nil {
		t.Fatal(err)
	}
	if p.SchemaVersion != SchemaVersion {
		t.Fatalf("schemaVersion = %q", p.SchemaVersion)
	}
	if len(p.Requirements) != 6 {
		t.Fatalf("requirements = %d, want 6", len(p.Requirements))
	}
	if len(p.Terms) != 2 || p.Terms[0].ID != "coverage" {
		t.Fatalf("terms = %#v", p.Terms)
	}
	if len(p.Relations) != 1 || p.Relations[0].Predicate != "owned_by" {
		t.Fatalf("relations = %#v", p.Relations)
	}
	if rank, ok := p.gradeRank("observed"); !ok || rank != 2 {
		t.Fatalf("observed rank = %d, %v", rank, ok)
	}
	if p.Thresholds == nil || p.Thresholds.Answerable == nil || *p.Thresholds.Answerable != 0.75 {
		t.Fatalf("thresholds = %#v", p.Thresholds)
	}
}

func TestLoadDirValid(t *testing.T) {
	p, err := LoadDir(writePackDir(t, validPackFiles()))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Requirements) != 1 || p.Requirements[0].ID != "r1" {
		t.Fatalf("requirements = %#v", p.Requirements)
	}
}

func TestLoadDirTermSemanticMetadata(t *testing.T) {
	files := validPackFiles()
	files["terms.json"] = `{"terms":[{
		"id":"coverage",
		"name":"Coverage",
		"displayName":"Evidence coverage",
		"definition":"Share of required weight.",
		"synonyms":["readiness"],
		"instructions":"Use with answerability.",
		"examples":["0.82"],
		"groupLabels":["quality","evidence"]
	}]}`
	p, err := LoadDir(writePackDir(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Terms) != 1 {
		t.Fatalf("terms = %#v", p.Terms)
	}
	term := p.Terms[0]
	if term.DisplayName != "Evidence coverage" || term.Instructions != "Use with answerability." ||
		len(term.Examples) != 1 || term.Examples[0] != "0.82" ||
		len(term.GroupLabels) != 2 || term.GroupLabels[0] != "quality" {
		t.Fatalf("term semantic metadata = %#v", term)
	}
}

func TestLoadDirTermSemanticMetadataRejectsUnknownAndWrongShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		term string
	}{
		{"unknown field", `{"id":"a","name":"A","bogus":true}`},
		{"instructions wrong kind", `{"id":"a","name":"A","instructions":1}`},
		{"examples wrong kind", `{"id":"a","name":"A","examples":"x"}`},
		{"groupLabels wrong kind", `{"id":"a","name":"A","groupLabels":[1]}`},
		{"displayName wrong kind", `{"id":"a","name":"A","displayName":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := validPackFiles()
			files["terms.json"] = `{"terms":[` + tc.term + `]}`
			if _, err := LoadDir(writePackDir(t, files)); err == nil {
				t.Fatal("invalid term metadata accepted")
			}
		})
	}
}

func TestLoadDirInvalid(t *testing.T) {
	tests := []struct {
		name string
		file string
		body string
		want string
	}{
		{
			name: "wrong schema version",
			file: "pack.json",
			body: `{"schemaVersion":"context/v2","grades":[{"id":"observed","rank":1}],"subjectTypes":["dataset"]}`,
			want: "schemaVersion",
		},
		{
			name: "no grades",
			file: "pack.json",
			body: `{"schemaVersion":"context/v1","grades":[],"subjectTypes":["dataset"]}`,
			want: "at least one grade",
		},
		{
			name: "duplicate grade id",
			file: "pack.json",
			body: `{"schemaVersion":"context/v1","grades":[{"id":"observed","rank":0},{"id":"observed","rank":1}],"subjectTypes":["dataset"]}`,
			want: "duplicate id",
		},
		{
			name: "duplicate grade rank",
			file: "pack.json",
			body: `{"schemaVersion":"context/v1","grades":[{"id":"unknown","rank":0},{"id":"observed","rank":0}],"subjectTypes":["dataset"]}`,
			want: "duplicate rank",
		},
		{
			name: "empty subject types",
			file: "pack.json",
			body: `{"schemaVersion":"context/v1","grades":[{"id":"observed","rank":1}],"subjectTypes":[]}`,
			want: "subjectTypes must not be empty",
		},
		{
			name: "empty subject type entry",
			file: "pack.json",
			body: `{"schemaVersion":"context/v1","grades":[{"id":"observed","rank":1}],"subjectTypes":[""]}`,
			want: "empty type",
		},
		{
			name: "unknown pack field",
			file: "pack.json",
			body: `{"schemaVersion":"context/v1","grades":[{"id":"observed","rank":1}],"subjectTypes":["dataset"],"bogus":true}`,
			want: `unknown field "bogus"`,
		},
		{
			name: "trailing json",
			file: "pack.json",
			body: validPackJSON + "\n{}",
			want: "trailing JSON",
		},
		{
			name: "duplicate requirement id",
			file: "requirements.json",
			body: `{"requirements":[
				{"id":"r1","appliesTo":"dataset","kind":"fact","selector":"a","weight":1},
				{"id":"r1","appliesTo":"dataset","kind":"fact","selector":"b","weight":1}
			]}`,
			want: "duplicate id",
		},
		{
			name: "empty requirement id",
			file: "requirements.json",
			body: `{"requirements":[{"id":"","appliesTo":"dataset","kind":"fact","selector":"a","weight":1}]}`,
			want: "empty id",
		},
		{
			name: "invalid requirement kind",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"guess","selector":"a","weight":1}]}`,
			want: "invalid kind",
		},
		{
			name: "zero weight",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"fact","selector":"a","weight":0}]}`,
			want: "weight must be > 0",
		},
		{
			name: "undeclared appliesTo",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"table","kind":"fact","selector":"a","weight":1}]}`,
			want: "appliesTo",
		},
		{
			name: "undeclared minGrade",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"fact","selector":"a","minGrade":"verified","weight":1}]}`,
			want: "minGrade",
		},
		{
			name: "malformed selector",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"fact","selector":"a..b","weight":1}]}`,
			want: "empty token",
		},
		{
			name: "fact missing selector",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"fact","weight":1}]}`,
			want: "selector is required",
		},
		{
			name: "claim missing predicate",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"claim","weight":1}]}`,
			want: "predicate is required",
		},
		{
			name: "artifact missing name",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"artifact","weight":1}]}`,
			want: "artifact is required",
		},
		{
			name: "relation missing predicate",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"relation","weight":1}]}`,
			want: "predicate is required",
		},
		{
			name: "negative maxAgeDays",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"fact","selector":"a","maxAgeDays":-1,"weight":1}]}`,
			want: "maxAgeDays",
		},
		{
			name: "negative minCount",
			file: "requirements.json",
			body: `{"requirements":[{"id":"r1","appliesTo":"dataset","kind":"relation","predicate":"p","minCount":-1,"weight":1}]}`,
			want: "minCount",
		},
		{
			name: "duplicate term id",
			file: "terms.json",
			body: `{"terms":[{"id":"t"},{"id":"t"}]}`,
			want: "duplicate id",
		},
		{
			name: "empty term id",
			file: "terms.json",
			body: `{"terms":[{"id":""}]}`,
			want: "empty id",
		},
		{
			name: "empty relation endpoint",
			file: "relations.json",
			body: `{"relations":[{"from":"","predicate":"owned_by","to":"team"}]}`,
			want: "from, predicate, and to are required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := validPackFiles()
			files[tt.file] = tt.body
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

func TestLoadDirMissingFile(t *testing.T) {
	files := validPackFiles()
	delete(files, "terms.json")
	_, err := LoadDir(writePackDir(t, files))
	if err == nil || !strings.Contains(err.Error(), "terms.json") {
		t.Fatalf("error = %v, want missing terms.json", err)
	}
}
