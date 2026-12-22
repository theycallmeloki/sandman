package cli

// TestQuickstartLocalFirstOnce exercises the documented primary first-run
// path with the real CLI binary: init -> validate -> dev --once. A local
// docker CLI shim executes the placed pipeline without requiring a Docker
// daemon, keeping the test deterministic and offline while still covering
// generation, validation, bounded dev execution, and cleanup.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuickstartLocalFirstOnce(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to execute the template transform through the local docker shim")
	}

	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	hostState := filepath.Join(t.TempDir(), "host-state")
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(workflowFakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("SANDMAN_STATE", hostState)
	// Any accidental real docker invocation must fail instead of touching the
	// operator's live Docker daemon; the shim above ignores DOCKER_HOST.
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"))
	env := cleanSandmanEnv("SANDMAN_STATE=" + hostState)

	out, errOut, code := workflowRunCLI(t, root, env, "init", "python-etl", "demo")
	if code != 0 || errOut != "" {
		t.Fatalf("init exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	for _, want := range []string{
		"Initialized python-etl project demo",
		"created   sandman.yaml",
		"Sample data:",
		"raw@master:orders.csv",
		"sandman dev --once",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("init output missing %q:\n%s", want, out)
		}
	}

	projectDir := filepath.Join(root, "demo")
	for _, rel := range []string{
		"sandman.yaml", "README.md", ".gitignore",
		"data/orders.csv", ".sandman/template.json",
		".sandman/contexts.yaml", ".sandman/workspace.yaml",
	} {
		if _, err := os.Stat(filepath.Join(projectDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("init did not create %s: %v", rel, err)
		}
	}

	out, errOut, code = workflowRunCLI(t, projectDir, env, "validate", "sandman.yaml")
	if code != 0 || errOut != "" {
		t.Fatalf("validate exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	for _, want := range []string{
		"ok: sandman.yaml",
		"project:   demo (sandman/v1)",
		"pipelines: 1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("validate output missing %q:\n%s", want, out)
		}
	}

	out, errOut, code = workflowRunCLI(t, projectDir, env, "dev", "--once", "--port", "0", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("dev --once exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	var sum DevSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("decode dev summary: %v\n%s", err, out)
	}
	if sum.SchemaVersion != 1 || sum.Project != "demo" || sum.Context != "dev" {
		t.Fatalf("dev summary header = %+v", sum)
	}
	if len(sum.Bootstrap.Published) != 1 || sum.Bootstrap.Published[0].Repo != "raw" ||
		sum.Bootstrap.Published[0].Branch != "master" {
		t.Fatalf("dev bootstrap = %+v", sum.Bootstrap)
	}
	if sum.Job.State != "success" || sum.Job.Pipeline != "transform" || sum.Job.OutputCommit == "" {
		t.Fatalf("dev job = %+v", sum.Job)
	}
	if !sum.Cleanup.DaemonStopped || !sum.Cleanup.WorkerStopped || sum.Cleanup.StateRemoved {
		t.Fatalf("dev cleanup = %+v", sum.Cleanup)
	}

	devDir := filepath.Join(projectDir, ".sandman", "dev")
	if _, err := os.Stat(filepath.Join(devDir, "run", "lock")); !os.IsNotExist(err) {
		t.Fatalf("dev lock left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(devDir, "state")); err != nil {
		t.Fatalf("dev state missing after --once: %v", err)
	}
	if _, err := os.Stat(hostState); !os.IsNotExist(err) {
		t.Fatalf("dev touched host state: %v", err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("dev wrote into HOME: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(devDir, "run", "session.json")); !os.IsNotExist(err) {
		t.Fatalf("dev session left behind: %v", err)
	}

	// Human-mode output shows progress phases, prerequisites, the produced
	// output location, and explicit next steps.
	out, errOut, code = workflowRunCLI(t, projectDir, env, "dev", "--once", "--port", "0", "--clean")
	if code != 0 || errOut != "" {
		t.Fatalf("dev --once human exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	for _, want := range []string{
		"phase 1/6 preflight: checking project and prerequisites",
		"prerequisites: docker=ok (required for placed pipeline labels=cpu); worker=sandman-dev-demo labels=cpu; images=python:3.12-slim",
		"phase 2/6 start: launching local control plane at 127.0.0.1:",
		"and worker sandman-dev-demo labels=cpu",
		"phase 3/6 apply: deploying project demo",
		"phase 4/6 bootstrap: publishing sample data",
		"phase 5/6 run: executing primary pipeline transform (timeout 5m0s)",
		"phase 6/6 cleanup: stopping local environment",
		"cleanup: daemonStopped=true workerStopped=true stateRemoved=true",
		"output: transform@master commit ",
		"files=clean.csv, summary.json",
		"next steps:",
		"edit data/ and run `sandman dev` to watch for changes (Ctrl-C stops)",
		"inspect output while `sandman dev` is running:",
		"sandman ls transform@master --addr 127.0.0.1:",
		"sandman get transform@master:summary.json --addr 127.0.0.1:",
		"run `sandman dev --once --json` for a machine-readable DevSummary",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("dev --once human output missing %q:\n%s", want, out)
		}
	}
}

// TestQuickstartDockerUnavailableOffline covers the Docker gating documented
// in docs/getting-started/quickstart.md through the real CLI binary and no docker executable:
// init and validate complete offline without touching host state, while a
// placed pipeline's dev --once fails in preflight with an actionable
// prerequisite error, starts no children, and leaves no dev directory behind.
func TestQuickstartDockerUnavailableOffline(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	hostState := filepath.Join(t.TempDir(), "host-state")
	// An empty PATH guarantees docker is unavailable to the binary.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("SANDMAN_STATE", hostState)
	env := cleanSandmanEnv("SANDMAN_STATE=" + hostState)

	out, errOut, code := workflowRunCLI(t, root, env, "init", "python-etl", "demo")
	if code != 0 || errOut != "" {
		t.Fatalf("init without docker exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	projectDir := filepath.Join(root, "demo")
	out, errOut, code = workflowRunCLI(t, projectDir, env, "validate", "sandman.yaml")
	if code != 0 || errOut != "" {
		t.Fatalf("validate without docker exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if !strings.Contains(out, "ok: sandman.yaml") {
		t.Fatalf("validate output missing ok line:\n%s", out)
	}

	out, errOut, code = workflowRunCLI(t, projectDir, env, "dev", "--once", "--port", "0", "--json")
	if code != 1 || out != "" {
		t.Fatalf("dev without docker exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	var envelope jsonErrorEnvelope
	if err := json.Unmarshal([]byte(errOut), &envelope); err != nil {
		t.Fatalf("dev without docker stderr envelope: %v\n%s", err, errOut)
	}
	if envelope.Error.Code != ErrorCodeOperation || envelope.Error.ExitCode != 1 {
		t.Fatalf("dev without docker envelope = %+v", envelope.Error)
	}
	for _, want := range []string{
		"prerequisite failed",
		"docker CLI not found on PATH",
		"placement labels=cpu",
		"images=python:3.12-slim",
	} {
		if !strings.Contains(envelope.Error.Message, want) {
			t.Fatalf("dev without docker message missing %q: %+v", want, envelope.Error)
		}
	}
	for _, path := range []string{
		filepath.Join(projectDir, ".sandman", "dev"),
		hostState,
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("Docker-unavailable dev touched %s: %v", path, err)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("dev without docker wrote into HOME: %v", entries)
	}
}
