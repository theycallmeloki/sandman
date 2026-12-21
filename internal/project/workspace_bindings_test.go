package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseWorkspaceBindingsStrictAndRoundTrip(t *testing.T) {
	valid := `apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: ml-platform
environments:
  prod:
    context: prod
  dev:
    context: dev
`
	b, err := ParseWorkspaceBindings("workspace.yaml", []byte(valid))
	if err != nil {
		t.Fatalf("parse valid: %v", err)
	}
	if b.Workspace != "ml-platform" || len(b.Environments) != 2 || b.Environments["prod"].Context != "prod" {
		t.Fatalf("bindings = %+v", b)
	}
	if got := b.EnvironmentNames(); strings.Join(got, ",") != "dev,prod" {
		t.Fatalf("environment names = %v", got)
	}
	if env, ok := b.ContextBinding("prod"); !ok || env != "prod" {
		t.Fatalf("context binding = %q %v", env, ok)
	}
	if ctx, ok := b.EnvironmentBinding("dev"); !ok || ctx != "dev" {
		t.Fatalf("environment binding = %q %v", ctx, ok)
	}
	rendered, err := WorkspaceBindingsYAML(*b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rendered), "  dev:\n    context: dev\n  prod:\n    context: prod\n") {
		t.Fatalf("rendered bindings = %s", rendered)
	}
	if _, err := ParseWorkspaceBindings("workspace.yaml", rendered); err != nil {
		t.Fatalf("roundtrip parse: %v", err)
	}

	cases := map[string]string{
		"wrong apiVersion": `apiVersion: sandman.workspace-bindings/v2
kind: WorkspaceBindings
workspace: ws
environments:
  dev: {context: dev}
`,
		"wrong kind": `apiVersion: sandman.workspace-bindings/v1
kind: Contexts
workspace: ws
environments:
  dev: {context: dev}
`,
		"unknown field": `apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: ws
address: 127.0.0.1:4242
environments:
  dev: {context: dev}
`,
		"credential field": `apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: ws
environments:
  dev:
    context: dev
    password: secret
`,
		"missing context": `apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: ws
environments:
  dev: {}
`,
		"unsafe workspace": `apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: "bad/ws"
environments:
  dev: {context: dev}
`,
		"duplicate environment": `apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: ws
environments:
  dev: {context: dev}
  dev: {context: dev2}
`,
		"multiple documents": valid + "---\nkind: WorkspaceBindings\n",
		"empty":              "   \n",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseWorkspaceBindings("workspace.yaml", []byte(raw)); err == nil {
				t.Fatal("invalid bindings accepted")
			} else if !errors.Is(err, ErrBindingsInvalid) {
				t.Fatalf("error = %v, want ErrBindingsInvalid", err)
			}
		})
	}
	if _, err := LoadWorkspaceBindingsFile(filepath.Join(t.TempDir(), "missing.yaml")); !errors.Is(err, ErrBindingsFileNotFound) {
		t.Fatalf("missing file error = %v", err)
	}
}

func TestBuildWorkspaceBindingsAndAtomicWrite(t *testing.T) {
	doc := &ContextsDocument{
		APIVersion: ContextsAPIVersion,
		Kind:       ContextsKind,
		Contexts: map[string]Context{
			"dev":     {Address: "127.0.0.1:1", Project: "ml-demo"},
			"staging": {Address: "127.0.0.1:2", Project: "ml-demo"},
			"prod":    {Address: "127.0.0.1:3", Project: "ml-demo"},
		},
	}
	b, conflicts, err := BuildWorkspaceBindings(doc, "ml-platform", "ml-demo", map[string]string{"prod": "production"})
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("build = %v conflicts=%v", err, conflicts)
	}
	if b.Workspace != "ml-platform" || b.Environments["dev"].Context != "dev" ||
		b.Environments["production"].Context != "prod" || len(b.Environments) != 3 {
		t.Fatalf("built bindings = %+v", b)
	}

	if _, _, err := BuildWorkspaceBindings(doc, "ml-platform", "ml-demo", map[string]string{"prod": "dev"}); err == nil {
		t.Fatal("duplicate mapped environment accepted")
	}
	if _, _, err := BuildWorkspaceBindings(doc, "ml-platform", "other-project", nil); err == nil {
		t.Fatal("project mismatch accepted")
	}
	if _, _, err := BuildWorkspaceBindings(doc, "ml-platform", "ml-demo", map[string]string{"missing": "env"}); err == nil {
		t.Fatal("unknown mapped context accepted")
	}

	path := filepath.Join(t.TempDir(), ".sandman", "workspace.yaml")
	if err := WriteWorkspaceBindingsFile(path, *b); err != nil {
		t.Fatalf("write bindings: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := ParseWorkspaceBindings(path, raw)
	if err != nil {
		t.Fatalf("reload bindings: %v\n%s", err, raw)
	}
	if loaded.Workspace != b.Workspace || loaded.Environments["production"].Context != "prod" {
		t.Fatalf("reloaded bindings = %+v", loaded)
	}
}
