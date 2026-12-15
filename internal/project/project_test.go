package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const baseProject = `apiVersion: sandman/v1
kind: Project
name: demo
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
`

func replaceOnce(t *testing.T, s, old, new string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("test fixture does not contain %q", old)
	}
	return strings.Replace(s, old, new, 1)
}

func TestValidExampleFile(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "examples", "sandman.yaml")
	rep := ValidateFile(path)
	if !rep.Valid {
		t.Fatalf("example project does not validate: %+v", rep.Diagnostics)
	}
	if rep.File != path || rep.APIVersion != APIVersion || rep.ProjectName != "ml-demo" {
		t.Fatalf("unexpected report header: %+v", rep)
	}
	want := Summary{Repos: 2, Inputs: 1, Images: 1, Resources: 1, Secrets: 1, Pipelines: 1}
	if rep.Summary != want {
		t.Fatalf("summary = %+v, want %+v", rep.Summary, want)
	}
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("valid example has diagnostics: %+v", rep.Diagnostics)
	}
	if rep.Diagnostics == nil {
		t.Fatal("diagnostics must be an empty list in JSON reports, not nil")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	proj, parsed := Parse(path, data)
	if !parsed.Valid || proj == nil {
		t.Fatalf("Parse(%s) valid=%v diagnostics=%+v", path, parsed.Valid, parsed.Diagnostics)
	}
	specs, err := proj.ClientPipelines()
	if err != nil {
		t.Fatalf("ClientPipelines: %v", err)
	}
	if len(specs) != 1 {
		t.Fatalf("got %d pipelines, want 1", len(specs))
	}
	p := specs[0]
	if p.Name != "train" || p.Transform == nil || p.Transform.Image != "python:3.12-slim" {
		t.Fatalf("unexpected resolved pipeline: %+v", p)
	}
	if p.Input == nil || p.Input.Repo != "raw-data" || p.Input.Glob != "/*.csv" {
		t.Fatalf("unexpected resolved input: %+v", p.Input)
	}
	req := p.Transform.ResourceRequests
	if req == nil || req.GPU != 1 || req.CPU != 2 || req.Memory != "4G" || req.Disk != "10G" {
		t.Fatalf("unexpected resolved requests: %+v", req)
	}
	lim := p.Transform.ResourceLimits
	if lim == nil || lim.CPU != 4 || lim.Memory != "8G" {
		t.Fatalf("unexpected resolved limits: %+v", lim)
	}
	if len(p.Transform.Secrets) != 1 {
		t.Fatalf("unexpected resolved secrets: %+v", p.Transform.Secrets)
	}
	s := p.Transform.Secrets[0]
	if s.Name != "registry-token" || s.Key != "token" || s.EnvVar != "REGISTRY_TOKEN" || s.MountPath != "/sandman/secrets" {
		t.Fatalf("unexpected resolved secret binding: %+v", s)
	}
	if got := p.Transform.Env["LOG_LEVEL"]; got != "info" {
		t.Fatalf("resolved env LOG_LEVEL = %q", got)
	}
}

