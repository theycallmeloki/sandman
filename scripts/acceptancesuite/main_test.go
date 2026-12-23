package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkedInManifest(t *testing.T) (*manifest, string) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	man, err := loadManifest(filepath.Join(root, defaultManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateManifest(man, root); err != nil {
		t.Fatalf("checked-in manifest is invalid: %v", err)
	}
	return man, root
}

func TestCheckedInManifestCoversUserQuestions(t *testing.T) {
	man, _ := checkedInManifest(t)
	present := map[string]question{}
	for _, q := range man.Questions {
		present[q.ID] = q
	}
	for _, id := range requiredQuestions {
		q, ok := present[id]
		if !ok {
			t.Fatalf("checked-in manifest is missing question %q", id)
		}
		if len(q.Checks) == 0 || len(q.Docs) == 0 {
			t.Fatalf("question %q has no checks or docs", id)
		}
	}
	if len(man.Checks) == 0 {
		t.Fatal("checked-in manifest has no checks")
	}
}

func TestValidateRejectsIncompleteManifest(t *testing.T) {
	man, root := checkedInManifest(t)

	missing := *man
	missing.Questions = nil
	for _, q := range man.Questions {
		if q.ID != "upgrade" {
			missing.Questions = append(missing.Questions, q)
		}
	}
	if err := validateManifest(&missing, root); err == nil || !strings.Contains(err.Error(), `missing required user question "upgrade"`) {
		t.Fatalf("missing required question error = %v", err)
	}

	dangling := *man
	dangling.Questions = append([]question(nil), man.Questions...)
	dangling.Questions[0].Checks = append(append([]string(nil), dangling.Questions[0].Checks...), "no-such-check")
	if err := validateManifest(&dangling, root); err == nil || !strings.Contains(err.Error(), `unknown check "no-such-check"`) {
		t.Fatalf("dangling check error = %v", err)
	}

	extra := *man
	extra.Checks = append(append([]check(nil), man.Checks...), check{
		ID: "unused", Kind: "shell", Description: "unused", Command: []string{"scripts/check-binary-install-docs.sh"},
	})
	if err := validateManifest(&extra, root); err == nil || !strings.Contains(err.Error(), `check "unused" is not referenced`) {
		t.Fatalf("unreferenced check error = %v", err)
	}

	badKind := *man
	badKind.Checks = append([]check(nil), man.Checks...)
	badKind.Checks[0].Kind = "magic"
	if err := validateManifest(&badKind, root); err == nil || !strings.Contains(err.Error(), `unknown kind "magic"`) {
		t.Fatalf("unknown kind error = %v", err)
	}
}

func writeFixtureRoot(t *testing.T, scriptBody string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "scripts", "acceptance"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "ok.md"), []byte("# ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "ok.sh")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\n"+scriptBody+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := manifest{
		SchemaVersion: schemaVersion,
		Kind:          suiteKind,
		Checks: []check{{
			ID:          "fixture-check",
			Kind:        "shell",
			Description: "fixture shell check",
			Command:     []string{"scripts/ok.sh"},
		}},
	}
	for _, id := range requiredQuestions {
		fixture.Questions = append(fixture.Questions, question{
			ID:       id,
			Question: "Fixture question for " + id + "?",
			Docs:     []string{"docs/ok.md"},
			Checks:   []string{"fixture-check"},
		})
	}
	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, defaultManifest), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRunExecutesFilteredShellCheck(t *testing.T) {
	root := writeFixtureRoot(t, `echo "fixture ran"`)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--root", root, "--question", "clean-install"}, &stdout, &stderr); code != 0 {
		t.Fatalf("run exit = %d, stderr=%s, stdout=%s", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "PASS fixture-check") {
		t.Fatalf("stdout missing PASS line:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "1 user questions, 1 checks") {
		t.Fatalf("stdout missing summary:\n%s", stdout.String())
	}
}

func TestRunReportsFailingCheck(t *testing.T) {
	root := writeFixtureRoot(t, `echo "fixture boom" >&2; exit 1`)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--root", root}, &stdout, &stderr); code != 1 {
		t.Fatalf("run exit = %d, want 1; stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "FAIL fixture-check") {
		t.Fatalf("stdout missing FAIL line:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "fixture boom") {
		t.Fatalf("failure output missing captured diagnostics:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), `question "clean-install" check "fixture-check"`) {
		t.Fatalf("stderr missing failure identity: %s", stderr.String())
	}
}

func TestDryRunDoesNotExecute(t *testing.T) {
	root := writeFixtureRoot(t, `touch executed.marker`)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--root", root, "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("dry-run exit = %d, stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, "executed.marker")); !os.IsNotExist(err) {
		t.Fatalf("dry-run executed the check: %v", err)
	}
	if !strings.Contains(stdout.String(), "scripts/ok.sh") || !strings.Contains(stdout.String(), "dry-run") {
		t.Fatalf("dry-run output missing command or notice:\n%s", stdout.String())
	}
}

func TestListAndUnknownQuestion(t *testing.T) {
	root := writeFixtureRoot(t, `true`)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--root", root, "--list"}, &stdout, &stderr); code != 0 {
		t.Fatalf("list exit = %d, stderr=%s", code, stderr.String())
	}
	for _, id := range requiredQuestions {
		if !strings.Contains(stdout.String(), "["+id+"]") {
			t.Fatalf("list output missing question %q:\n%s", id, stdout.String())
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--root", root, "--question", "not-a-question"}, &stdout, &stderr); code != 2 {
		t.Fatalf("unknown question exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), `unknown question "not-a-question"`) {
		t.Fatalf("unknown question stderr = %s", stderr.String())
	}
}
