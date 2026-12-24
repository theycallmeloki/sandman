package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/project"
	"sandman/internal/templates"
)

func TestInitJSONReportIdempotentAndConflict(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "demo")
	out, errOut, err := runJSONContractCommand(t, NewInitCmd(), "python-etl", dir, "--name", "demo", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("init --json err=%v stderr=%q", err, errOut)
	}
	if !strings.Contains(out, `"schemaVersion": 1`) {
		t.Fatalf("missing schemaVersion in report: %s", out)
	}
	var rep templates.InitReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out)
	}
	if rep.Template != "python-etl" || rep.Project != "demo" || rep.TemplateVersion != 1 {
		t.Fatalf("report header = %+v", rep)
	}
	if len(rep.Conflicts) != 0 || len(rep.Files) != 11 {
		t.Fatalf("report files/conflicts = %+v / %+v", rep.Files, rep.Conflicts)
	}
	if !strings.Contains(out, `"conflicts": []`) {
		t.Fatalf("conflicts must render as []: %s", out)
	}
	if !strings.Contains(out, `"nextSteps"`) || !strings.Contains(out, "sandman dev --once") {
		t.Fatalf("nextSteps missing: %s", out)
	}
	if strings.Contains(out, "generatedAt") || strings.Contains(out, "timestamp") {
		t.Fatalf("report must not contain timestamps: %s", out)
	}
	// Sorted paths.
	prev := ""
	for _, f := range rep.Files {
		if prev > f.Path {
			t.Fatalf("files not sorted: %+v", rep.Files)
		}
		prev = f.Path
		if f.Action != templates.ActionCreated {
			t.Fatalf("action %s = %s, want created", f.Path, f.Action)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sandman.yaml")); err != nil {
		t.Fatalf("sandman.yaml missing: %v", err)
	}
	if !project.ValidateFile(filepath.Join(dir, "sandman.yaml")).Valid {
		t.Fatal("generated sandman.yaml does not validate")
	}
	// The generated contexts file seeds only the dev context and comments prod.
	ctx, err := os.ReadFile(filepath.Join(dir, ".sandman", "contexts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ctx), "dev:") || !strings.Contains(string(ctx), "  # prod:") {
		t.Fatalf("contexts.yaml = %s", ctx)
	}

	// Second run is idempotent and reports unchanged/kept only.
	before, _ := os.ReadFile(filepath.Join(dir, "sandman.yaml"))
	out2, errOut2, err2 := runJSONContractCommand(t, NewInitCmd(), "python-etl", dir, "--name", "demo", "--json")
	if err2 != nil || errOut2 != "" {
		t.Fatalf("second init err=%v stderr=%q", err2, errOut2)
	}
	var rep2 templates.InitReport
	if err := json.Unmarshal([]byte(out2), &rep2); err != nil {
		t.Fatal(err)
	}
	for _, f := range rep2.Files {
		if f.Action != templates.ActionUnchanged && f.Action != templates.ActionKept {
			t.Fatalf("second action %s = %s, want unchanged/kept", f.Path, f.Action)
		}
	}
	after, _ := os.ReadFile(filepath.Join(dir, "sandman.yaml"))
	if !bytes.Equal(before, after) {
		t.Fatal("second init changed sandman.yaml bytes")
	}

	// Modified managed file conflicts: report on stdout, envelope on stderr, no writes.
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	out3, errOut3, err3 := runJSONContractCommand(t, NewInitCmd(), "python-etl", dir, "--name", "demo", "--json")
	if err3 == nil || ExitCode(err3) != 1 {
		t.Fatalf("conflict err=%v exit=%d", err3, ExitCode(err3))
	}
	var rep3 templates.InitReport
	if err := json.Unmarshal([]byte(out3), &rep3); err != nil {
		t.Fatalf("conflict stdout is not a report: %v\n%s", err, out3)
	}
	if len(rep3.Conflicts) == 0 || rep3.Conflicts[0].Path == "" || rep3.Conflicts[0].Reason == "" {
		t.Fatalf("conflict report = %+v", rep3.Conflicts)
	}
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(errOut3), &env); err != nil {
		t.Fatalf("conflict stderr not envelope: %v\n%s", err, errOut3)
	}
	if env.Error.Code != ErrorCodeOperation || env.Error.ExitCode != 1 {
		t.Fatalf("conflict envelope = %+v", env.Error)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "README.md")); string(got) != "changed\n" {
		t.Fatalf("conflict wrote README: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("conflict restored .gitignore: %v", err)
	}
}