func TestInvalidProjectDiagnostics(t *testing.T) {
	base := baseProject
	cases := []struct {
		name    string
		yaml    string
		code    string
		wantMsg string
	}{
		{
			name:    "unknown top-level field",
			yaml:    base + "extraField: true\n",
			code:    "unknown_field",
			wantMsg: `unknown field "extraField"`,
		},
		{
			name:    "unknown nested pipeline field",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    wait: true\n"),
			code:    "unknown_field",
			wantMsg: `unknown field "wait"`,
		},
		{
			name:    "missing required apiVersion",
			yaml:    replaceOnce(t, base, "apiVersion: sandman/v1\n", ""),
			code:    "missing_required",
			wantMsg: "apiVersion is required",
		},
		{
			name:    "missing required project name",
			yaml:    replaceOnce(t, base, "name: demo\n", ""),
			code:    "missing_required",
			wantMsg: "project name is required",
		},
		{
			name:    "missing required pipeline image",
			yaml:    replaceOnce(t, base, "  - name: run\n    image: img\n    input: in\n", "  - name: run\n    input: in\n"),
			code:    "missing_required",
			wantMsg: "must reference an image",
		},
		{
			name:    "missing required pipeline input",
			yaml:    replaceOnce(t, base, "  - name: run\n    image: img\n    input: in\n", "  - name: run\n    image: img\n"),
			code:    "missing_required",
			wantMsg: "must reference an input",
		},
		{
			name:    "missing required input repo",
			yaml:    replaceOnce(t, base, "    repo: src\n    glob: \"/*\"\n", "    glob: \"/*\"\n"),
			code:    "invalid_input",
			wantMsg: "input must specify a repo",
		},
		{
			name:    "duplicate pipeline names",
			yaml:    base + "  - name: run\n    image: img\n    input: in\n",
			code:    "duplicate_name",
			wantMsg: `duplicate pipeline name "run"`,
		},
		{
			name:    "duplicate repo names",
			yaml:    replaceOnce(t, base, "repos:\n  - name: src\n", "repos:\n  - name: src\n  - name: src\n"),
			code:    "duplicate_name",
			wantMsg: `duplicate repository name "src"`,
		},
		{
			name:    "duplicate input names",
			yaml:    replaceOnce(t, base, "inputs:\n  - name: in\n    repo: src\n    glob: \"/*\"\n", "inputs:\n  - name: in\n    repo: src\n    glob: \"/*\"\n  - name: in\n    repo: src\n    glob: \"/*\"\n"),
			code:    "duplicate_name",
			wantMsg: `duplicate input name "in"`,
		},
		{
			name:    "duplicate image names",
			yaml:    replaceOnce(t, base, "images:\n  - name: img\n    image: alpine:3.21\n", "images:\n  - name: img\n    image: alpine:3.21\n  - name: img\n    image: busybox:1\n"),
			code:    "duplicate_name",
			wantMsg: `duplicate image name "img"`,
		},
		{
			name:    "duplicate resource names",
			yaml:    base + "resources:\n  - name: r\n    requests:\n      cpu: 1\n  - name: r\n    requests:\n      cpu: 1\n",
			code:    "duplicate_name",
			wantMsg: `duplicate resource profile name "r"`,
		},
		{
			name:    "duplicate secret names",
			yaml:    base + "secrets:\n  - name: tok\n  - name: tok\n",
			code:    "duplicate_name",
			wantMsg: `duplicate secret name "tok"`,
		},
		{
			name:    "missing input reference",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: absent\n"),
			code:    "missing_reference",
			wantMsg: `references unknown input "absent"`,
		},
		{
			name:    "missing repo reference",
			yaml:    replaceOnce(t, base, "    repo: src\n", "    repo: absent\n"),
			code:    "missing_reference",
			wantMsg: `references unknown repo "absent"`,
		},
		{
			name:    "missing image reference",
			yaml:    replaceOnce(t, base, "    image: img\n    input: in\n", "    image: absent\n    input: in\n"),
			code:    "missing_reference",
			wantMsg: `references unknown image "absent"`,
		},
		{
			name:    "missing resource reference",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    resources: gpu\n"),
			code:    "missing_reference",
			wantMsg: `references unknown resource profile "gpu"`,
		},
		{
			name:    "missing secret reference",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    secrets:\n      - name: absent\n        key: token\n        envVar: TOKEN\n"),
			code:    "missing_reference",
			wantMsg: `unknown secret "absent"`,
		},
		{
			name:    "malformed memory quantity",
			yaml:    base + "resources:\n  - name: bad\n    requests:\n      memory: 10XB\n",
			code:    "invalid_resource",
			wantMsg: `memory quantity "10XB" is invalid`,
		},
		{
			name:    "malformed disk quantity",
			yaml:    base + "resources:\n  - name: bad\n    requests:\n      disk: -5G\n",
			code:    "invalid_resource",
			wantMsg: `disk quantity "-5G" is invalid`,
		},
		{
			name:    "malformed disk non-string quantity",
			yaml:    base + "resources:\n  - name: bad\n    requests:\n      disk: 10\n",
			code:    "invalid_type",
			wantMsg: "expected a string",
		},
		{
			name:    "malformed gpu string quantity",
			yaml:    base + "resources:\n  - name: bad\n    requests:\n      gpu: \"one\"\n",
			code:    "invalid_type",
			wantMsg: "expected an integer",
		},
		{
			name:    "malformed negative gpu quantity",
			yaml:    base + "resources:\n  - name: bad\n    requests:\n      gpu: -1\n",
			code:    "invalid_resource",
			wantMsg: "gpu quantity -1 is invalid",
		},
		{
			name:    "malformed cpu quantity",
			yaml:    base + "resources:\n  - name: bad\n    requests:\n      cpu: 0\n",
			code:    "invalid_resource",
			wantMsg: "cpu quantity 0 is invalid",
		},
		{
			name:    "request exceeds limit",
			yaml:    base + "resources:\n  - name: bad\n    requests:\n      memory: 4G\n    limits:\n      memory: 2G\n",
			code:    "invalid_resource",
			wantMsg: "exceeds memory limit",
		},
		{
			name:    "empty resource profile",
			yaml:    base + "resources:\n  - name: empty\n    requests: {}\n",
			code:    "missing_required",
			wantMsg: "must declare at least one request or limit",
		},
		{
			name:    "malformed top-level secret name",
			yaml:    base + "secrets:\n  - name: ../token\n",
			code:    "invalid_secret",
			wantMsg: "invalid secret name",
		},
		{
			name:    "secret binding missing mount and env",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    secrets:\n      - name: tok\n") + "secrets:\n  - name: tok\n",
			code:    "invalid_secret",
			wantMsg: "must set a mount path or an env var",
		},
		{
			name:    "secret binding bad mount path",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    secrets:\n      - name: tok\n        mountPath: /etc/token\n") + "secrets:\n  - name: tok\n",
			code:    "invalid_secret",
			wantMsg: "must be under /sandman/",
		},
		{
			name:    "secret binding env needs key",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    secrets:\n      - name: tok\n        envVar: TOKEN\n") + "secrets:\n  - name: tok\n",
			code:    "invalid_secret",
			wantMsg: "needs a key",
		},
		{
			name:    "secret binding invalid env identifier",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    secrets:\n      - name: tok\n        key: token\n        envVar: BAD-NAME\n") + "secrets:\n  - name: tok\n",
			code:    "invalid_secret",
			wantMsg: "not a valid shell identifier",
		},
		{
			name:    "secret binding reserved env",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    secrets:\n      - name: tok\n        key: token\n        envVar: OUT\n") + "secrets:\n  - name: tok\n",
			code:    "invalid_secret",
			wantMsg: "is reserved",
		},
		{
			name:    "secret value in secret declaration",
			yaml:    base + "secrets:\n  - name: tok\n    value: hunter2\n",
			code:    "secret_value",
			wantMsg: "must never contain secret values",
		},
		{
			name:    "secret values via inline mapping",
			yaml:    base + "secrets:\n  token: hunter2\n",
			code:    "secret_value",
			wantMsg: "inline secret values are not allowed",
		},
		{
			name:    "secret value in pipeline binding",
			yaml:    replaceOnce(t, base, "    input: in\n", "    input: in\n    secrets:\n      - name: tok\n        key: token\n        envVar: TOKEN\n        value: hunter2\n") + "secrets:\n  - name: tok\n",
			code:    "secret_value",
			wantMsg: `field "value" looks like a secret value`,
		},
		{
			name:    "duplicate YAML field",
			yaml:    replaceOnce(t, base, "name: demo\n", "name: demo\nname: other\n"),
			code:    "duplicate_field",
			wantMsg: `field "name" is declared more than once`,
		},
		{
			name:    "unsupported apiVersion",
			yaml:    replaceOnce(t, base, "apiVersion: sandman/v1\n", "apiVersion: sandman/v2\n"),
			code:    "invalid_value",
			wantMsg: `unsupported apiVersion "sandman/v2"`,
		},
		{
			name:    "syntax error",
			yaml:    "apiVersion: [unclosed\n",
			code:    "syntax",
			wantMsg: "invalid YAML",
		},
		{
			name:    "empty file",
			yaml:    "   \n# just a comment\n",
			code:    "syntax",
			wantMsg: "project definition is empty",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := ValidateBytes("sandman.yaml", []byte(tc.yaml))
			if rep.Valid {
				t.Fatalf("expected invalid project, got valid: %+v", rep)
			}
			if len(rep.Diagnostics) == 0 {
				t.Fatal("expected at least one diagnostic")
			}
			found := false
			for _, d := range rep.Diagnostics {
				if d.Code == tc.code && strings.Contains(d.Message, tc.wantMsg) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("no %s diagnostic containing %q; got %+v", tc.code, tc.wantMsg, rep.Diagnostics)
			}
		})
	}
}

