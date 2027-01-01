package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/contextpack"
)

// runContextCLI runs the real binary for the local context-pack commands.
// Those commands are offline and never contact the daemon, so no fake HTTP
// server is started. The control-plane address points at an unlistening
// loopback port and proxy settings are cleared so any accidental network
// use fails fast instead of reaching a real daemon.
func runContextCLI(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "SANDMAN_"):
			continue
		case strings.EqualFold(name, "HTTP_PROXY"),
			strings.EqualFold(name, "HTTPS_PROXY"),
			strings.EqualFold(name, "ALL_PROXY"),
			strings.EqualFold(name, "NO_PROXY"):
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "SANDMAN_ADDR=127.0.0.1:1")

	cmd := exec.Command(binPath, append([]string{"-addr", "127.0.0.1:1"}, args...)...)
	cmd.Env = env
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code = 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running %s: %v", binPath, err)
		}
	}
	return outB.String(), errB.String(), code
}

func contextExample(t *testing.T) (pack, subject string) {
	t.Helper()
	pack = filepath.Join(moduleRoot(), "internal", "contextpack", "testdata", "example")
	subject = filepath.Join(pack, "subject.json")
	return pack, subject
}

func TestContextCoverageExample(t *testing.T) {
	pack, subject := contextExample(t)
	out, errOut, code := runContextCLI(t,
		"context", "coverage", "--pack", pack, "--subject", subject, "--as-of", "2026-12-10")
	if code != 0 {
		t.Fatalf("coverage exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	for _, want := range []string{
		"coverage   0.571",
		"missing 1, unknown 1, stale 1",
		"publish the schema contract artifact",
		"run the PII scan",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("coverage output missing %q:\n%s", want, out)
		}
	}
}

func TestContextCoverageJSON(t *testing.T) {
	pack, subject := contextExample(t)
	out, errOut, code := runContextCLI(t,
		"context", "coverage", "--pack", pack, "--subject", subject, "--as-of", "2026-12-10", "--json")
	if code != 0 {
		t.Fatalf("coverage --json exit %d: %s", code, errOut)
	}
	var report struct {
		Coverage   float64 `json:"coverage"`
		Answerable bool    `json:"answerable"`
		Required   int     `json:"required"`
		Satisfied  int     `json:"satisfied"`
		Items      []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"items"`
		Next []struct {
			Action string `json:"action"`
		} `json:"next"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("coverage --json is not JSON: %v\n%s", err, out)
	}
	if report.Required != 6 || report.Satisfied != 3 || report.Answerable {
		t.Fatalf("unexpected report: %+v", report)
	}
	if len(report.Items) != 6 || len(report.Next) != 3 {
		t.Fatalf("unexpected item/next counts: %d/%d", len(report.Items), len(report.Next))
	}
	if report.Items[1].Status != "stale" || report.Items[5].Status != "unknown" {
		t.Fatalf("unexpected statuses: %+v", report.Items)
	}
}

func TestContextValidateRejectsMissingPackFiles(t *testing.T) {
	out, errOut, code := runContextCLI(t,
		"context", "validate", "--pack", t.TempDir())
	if code == 0 {
		t.Fatalf("expected nonzero exit, got 0\n%s", out)
	}
	if !strings.Contains(errOut, "pack.json") {
		t.Fatalf("error should name pack.json: %s", errOut)
	}
}

func TestContextCoverageRequiresSubjectAndValidDate(t *testing.T) {
	pack, subject := contextExample(t)
	_, errOut, code := runContextCLI(t,
		"context", "coverage", "--pack", pack)
	if code == 0 || !strings.Contains(errOut, "subject") {
		t.Fatalf("missing --subject should fail naming it: code=%d err=%s", code, errOut)
	}

	_, errOut, code = runContextCLI(t,
		"context", "coverage", "--pack", pack, "--subject", subject, "--as-of", "12/10/2026")
	if code == 0 || !strings.Contains(errOut, "YYYY-MM-DD") {
		t.Fatalf("bad --as-of should fail with the accepted format: code=%d err=%s", code, errOut)
	}
}

const cliClaimTerms = `{"terms":[{"id":"coverage","name":"Coverage"}]}`

func readSHA(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// writeCLIPack writes a minimal pack with a claim requirement and returns its
// directory. The claim is written separately by writeCLIClaim.
func writeCLIPack(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "pack.json", `{"schemaVersion":"context/v1","grades":[{"id":"unknown","rank":0},{"id":"observed","rank":2}],"subjectTypes":["dataset"],"thresholds":{"answerable":0.75}}`)
	writeFile(t, dir, "terms.json", cliClaimTerms)
	writeFile(t, dir, "relations.json", `{"relations":[]}`)
	writeFile(t, dir, "requirements.json", `{"requirements":[{"id":"quality.grade","appliesTo":"dataset","kind":"claim","predicate":"quality.grade","minGrade":"observed","weight":1,"settle":{"action":"refresh the quality assessment"}}]}`)
	writeFile(t, dir, "subject.json", `{"id":"dataset","type":"dataset","claims":[]}`)
	writeFile(t, dir, "observations/quality.json", `{"grade": 0.9}`)
	return dir
}

func cliClaim(t *testing.T, dir string) contextpack.Claim {
	t.Helper()
	return contextpack.Claim{
		ID:          "quality.grade",
		Subject:     "dataset",
		Predicate:   "quality.grade",
		Value:       0.9,
		Grade:       "observed",
		Status:      "current",
		AsOf:        "2026-12-01",
		Source:      "quality report",
		CertifiedBy: "data",
		Binding: &contextpack.Binding{
			Evaluator: contextpack.EvaluatorVersion,
			Evidence: []contextpack.EvidenceRef{
				{Kind: "file", Path: "observations/quality.json", SHA256: readSHA(t, filepath.Join(dir, "observations", "quality.json"))},
				{Kind: "commit", Repo: "repo", Branch: "main", Commit: "abc123", Path: "data/x.csv"},
				{Kind: "observation", ObservationID: "obs-1", Repo: "repo", Branch: "main"},
			},
			Definitions: []contextpack.DefinitionRef{
				{Path: "terms.json", SHA256: readSHA(t, filepath.Join(dir, "terms.json"))},
			},
		},
	}
}

