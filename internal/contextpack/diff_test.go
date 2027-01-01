package contextpack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const diffPackJSON = `{
  "schemaVersion": "context/v1",
  "grades": [{"id":"unknown","rank":0},{"id":"observed","rank":2}],
  "subjectTypes": ["dataset"]
}`

const diffTermsJSON = `{"terms":[{"id":"coverage","name":"Coverage"}]}`

const diffRelationsJSON = `{"relations":[]}`

const diffBaseRequirementsJSON = `{
  "requirements": [
    {"id":"r.keep","appliesTo":"dataset","kind":"fact","selector":"profile.row_count","weight":1,"settle":{"action":"keep"}},
    {"id":"r.change","appliesTo":"dataset","kind":"fact","selector":"profile.old_count","weight":1,"settle":{"action":"refresh old"}}
  ]
}`

const diffCurrentRequirementsJSON = `{
  "requirements": [
    {"id":"r.keep","appliesTo":"dataset","kind":"fact","selector":"profile.row_count","weight":1,"settle":{"action":"keep"}},
    {"id":"r.change","appliesTo":"dataset","kind":"fact","selector":"profile.new_count","weight":1,"settle":{"action":"refresh new"}},
    {"id":"r.new","appliesTo":"dataset","kind":"fact","selector":"profile.row_count","weight":1,"settle":{"action":"add"}}
  ]
}`

const diffSubjectJSON = `{
  "id": "demo",
  "type": "dataset",
  "record": {
    "profile": {
      "row_count": {"value": 10, "evidence": "observed", "as_of": "2026-12-01"},
      "old_count": {"value": 5, "evidence": "observed", "as_of": "2026-12-01"}
    }
  },
  "relations": {}
}`

const diffObservationJSON = `{"grade": 0.8}`