func TestSecretValueRejectedWithPathAndLine(t *testing.T) {
	data := baseProject + "secrets:\n  - name: tok\n    password: hunter2\n"
	rep := ValidateBytes("secret.yaml", []byte(data))
	if rep.Valid {
		t.Fatal("secret value must be rejected")
	}
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "secret_value" && d.Path == "secrets[0].password" {
			if d.Line == 0 {
				t.Fatalf("secret_value diagnostic missing line: %+v", d)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("missing secret_value diagnostic at secrets[0].password: %+v", rep.Diagnostics)
	}
}

func TestUnknownFieldHasPathAndLine(t *testing.T) {
	data := replaceOnce(t, baseProject, "    input: in\n", "    input: in\n    bogus: 1\n")
	rep := ValidateBytes("unknown.yaml", []byte(data))
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "unknown_field" && d.Path == "pipelines[0].bogus" {
			if d.Line == 0 {
				t.Fatalf("unknown_field diagnostic missing line: %+v", d)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("missing unknown_field diagnostic at pipelines[0].bogus: %+v", rep.Diagnostics)
	}
}

func TestDiagnosticsBoundedAndDeterministic(t *testing.T) {
	var b strings.Builder
	b.WriteString(baseProject)
	for i := range 80 {
		fmt.Fprintf(&b, "extra%d: true\n", i)
	}
	data := b.String()
	_, rep1 := Parse("many.yaml", []byte(data))
	_, rep2 := Parse("many.yaml", []byte(data))
	if rep1.Valid || rep2.Valid {
		t.Fatal("project with unknown fields must be invalid")
	}
	if len(rep1.Diagnostics) != MaxDiagnostics {
		t.Fatalf("got %d diagnostics, want capped %d", len(rep1.Diagnostics), MaxDiagnostics)
	}
	if rep1.Diagnostics[len(rep1.Diagnostics)-1].Code != "truncated" {
		t.Fatalf("last diagnostic = %+v, want truncation notice", rep1.Diagnostics[len(rep1.Diagnostics)-1])
	}
	got1, err := json.Marshal(rep1)
	if err != nil {
		t.Fatal(err)
	}
	got2, err := json.Marshal(rep2)
	if err != nil {
		t.Fatal(err)
	}
	if string(got1) != string(got2) {
		t.Fatalf("validation report is not deterministic:\n%s\n%s", got1, got2)
	}
}

func TestDuplicateFieldBoundedAndDeterministic(t *testing.T) {
	var b strings.Builder
	b.WriteString(baseProject)
	for range 55 {
		b.WriteString("  - name: run\n    image: img\n    input: in\n")
	}
	_, rep := Parse("dup.yaml", []byte(b.String()))
	if rep.Valid {
		t.Fatal("duplicate pipelines must be invalid")
	}
	if len(rep.Diagnostics) > MaxDiagnostics {
		t.Fatalf("diagnostics not bounded: %d", len(rep.Diagnostics))
	}
}

func TestClientPipelinesRejectsInvalidProject(t *testing.T) {
	data := replaceOnce(t, baseProject, "    input: in\n", "    input: absent\n")
	proj, rep := Parse("invalid.yaml", []byte(data))
	if rep.Valid {
		t.Fatal("fixture must be invalid")
	}
	if _, err := proj.ClientPipelines(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ClientPipelines error = %v, want ErrInvalid", err)
	}
}

func TestValidateFileErrors(t *testing.T) {
	rep := ValidateFile(filepath.Join(t.TempDir(), "missing.yaml"))
	if rep.Valid || len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Code != "io" {
		t.Fatalf("missing file report = %+v", rep)
	}
	dir := t.TempDir()
	rep = ValidateFile(dir)
	if rep.Valid || len(rep.Diagnostics) != 1 || !strings.Contains(rep.Diagnostics[0].Message, "directory") {
		t.Fatalf("directory report = %+v", rep)
	}
}

func TestSpoutAndServiceRules(t *testing.T) {
	spout := replaceOnce(t, baseProject,
		"pipelines:\n  - name: run\n    image: img\n    input: in\n",
		"pipelines:\n  - name: run\n    image: img\n    input: in\n    spout:\n      overwrite: true\n")
	rep := ValidateBytes("spout.yaml", []byte(spout))
	if rep.Valid {
		t.Fatal("spout with input must be invalid")
	}
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "invalid_pipeline" && strings.Contains(d.Message, "cannot declare an input") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing spout input diagnostic: %+v", rep.Diagnostics)
	}

	svc := replaceOnce(t, baseProject,
		"    input: in\n",
		"    input: in\n    service:\n      internalPort: 8080\n      externalPort: 8080\n")
	rep = ValidateBytes("service.yaml", []byte(svc))
	if !rep.Valid {
		t.Fatalf("valid service pipeline rejected: %+v", rep.Diagnostics)
	}
}

func TestMissingTriggerSize(t *testing.T) {
	data := replaceOnce(t, baseProject,
		"    glob: \"/*\"\n",
		"    glob: \"/*\"\n    trigger:\n      branch: master\n")
	rep := ValidateBytes("trigger.yaml", []byte(data))
	if rep.Valid {
		t.Fatal("trigger without sizeBytes must be invalid")
	}
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "invalid_input" && strings.Contains(d.Message, "sizeBytes") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing trigger diagnostic: %+v", rep.Diagnostics)
	}
}

func TestUnionValidationDoesNotRecurseForever(t *testing.T) {
	data := replaceOnce(t, baseProject,
		"inputs:\n  - name: in\n    repo: src\n    glob: \"/*\"\n",
		"inputs:\n  - name: merged\n    union:\n      - name: a\n        repo: src\n        glob: \"/*\"\n      - name: b\n        repo: src\n        glob: \"/*.txt\"\n")
	data = replaceOnce(t, data, "    input: in\n", "    input: merged\n")
	rep := ValidateBytes("union.yaml", []byte(data))
	if !rep.Valid {
		t.Fatalf("valid union input rejected: %+v", rep.Diagnostics)
	}

	bad := strings.Replace(data,
		"        glob: \"/*\"\n",
		"        glob: \"/*\"\n        trigger:\n          sizeBytes: 10\n", 1)
	rep = ValidateBytes("union-trigger.yaml", []byte(bad))
	if rep.Valid {
		t.Fatal("size trigger inside union must be invalid")
	}
}
