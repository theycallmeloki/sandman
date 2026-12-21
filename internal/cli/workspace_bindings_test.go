package cli

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/project"
)

func writeWorkspaceBindingsFile(t *testing.T, dir, workspace string, envs map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, ".sandman", "workspace.yaml")
	b := project.WorkspaceBindings{
		APIVersion:   project.WorkspaceBindingsAPIVersion,
		Kind:         project.WorkspaceBindingsKind,
		Workspace:    workspace,
		Environments: map[string]project.WorkspaceBinding{},
	}
	for env, ctx := range envs {
		b.Environments[env] = project.WorkspaceBinding{Context: ctx}
	}
	if err := project.WriteWorkspaceBindingsFile(path, b); err != nil {
		t.Fatalf("write workspace bindings: %v", err)
	}
	return path
}

func TestProjectEnvironmentBindingSelectionAndConflicts(t *testing.T) {
	devState := newCLIFakeServer()
	devState.secrets["registry-token"] = true
	devGuard := newProjectContextGuard(devState.handler(), false, "", "")
	devTS := httptest.NewServer(devGuard)
	defer devTS.Close()
	prodState := newCLIFakeServer()
	prodGuard := newProjectContextGuard(prodState.handler(), false, "", "")
	prodTS := httptest.NewServer(prodGuard)
	defer prodTS.Close()

	dir := t.TempDir()
	projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))
	writeProjectContextsFile(t, dir, contextYAML(contextServerAddr(devTS), contextServerAddr(prodTS), ""))
	writeWorkspaceBindingsFile(t, dir, "ml-platform", map[string]string{"dev": "dev", "prod": "prod"})

	oldAddr := addr
	t.Cleanup(func() { addr = oldAddr })
	SetAddr("127.0.0.1:1")
	SetAuth("", "")

	out, errOut, err := runCLIProjectCmd(t, newPlanCmd(), projectPath, "--environment", "dev", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("plan --environment dev: %v stderr=%s", err, errOut)
	}
	var devPlan project.Plan
	if err := json.Unmarshal([]byte(out), &devPlan); err != nil {
		t.Fatal(err)
	}
	if devPlan.Context == nil || devPlan.Context.Name != "dev" ||
		devPlan.Context.Workspace != "ml-platform" || devPlan.Context.Environment != "dev" ||
		devPlan.Context.EnvironmentSource != "explicit" {
		t.Fatalf("environment context = %+v", devPlan.Context)
	}
	if devGuard.requestCount() == 0 || prodGuard.requestCount() != 0 {
		t.Fatalf("plan environment hit wrong daemons: dev=%d prod=%d", devGuard.requestCount(), prodGuard.requestCount())
	}

	// Explicit --context resolves binding metadata when a binding exists.
	out, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "dev", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("plan --context dev: %v stderr=%s", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &devPlan); err != nil {
		t.Fatal(err)
	}
	if devPlan.Context == nil || devPlan.Context.Environment != "dev" ||
		devPlan.Context.EnvironmentSource != "binding" {
		t.Fatalf("binding context = %+v", devPlan.Context)
	}

	// Conflicting --context + --environment fails before any daemon request.
	devReqs, prodReqs := devGuard.requestCount(), prodGuard.requestCount()
	_, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--context", "prod", "--environment", "dev", "--json")
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("conflict err=%v exit=%d", err, ExitCode(err))
	}
	if !strings.Contains(errOut, "conflicting_environment_selection") {
		t.Fatalf("conflict stderr = %s", errOut)
	}
	if devGuard.requestCount() != devReqs || prodGuard.requestCount() != prodReqs {
		t.Fatal("conflicting selection contacted a daemon")
	}

	// Unknown environment is not_found.
	_, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--environment", "staging", "--json")
	if err == nil || ExitCode(err) != 1 || !strings.Contains(errOut, "not_found") {
		t.Fatalf("unknown environment err=%v exit=%d stderr=%s", err, ExitCode(err), errOut)
	}

	// Human output names the selected workspace and environment.
	out, errOut, err = runCLIProjectCmd(t, newPlanCmd(), projectPath, "--environment", "dev")
	if err != nil || errOut != "" || !strings.Contains(out, "workspace=ml-platform environment=dev") {
		t.Fatalf("human plan = %q err=%v stderr=%s", out, err, errOut)
	}

	// Apply through the binding keeps the legacy context-only daemon untouched.
	out, errOut, err = runCLIProjectCmd(t, newApplyCmd(), projectPath, "--environment", "dev", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("apply --environment dev: %v stderr=%s", err, errOut)
	}
	var res project.ApplyResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if res.Context == nil || res.Context.Workspace != "ml-platform" || res.Context.Environment != "dev" {
		t.Fatalf("apply context = %+v", res.Context)
	}
	if !devState.repos["raw-data"] || prodGuard.requestCount() != prodReqs {
		t.Fatalf("apply touched wrong state: dev=%v prodReqs=%d", devState.repos, prodGuard.requestCount())
	}
}