func writeDiffPack(t *testing.T, requirements string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"pack.json":              diffPackJSON,
		"terms.json":             diffTermsJSON,
		"relations.json":         diffRelationsJSON,
		"requirements.json":      requirements,
		"subjects/demo.json":     diffSubjectJSON,
		"observations/eval.json": diffObservationJSON,
	}
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	packHash, err := hashFile(filepath.Join(dir, "pack.json"))
	if err != nil {
		t.Fatal(err)
	}
	termsHash, err := hashFile(filepath.Join(dir, "terms.json"))
	if err != nil {
		t.Fatal(err)
	}
	reqHash, err := hashFile(filepath.Join(dir, "requirements.json"))
	if err != nil {
		t.Fatal(err)
	}
	obsHash, err := hashFile(filepath.Join(dir, "observations/eval.json"))
	if err != nil {
		t.Fatal(err)
	}
	claim := Claim{
		ID:        "quality.grade",
		Subject:   "demo",
		Predicate: "quality.grade",
		Value:     0.8,
		Grade:     "observed",
		Status:    "current",
		AsOf:      "2026-12-01",
		Source:    "fixture",
		Binding: &Binding{
			Evidence: []EvidenceRef{{Kind: EvidenceFile, Path: "observations/eval.json", SHA256: obsHash}},
			Definitions: []DefinitionRef{
				{Path: "pack.json", SHA256: packHash},
				{Path: "terms.json", SHA256: termsHash},
				{Path: "requirements.json", SHA256: reqHash},
			},
			Evaluator: EvaluatorVersion,
		},
	}
	self, err := ClaimSelfHash(claim)
	if err != nil {
		t.Fatal(err)
	}
	claim.SelfHash = self
	body, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	claimsDir := filepath.Join(dir, "claims")
	if err := os.MkdirAll(claimsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claimsDir, "quality.grade.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDiffReportsCoverageAndClaimImpact(t *testing.T) {
	baseDir := writeDiffPack(t, diffBaseRequirementsJSON)
	currentDir := writeDiffPack(t, diffCurrentRequirementsJSON)
	// Carry the baseline claim document into the current pack unchanged so it
	// still binds the baseline requirements.json hash.
	claimBytes, err := os.ReadFile(filepath.Join(baseDir, "claims", "quality.grade.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(currentDir, "claims", "quality.grade.json"), claimBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	base, err := LoadDir(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	current, err := LoadDir(currentDir)
	if err != nil {
		t.Fatal(err)
	}

	// Baseline claim is current; editing requirements.json without re-sealing
	// the claim makes the same claim stale in the current pack.
	if got := base.ClaimStatus(base.Claims[0]); got.State != EvidenceCurrent {
		t.Fatalf("baseline claim state = %q, reasons %v", got.State, got.Reasons)
	}
	if got := current.ClaimStatus(current.Claims[0]); got.State != StatusStale {
		t.Fatalf("current claim state = %q, reasons %v", got.State, got.Reasons)
	}

	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	report, err := Diff(base, current, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Impacted {
		t.Fatal("impacted = false, want true")
	}
	if len(report.Requirements) != 2 {
		t.Fatalf("requirements = %#v, want changed r.change and added r.new", report.Requirements)
	}
	if report.Requirements[0].ID != "r.change" || report.Requirements[0].Change != ChangeChanged {
		t.Fatalf("requirements[0] = %#v", report.Requirements[0])
	}
	if report.Requirements[1].ID != "r.new" || report.Requirements[1].Change != ChangeAdded {
		t.Fatalf("requirements[1] = %#v", report.Requirements[1])
	}
	if len(report.Subjects) != 1 {
		t.Fatalf("subjects = %#v, want demo", report.Subjects)
	}
	subject := report.Subjects[0]
	if subject.Subject != "demo" || subject.Added || subject.Removed {
		t.Fatalf("subject = %#v", subject)
	}
	if subject.OldCoverage == nil || *subject.OldCoverage != 1 {
		t.Fatalf("old coverage = %v, want 1", subject.OldCoverage)
	}
	if subject.NewCoverage == nil || *subject.NewCoverage <= 0 || *subject.NewCoverage >= 1 {
		t.Fatalf("new coverage = %v, want partial", subject.NewCoverage)
	}
	if subject.OldAnswerable == nil || !*subject.OldAnswerable {
		t.Fatalf("old answerable = %v, want true", subject.OldAnswerable)
	}
	if subject.NewAnswerable == nil || *subject.NewAnswerable {
		t.Fatalf("new answerable = %v, want false", subject.NewAnswerable)
	}
	wantChanges := map[string][2]string{
		"r.change": {"satisfied", "missing"},
		"r.new":    {"", "satisfied"},
	}
	if len(subject.Changes) != len(wantChanges) {
		t.Fatalf("subject changes = %#v", subject.Changes)
	}
	for _, ch := range subject.Changes {
		want, ok := wantChanges[ch.Requirement]
		if !ok || ch.From != want[0] || ch.To != want[1] {
			t.Fatalf("unexpected change %#v (want %v)", ch, wantChanges)
		}
	}

	if len(report.Claims) != 1 {
		t.Fatalf("claims = %#v, want quality.grade", report.Claims)
	}
	claim := report.Claims[0]
	if claim.ID != "quality.grade" || claim.Change != ChangeChanged || claim.OldState != EvidenceCurrent || claim.NewState != StatusStale {
		t.Fatalf("claim impact = %#v", claim)
	}
	if len(claim.Reasons) == 0 || claim.Reasons[0] == "" {
		t.Fatalf("claim reasons = %v", claim.Reasons)
	}

	// Deterministic JSON encoding.
	first, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Diff(base, current, asOf)
	if err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("diff is not deterministic\nfirst:  %s\nsecond: %s", first, second)
	}
}

func TestDiffNoChanges(t *testing.T) {
	dir := writeDiffPack(t, diffBaseRequirementsJSON)
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	report, err := Diff(p, p, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if report.Impacted {
		t.Fatalf("impacted = true, want false: %#v", report)
	}
	if report.Requirements == nil || report.Relations == nil || report.Terms == nil ||
		report.Subjects == nil || report.Claims == nil {
		t.Fatalf("diff slices must be non-nil for stable JSON: %#v", report)
	}
	if len(report.Requirements)+len(report.Relations)+len(report.Terms)+len(report.Subjects)+len(report.Claims) != 0 {
		t.Fatalf("no-change diff is not empty: %#v", report)
	}
}