func writeCLIClaim(t *testing.T, dir string, claim contextpack.Claim) {
	t.Helper()
	selfHash, err := contextpack.ClaimSelfHash(claim)
	if err != nil {
		t.Fatal(err)
	}
	claim.SelfHash = selfHash
	body, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "claims/quality.grade.json", string(body))
}

func TestContextClaimsList(t *testing.T) {
	dir := writeCLIPack(t)
	writeCLIClaim(t, dir, cliClaim(t, dir))

	out, errOut, code := runContextCLI(t,
		"context", "claims", "list", "--pack", dir)
	if code != 0 {
		t.Fatalf("claims list exit %d: %s", code, errOut)
	}
	for _, want := range []string{"ID", "SUBJECT", "PREDICATE", "STATE", "quality.grade", "dataset", "current"} {
		if !strings.Contains(out, want) {
			t.Fatalf("claims list missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = runContextCLI(t,
		"context", "claims", "list", "--pack", dir, "--json")
	if code != 0 {
		t.Fatalf("claims list --json exit %d: %s", code, errOut)
	}
	var statuses []contextpack.ClaimStatus
	if err := json.Unmarshal([]byte(out), &statuses); err != nil {
		t.Fatalf("claims list --json is not JSON: %v\n%s", err, out)
	}
	if len(statuses) != 1 || statuses[0].ID != "quality.grade" || statuses[0].State != "current" {
		t.Fatalf("statuses = %#v", statuses)
	}
	if len(statuses[0].Evidence) != 3 || len(statuses[0].Definitions) != 1 {
		t.Fatalf("trace details = %#v", statuses[0])
	}
}

func TestContextClaimsVerify(t *testing.T) {
	t.Run("current succeeds", func(t *testing.T) {
		dir := writeCLIPack(t)
		writeCLIClaim(t, dir, cliClaim(t, dir))
		out, errOut, code := runContextCLI(t,
			"context", "claims", "verify", "--pack", dir)
		if code != 0 {
			t.Fatalf("verify exit %d: %s", code, errOut)
		}
		if !strings.Contains(out, "current") {
			t.Fatalf("verify output missing state:\n%s", out)
		}
	})

	t.Run("changed evidence fails", func(t *testing.T) {
		dir := writeCLIPack(t)
		writeCLIClaim(t, dir, cliClaim(t, dir))
		writeFile(t, dir, "observations/quality.json", `{"grade": 0.1}`)
		out, errOut, code := runContextCLI(t,
			"context", "claims", "verify", "--pack", dir)
		if code == 0 {
			t.Fatalf("verify should fail on drift\nstdout: %s", out)
		}
		if !strings.Contains(out, "stale") || !strings.Contains(out, "changed") {
			t.Fatalf("verify output missing stale/changed reason:\n%s", out)
		}
		if !strings.Contains(errOut, "not current") {
			t.Fatalf("verify error missing not-current: %s", errOut)
		}
	})

	t.Run("revoked fails with JSON output", func(t *testing.T) {
		dir := writeCLIPack(t)
		claim := cliClaim(t, dir)
		claim.Status = contextpack.StatusRevoked
		writeCLIClaim(t, dir, claim)
		out, errOut, code := runContextCLI(t,
			"context", "claims", "verify", "--pack", dir, "--json")
		if code == 0 {
			t.Fatalf("verify should fail on a revoked claim\nstdout: %s", out)
		}
		var statuses []contextpack.ClaimStatus
		if err := json.Unmarshal([]byte(out), &statuses); err != nil {
			t.Fatalf("verify --json output is not JSON: %v\n%s", err, out)
		}
		if len(statuses) != 1 || statuses[0].State != "revoked" {
			t.Fatalf("statuses = %#v", statuses)
		}
		if !strings.Contains(errOut, "not current") {
			t.Fatalf("verify error missing not-current: %s", errOut)
		}
	})
}

func TestContextTrace(t *testing.T) {
	dir := writeCLIPack(t)
	writeCLIClaim(t, dir, cliClaim(t, dir))

	out, errOut, code := runContextCLI(t,
		"context", "trace", "--pack", dir, "--claim", "quality.grade")
	if code != 0 {
		t.Fatalf("trace exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"quality.grade", "dataset", "current",
		"observations/quality.json", "abc123", "obs-1", "repo", "main",
		"KIND", "REPO", "BRANCH", "COMMIT", "OBSERVATION", "PATH",
		"terms.json",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("trace output missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = runContextCLI(t,
		"context", "trace", "--pack", dir, "--claim", "quality.grade", "--json")
	if code != 0 {
		t.Fatalf("trace --json exit %d: %s", code, errOut)
	}
	var status contextpack.ClaimStatus
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatalf("trace --json is not JSON: %v\n%s", err, out)
	}
	if status.State != "current" || len(status.Evidence) != 3 {
		t.Fatalf("trace status = %#v", status)
	}
	if status.Evidence[1].Commit != "abc123" || status.Evidence[2].ObservationID != "obs-1" {
		t.Fatalf("trace evidence = %#v", status.Evidence)
	}

	_, errOut, code = runContextCLI(t,
		"context", "trace", "--pack", dir, "--claim", "no.such.claim")
	if code == 0 || !strings.Contains(errOut, "not found") {
		t.Fatalf("unknown claim should fail: code=%d err=%s", code, errOut)
	}
}

func TestContextTraceMissingEvidence(t *testing.T) {
	dir := writeCLIPack(t)
	claim := cliClaim(t, dir)
	claim.Binding.Evidence[0].Path = "observations/missing.json"
	writeCLIClaim(t, dir, claim)

	out, errOut, code := runContextCLI(t,
		"context", "trace", "--pack", dir, "--claim", "quality.grade")
	if code != 0 {
		t.Fatalf("trace exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "observations/missing.json") || !strings.Contains(out, "missing") {
		t.Fatalf("trace should show the missing evidence row:\n%s", out)
	}
	if !strings.Contains(out, "stale") {
		t.Fatalf("trace should show stale state:\n%s", out)
	}
}

func TestContextValidatePrintsClaims(t *testing.T) {
	dir := writeCLIPack(t)
	writeCLIClaim(t, dir, cliClaim(t, dir))
	out, errOut, code := runContextCLI(t,
		"context", "validate", "--pack", dir)
	if code != 0 {
		t.Fatalf("validate exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "claims:") || !strings.Contains(out, "1") {
		t.Fatalf("validate output missing claims count:\n%s", out)
	}
}

func TestContextCoverageRevokedClaim(t *testing.T) {
	dir := writeCLIPack(t)
	claim := cliClaim(t, dir)
	claim.Status = contextpack.StatusRevoked
	writeCLIClaim(t, dir, claim)
	subject := filepath.Join(dir, "subject.json")

	out, errOut, code := runContextCLI(t,
		"context", "coverage", "--pack", dir, "--subject", subject, "--as-of", "2026-12-10")
	if code != 0 {
		t.Fatalf("coverage exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "revoked 1") || !strings.Contains(out, "revoked") {
		t.Fatalf("coverage output missing revoked gap:\n%s", out)
	}

	out, errOut, code = runContextCLI(t,
		"context", "coverage", "--pack", dir, "--subject", subject, "--as-of", "2026-12-10", "--json")
	if code != 0 {
		t.Fatalf("coverage --json exit %d: %s", code, errOut)
	}
	var report struct {
		Coverage  float64 `json:"coverage"`
		Satisfied int     `json:"satisfied"`
		Revoked   int     `json:"revoked"`
		Items     []struct {
			Status string `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("coverage --json is not JSON: %v\n%s", err, out)
	}
	if report.Revoked != 1 || report.Satisfied != 0 || report.Coverage != 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(report.Items) != 1 || report.Items[0].Status != "revoked" {
		t.Fatalf("items = %#v", report.Items)
	}
}

const cliConstraintPackJSON = `{"schemaVersion":"context/v1","grades":[{"id":"unknown","rank":0},{"id":"observed","rank":2}],"subjectTypes":["model","team"],"thresholds":{"answerable":0.75}}`

const cliConstraintRelationsJSON = `{"relations":[{"from":"model","predicate":"owned_by","to":"team","cardinality":"one"}]}`

const cliConstraintRequirementsJSON = `{"requirements":[{"id":"model.owner","appliesTo":"model","kind":"relation","predicate":"owned_by","minCount":1,"weight":1,"settle":{"action":"name the owning team"}}]}`

func writeCLIConstraintPack(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "pack.json", cliConstraintPackJSON)
	writeFile(t, dir, "terms.json", cliClaimTerms)
	writeFile(t, dir, "relations.json", cliConstraintRelationsJSON)
	writeFile(t, dir, "requirements.json", cliConstraintRequirementsJSON)
	return dir
}

func TestContextValidateRelationConstraints(t *testing.T) {
	example := filepath.Join(moduleRoot(), "docs", "examples", "model-context-pack")
	out, errOut, code := runContextCLI(t, "context", "validate", "--pack", example)
	if code != 0 {
		t.Fatalf("validate example pack exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "relations:     4") {
		t.Fatalf("validate output missing relation count:\n%s", out)
	}

	dir := writeCLIConstraintPack(t)
	writeFile(t, dir, "subjects/bad.json", `{"id":"bad","type":"model","record":{},"relations":{"owned_by":[{"id":"team-a","type":"team"},{"id":"team-b","type":"team"}]}}`)
	_, errOut, code = runContextCLI(t, "context", "validate", "--pack", dir)
	if code == 0 {
		t.Fatal("validate accepted a cardinality violation")
	}
	for _, want := range []string{"subjects/bad.json", "relation_cardinality", `cardinality is "one"`} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("validate stderr missing %q:\n%s", want, errOut)
		}
	}

	writeFile(t, dir, "subjects/bad.json", `{"id":"bad","type":"model","record":{},"relations":{"owned_by":[{"id":"team-a","type":"team"}]}}`)
	out, errOut, code = runContextCLI(t, "context", "validate", "--pack", dir)
	if code != 0 {
		t.Fatalf("validate rejected valid subject exit %d: %s\n%s", code, errOut, out)
	}
}

func TestContextCoverageReportsInvalidRelation(t *testing.T) {
	dir := writeCLIConstraintPack(t)
	subject := filepath.Join(dir, "subject.json")
	writeFile(t, dir, "subject.json", `{"id":"bad","type":"model","record":{},"relations":{"owned_by":[{"id":"team-a","type":"team"},{"id":"team-b","type":"team"}]}}`)

	out, errOut, code := runContextCLI(t,
		"context", "coverage", "--pack", dir, "--subject", subject, "--as-of", "2026-12-10")
	if code != 0 {
		t.Fatalf("coverage exit %d: %s", code, errOut)
	}
	for _, want := range []string{"invalid 1", "invalid", `cardinality is "one"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("coverage output missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = runContextCLI(t,
		"context", "coverage", "--pack", dir, "--subject", subject, "--as-of", "2026-12-10", "--json")
	if code != 0 {
		t.Fatalf("coverage --json exit %d: %s", code, errOut)
	}
	var report struct {
		Coverage  float64 `json:"coverage"`
		Satisfied int     `json:"satisfied"`
		Invalid   int     `json:"invalid"`
		Items     []struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("coverage --json is not JSON: %v\n%s", err, out)
	}
	if report.Invalid != 1 || report.Satisfied != 0 || report.Coverage != 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(report.Items) != 1 || report.Items[0].Status != "invalid" || !strings.Contains(report.Items[0].Reason, "cardinality") {
		t.Fatalf("items = %#v", report.Items)
	}
}

const cliDiffPackJSON = `{"schemaVersion":"context/v1","grades":[{"id":"unknown","rank":0},{"id":"observed","rank":2}],"subjectTypes":["dataset"]}`

const cliDiffBaseReqs = `{"requirements":[
	{"id":"r.keep","appliesTo":"dataset","kind":"fact","selector":"profile.row_count","weight":1,"settle":{"action":"keep"}},
	{"id":"r.change","appliesTo":"dataset","kind":"fact","selector":"profile.old_count","weight":1,"settle":{"action":"refresh old"}}
]}`

const cliDiffCurrentReqs = `{"requirements":[
	{"id":"r.keep","appliesTo":"dataset","kind":"fact","selector":"profile.row_count","weight":1,"settle":{"action":"keep"}},
	{"id":"r.change","appliesTo":"dataset","kind":"fact","selector":"profile.new_count","weight":1,"settle":{"action":"refresh new"}}
]}`

const cliDiffSubjectJSON = `{"id":"demo","type":"dataset","record":{"profile":{
	"row_count":{"value":10,"evidence":"observed","as_of":"2026-12-01"},
	"old_count":{"value":5,"evidence":"observed","as_of":"2026-12-01"}
}},"relations":{}}`

func writeCLIDiffPackAt(t *testing.T, dir, reqs string) {
	t.Helper()
	writeFile(t, dir, "pack.json", cliDiffPackJSON)
	writeFile(t, dir, "terms.json", cliClaimTerms)
	writeFile(t, dir, "relations.json", `{"relations":[]}`)
	writeFile(t, dir, "requirements.json", reqs)
	writeFile(t, dir, "subjects/demo.json", cliDiffSubjectJSON)
	writeFile(t, dir, "observations/eval.json", `{"grade":0.8}`)
	claim := contextpack.Claim{
		ID:        "quality.grade",
		Subject:   "demo",
		Predicate: "quality.grade",
		Value:     0.8,
		Grade:     "observed",
		Status:    "current",
		AsOf:      "2026-12-01",
		Source:    "fixture",
		Binding: &contextpack.Binding{
			Evaluator: contextpack.EvaluatorVersion,
			Evidence: []contextpack.EvidenceRef{
				{Kind: contextpack.EvidenceFile, Path: "observations/eval.json", SHA256: readSHA(t, filepath.Join(dir, "observations/eval.json"))},
			},
			Definitions: []contextpack.DefinitionRef{
				{Path: "requirements.json", SHA256: readSHA(t, filepath.Join(dir, "requirements.json"))},
			},
		},
	}
	selfHash, err := contextpack.ClaimSelfHash(claim)
	if err != nil {
		t.Fatal(err)
	}
	claim.SelfHash = selfHash
	body, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "claims/quality.grade.json", string(body))
}

func TestContextDiffDirectory(t *testing.T) {
	baseDir := t.TempDir()
	currentDir := t.TempDir()
	writeCLIDiffPackAt(t, baseDir, cliDiffBaseReqs)
	writeCLIDiffPackAt(t, currentDir, cliDiffCurrentReqs)
	baseClaim, err := os.ReadFile(filepath.Join(baseDir, "claims", "quality.grade.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, currentDir, "claims/quality.grade.json", string(baseClaim))

	out, errOut, code := runContextCLI(t,
		"context", "diff", "--pack", currentDir, "--against", baseDir, "--as-of", "2026-12-10", "--json")
	if code != 0 {
		t.Fatalf("diff --json exit %d: %s", code, errOut)
	}
	var report contextpack.DiffReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("diff --json is not JSON: %v\n%s", err, out)
	}
	if !report.Impacted || report.Pack != currentDir || report.Against != baseDir {
		t.Fatalf("report header = %#v", report)
	}
	if len(report.Requirements) != 1 || report.Requirements[0].ID != "r.change" || report.Requirements[0].Change != "changed" {
		t.Fatalf("requirements = %#v", report.Requirements)
	}
	if len(report.Subjects) != 1 || report.Subjects[0].Subject != "demo" {
		t.Fatalf("subjects = %#v", report.Subjects)
	}
	if len(report.Subjects[0].Changes) != 1 || report.Subjects[0].Changes[0].From != "satisfied" || report.Subjects[0].Changes[0].To != "missing" {
		t.Fatalf("subject changes = %#v", report.Subjects[0].Changes)
	}
	if len(report.Claims) != 1 || report.Claims[0].OldState != "current" || report.Claims[0].NewState != "stale" {
		t.Fatalf("claims = %#v", report.Claims)
	}

	out, errOut, code = runContextCLI(t,
		"context", "diff", "--pack", currentDir, "--against", baseDir, "--as-of", "2026-12-10")
	if code != 0 {
		t.Fatalf("diff text exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"impacted   true", "requirements:", "r.change", "changed",
		"subjects:", "demo", "satisfied -> missing", "claims:", "quality.grade", "current", "stale",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("diff output missing %q:\n%s", want, out)
		}
	}
}

func TestContextDiffGitRevision(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q", "-b", "master")
	runGit("config", "user.email", "test@sandman")
	runGit("config", "user.name", "sandman test")
	packDir := filepath.Join(repo, "context")
	writeCLIDiffPackAt(t, packDir, cliDiffBaseReqs)
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base pack")
	baseSHA := runGit("rev-parse", "HEAD")

	// Edit only requirements.json in the worktree; the claim still binds the
	// committed requirements.json, so it must report stale.
	writeFile(t, packDir, "requirements.json", cliDiffCurrentReqs)

	out, errOut, code := runContextCLI(t,
		"context", "diff", "--pack", packDir, "--against", baseSHA, "--as-of", "2026-12-10", "--json")
	if code != 0 {
		t.Fatalf("diff --against rev exit %d: %s", code, errOut)
	}
	var report contextpack.DiffReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("diff --json is not JSON: %v\n%s", err, out)
	}
	if !report.Impacted || report.Against != baseSHA {
		t.Fatalf("report = %#v", report)
	}
	if len(report.Requirements) != 1 || report.Requirements[0].ID != "r.change" {
		t.Fatalf("requirements = %#v", report.Requirements)
	}
	if len(report.Claims) != 1 || report.Claims[0].NewState != "stale" {
		t.Fatalf("claims = %#v", report.Claims)
	}
	if len(report.Subjects) != 1 || len(report.Subjects[0].Changes) != 1 {
		t.Fatalf("subjects = %#v", report.Subjects)
	}

	_, errOut, code = runContextCLI(t,
		"context", "diff", "--pack", packDir, "--against", "no-such-rev")
	if code == 0 || !strings.Contains(errOut, "unknown revision") {
		t.Fatalf("unknown revision should fail: code=%d err=%s", code, errOut)
	}
}

func newCLIGitRepo(t *testing.T) (string, func(args ...string) string) {
	t.Helper()
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q", "-b", "master")
	runGit("config", "user.email", "test@sandman")
	runGit("config", "user.name", "sandman test")
	return repo, runGit
}

func contextDiffReport(t *testing.T, packDir, against, asOf string) contextpack.DiffReport {
	t.Helper()
	out, errOut, code := runContextCLI(t,
		"context", "diff", "--pack", packDir, "--against", against, "--as-of", asOf, "--json")
	if code != 0 {
		t.Fatalf("diff %s against %s exit %d: %s", packDir, against, code, errOut)
	}
	var report contextpack.DiffReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("diff --json is not JSON: %v\n%s", err, out)
	}
	return report
}

func assertContextDiffParity(t *testing.T, gitReport, dirReport contextpack.DiffReport) {
	t.Helper()
	a, b := gitReport, dirReport
	a.Pack, a.Against = "", ""
	b.Pack, b.Against = "", ""
	aj, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	bj, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(aj) != string(bj) {
		t.Fatalf("git baseline and directory baseline disagree:\ngit: %s\ndir: %s", aj, bj)
	}
}

func TestContextDiffExampleCleanAgainstGit(t *testing.T) {
	const asOf = "2026-12-20"
	repo, runGit := newCLIGitRepo(t)
	packDir := filepath.Join(repo, "docs", "examples", "context-pack")
	copyAcceptanceTree(t, docsContextExample(t), packDir)
	runGit("add", ".")
	runGit("commit", "-q", "-m", "example pack")
	baseDir := filepath.Join(t.TempDir(), "baseline")
	copyAcceptanceTree(t, packDir, baseDir)

	cleanGit := contextDiffReport(t, packDir, "HEAD", asOf)
	cleanDir := contextDiffReport(t, packDir, baseDir, asOf)
	if cleanGit.Impacted || len(cleanGit.Claims) != 0 || len(cleanGit.Requirements) != 0 ||
		len(cleanGit.Relations) != 0 || len(cleanGit.Terms) != 0 || len(cleanGit.Subjects) != 0 {
		t.Fatalf("clean example against HEAD reported impact: %#v", cleanGit)
	}
	if cleanDir.Impacted || len(cleanDir.Claims) != 0 {
		t.Fatalf("clean example against directory baseline reported impact: %#v", cleanDir)
	}
	assertContextDiffParity(t, cleanGit, cleanDir)

	// Real runtime evidence drift must still surface, identically for both baselines.
	writeFile(t, packDir, "observations/claim-drift-fix.md",
		string(mustReadFile(t, filepath.Join(packDir, "observations", "claim-drift-fix.md")))+"\nextra evidence\n")
	driftGit := contextDiffReport(t, packDir, "HEAD", asOf)
	driftDir := contextDiffReport(t, packDir, baseDir, asOf)
	if !driftGit.Impacted || len(driftGit.Claims) != 1 {
		t.Fatalf("changed observation should surface one stale claim: %#v", driftGit)
	}
	claim := driftGit.Claims[0]
	if claim.ID != "fix.verify-claims-per-read.resolution" || claim.OldState != "current" || claim.NewState != "stale" {
		t.Fatalf("drift claim = %#v", claim)
	}
	assertContextDiffParity(t, driftGit, driftDir)
}

func TestContextDiffGitRevisionMaterializesOntologySources(t *testing.T) {
	const asOf = "2026-12-10"
	repo, runGit := newCLIGitRepo(t)
	packDir := filepath.Join(repo, "context")
	writeCLIDiffPackAt(t, packDir, cliDiffBaseReqs)
	ontologyPath := writeFile(t, packDir, "ontology/people.yaml", cliOssieOntology)
	writeFile(t, packDir, "ontology.json", `{"sources":[{"kind":"ontology","name":"people","version":"0.3.0.dev0","path":"ontology/people.yaml","sha256":"`+
		readSHA(t, ontologyPath)+`"}]}`)
	claim := contextpack.Claim{
		ID:        "quality.grade",
		Subject:   "demo",
		Predicate: "quality.grade",
		Value:     0.8,
		Grade:     "observed",
		Status:    "current",
		AsOf:      "2026-12-01",
		Source:    "fixture",
		Binding: &contextpack.Binding{
			Evaluator: contextpack.EvaluatorVersion,
			Evidence: []contextpack.EvidenceRef{
				{Kind: contextpack.EvidenceFile, Path: "observations/eval.json", SHA256: readSHA(t, filepath.Join(packDir, "observations/eval.json"))},
			},
			Definitions: []contextpack.DefinitionRef{
				{Path: "requirements.json", SHA256: readSHA(t, filepath.Join(packDir, "requirements.json"))},
				{Path: "ontology/people.yaml", SHA256: readSHA(t, ontologyPath)},
			},
		},
	}
	selfHash, err := contextpack.ClaimSelfHash(claim)
	if err != nil {
		t.Fatal(err)
	}
	claim.SelfHash = selfHash
	body, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, packDir, "claims/quality.grade.json", string(body))
	runGit("add", ".")
	runGit("commit", "-q", "-m", "pack with ontology source")
	baseDir := filepath.Join(t.TempDir(), "baseline")
	copyAcceptanceTree(t, packDir, baseDir)

	cleanGit := contextDiffReport(t, packDir, "HEAD", asOf)
	cleanDir := contextDiffReport(t, packDir, baseDir, asOf)
	if cleanGit.Impacted || len(cleanGit.Claims) != 0 {
		t.Fatalf("clean pack with ontology source reported impact: %#v", cleanGit)
	}
	if cleanDir.Impacted || len(cleanDir.Claims) != 0 {
		t.Fatalf("clean pack against directory baseline reported impact: %#v", cleanDir)
	}
	assertContextDiffParity(t, cleanGit, cleanDir)

	writeFile(t, packDir, "ontology/people.yaml", cliOssieOntology+"# changed\n")
	driftGit := contextDiffReport(t, packDir, "HEAD", asOf)
	driftDir := contextDiffReport(t, packDir, baseDir, asOf)
	if !driftGit.Impacted || len(driftGit.Claims) != 1 {
		t.Fatalf("changed ontology source should surface one stale claim: %#v", driftGit)
	}
	if dr := driftGit.Claims[0]; dr.OldState != "current" || dr.NewState != "stale" {
		t.Fatalf("drift claim = %#v", dr)
	}
	assertContextDiffParity(t, driftGit, driftDir)
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

const cliOssieOntology = `version: "0.3.0.dev0"
name: people
concepts:
  - name: EmployeeNumber
    type: ValueType
    extends: [String]
  - name: Department
    type: EntityType
    identify_by: [code]
    relationships:
      - name: code
        roles:
          - concept: String
        multiplicity: OneToOne
        verbalizes:
          - "{Department} is identified by {String}"
  - name: Employee
    type: EntityType
    ai_context:
      synonyms: [Worker]
    identify_by: [nr]
    relationships:
      - name: nr
        roles:
          - concept: EmployeeNumber
        multiplicity: OneToOne
        verbalizes:
          - "{Employee} is identified by {EmployeeNumber}"
      - name: works_in
        roles:
          - concept: Department
        multiplicity: ManyToOne
        verbalizes:
          - "{Employee} works in {Department}"
`

const cliOssieMapping = `version: "0.3.0.dev0"
name: people_mapping
ontology_ref:
  name: people
  iri: ./people.yaml
semantic_model_ref:
  name: people_hr
  iri: ./people.semantic_model.yaml
concept_mappings:
  - concept: Employee
    object_mappings:
      - referent_mappings:
          - relationship: nr
            expression: "EMPLOYEE.EMPLOYEE_ID"
`

func TestContextImportJSONDeterministic(t *testing.T) {
	dir := t.TempDir()
	ontologyPath := writeFile(t, dir, "ontology/people.yaml", cliOssieOntology)
	mappingPath := writeFile(t, dir, "ontology/people.mapping.yaml", cliOssieMapping)

	out, errOut, code := runContextCLI(t,
		"context", "import", "--ontology", ontologyPath, "--mapping", mappingPath, "--json")
	if code != 0 {
		t.Fatalf("import exit %d: %s", code, errOut)
	}
	var imp contextpack.OssieImport
	if err := json.Unmarshal([]byte(out), &imp); err != nil {
		t.Fatalf("import --json is not JSON: %v\n%s", err, out)
	}
	if len(imp.Sources) != 2 || len(imp.Terms) != 3 || len(imp.Relations) != 3 || len(imp.Mappings) != 1 {
		t.Fatalf("import = %d sources, %d terms, %d relations, %d mappings",
			len(imp.Sources), len(imp.Terms), len(imp.Relations), len(imp.Mappings))
	}
	if imp.Mappings[0].Expression != "EMPLOYEE.EMPLOYEE_ID" || imp.Mappings[0].Relationship != "nr" {
		t.Fatalf("mapping = %+v", imp.Mappings[0])
	}
	for _, rel := range imp.Relations {
		if rel.Cardinality != contextpack.CardinalityOne || rel.Inverse != "" {
			t.Fatalf("imported relation %s.%s = cardinality %q inverse %q, want one and empty",
				rel.From, rel.Predicate, rel.Cardinality, rel.Inverse)
		}
	}
	foundSynonym := false
	for _, term := range imp.Terms {
		if term.ID == "Employee" && len(term.Synonyms) == 1 && term.Synonyms[0] == "Worker" {
			foundSynonym = true
		}
	}
	if !foundSynonym {
		t.Fatalf("terms = %#v, want Employee synonym Worker", imp.Terms)
	}

	second, errOut, code := runContextCLI(t,
		"context", "import", "--ontology", ontologyPath, "--mapping", mappingPath, "--json")
	if code != 0 {
		t.Fatalf("second import exit %d: %s", code, errOut)
	}
	if out != second {
		t.Fatalf("repeat import output differs:\n%s\n---\n%s", out, second)
	}

	human, errOut, code := runContextCLI(t,
		"context", "import", "--ontology", ontologyPath, "--mapping", mappingPath)
	if code != 0 {
		t.Fatalf("human import exit %d: %s", code, errOut)
	}
	for _, want := range []string{"sources:", "people", "terms:", "Employee", "relations:", "works_in", "mappings:", "EMPLOYEE.EMPLOYEE_ID"} {
		if !strings.Contains(human, want) {
			t.Fatalf("import output missing %q:\n%s", want, human)
		}
	}
}

func TestContextListAndValidateWithOntology(t *testing.T) {
	packDir := writeCLIPack(t)
	ontologyPath := writeFile(t, packDir, "ontology/people.yaml", cliOssieOntology)
	mappingPath := writeFile(t, packDir, "ontology/people.mapping.yaml", cliOssieMapping)

	out, errOut, code := runContextCLI(t,
		"context", "list", "--pack", packDir, "--ontology", ontologyPath, "--mapping", mappingPath, "--json")
	if code != 0 {
		t.Fatalf("list exit %d: %s", code, errOut)
	}
	var summary struct {
		Terms     []contextpack.Term              `json:"terms"`
		Relations []contextpack.RelationDecl      `json:"relations"`
		Sources   []contextpack.OssieSource       `json:"sources"`
		Mappings  []contextpack.OssieFieldMapping `json:"mappings"`
	}
	if err := json.Unmarshal([]byte(out), &summary); err != nil {
		t.Fatalf("list --json is not JSON: %v\n%s", err, out)
	}
	hasCoverage, hasEmployee, hasWorksIn := false, false, false
	for _, term := range summary.Terms {
		switch term.ID {
		case "coverage":
			hasCoverage = true
		case "Employee":
			hasEmployee = true
		}
	}
	for _, rel := range summary.Relations {
		if rel.From == "Employee" && rel.Predicate == "works_in" && rel.To == "Department" &&
			rel.Multiplicity == "ManyToOne" && rel.Cardinality == contextpack.CardinalityOne && rel.Inverse == "" {
			hasWorksIn = true
		}
	}
	if !hasCoverage || !hasEmployee || !hasWorksIn {
		t.Fatalf("summary terms=%#v relations=%#v", summary.Terms, summary.Relations)
	}
	if len(summary.Sources) != 2 {
		t.Fatalf("sources = %#v", summary.Sources)
	}
	for _, s := range summary.Sources {
		if s.Kind != "ontology" && s.Kind != "mapping" {
			t.Fatalf("source kind = %q", s.Kind)
		}
		if s.Path != "ontology/people.yaml" && s.Path != "ontology/people.mapping.yaml" {
			t.Fatalf("source path = %q, want pack-relative", s.Path)
		}
		if s.SHA256 != readSHA(t, filepath.Join(packDir, filepath.FromSlash(s.Path))) {
			t.Fatalf("source %s sha mismatch", s.Path)
		}
	}
	if len(summary.Mappings) != 1 || summary.Mappings[0].Expression != "EMPLOYEE.EMPLOYEE_ID" {
		t.Fatalf("mappings = %#v", summary.Mappings)
	}

	// Listing without the ontology flags keeps the existing pack view.
	baseOut, errOut, code := runContextCLI(t, "context", "list", "--pack", packDir, "--json")
	if code != 0 {
		t.Fatalf("base list exit %d: %s", code, errOut)
	}
	if strings.Contains(baseOut, "Employee") || strings.Contains(baseOut, "ontology/people.yaml") {
		t.Fatalf("base list should not include unimported ontology:\n%s", baseOut)
	}

	out, errOut, code = runContextCLI(t,
		"context", "validate", "--pack", packDir, "--ontology", ontologyPath, "--mapping", mappingPath)
	if code != 0 {
		t.Fatalf("validate exit %d: %s", code, errOut)
	}
	for _, want := range []string{"ok:", "ontology sources:", "ontology mappings:", "terms:", "relations:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("validate output missing %q:\n%s", want, out)
		}
	}
}

func TestContextValidateEnforcesImportedOntologyCardinality(t *testing.T) {
	packDir := writeCLIPack(t)
	writeFile(t, packDir, "pack.json", `{"schemaVersion":"context/v1","grades":[{"id":"unknown","rank":0},{"id":"observed","rank":2}],"subjectTypes":["Employee","Department"],"thresholds":{"answerable":0.75}}`)
	writeFile(t, packDir, "requirements.json", `{"requirements":[{"id":"employee.works_in","appliesTo":"Employee","kind":"relation","predicate":"works_in","weight":1,"settle":{"action":"fix"}}]}`)
	writeFile(t, packDir, "subjects/e1.json", `{"id":"e1","type":"Employee","record":{},"relations":{"works_in":[{"id":"d1"},{"id":"d2"}]}}`)
	ontologyPath := writeFile(t, packDir, "ontology/people.yaml", cliOssieOntology)

	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
		"context", "validate", "--pack", packDir, "--ontology", ontologyPath)
	if code == 0 {
		t.Fatalf("validate should fail on imported cardinality violation\nstdout: %s", out)
	}
	if !strings.Contains(errOut, "subjects/e1.json") || !strings.Contains(errOut, "relation_cardinality") {
		t.Fatalf("stderr missing cardinality violation: %s", errOut)
	}
}

func TestContextImportRejectsInvalidOntology(t *testing.T) {
	dir := t.TempDir()
	bad := `version: "0.3.0.dev0"
name: cycle
concepts:
  - name: A
    type: EntityType
    extends: [B]
  - name: B
    type: EntityType
    extends: [A]
`
	path := writeFile(t, dir, "cycle.yaml", bad)
	out, errOut, code := runContextCLI(t,
		"context", "import", "--ontology", path)
	if code == 0 {
		t.Fatalf("import should fail\nstdout: %s", out)
	}
	if !strings.Contains(errOut, "ossie.extends_cycle") || !strings.Contains(errOut, "concepts[0].extends") {
		t.Fatalf("stderr missing stable diagnostic: %s", errOut)
	}
}

func TestContextValidateDetectsOntologySourceDrift(t *testing.T) {
	packDir := writeCLIPack(t)
	ontologyPath := writeFile(t, packDir, "ontology/people.yaml", cliOssieOntology)
	meta := `{"sources":[{"kind":"ontology","name":"people","version":"0.3.0.dev0","path":"ontology/people.yaml","sha256":"` +
		readSHA(t, ontologyPath) + `"}]}`
	writeFile(t, packDir, "ontology.json", meta)

	out, errOut, code := runContextCLI(t, "context", "validate", "--pack", packDir)
	if code != 0 {
		t.Fatalf("initial validate exit %d: %s\n%s", code, errOut, out)
	}

	writeFile(t, packDir, "ontology/people.yaml", cliOssieOntology+"\n# changed\n")
	out, errOut, code = runContextCLI(t, "context", "validate", "--pack", packDir)
	if code == 0 {
		t.Fatalf("validate should fail on changed ontology source\nstdout: %s", out)
	}
	if !strings.Contains(errOut, "ontology/people.yaml") || !strings.Contains(errOut, "changed") {
		t.Fatalf("drift error missing path/changed: %s", errOut)
	}
}
func docsContextExample(t *testing.T) string {
	t.Helper()
	return filepath.Join(moduleRoot(), "docs", "examples", "context-pack")
}

func TestContextResolveExample(t *testing.T) {
	pack := docsContextExample(t)
	out, errOut, code := runContextCLI(t,
		"context", "resolve", "--pack", pack, "--query", "resolve source", "--as-of", "2027-01-01")
	if code != 0 {
		t.Fatalf("resolve exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"resolve   resolve source",
		"decisions:",
		"decision.local-first-resolve",
		"fixes:",
		"fix.verify-claims-per-read",
		"conventions:",
		"convention.sources-required",
		"source=docs/guides/context-packs.md#claims-and-drift",
		"gaps:",
		"component.export tests.recorded (missing): source reference is required",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("resolve output missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = runContextCLI(t,
		"context", "resolve", "--pack", pack, "--query", "resolve source", "--as-of", "2027-01-01", "--json")
	if code != 0 {
		t.Fatalf("resolve --json exit %d: %s", code, errOut)
	}
	var res contextpack.Resolution
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("resolve --json is not JSON: %v\n%s", err, out)
	}
	if len(res.Decisions) != 1 || res.Decisions[0].ID != "decision.local-first-resolve" {
		t.Fatalf("decisions = %#v", res.Decisions)
	}
	if len(res.Fixes) != 1 || res.Fixes[0].ID != "fix.verify-claims-per-read" {
		t.Fatalf("fixes = %#v", res.Fixes)
	}
	if len(res.Conventions) != 1 || res.Conventions[0].ID != "convention.sources-required" {
		t.Fatalf("conventions = %#v", res.Conventions)
	}
	if len(res.Decisions[0].Sources) == 0 || res.Decisions[0].Sources[0] != "docs/guides/context-packs.md#non-goals" {
		t.Fatalf("decision sources = %#v", res.Decisions[0].Sources)
	}

	out, errOut, code = runContextCLI(t,
		"context", "resolve", "--pack", pack, "--subject", "component.resolve", "--as-of", "2027-01-01")
	if code != 0 {
		t.Fatalf("resolve --subject exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "matched   component.resolve") || !strings.Contains(out, "convention.sources-required") {
		t.Fatalf("resolve --subject output:\n%s", out)
	}
}

func TestContextResolveNoMatchAndErrors(t *testing.T) {
	pack := docsContextExample(t)
	out, errOut, code := runContextCLI(t,
		"context", "resolve", "--pack", pack, "--query", "zebra", "--json")
	if code != 0 {
		t.Fatalf("no-match resolve exit %d: %s", code, errOut)
	}
	var res contextpack.Resolution
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("no-match resolve --json is not JSON: %v\n%s", err, out)
	}
	if len(res.Matched) != 0 || len(res.Decisions) != 0 || len(res.Fixes) != 0 || len(res.Conventions) != 0 {
		t.Fatalf("no-match result = %#v", res)
	}
	if len(res.Gaps) != 1 || res.Gaps[0].Kind != "no_match" {
		t.Fatalf("no-match gaps = %#v", res.Gaps)
	}

	_, errOut, code = runContextCLI(t, "context", "resolve", "--pack", pack)
	if code == 0 || !strings.Contains(errOut, "--query or --subject") {
		t.Fatalf("missing query/subject should fail: code=%d err=%s", code, errOut)
	}
	_, errOut, code = runContextCLI(t,
		"context", "resolve", "--pack", pack, "--subject", "no.such.subject")
	if code == 0 || !strings.Contains(errOut, "not found") {
		t.Fatalf("unknown subject should fail: code=%d err=%s", code, errOut)
	}
	_, errOut, code = runContextCLI(t,
		"context", "resolve", "--pack", pack, "--query", "resolve", "--as-of", "12/10/2026")
	if code == 0 || !strings.Contains(errOut, "YYYY-MM-DD") {
		t.Fatalf("bad --as-of should fail: code=%d err=%s", code, errOut)
	}
}

func TestContextCoverageSourceGapsOutput(t *testing.T) {
	pack := docsContextExample(t)
	subject := filepath.Join(pack, "subjects", "component.export.json")
	out, errOut, code := runContextCLI(t,
		"context", "coverage", "--pack", pack, "--subject", subject, "--as-of", "2027-01-01")
	if code != 0 {
		t.Fatalf("coverage exit %d: %s", code, errOut)
	}
	for _, want := range []string{"source reference is required", "missing 1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("coverage output missing %q:\n%s", want, out)
		}
	}
}
