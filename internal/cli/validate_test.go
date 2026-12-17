package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/project"
)

func runValidateCmd(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := newValidateCmd()
	var out, errB bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errB)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), errB.String(), err
}

func validExamplePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(moduleRoot(), "docs", "examples", "sandman.yaml")
}

func TestValidateCommandValidHuman(t *testing.T) {
	out, errOut, err := runValidateCmd(t, validExamplePath(t))
	if err != nil {
		t.Fatalf("validate valid example: %v (stderr=%s)", err, errOut)
	}
	if errOut != "" {
		t.Fatalf("unexpected stderr: %s", errOut)
	}
	for _, want := range []string{
		"ok: ",
		"project:   ml-demo (sandman/v1)",
		"repos:     2",
		"inputs:    1",
		"images:    1",
		"resources: 1",
		"secrets:   1",
		"pipelines: 1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("human output missing %q:\n%s", want, out)
		}
	}
}

func TestValidateCommandInvalidHuman(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.yaml")
	body := `apiVersion: sandman/v1
kind: Project
name: bad
repos:
  - name: src
images:
  - name: img
    image: alpine:3.21
inputs:
  - name: in
    repo: src
    glob: "/*"
pipelines:
  - name: run
    image: img
    input: missing
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runValidateCmd(t, path)
	if err == nil {
		t.Fatal("validate invalid file returned nil error")
	}
	if !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
	if out != "" {
		t.Fatalf("invalid human run wrote stdout: %q", out)
	}
	if !strings.Contains(errOut, "sandman: validate: "+path) ||
		!strings.Contains(errOut, `unknown input "missing"`) ||
		!strings.Contains(errOut, "1 error(s)") {
		t.Fatalf("unexpected stderr:\n%s", errOut)
	}
}

func TestValidateCommandJSONValidAndInvalid(t *testing.T) {
	out, errOut, err := runValidateCmd(t, validExamplePath(t), "--json")
	if err != nil {
		t.Fatalf("valid --json: %v (stderr=%s)", err, errOut)
	}
	if errOut != "" {
		t.Fatalf("valid --json wrote stderr: %s", errOut)
	}
	var validRep project.Report
	if err := json.Unmarshal([]byte(out), &validRep); err != nil {
		t.Fatalf("valid --json output is not JSON: %v\n%s", err, out)
	}
	if !validRep.Valid || validRep.ProjectName != "ml-demo" || len(validRep.Diagnostics) != 0 {
		t.Fatalf("unexpected valid report: %+v", validRep)
	}

	path := filepath.Join(t.TempDir(), "bad.yaml")
	body := `apiVersion: sandman/v1
kind: Project
name: bad
repos:
  - name: src
images:
  - name: img
    image: alpine:3.21
inputs:
  - name: in
    repo: src
    glob: "/*"
pipelines:
  - name: run
    image: img
    input: in
    secrets:
      - name: tok
        value: hunter2
        envVar: TOKEN
        key: token
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, err = runValidateCmd(t, path, "--json")
	if !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("invalid --json error = %v, want ErrInvalid", err)
	}
	var env jsonErrorEnvelope
	if jerr := json.Unmarshal([]byte(errOut), &env); jerr != nil {
		t.Fatalf("invalid --json stderr is not a JSON error envelope: %v\n%s", jerr, errOut)
	}
	if env.SchemaVersion != JSONErrorSchemaVersion || env.Error.Code != ErrorCodeValidation || env.Error.ExitCode != 1 {
		t.Fatalf("invalid --json error envelope = %+v", env)
	}
	var rep project.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("invalid --json output is not JSON: %v\n%s", err, out)
	}
	if rep.Valid || len(rep.Diagnostics) == 0 {
		t.Fatalf("unexpected invalid report: %+v", rep)
	}
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "secret_value" && strings.Contains(d.Message, "never contain secret values") {
			found = true
		}
	}
	if !found {
		t.Fatalf("JSON diagnostics missing secret_value: %+v", rep.Diagnostics)
	}
}

func TestValidateCommandMissingFileAndArgs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	out, _, err := runValidateCmd(t, path, "--json")
	if !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("missing file --json error = %v, want ErrInvalid", err)
	}
	var rep project.Report
	if jerr := json.Unmarshal([]byte(out), &rep); jerr != nil {
		t.Fatalf("missing file --json output is not JSON: %v\n%s", jerr, out)
	}
	if rep.Valid || len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Code != "io" {
		t.Fatalf("unexpected missing-file report: %+v", rep)
	}

	_, _, err = runValidateCmd(t)
	if err == nil {
		t.Fatal("validate with no file argument must fail")
	}
}
