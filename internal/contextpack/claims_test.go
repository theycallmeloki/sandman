package contextpack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const qualityObservation = `{"grade": 0.9}`

func writeTestFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func resealClaim(t *testing.T, c *Claim) {
	t.Helper()
	selfHash, err := ClaimSelfHash(*c)
	if err != nil {
		t.Fatal(err)
	}
	c.SelfHash = selfHash
}

func writeClaimFile(t *testing.T, dir, name string, c Claim) {
	t.Helper()
	body, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, filepath.Join("claims", name), string(body))
}

// newClaimPack writes a pack whose requirement asks for a quality.grade
// claim, plus one observation file the claim can bind.
func newClaimPack(t *testing.T) string {
	t.Helper()
	files := validPackFiles()
	files["terms.json"] = `{"terms":[{"id":"coverage","name":"Coverage"}]}`
	files["requirements.json"] = `{"requirements":[{"id":"quality.grade","appliesTo":"dataset","kind":"claim","predicate":"quality.grade","minGrade":"observed","weight":1,"settle":{"action":"refresh the quality assessment"}}]}`
	dir := writePackDir(t, files)
	writeTestFile(t, dir, "observations/quality.json", qualityObservation)
	return dir
}

func packClaim(t *testing.T, dir string) Claim {
	t.Helper()
	claim := Claim{
		ID:          "quality.grade",
		Subject:     "demo",
		Predicate:   "quality.grade",
		Value:       0.9,
		Grade:       "observed",
		Status:      "current",
		AsOf:        "2026-12-01",
		Source:      "quality report",
		CertifiedBy: "data",
		Binding: &Binding{
			Evaluator: EvaluatorVersion,
			Evidence: []EvidenceRef{{
				Kind:   EvidenceFile,
				Path:   "observations/quality.json",
				SHA256: fileSHA(t, filepath.Join(dir, "observations", "quality.json")),
			}},
			Definitions: []DefinitionRef{
				{Path: "terms.json", SHA256: fileSHA(t, filepath.Join(dir, "terms.json"))},
				{Path: "requirements.json", SHA256: fileSHA(t, filepath.Join(dir, "requirements.json"))},
			},
		},
	}
	resealClaim(t, &claim)
	return claim
}

