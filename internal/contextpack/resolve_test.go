package contextpack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeResolveFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) string {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(body))
		return hex.EncodeToString(sum[:])
	}
	packHash := write("pack.json", `{
  "schemaVersion": "context/v1",
  "grades": [
    {"id": "unknown", "rank": 0},
    {"id": "observed", "rank": 2},
    {"id": "verified", "rank": 3}
  ],
  "subjectTypes": ["component", "decision", "fix", "convention"],
  "thresholds": {"answerable": 0.75},
  "requireSources": true
}`)
	termsHash := write("terms.json", `{
  "terms": [
    {"id": "retry", "name": "Retry backoff", "definition": "Bounded retry policy.", "source": "docs/retry.md", "owner": "platform"},
    {"id": "unsourced", "name": "Unsourced term", "definition": "A term without a source.", "source": "", "owner": "platform"}
  ]
}`)
	relationsHash := write("relations.json", `{
  "relations": [
    {"from": "decision", "predicate": "governs", "to": "component"},
    {"from": "fix", "predicate": "governs", "to": "component"},
    {"from": "convention", "predicate": "governs", "to": "component"},
    {"from": "component", "predicate": "depends_on", "to": "component"},
    {"from": "component", "predicate": "owned_by", "to": "team"}
  ]
}`)
	reqHash := write("requirements.json", `{
  "requirements": [
    {
      "id": "tests.recorded",
      "appliesTo": "component",
      "kind": "fact",
      "selector": "tests",
      "minGrade": "observed",
      "maxAgeDays": 30,
      "weight": 1,
      "settle": {"action": "run tests"}
    },
    {
      "id": "owned_by",
      "appliesTo": "component",
      "kind": "relation",
      "predicate": "owned_by",
      "minCount": 1,
      "weight": 1,
      "settle": {"action": "record owner"}
    }
  ]
}`)
	obsHash := write("observations/retry.md", "# Retry decision\n\nBackoff is deterministic and bounded.\n")

	write("subjects/component.alpha.json", `{
  "id": "component.alpha",
  "type": "component",
  "record": {
    "title": "Retry handler",
    "summary": "Bounded retry backoff and jitter",
    "tests": {"value": 5, "unit": "cases", "evidence": "observed", "source": "tests", "as_of": "2026-12-20", "note": ""}
  },
  "relations": {
    "owned_by": [{"id": "team-a"}],
    "depends_on": [{"id": "component.beta"}]
  }
}`)
	write("subjects/component.beta.json", `{
  "id": "component.beta",
  "type": "component",
  "record": {
    "title": "Export path",
    "summary": "Writes results",
    "tests": {"value": 4, "unit": "cases", "evidence": "observed", "source": "", "as_of": "2026-12-20", "note": ""}
  },
  "relations": {
    "owned_by": [{"id": "team-b"}]
  }
}`)
	write("subjects/decision.retry.json", `{
  "id": "decision.retry",
  "type": "decision",
  "record": {"title": "Retry policy", "summary": "Backoff stays deterministic", "decidedAt": "2026-12-20"},
  "relations": {"governs": [{"id": "component.alpha"}]}
}`)
	write("subjects/decision.retry-two.json", `{
  "id": "decision.retry-two",
  "type": "decision",
  "record": {"title": "Retry logging policy", "summary": "Retry backoff events are logged", "decidedAt": "2026-12-20"},
  "relations": {"governs": [{"id": "component.alpha"}]}
}`)
	write("subjects/fix.retry.json", `{
  "id": "fix.retry",
  "type": "fix",
  "record": {"title": "Retry cap fix", "summary": "Capped retry attempts to avoid stall", "fixedAt": "2026-12-20"},
  "claims": [
    {"predicate": "resolution", "value": "Cap retry attempts at three", "grade": "observed", "status": "current", "asOf": "2026-12-20", "source": "commit:abc123", "note": ""},
    {"predicate": "note", "value": "No source recorded for this note", "grade": "estimated", "status": "current", "asOf": "2026-12-20", "source": "", "note": ""}
  ],
  "relations": {"governs": [{"id": "component.alpha"}]}
}`)
	write("subjects/convention.retry.json", `{
  "id": "convention.retry",
  "type": "convention",
  "record": {"title": "Retry conventions", "summary": "Record a source for every retry tuning fact", "adoptedAt": "2026-12-20"},
  "claims": [
    {"predicate": "rule", "value": "Every retry tuning fact names its source", "grade": "verified", "status": "current", "asOf": "2026-12-20", "source": "docs/style.md", "note": ""}
  ],
  "relations": {"governs": [{"id": "component.beta"}]}
}`)

	claim := Claim{
		ID:          "decision.retry.rationale",
		Subject:     "decision.retry",
		Predicate:   "rationale",
		Value:       "Retry backoff is deterministic and bounded.",
		Grade:       "verified",
		Status:      "current",
		AsOf:        "2026-12-20",
		Source:      "docs/retry.md",
		CertifiedBy: "platform",
		Binding: &Binding{
			Evidence: []EvidenceRef{
				{Kind: EvidenceFile, Path: "observations/retry.md", SHA256: obsHash},
			},
			Definitions: []DefinitionRef{
				{Path: "pack.json", SHA256: packHash},
				{Path: "terms.json", SHA256: termsHash},
				{Path: "relations.json", SHA256: relationsHash},
				{Path: "requirements.json", SHA256: reqHash},
			},
			Evaluator: EvaluatorVersion,
		},
	}
	selfHash, err := ClaimSelfHash(claim)
	if err != nil {
		t.Fatal(err)
	}
	claim.SelfHash = selfHash
	body, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	write("claims/decision.retry.rationale.json", string(append(body, '\n')))
	return dir
}

