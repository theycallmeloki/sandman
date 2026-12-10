package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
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