func mustLoad(t *testing.T, dir string) *Pack {
	t.Helper()
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func claimStatusFor(t *testing.T, p *Pack, id string) ClaimStatus {
	t.Helper()
	c, ok := p.FindClaim(id)
	if !ok {
		t.Fatalf("claim %q not found", id)
	}
	return p.ClaimStatus(*c)
}

func TestLoadDirOptionalClaims(t *testing.T) {
	dir := newClaimPack(t)
	p := mustLoad(t, dir)
	if p.Dir != dir {
		t.Fatalf("Dir = %q, want %q", p.Dir, dir)
	}
	if len(p.Claims) != 0 {
		t.Fatalf("claims = %d, want 0 without a claims directory", len(p.Claims))
	}

	writeClaimFile(t, dir, "b.json", packClaim(t, dir))

	second := packClaim(t, dir)
	second.ID = "dataset.owner"
	second.Predicate = "dataset.owner"
	second.Value = "data"
	resealClaim(t, &second)
	writeClaimFile(t, dir, "a.json", second)

	p = mustLoad(t, dir)
	if len(p.Claims) != 2 {
		t.Fatalf("claims = %d, want 2", len(p.Claims))
	}
	// Claims load in file-name order (a.json before b.json).
	if p.Claims[0].ID != "dataset.owner" || p.Claims[1].ID != "quality.grade" {
		t.Fatalf("claim load order = %q, %q", p.Claims[0].ID, p.Claims[1].ID)
	}
	statuses := p.ClaimStatuses()
	if len(statuses) != 2 || statuses[0].ID != "dataset.owner" || statuses[1].ID != "quality.grade" {
		t.Fatalf("statuses not sorted by id: %#v", statuses)
	}
	if statuses[0].State != "current" || statuses[1].State != "current" {
		t.Fatalf("states = %q, %q", statuses[0].State, statuses[1].State)
	}
}

func TestLoadDirRejectsInvalidClaims(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Claim)
		want   string
	}{
		{"missing selfHash", func(c *Claim) { c.SelfHash = "" }, "selfHash is required"},
		{"bad selfHash", func(c *Claim) { c.SelfHash = "deadbeef" }, "selfHash must be 64 lowercase hex"},
		{"unbound claim", func(c *Claim) { c.Binding = nil }, "binding is required"},
		{"empty evidence", func(c *Claim) { c.Binding.Evidence = nil }, "evidence must not be empty"},
		{"empty definitions", func(c *Claim) { c.Binding.Definitions = nil }, "definitions must not be empty"},
		{"wrong evaluator", func(c *Claim) { c.Binding.Evaluator = "context/v2" }, "evaluator must be"},
		{"empty id", func(c *Claim) { c.ID = "" }, "empty id"},
		{"empty subject", func(c *Claim) { c.Subject = "" }, "empty subject"},
		{"empty predicate", func(c *Claim) { c.Predicate = "" }, "empty predicate"},
		{"empty grade", func(c *Claim) { c.Grade = "" }, "empty grade"},
		{"undeclared grade", func(c *Claim) { c.Grade = "verified" }, "not a declared grade"},
		{"invalid status", func(c *Claim) { c.Status = "fresh" }, "invalid status"},
		{"bad definition path", func(c *Claim) {
			c.Binding.Definitions[0].Path = "other.json"
		}, "is not a pack file"},
		{"absolute definition path", func(c *Claim) {
			c.Binding.Definitions[0].Path = "/terms.json"
		}, "is not a pack file"},
		{"duplicate definition", func(c *Claim) {
			c.Binding.Definitions[1].Path = c.Binding.Definitions[0].Path
		}, "duplicate definition"},
		{"bad definition hash", func(c *Claim) {
			c.Binding.Definitions[0].SHA256 = "deadbeef"
		}, "sha256 must be 64 lowercase hex"},
		{"invalid evidence kind", func(c *Claim) { c.Binding.Evidence[0].Kind = "guess" }, "invalid kind"},
		{"absolute evidence path", func(c *Claim) {
			c.Binding.Evidence[0].Path = "/etc/passwd"
		}, "safe pack-relative path"},
		{"parent evidence path", func(c *Claim) {
			c.Binding.Evidence[0].Path = "../outside.json"
		}, "safe pack-relative path"},
		{"empty evidence path", func(c *Claim) { c.Binding.Evidence[0].Path = "" }, "safe pack-relative path"},
		{"directory evidence path", func(c *Claim) { c.Binding.Evidence[0].Path = "." }, "safe pack-relative path"},
		{"bad file hash", func(c *Claim) {
			c.Binding.Evidence[0].SHA256 = strings.Repeat("A", 64)
		}, "file sha256 must be 64 lowercase hex"},
		{"commit without id", func(c *Claim) {
			c.Binding.Evidence = []EvidenceRef{{Kind: EvidenceCommit}}
		}, "commit is required"},
		{"observation without id", func(c *Claim) {
			c.Binding.Evidence = []EvidenceRef{{Kind: EvidenceObservation}}
		}, "observationId is required"},
		{"sha256 without hash", func(c *Claim) {
			c.Binding.Evidence = []EvidenceRef{{Kind: EvidenceSHA256}}
		}, "sha256 must be 64 lowercase hex"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := newClaimPack(t)
			claim := packClaim(t, dir)
			tt.mutate(&claim)
			writeClaimFile(t, dir, "c.json", claim)
			_, err := LoadDir(dir)
			if err == nil {
				t.Fatal("LoadDir succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want substring %q", err, tt.want)
			}
			if !strings.Contains(err.Error(), "claims") || !strings.Contains(err.Error(), "c.json") {
				t.Fatalf("error should name the claim file: %q", err)
			}
		})
	}
}