func TestResolveTaskKeywordOrderAndSourceRefs(t *testing.T) {
	dir := writeResolveFixture(t)
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	res, err := ResolveTask(p, ResolveInput{Query: "retry backoff", AsOf: asOf})
	if err != nil {
		t.Fatal(err)
	}
	wantMatched := []string{"component.alpha", "decision.retry", "decision.retry-two", "convention.retry", "fix.retry"}
	if !reflect.DeepEqual(res.Matched, wantMatched) {
		t.Fatalf("matched = %v, want %v", res.Matched, wantMatched)
	}
	if len(res.Decisions) != 2 || res.Decisions[0].ID != "decision.retry" || res.Decisions[1].ID != "decision.retry-two" {
		t.Fatalf("decisions order = %#v", res.Decisions)
	}
	if len(res.Fixes) != 1 || res.Fixes[0].ID != "fix.retry" {
		t.Fatalf("fixes = %#v", res.Fixes)
	}
	if len(res.Conventions) != 1 || res.Conventions[0].ID != "convention.retry" {
		t.Fatalf("conventions = %#v", res.Conventions)
	}

	decision := res.Decisions[0]
	if decision.Match != "keyword" || decision.Score != 2 {
		t.Fatalf("decision match/score = %q/%d, want keyword/2", decision.Match, decision.Score)
	}
	if len(decision.Claims) != 1 {
		t.Fatalf("decision claims = %#v", decision.Claims)
	}
	claim := decision.Claims[0]
	if claim.Predicate != "rationale" || claim.Source != "docs/retry.md" || claim.State != EvidenceCurrent {
		t.Fatalf("decision claim = %#v", claim)
	}
	if !reflect.DeepEqual(decision.Sources, []string{"docs/retry.md"}) {
		t.Fatalf("decision sources = %v", decision.Sources)
	}
	if !reflect.DeepEqual(decision.Relations["governs"], []string{"component.alpha"}) {
		t.Fatalf("decision relations = %#v", decision.Relations)
	}

	fix := res.Fixes[0]
	if fix.Match != "keyword" || fix.Score != 1 {
		t.Fatalf("fix match/score = %q/%d, want keyword/1", fix.Match, fix.Score)
	}
	if len(fix.Claims) != 2 || fix.Claims[0].Predicate != "note" || fix.Claims[1].Predicate != "resolution" {
		t.Fatalf("fix claims order = %#v", fix.Claims)
	}
	if fix.Claims[1].Source != "commit:abc123" || fix.Claims[1].State != EvidenceCurrent {
		t.Fatalf("fix resolution claim = %#v", fix.Claims[1])
	}
	if !reflect.DeepEqual(fix.Sources, []string{"commit:abc123"}) {
		t.Fatalf("fix sources = %v", fix.Sources)
	}
}

