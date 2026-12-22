package quality

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/internal/project"
)

func requireShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
}

func evalCommand(t *testing.T, check project.QualityCheck, ev Evaluation) Report {
	t.Helper()
	requireShell(t)
	if ev.OutDir == "" {
		ev.OutDir = t.TempDir()
	}
	ev.JobID = "job-1"
	ev.Pipeline = "train"
	ev.Quality = &project.Quality{Checks: []project.QualityCheck{check}}
	return Evaluate(context.Background(), ev)
}

func TestCustomCheckPassAndArtifact(t *testing.T) {
	rep := evalCommand(t, project.QualityCheck{
		Name:     "validate",
		Command:  []string{"sh", "-c", `mkdir -p quality && printf '{"score":0.9,"ok":true}' > quality/report.json && echo validated`},
		Timeout:  "2s",
		Artifact: "quality/report.json",
	}, Evaluation{})
	if !rep.Passed {
		t.Fatalf("custom check should pass: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if c.Type != TypeCommand || c.Status != StatusPassed || c.ExitCode == nil || *c.ExitCode != 0 {
		t.Fatalf("unexpected command evidence: %+v", c)
	}
	if !strings.Contains(c.Logs, "validated") {
		t.Fatalf("logs = %q", c.Logs)
	}
	if c.Artifact == nil || c.Artifact.Path != "quality/report.json" || c.Artifact.Truncated {
		t.Fatalf("artifact = %+v", c.Artifact)
	}
	var doc map[string]any
	if err := json.Unmarshal(c.Artifact.JSON, &doc); err != nil {
		t.Fatalf("artifact JSON = %q: %v", c.Artifact.JSON, err)
	}
	if doc["ok"] != true || doc["score"] != 0.9 {
		t.Fatalf("artifact content = %v", doc)
	}
}

func TestCustomCheckFailAndExpectedExitCode(t *testing.T) {
	rep := evalCommand(t, project.QualityCheck{
		Name:    "lint",
		Command: []string{"sh", "-c", "echo bad; exit 3"},
		Timeout: "2s",
	}, Evaluation{})
	c := onlyCheck(t, rep)
	if rep.Passed || c.Passed || c.Status != StatusFailed {
		t.Fatalf("exit 3 should fail expected 0: %+v", c)
	}
	if c.ExitCode == nil || *c.ExitCode != 3 {
		t.Fatalf("exitCode = %v", c.ExitCode)
	}
	if !strings.Contains(c.Reason, "exited with code 3") || !strings.Contains(c.Logs, "bad") {
		t.Fatalf("reason/logs = %q / %q", c.Reason, c.Logs)
	}

	expected3 := new(3)
	rep = evalCommand(t, project.QualityCheck{
		Name:             "lint-accepts-3",
		Command:          []string{"sh", "-c", "exit 3"},
		Timeout:          "2s",
		ExpectedExitCode: expected3,
	}, Evaluation{})
	c = onlyCheck(t, rep)
	if !rep.Passed || !c.Passed || c.ExitCode == nil || *c.ExitCode != 3 {
		t.Fatalf("exit 3 should pass expectedExitCode 3: %+v", c)
	}
	if c.Limit["expectedExitCode"] != 3 {
		t.Fatalf("limit = %+v", c.Limit)
	}
}

func TestCustomCheckTimeout(t *testing.T) {
	start := time.Now()
	rep := evalCommand(t, project.QualityCheck{
		Name:    "slow",
		Command: []string{"sh", "-c", "sleep 5"},
		Timeout: "150ms",
	}, Evaluation{})
	elapsed := time.Since(start)
	c := onlyCheck(t, rep)
	if rep.Passed || !c.Timeout || c.Status != StatusFailed {
		t.Fatalf("timeout evidence = %+v", c)
	}
	if !strings.Contains(c.Reason, "timed out") {
		t.Fatalf("reason = %q", c.Reason)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("timeout took too long: %s", elapsed)
	}
}

// TestDeadlineCancellationPrecedenceCustomCheckTimeoutBoundedByJobDeadline pins deadline precedence: a custom check with
// a long configured timeout is cancelled at the shared job deadline and the
// evidence identifies the deadline-bound cancellation.
func TestDeadlineCancellationPrecedenceCustomCheckTimeoutBoundedByJobDeadline(t *testing.T) {
	requireShell(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Millisecond)
	defer cancel()
	outDir := t.TempDir()
	start := time.Now()
	rep := Evaluate(ctx, Evaluation{
		JobID: "job-deadline", Pipeline: "train", OutDir: outDir,
		Quality: &project.Quality{Checks: []project.QualityCheck{{
			Name:    "slow-fail",
			Command: []string{"sh", "-c", "sleep 5; exit 1"},
			Timeout: "10s",
		}}},
	})
	elapsed := time.Since(start)
	c := onlyCheck(t, rep)
	if rep.Passed || c.Status != StatusFailed || !c.Timeout {
		t.Fatalf("deadline-bounded check evidence = %+v", c)
	}
	if c.Observed["timedOut"] != true || c.Observed["jobDeadline"] != true {
		t.Fatalf("deadline observation = %+v reason=%q", c.Observed, c.Reason)
	}
	if c.Limit["boundedByDeadline"] != true || c.Limit["timeout"] != "10s" || c.Limit["effectiveTimeout"] == nil {
		t.Fatalf("deadline-bounded limits = %+v", c.Limit)
	}
	if !strings.Contains(c.Reason, "job deadline") {
		t.Fatalf("reason = %q, want job deadline evidence", c.Reason)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("check outlived job deadline: elapsed %s", elapsed)
	}
}

// TestDeadlineCancellationPrecedenceCustomCheckCancellationPropagates pins cancellation propagation
// into a running custom check command.
func TestDeadlineCancellationPrecedenceCustomCheckCancellationPropagates(t *testing.T) {
	requireShell(t)
	ctx, cancel := context.WithCancel(context.Background())
	outDir := t.TempDir()
	go func() {
		time.Sleep(120 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	rep := Evaluate(ctx, Evaluation{
		JobID: "job-cancel", Pipeline: "train", OutDir: outDir,
		Quality: &project.Quality{Checks: []project.QualityCheck{{
			Name:    "slow",
			Command: []string{"sh", "-c", "sleep 5"},
			Timeout: "10s",
		}}},
	})
	elapsed := time.Since(start)
	c := onlyCheck(t, rep)
	if rep.Passed || c.Status != StatusFailed || c.Timeout {
		t.Fatalf("cancelled check evidence = %+v", c)
	}
	if c.Observed["canceled"] != true || !strings.Contains(c.Reason, "cancelled") {
		t.Fatalf("cancelled observation = %+v reason=%q", c.Observed, c.Reason)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("check outlived cancellation: elapsed %s", elapsed)
	}
}

func TestCustomCheckCrashSignalAndStartFailure(t *testing.T) {
	rep := evalCommand(t, project.QualityCheck{
		Name:    "signal-crash",
		Command: []string{"sh", "-c", "kill -9 $$"},
		Timeout: "2s",
	}, Evaluation{})
	c := onlyCheck(t, rep)
	if rep.Passed || !c.Crashed || c.Status != StatusFailed {
		t.Fatalf("signal crash evidence = %+v", c)
	}
	if !strings.Contains(c.Reason, "signal") {
		t.Fatalf("reason = %q", c.Reason)
	}
	if c.ExitCode == nil || *c.ExitCode != -1 {
		t.Fatalf("exitCode = %v", c.ExitCode)
	}

	mask := filepath.Join(t.TempDir(), "no-such-quality-binary")
	rep = evalCommand(t, project.QualityCheck{
		Name:    "missing-binary",
		Command: []string{mask},
		Timeout: "2s",
	}, Evaluation{})
	c = onlyCheck(t, rep)
	if rep.Passed || !c.Crashed || c.Status != StatusFailed {
		t.Fatalf("start crash evidence = %+v", c)
	}
	if c.ExitCode != nil {
		t.Fatalf("start failure should not fabricate exit code: %v", *c.ExitCode)
	}
	if !strings.Contains(c.Reason, "failed to start") {
		t.Fatalf("reason = %q", c.Reason)
	}
}

func TestCustomCheckIsolationCopy(t *testing.T) {
	outDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outDir, "data.txt"), []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep := evalCommand(t, project.QualityCheck{
		Name:     "mutates-copy",
		Command:  []string{"sh", "-c", `printf mutated > data.txt && test "$(cat data.txt)" = "mutated"`},
		Timeout:  "2s",
		Artifact: "data.txt",
	}, Evaluation{OutDir: outDir})
	if !rep.Passed {
		t.Fatalf("check should see its isolated copy: %+v", rep)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "data.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "original" {
		t.Fatalf("staged output was mutated by check: %q", got)
	}
	c := onlyCheck(t, rep)
	if c.Artifact == nil || c.Artifact.Text != "mutated" {
		t.Fatalf("non-JSON artifact capture = %+v", c.Artifact)
	}
}

func TestCustomCheckMissingArtifactFails(t *testing.T) {
	rep := evalCommand(t, project.QualityCheck{
		Name:     "artifact-required",
		Command:  []string{"sh", "-c", "exit 0"},
		Timeout:  "2s",
		Artifact: "report.json",
	}, Evaluation{})
	c := onlyCheck(t, rep)
	if rep.Passed || c.Status != StatusFailed || !strings.Contains(c.Reason, "artifact") {
		t.Fatalf("missing artifact evidence = %+v", c)
	}
	if c.ExitCode == nil || *c.ExitCode != 0 {
		t.Fatalf("exit evidence should still be present: %+v", c)
	}
}

func TestCustomCheckSecretRedaction(t *testing.T) {
	secret := "exact-secret-value-42"
	envSecret := "env-secret-987"
	rep := evalCommand(t, project.QualityCheck{
		Name: "leaks",
		Command: []string{"sh", "-c",
			`echo "$API_TOKEN"; echo ` + secret + `; echo "password=abc123"; printf '{"token":"%s","raw":"%s","ok":true}' "$API_TOKEN" "` + secret + `" > report.json`},
		Timeout:  "2s",
		Artifact: "report.json",
	}, Evaluation{
		RedactSecrets: []string{secret},
		ExtraEnv:      []string{"API_TOKEN=" + envSecret},
	})
	if !rep.Passed {
		t.Fatalf("check should pass while redacting evidence: %+v", rep)
	}
	c := onlyCheck(t, rep)
	for _, leaked := range []string{secret, envSecret, "abc123"} {
		if strings.Contains(c.Logs, leaked) {
			t.Fatalf("logs leaked secret %q: %q", leaked, c.Logs)
		}
		if c.Artifact != nil && strings.Contains(string(c.Artifact.JSON)+c.Artifact.Text, leaked) {
			t.Fatalf("artifact leaked secret %q: %+v", leaked, c.Artifact)
		}
	}
	if !strings.Contains(c.Logs, "[REDACTED]") {
		t.Fatalf("logs should contain redaction marker: %q", c.Logs)
	}
	if c.Artifact == nil {
		t.Fatalf("artifact not captured")
	}
	var doc map[string]any
	if err := json.Unmarshal(c.Artifact.JSON, &doc); err != nil {
		t.Fatalf("redacted artifact is not valid JSON: %q: %v", c.Artifact.JSON, err)
	}
	if doc["token"] != "[REDACTED]" || doc["raw"] != "[REDACTED]" || doc["ok"] != true {
		t.Fatalf("redacted artifact = %v", doc)
	}
}

func TestCustomCheckLogBounded(t *testing.T) {
	rep := evalCommand(t, project.QualityCheck{
		Name:    "noisy",
		Command: []string{"sh", "-c", `yes x | head -c 200000`},
		Timeout: "2s",
	}, Evaluation{})
	c := onlyCheck(t, rep)
	if !rep.Passed {
		t.Fatalf("noisy check should pass: %+v", c)
	}
	if !c.LogsTruncated {
		t.Fatalf("logs should report truncation")
	}
	if len(c.Logs) > MaxLogBytes+16 {
		t.Fatalf("logs exceeded bound: %d", len(c.Logs))
	}
}

func TestCustomCheckDoesNotReceiveParentSecretsEnvironment(t *testing.T) {
	secret := "parent-only-secret-value"
	t.Setenv("SANDBOX_UNRELATED_SECRET", secret)
	rep := evalCommand(t, project.QualityCheck{
		Name:    "env-check",
		Command: []string{"sh", "-c", `if [ -n "$SANDBOX_UNRELATED_SECRET" ]; then echo leaked; exit 1; fi; echo clean`},
		Timeout: "2s",
	}, Evaluation{})
	if !rep.Passed {
		t.Fatalf("unexpected environment leaked into check: %+v", rep)
	}
	c := onlyCheck(t, rep)
	if strings.Contains(c.Logs, secret) {
		t.Fatalf("logs leaked parent secret: %q", c.Logs)
	}
}