func TestLoadDirRejectsUnknownClaimFields(t *testing.T) {
	dir := newClaimPack(t)
	writeTestFile(t, dir, "claims/c.json", `{"id":"c","subject":"dataset"}`)
	_, err := LoadDir(dir)
	if err == nil || !strings.Contains(err.Error(), "c.json") {
		t.Fatalf("error = %v, want path-named unknown-field error", err)
	}
}

func TestLoadDirRejectsDuplicateClaims(t *testing.T) {
	t.Run("duplicate id", func(t *testing.T) {
		dir := newClaimPack(t)
		first := packClaim(t, dir)
		second := packClaim(t, dir)
		second.Predicate = "quality.other"
		writeClaimFile(t, dir, "a.json", first)
		writeClaimFile(t, dir, "b.json", second)
		_, err := LoadDir(dir)
		if err == nil || !strings.Contains(err.Error(), "duplicate id") {
			t.Fatalf("error = %v, want duplicate id", err)
		}
	})

	t.Run("duplicate subject and predicate", func(t *testing.T) {
		dir := newClaimPack(t)
		first := packClaim(t, dir)
		second := packClaim(t, dir)
		second.ID = "quality.grade.2"
		writeClaimFile(t, dir, "a.json", first)
		writeClaimFile(t, dir, "b.json", second)
		_, err := LoadDir(dir)
		if err == nil || !strings.Contains(err.Error(), "duplicate subject") {
			t.Fatalf("error = %v, want duplicate subject", err)
		}
	})
}

func TestClaimSelfHashDetectsClaimDocumentEdit(t *testing.T) {
	dir := newClaimPack(t)
	claim := packClaim(t, dir)
	writeClaimFile(t, dir, "quality.json", claim)
	p := mustLoad(t, dir)
	if status := claimStatusFor(t, p, "quality.grade"); status.State != "current" {
		t.Fatalf("initial state = %q, want current (reasons %v)", status.State, status.Reasons)
	}

	// Edit the statement itself without updating its selfHash.
	path := filepath.Join(dir, "claims", "quality.json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	doc["value"] = 0.1
	body, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, "claims/quality.json", string(body))

	p = mustLoad(t, dir)
	status := claimStatusFor(t, p, "quality.grade")
	if status.State != StatusStale {
		t.Fatalf("state after claim edit = %q, want stale", status.State)
	}
	if !strings.Contains(strings.Join(status.Reasons, "; "), "selfHash") {
		t.Fatalf("reasons = %v, want selfHash mismatch", status.Reasons)
	}
}