func TestResolveTaskRelationTraversalAndGaps(t *testing.T) {
	dir := writeResolveFixture(t)
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	res, err := ResolveTask(p, ResolveInput{Subjects: []string{"component.alpha"}, AsOf: asOf})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Matched, []string{"component.alpha"}) {
		t.Fatalf("matched = %v", res.Matched)
	}
	if len(res.Decisions) != 2 || res.Decisions[0].Match != "relation" || res.Decisions[1].Match != "relation" {
		t.Fatalf("decisions via relation = %#v", res.Decisions)
	}
	if len(res.Conventions) != 1 || res.Conventions[0].ID != "convention.retry" {
		t.Fatalf("conventions via two-hop traversal = %#v", res.Conventions)
	}
	if len(res.Gaps) != 3 {
		t.Fatalf("gaps = %#v, want 3", res.Gaps)
	}
	if res.Gaps[0].Kind != "missing_source" || res.Gaps[0].Subject != "fix.retry" || res.Gaps[0].ID != "note" {
		t.Fatalf("gap[0] = %+v", res.Gaps[0])
	}
	if res.Gaps[1].Kind != "missing_source" || res.Gaps[1].Subject != "term" || res.Gaps[1].ID != "unsourced" {
		t.Fatalf("gap[1] = %+v", res.Gaps[1])
	}
	if res.Gaps[2].Kind != "coverage" || res.Gaps[2].Subject != "component.beta" ||
		res.Gaps[2].ID != "tests.recorded" || res.Gaps[2].Status != StatusMissing ||
		res.Gaps[2].Reason != "source reference is required" {
		t.Fatalf("gap[2] = %+v", res.Gaps[2])
	}
	if res.Gaps[2].Settle == nil || res.Gaps[2].Settle.Action != "run tests" {
		t.Fatalf("gap[2] settle = %#v", res.Gaps[2].Settle)
	}
}

