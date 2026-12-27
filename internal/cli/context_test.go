package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/contextpack"
)

func contextExample(t *testing.T) (pack, subject string) {
	t.Helper()
	pack = filepath.Join(moduleRoot(), "internal", "contextpack", "testdata", "example")
	subject = filepath.Join(pack, "subject.json")
	return pack, subject
}

func TestContextCoverageExample(t *testing.T) {
	pack, subject := contextExample(t)
	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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
	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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
	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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
	_, errOut, code := runCLI(t, newFakeDaemon(), nil,
		"context", "coverage", "--pack", pack)
	if code == 0 || !strings.Contains(errOut, "subject") {
		t.Fatalf("missing --subject should fail naming it: code=%d err=%s", code, errOut)
	}

	_, errOut, code = runCLI(t, newFakeDaemon(), nil,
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

	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
		"context", "claims", "list", "--pack", dir)
	if code != 0 {
		t.Fatalf("claims list exit %d: %s", code, errOut)
	}
	for _, want := range []string{"ID", "SUBJECT", "PREDICATE", "STATE", "quality.grade", "dataset", "current"} {
		if !strings.Contains(out, want) {
			t.Fatalf("claims list missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = runCLI(t, newFakeDaemon(), nil,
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
		out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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
		out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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
		out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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

	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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

	out, errOut, code = runCLI(t, newFakeDaemon(), nil,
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

	_, errOut, code = runCLI(t, newFakeDaemon(), nil,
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

	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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
	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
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

	out, errOut, code := runCLI(t, newFakeDaemon(), nil,
		"context", "coverage", "--pack", dir, "--subject", subject, "--as-of", "2026-12-10")
	if code != 0 {
		t.Fatalf("coverage exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "revoked 1") || !strings.Contains(out, "revoked") {
		t.Fatalf("coverage output missing revoked gap:\n%s", out)
	}

	out, errOut, code = runCLI(t, newFakeDaemon(), nil,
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