func TestEvaluateClaimRequirementMaxAgeDays(t *testing.T) {
	dir := newClaimPack(t)
	files := validPackFiles()
	files["terms.json"] = `{"terms":[{"id":"coverage","name":"Coverage"}]}`
	files["requirements.json"] = `{"requirements":[{"id":"quality.grade","appliesTo":"dataset","kind":"claim","predicate":"quality.grade","minGrade":"observed","maxAgeDays":30,"weight":1,"settle":{"action":"refresh the quality assessment"}}]}`
	dir = writePackDir(t, files)
	writeTestFile(t, dir, "observations/quality.json", qualityObservation)
	writeClaimFile(t, dir, "quality.json", packClaim(t, dir))
	p := mustLoad(t, dir)
	s := &Subject{ID: "demo", Type: "dataset"}

	fresh, err := time.Parse("2006-01-02", "2026-12-10")
	if err != nil {
		t.Fatal(err)
	}
	report, err := Evaluate(p, s, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if report.Items[0].Status != StatusSatisfied {
		t.Fatalf("fresh status = %q, want satisfied (reasons %v)", report.Items[0].Status, report.Items[0].Reason)
	}

	stale, err := time.Parse("2006-01-02", "2027-01-15")
	if err != nil {
		t.Fatal(err)
	}
	report, err = Evaluate(p, s, stale)
	if err != nil {
		t.Fatal(err)
	}
	item := report.Items[0]
	if item.Status != StatusStale {
		t.Fatalf("stale status = %q, want stale", item.Status)
	}
	if !strings.Contains(item.Reason, "older than 30 days") {
		t.Fatalf("reason = %q, want age reason", item.Reason)
	}
	if report.Stale != 1 || report.Satisfied != 0 || report.Coverage != 0 {
		t.Fatalf("report counts = %+v", report)
	}
}

func TestEvaluateRelationRequirement(t *testing.T) {
	req := Requirement{
		ID:        "lineage.owner",
		AppliesTo: "dataset",
		Kind:      KindRelation,
		Predicate: "owned_by",
		MinCount:  1,
		Weight:    1,
	}
	p := testPack(req)
	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	missing := &Subject{ID: "demo", Type: "dataset"}
	report, err := Evaluate(p, missing, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if report.Items[0].Status != StatusMissing {
		t.Fatalf("missing relation status = %q, want missing", report.Items[0].Status)
	}
	if report.Missing != 1 || report.Coverage != 0 {
		t.Fatalf("report = %+v", report)
	}

	present := &Subject{
		ID:   "demo",
		Type: "dataset",
		Relations: map[string][]map[string]any{
			"owned_by": {{"id": "team-data"}},
		},
	}
	report, err = Evaluate(p, present, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if report.Items[0].Status != StatusSatisfied {
		t.Fatalf("present relation status = %q, want satisfied", report.Items[0].Status)
	}
	if report.Satisfied != 1 || report.Coverage != 1 {
		t.Fatalf("report = %+v", report)
	}
}

func TestClaimStatusDrift(t *testing.T) {
	dir := newClaimPack(t)
	writeClaimFile(t, dir, "quality.json", packClaim(t, dir))

	status := claimStatusFor(t, mustLoad(t, dir), "quality.grade")
	if status.State != "current" {
		t.Fatalf("state = %q, want current (reasons %v)", status.State, status.Reasons)
	}
	if len(status.Evidence) != 1 || status.Evidence[0].State != "current" {
		t.Fatalf("evidence = %#v", status.Evidence)
	}
	if status.Evidence[0].ActualSHA256 != status.Evidence[0].ExpectedSHA256 {
		t.Fatalf("actual = %q, expected = %q", status.Evidence[0].ActualSHA256, status.Evidence[0].ExpectedSHA256)
	}
	for _, d := range status.Definitions {
		if d.State != "current" {
			t.Fatalf("definition %s state = %q, reasons %v", d.Path, d.State, status.Reasons)
		}
	}

	writeTestFile(t, dir, "observations/quality.json", `{"grade": 0.1}`)
	status = claimStatusFor(t, mustLoad(t, dir), "quality.grade")
	if status.State != "stale" {
		t.Fatalf("state = %q, want stale", status.State)
	}
	if status.Evidence[0].State != "changed" {
		t.Fatalf("evidence state = %q, want changed", status.Evidence[0].State)
	}
	if status.Evidence[0].ActualSHA256 == status.Evidence[0].ExpectedSHA256 {
		t.Fatal("changed evidence should report a different actual hash")
	}
	if !strings.Contains(strings.Join(status.Reasons, "; "), "changed") {
		t.Fatalf("reasons = %v, want changed", status.Reasons)
	}

	writeTestFile(t, dir, "observations/quality.json", qualityObservation)
	status = claimStatusFor(t, mustLoad(t, dir), "quality.grade")
	if status.State != "current" {
		t.Fatalf("restored state = %q, want current (reasons %v)", status.State, status.Reasons)
	}

	writeTestFile(t, dir, "terms.json", `{"terms":[{"id":"coverage","name":"Coverage v2"}]}`)
	status = claimStatusFor(t, mustLoad(t, dir), "quality.grade")
	if status.State != "stale" {
		t.Fatalf("state after definition change = %q, want stale", status.State)
	}
	var definitionChanged bool
	for _, d := range status.Definitions {
		if d.Path == "terms.json" && d.State == "changed" {
			definitionChanged = true
		}
	}
	if !definitionChanged {
		t.Fatalf("definitions = %#v, want terms.json changed", status.Definitions)
	}
	if status.Evidence[0].State != "current" {
		t.Fatalf("evidence state = %q, want current", status.Evidence[0].State)
	}
}

func TestClaimStatusStoredStates(t *testing.T) {
	t.Run("revoked", func(t *testing.T) {
		dir := newClaimPack(t)
		claim := packClaim(t, dir)
		claim.Status = StatusRevoked
		writeClaimFile(t, dir, "quality.json", claim)
		status := claimStatusFor(t, mustLoad(t, dir), "quality.grade")
		if status.State != StatusRevoked {
			t.Fatalf("state = %q, want revoked", status.State)
		}
		if !strings.Contains(strings.Join(status.Reasons, "; "), "revoked") {
			t.Fatalf("reasons = %v", status.Reasons)
		}
	})

	t.Run("stale survives restored evidence", func(t *testing.T) {
		dir := newClaimPack(t)
		claim := packClaim(t, dir)
		claim.Status = StatusStale
		writeClaimFile(t, dir, "quality.json", claim)
		writeTestFile(t, dir, "observations/quality.json", `{"grade": 0.1}`)
		writeTestFile(t, dir, "observations/quality.json", qualityObservation)
		status := claimStatusFor(t, mustLoad(t, dir), "quality.grade")
		if status.State != StatusStale {
			t.Fatalf("state = %q, want stale", status.State)
		}
		if status.Evidence[0].State != "current" {
			t.Fatalf("evidence state = %q, want current", status.Evidence[0].State)
		}
		if !strings.Contains(strings.Join(status.Reasons, "; "), "stored status is stale") {
			t.Fatalf("reasons = %v", status.Reasons)
		}
	})

	t.Run("revoked wins over missing evidence", func(t *testing.T) {
		dir := newClaimPack(t)
		claim := packClaim(t, dir)
		claim.Status = StatusRevoked
		claim.Binding.Evidence[0].Path = "observations/missing.json"
		writeClaimFile(t, dir, "quality.json", claim)
		status := claimStatusFor(t, mustLoad(t, dir), "quality.grade")
		if status.State != StatusRevoked {
			t.Fatalf("state = %q, want revoked", status.State)
		}
	})
}

func TestClaimStatusMissingEvidence(t *testing.T) {
	dir := newClaimPack(t)
	claim := packClaim(t, dir)
	claim.Binding.Evidence[0].Path = "observations/missing.json"
	writeClaimFile(t, dir, "quality.json", claim)

	status := claimStatusFor(t, mustLoad(t, dir), "quality.grade")
	if status.State != "stale" {
		t.Fatalf("state = %q, want stale", status.State)
	}
	if len(status.Evidence) != 1 || status.Evidence[0].State != "missing" {
		t.Fatalf("evidence = %#v, want one missing row", status.Evidence)
	}
	if !strings.Contains(status.Evidence[0].Reason, "missing") {
		t.Fatalf("reason = %q, want missing", status.Evidence[0].Reason)
	}
	if !strings.Contains(strings.Join(status.Reasons, "; "), "missing") {
		t.Fatalf("claim reasons = %v, want missing", status.Reasons)
	}
}

func TestClaimStatusImmutableEvidence(t *testing.T) {
	dir := newClaimPack(t)
	claim := packClaim(t, dir)
	claim.Binding.Evidence = []EvidenceRef{
		{Kind: EvidenceCommit, Repo: "repo", Branch: "main", Commit: "abc123", Path: "data/x.csv", SHA256: strings.Repeat("a", 64)},
		{Kind: EvidenceObservation, ObservationID: "obs-1", SHA256: strings.Repeat("b", 64)},
		{Kind: EvidenceSHA256, SHA256: strings.Repeat("c", 64)},
	}
	resealClaim(t, &claim)
	writeClaimFile(t, dir, "quality.json", claim)

	status := claimStatusFor(t, mustLoad(t, dir), "quality.grade")
	if status.State != "current" {
		t.Fatalf("state = %q, want current (reasons %v)", status.State, status.Reasons)
	}
	if len(status.Evidence) != 3 {
		t.Fatalf("evidence rows = %d, want 3", len(status.Evidence))
	}
	for _, e := range status.Evidence {
		if e.State != "recorded" {
			t.Fatalf("evidence %s state = %q, want recorded", e.Kind, e.State)
		}
	}
	commit := status.Evidence[0]
	if commit.Repo != "repo" || commit.Branch != "main" || commit.Commit != "abc123" || commit.Path != "data/x.csv" {
		t.Fatalf("commit evidence = %#v", commit)
	}
	if commit.ExpectedSHA256 != strings.Repeat("a", 64) {
		t.Fatalf("commit expected sha = %q", commit.ExpectedSHA256)
	}
	observation := status.Evidence[1]
	if observation.ObservationID != "obs-1" || observation.ExpectedSHA256 != strings.Repeat("b", 64) {
		t.Fatalf("observation evidence = %#v", observation)
	}
	raw := status.Evidence[2]
	if raw.ExpectedSHA256 != strings.Repeat("c", 64) {
		t.Fatalf("sha256 evidence = %#v", raw)
	}
}

func TestClaimStatusPackDirUnavailable(t *testing.T) {
	claim := Claim{
		ID:        "c1",
		Subject:   "dataset",
		Predicate: "quality.grade",
		Grade:     "observed",
		Binding: &Binding{
			Evaluator:   EvaluatorVersion,
			Evidence:    []EvidenceRef{{Kind: EvidenceFile, Path: "obs.json", SHA256: strings.Repeat("a", 64)}},
			Definitions: []DefinitionRef{{Path: "terms.json", SHA256: strings.Repeat("b", 64)}},
		},
	}
	p := &Pack{Claims: []Claim{claim}}
	status := p.ClaimStatus(claim)
	if status.State != "stale" {
		t.Fatalf("state = %q, want stale", status.State)
	}
	if !strings.Contains(strings.Join(status.Reasons, "; "), "pack directory unavailable") {
		t.Fatalf("reasons = %v, want pack directory unavailable", status.Reasons)
	}
	if status.Evidence[0].State != "missing" || status.Definitions[0].State != "missing" {
		t.Fatalf("evidence/definition = %#v / %#v", status.Evidence[0], status.Definitions[0])
	}
}

func TestPackFindClaimAndLoadSubject(t *testing.T) {
	dir := newClaimPack(t)
	writeClaimFile(t, dir, "quality.json", packClaim(t, dir))
	writeTestFile(t, dir, "subjects/demo.json", `{"id":"demo","type":"dataset"}`)
	p := mustLoad(t, dir)

	if _, ok := p.FindClaim("nope"); ok {
		t.Fatal("FindClaim found an unknown id")
	}
	if c, ok := p.FindClaim("quality.grade"); !ok || c.Predicate != "quality.grade" {
		t.Fatalf("FindClaim = %#v, %v", c, ok)
	}

	s, err := p.LoadSubject("demo")
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "demo" || s.Type != "dataset" {
		t.Fatalf("subject = %#v", s)
	}
	if _, err := p.LoadSubject("missing"); err == nil {
		t.Fatal("LoadSubject succeeded for a missing subject")
	}
}

func TestEvaluatePrefersPackClaim(t *testing.T) {
	asOf, err := time.Parse("2006-01-02", "2026-12-10")
	if err != nil {
		t.Fatal(err)
	}
	dir := newClaimPack(t)
	writeClaimFile(t, dir, "quality.json", packClaim(t, dir))
	p := mustLoad(t, dir)

	// The subject-embedded claim is below minGrade; the pack claim above it
	// must win.
	s := &Subject{
		ID:   "demo",
		Type: "dataset",
		Claims: []Claim{{
			Predicate: "quality.grade",
			Value:     0.4,
			Grade:     "unknown",
			Status:    "current",
		}},
	}
	report, err := Evaluate(p, s, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 1 || report.Items[0].Status != StatusSatisfied {
		t.Fatalf("items = %#v", report.Items)
	}
	if report.Items[0].Grade != "observed" || report.Coverage != 1 || !report.Answerable {
		t.Fatalf("report = %+v", report)
	}
	if report.Revoked != 0 {
		t.Fatalf("revoked = %d", report.Revoked)
	}
}

func TestEvaluateStaleAndRevokedPackClaims(t *testing.T) {
	asOf, err := time.Parse("2006-01-02", "2026-12-10")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("stale evidence", func(t *testing.T) {
		dir := newClaimPack(t)
		writeClaimFile(t, dir, "quality.json", packClaim(t, dir))
		writeTestFile(t, dir, "observations/quality.json", `{"grade": 0.1}`)
		p := mustLoad(t, dir)
		s := &Subject{ID: "demo", Type: "dataset"}
		report, err := Evaluate(p, s, asOf)
		if err != nil {
			t.Fatal(err)
		}
		item := report.Items[0]
		if item.Status != StatusStale {
			t.Fatalf("status = %q, want stale", item.Status)
		}
		if !strings.Contains(item.Reason, "changed") {
			t.Fatalf("reason = %q, want changed", item.Reason)
		}
		if report.Stale != 1 || report.Satisfied != 0 || report.Revoked != 0 {
			t.Fatalf("report counts = %+v", report)
		}
		if report.Coverage != 0 || len(report.Next) != 1 {
			t.Fatalf("coverage/next = %v/%d", report.Coverage, len(report.Next))
		}
	})

	t.Run("revoked claim", func(t *testing.T) {
		dir := newClaimPack(t)
		claim := packClaim(t, dir)
		claim.Status = StatusRevoked
		writeClaimFile(t, dir, "quality.json", claim)
		p := mustLoad(t, dir)
		s := &Subject{ID: "demo", Type: "dataset"}
		report, err := Evaluate(p, s, asOf)
		if err != nil {
			t.Fatal(err)
		}
		item := report.Items[0]
		if item.Status != StatusRevoked {
			t.Fatalf("status = %q, want revoked", item.Status)
		}
		if !strings.Contains(item.Reason, "revoked") {
			t.Fatalf("reason = %q", item.Reason)
		}
		if report.Revoked != 1 || report.Satisfied != 0 || report.Stale != 0 {
			t.Fatalf("report counts = %+v", report)
		}
		if report.Coverage != 0 {
			t.Fatalf("coverage = %v, want 0", report.Coverage)
		}
		if len(report.Next) != 1 {
			t.Fatalf("next = %d, want 1", len(report.Next))
		}
	})
}

func TestEvaluateFallsBackToSubjectClaims(t *testing.T) {
	asOf, err := time.Parse("2006-01-02", "2026-12-10")
	if err != nil {
		t.Fatal(err)
	}
	req := Requirement{
		ID:        "quality.grade",
		AppliesTo: "dataset",
		Kind:      KindClaim,
		Predicate: "quality.grade",
		MinGrade:  "observed",
		Weight:    1,
	}
	p := testPack(req)
	s := &Subject{
		ID:   "demo",
		Type: "dataset",
		Claims: []Claim{{
			Predicate: "quality.grade",
			Value:     0.8,
			Grade:     "observed",
			Status:    "current",
		}},
	}
	report, err := Evaluate(p, s, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 1 || report.Items[0].Status != StatusSatisfied {
		t.Fatalf("items = %#v", report.Items)
	}
}
