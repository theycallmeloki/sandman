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
}