func TestWorkspaceMigrateContextsCLI(t *testing.T) {
	oldAddr := addr
	t.Cleanup(func() { addr = oldAddr })
	SetAddr("")
	SetAuth("", "")

	dir := t.TempDir()
	projectPath := writeProjectAt(t, dir, cliProjectYAML("python train.py"))
	contextsPath := writeProjectContextsFile(t, dir, contextYAML("127.0.0.1:1", "127.0.0.1:2", ""))
	contextsBefore, err := os.ReadFile(contextsPath)
	if err != nil {
		t.Fatal(err)
	}
	bindingsPath := filepath.Join(dir, ".sandman", "workspace.yaml")

	out, errOut, err := runJSONContractCommand(t, newWorkspaceCmd(), "migrate-contexts", projectPath, "--dry-run", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("migrate dry-run: %v stderr=%s", err, errOut)
	}
	var rep contextMigrationReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decode migration report: %v\n%s", err, out)
	}
	if !rep.DryRun || rep.Action != "create" || rep.Changed || rep.Workspace != "ml-demo" ||
		rep.Environments["dev"] != "dev" || rep.Environments["prod"] != "prod" || rep.Bindings == nil {
		t.Fatalf("dry-run report = %+v", rep)
	}
	if _, err := os.Stat(bindingsPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote bindings: %v", err)
	}

	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "migrate-contexts", projectPath, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("migrate apply: %v stderr=%s", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.DryRun || !rep.Changed || rep.Action != "create" {
		t.Fatalf("apply report = %+v", rep)
	}
	bindings, err := project.LoadWorkspaceBindingsFile(bindingsPath)
	if err != nil || bindings.Workspace != "ml-demo" || bindings.Environments["prod"].Context != "prod" {
		t.Fatalf("written bindings = %+v err=%v", bindings, err)
	}
	contextsAfter, err := os.ReadFile(contextsPath)
	if err != nil || string(contextsAfter) != string(contextsBefore) {
		t.Fatalf("contexts file rewritten:\n%s", contextsAfter)
	}

	// Rerun is idempotent and reports unchanged.
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "migrate-contexts", projectPath, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("migrate rerun: %v stderr=%s", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Action != "unchanged" || rep.Changed || rep.DryRun {
		t.Fatalf("rerun report = %+v", rep)
	}

	// Existing different workspace conflicts without --force and is preserved.
	if err := project.WriteWorkspaceBindingsFile(bindingsPath, project.WorkspaceBindings{
		APIVersion: project.WorkspaceBindingsAPIVersion, Kind: project.WorkspaceBindingsKind,
		Workspace:    "other-workspace",
		Environments: map[string]project.WorkspaceBinding{"dev": {Context: "dev"}},
	}); err != nil {
		t.Fatal(err)
	}
	beforeConflict, _ := os.ReadFile(bindingsPath)
	if _, errOut, err := runJSONContractCommand(t, newWorkspaceCmd(), "migrate-contexts", projectPath, "--json"); err == nil || errOut == "" {
		t.Fatalf("conflicting workspace migration err=%v stderr=%s", err, errOut)
	}
	afterConflict, _ := os.ReadFile(bindingsPath)
	if string(beforeConflict) != string(afterConflict) {
		t.Fatal("conflict rewrote bindings file")
	}
	if _, errOut, err := runJSONContractCommand(t, newWorkspaceCmd(), "migrate-contexts", projectPath, "--force", "--json"); err != nil || errOut != "" {
		t.Fatalf("forced migration err=%v stderr=%s", err, errOut)
	}
	bindings, err = project.LoadWorkspaceBindingsFile(bindingsPath)
	if err != nil || bindings.Workspace != "ml-demo" {
		t.Fatalf("forced bindings = %+v err=%v", bindings, err)
	}

	// Environment map renames a target environment; duplicate targets conflict.
	otherDir := t.TempDir()
	otherProject := writeProjectAt(t, otherDir, cliProjectYAML("python train.py"))
	writeProjectContextsFile(t, otherDir, contextYAML("127.0.0.1:1", "127.0.0.1:2", ""))
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "migrate-contexts", otherProject,
		"--environment-map", "prod=production", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("mapped migration: %v stderr=%s", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Environments["production"] != "prod" || len(rep.Environments) != 3 {
		t.Fatalf("mapped environments = %+v", rep.Environments)
	}
	if _, errOut, err := runJSONContractCommand(t, newWorkspaceCmd(), "migrate-contexts", otherProject,
		"--environment-map", "prod=dev", "--bindings-file", filepath.Join(otherDir, ".sandman", "dup.yaml"), "--json"); err == nil || errOut == "" {
		t.Fatalf("duplicate environment mapping err=%v stderr=%s", err, errOut)
	}
}