func TestResolveTaskDeterministicRepeatAndLimit(t *testing.T) {
	dir := writeResolveFixture(t)
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	in := ResolveInput{Query: "retry backoff", AsOf: asOf}
	first, err := ResolveTask(p, in)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ResolveTask(p, in)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("resolve is not deterministic:\nfirst:  %#v\nsecond: %#v", first, second)
	}
	a, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("resolve JSON differs between runs:\n%s\n%s", a, b)
	}

	limited, err := ResolveTask(p, ResolveInput{Query: "retry backoff", AsOf: asOf, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !limited.Truncated {
		t.Fatal("limited resolve should report truncated")
	}
	if len(limited.Decisions) != 1 || limited.Decisions[0].ID != "decision.retry" ||
		len(limited.Fixes) != 0 || len(limited.Conventions) != 0 {
		t.Fatalf("limited records = %#v / %#v / %#v", limited.Decisions, limited.Fixes, limited.Conventions)
	}
}

func TestResolveTaskNoMatchAndErrors(t *testing.T) {
	dir := writeResolveFixture(t)
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	res, err := ResolveTask(p, ResolveInput{Query: "zebra", AsOf: asOf})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matched) != 0 || res.Decisions == nil || res.Fixes == nil || res.Conventions == nil {
		t.Fatalf("no-match result = %#v", res)
	}
	if len(res.Decisions) != 0 || len(res.Fixes) != 0 || len(res.Conventions) != 0 {
		t.Fatalf("no-match records = %#v / %#v / %#v", res.Decisions, res.Fixes, res.Conventions)
	}
	if len(res.Gaps) != 1 || res.Gaps[0].Kind != "no_match" || res.Gaps[0].ID != "resolve" ||
		!strings.Contains(res.Gaps[0].Reason, "zebra") {
		t.Fatalf("no-match gaps = %#v", res.Gaps)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"decisions":[]`, `"fixes":[]`, `"conventions":[]`, `"matched":[]`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("no-match JSON missing %s: %s", want, raw)
		}
	}

	if _, err := ResolveTask(p, ResolveInput{AsOf: asOf}); err == nil || !strings.Contains(err.Error(), "query or subject") {
		t.Fatalf("empty input error = %v", err)
	}
	if _, err := ResolveTask(p, ResolveInput{Subjects: []string{"no.such"}, AsOf: asOf}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown subject error = %v", err)
	}
}

func TestEvaluateRequireSources(t *testing.T) {
	dir := writeResolveFixture(t)
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !p.RequireSources {
		t.Fatal("fixture requireSources = false, want true")
	}
	asOf := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	beta, err := p.LoadSubject("component.beta")
	if err != nil {
		t.Fatal(err)
	}
	report, err := Evaluate(p, beta, asOf)
	if err != nil {
		t.Fatal(err)
	}
	var fact *Item
	for i := range report.Items {
		if report.Items[i].ID == "tests.recorded" {
			fact = &report.Items[i]
		}
	}
	if fact == nil || fact.Status != StatusMissing || fact.Reason != "source reference is required" {
		t.Fatalf("sourceless fact = %#v", fact)
	}
	if len(report.SourceGaps) != 1 || report.SourceGaps[0].Kind != "term" ||
		report.SourceGaps[0].ID != "unsourced" || report.SourceGaps[0].Settle.Action == "" {
		t.Fatalf("term source gaps = %#v", report.SourceGaps)
	}

	alpha, err := p.LoadSubject("component.alpha")
	if err != nil {
		t.Fatal(err)
	}
	clean, err := Evaluate(p, alpha, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if clean.Missing != 0 || !clean.Answerable {
		t.Fatalf("alpha report = %+v", clean)
	}
}

func TestDocsExampleContextPack(t *testing.T) {
	p, err := LoadDir(filepath.Join("..", "..", "docs", "examples", "context-pack"))
	if err != nil {
		t.Fatal(err)
	}
	if !p.RequireSources {
		t.Fatal("example pack requireSources = false, want true")
	}
	statuses := p.ClaimStatuses()
	if len(statuses) != 3 {
		t.Fatalf("example claims = %d, want 3", len(statuses))
	}
	for _, status := range statuses {
		if status.State != EvidenceCurrent {
			t.Fatalf("example claim %q state = %q: %v", status.ID, status.State, status.Reasons)
		}
	}
	subjects, err := p.LoadSubjects()
	if err != nil {
		t.Fatal(err)
	}
	if len(subjects) != 6 {
		t.Fatalf("example subjects = %d, want 6", len(subjects))
	}
	asOf := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	res, err := ResolveTask(p, ResolveInput{Query: "resolve source", AsOf: asOf})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Decisions) == 0 || res.Decisions[0].ID != "decision.local-first-resolve" {
		t.Fatalf("example decisions = %#v", res.Decisions)
	}
	if len(res.Fixes) == 0 || res.Fixes[0].ID != "fix.verify-claims-per-read" {
		t.Fatalf("example fixes = %#v", res.Fixes)
	}
	if len(res.Conventions) == 0 || res.Conventions[0].ID != "convention.sources-required" {
		t.Fatalf("example conventions = %#v", res.Conventions)
	}
	for _, group := range [][]ResolvedRecord{res.Decisions, res.Fixes, res.Conventions} {
		for _, record := range group {
			if len(record.Sources) == 0 || len(record.Claims) == 0 {
				t.Fatalf("example record %q missing sources/claims: %#v", record.ID, record)
			}
			for _, claim := range record.Claims {
				if claim.Source == "" || claim.State != EvidenceCurrent {
					t.Fatalf("example claim %q = %#v, want current with a source", claim.Predicate, claim)
				}
			}
		}
	}
	var exportGap *ResolveGap
	for i := range res.Gaps {
		if res.Gaps[i].Kind == "missing_source" {
			t.Fatalf("example resolve reported unexpected missing_source gap: %+v", res.Gaps[i])
		}
		if res.Gaps[i].Kind == "coverage" && res.Gaps[i].Subject == "component.export" &&
			res.Gaps[i].ID == "tests.recorded" {
			exportGap = &res.Gaps[i]
		}
	}
	if exportGap == nil || exportGap.Status != StatusMissing || exportGap.Reason != "source reference is required" {
		t.Fatalf("example gaps = %#v, want component.export tests.recorded missing source", res.Gaps)
	}
}