func TestInitUsageErrorsAndPrompt(t *testing.T) {
	oldTTY := initIsTerminal
	t.Cleanup(func() { initIsTerminal = oldTTY })
	initIsTerminal = func() bool { return false }

	out, errOut, err := runJSONContractCommand(t, NewInitCmd(), "bogus", t.TempDir(), "--json")
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("unknown template err=%v exit=%d", err, ExitCode(err))
	}
	if out != "" {
		t.Fatalf("usage error wrote stdout: %q", out)
	}
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("usage stderr not envelope: %v\n%s", err, errOut)
	}
	if env.Error.Code != ErrorCodeUsage || env.Error.ExitCode != 2 || !strings.Contains(env.Error.Message, "python-etl") {
		t.Fatalf("envelope = %+v", env.Error)
	}

	out, errOut, err = runJSONContractCommand(t, NewInitCmd())
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("missing template non-tty err=%v exit=%d", err, ExitCode(err))
	}
	if out != "" {
		t.Fatalf("missing template wrote stdout: %q", out)
	}
	for _, name := range templates.Names() {
		if !strings.Contains(errOut, name) {
			t.Fatalf("missing-template error does not list %s: %s", name, errOut)
		}
	}

	badDir := filepath.Join(t.TempDir(), "badname")
	out, errOut, err = runJSONContractCommand(t, NewInitCmd(), "python-etl", badDir, "--name", "../bad", "--json")
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("invalid --name err=%v exit=%d", err, ExitCode(err))
	}
	if out != "" {
		t.Fatalf("invalid --name wrote stdout: %q", out)
	}
	if !strings.Contains(errOut, ErrorCodeUsage) {
		t.Fatalf("invalid --name stderr = %s", errOut)
	}
	if _, err := os.Stat(badDir); !os.IsNotExist(err) {
		t.Fatalf("invalid --name created target dir: %v", err)
	}

	out, errOut, err = runJSONContractCommand(t, NewInitCmd(), "python-etl", badDir, "extra", "--json")
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("extra arg err=%v exit=%d", err, ExitCode(err))
	}
	if out != "" || !strings.Contains(errOut, ErrorCodeUsage) {
		t.Fatalf("extra arg out=%q stderr=%q", out, errOut)
	}

	// Prompt parser: numbered choice, name choice, invalid retries, EOF.
	var promptBuf bytes.Buffer
	selected, code := promptTemplate(strings.NewReader("9\nnope\n2\n"), &promptBuf)
	if code != 0 || selected != "document-ocr" {
		t.Fatalf("prompt selection = %q code=%d (%s)", selected, code, promptBuf.String())
	}
	if !strings.Contains(promptBuf.String(), "1. python-etl") || !strings.Contains(promptBuf.String(), "6. repository-analysis") {
		t.Fatalf("prompt listing = %s", promptBuf.String())
	}
	if !strings.Contains(promptBuf.String(), "invalid selection") {
		t.Fatalf("prompt did not report invalid input: %s", promptBuf.String())
	}
	selected, code = promptTemplate(strings.NewReader("embeddings\n"), &promptBuf)
	if code != 0 || selected != "embeddings" {
		t.Fatalf("prompt name selection = %q code=%d", selected, code)
	}
	_, code = promptTemplate(strings.NewReader(""), &promptBuf)
	if code != 2 {
		t.Fatalf("prompt EOF code = %d, want 2", code)
	}
	_, code = promptTemplate(strings.NewReader("x\ny\nz\nq\n"), &promptBuf)
	if code != 2 {
		t.Fatalf("prompt retries exhausted code = %d, want 2", code)
	}

	// Interactive command with a TTY: selection runs against cwd.
	initIsTerminal = func() bool { return true }
	work := t.TempDir()
	t.Chdir(work)
	cmd := NewInitCmd()
	var outB, errB bytes.Buffer
	cmd.SetOut(&outB)
	cmd.SetErr(&errB)
	cmd.SetIn(strings.NewReader("3\n"))
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("interactive init: %v (stderr=%s)", err, errB.String())
	}
	if !strings.Contains(outB.String(), "Initialized embeddings project") {
		t.Fatalf("interactive output = %s", outB.String())
	}
	if _, err := os.Stat(filepath.Join(work, "sandman.yaml")); err != nil {
		t.Fatalf("interactive init did not create project: %v", err)
	}
}
