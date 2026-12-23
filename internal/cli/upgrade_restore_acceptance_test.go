package cli

// User-visible acceptance coverage for two operator journeys documented in
// docs/operations/upgrade-recovery.md and docs/operations/runbook-operations.md:
//
//   - Upgrading an existing installation: a previous-release state directory
//     is started with the current binary, startup migration persists the
//     schema registry, legacy pipelines/jobs remain inspectable, and new
//     repositories/commits are accepted afterwards.
//   - Restoring backup state: a live daemon's state is backed up through the
//     CLI, verified, test-restored into an isolated directory, and started as
//     a restored daemon that serves the same repositories, pipeline, and data.
//
// Both run the real binary with the process runner on loopback ports, so they
// need no Docker daemon and no external network.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
)

func copyAcceptanceTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copy %s to %s: %v", src, dst, err)
	}
}

func startAcceptanceDaemon(t *testing.T, name, dir string, env []string, state string) (string, *client.Client) {
	t.Helper()
	port := workflowFreePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	logPath := filepath.Join(t.TempDir(), name+".log")
	proc := startWorkflowProcess(t, name, dir, env, logPath,
		"daemon", "-name", name, "-port", strconv.Itoa(port), "-state", state,
		"-runner", "process", "-bind", "127.0.0.1", "-no-mdns")
	c := workflowWaitDaemon(t, proc, addr, 20*time.Second)
	t.Cleanup(func() {
		if err := proc.stop(os.Interrupt, 10*time.Second); err != nil {
			t.Logf("stop %s: %v", name, err)
		}
		if t.Failed() {
			t.Logf("%s log:\n%s", name, proc.logContents())
		}
	})
	return addr, c
}

func TestUpgradeExistingInstallationAcceptance(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "existing-state")
	copyAcceptanceTree(t, filepath.Join(moduleRoot(), "testdata", "migrations", "v0.3.21", "state"), state)
	if _, err := os.Stat(filepath.Join(state, "metadata", "versions.json")); !os.IsNotExist(err) {
		t.Fatalf("previous-release fixture unexpectedly has a schema registry: %v", err)
	}
	env := cleanSandmanEnv("HOME="+home, "SANDMAN_STATE="+state)

	addr, _ := startAcceptanceDaemon(t, "upgrade-existing", root, env, state)

	// Startup migration persisted the registry and left no in-flight journal.
	if _, err := os.Stat(filepath.Join(state, "metadata", "versions.json")); err != nil {
		t.Fatalf("upgrade did not persist metadata schema registry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "metadata", "migration.json")); !os.IsNotExist(err) {
		t.Fatalf("upgrade left an in-flight migration journal: %v", err)
	}

	// Existing pipeline and job survive the upgrade and are served through the CLI.
	out, errOut, code := workflowRunCLI(t, root, env, "pipeline", "list", "--json", "--addr", addr)
	if code != 0 || errOut != "" {
		t.Fatalf("pipeline list after upgrade exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	var pipelines []client.Pipeline
	if err := json.Unmarshal([]byte(out), &pipelines); err != nil {
		t.Fatalf("decode pipeline list: %v\n%s", err, out)
	}
	foundPipeline := false
	for _, p := range pipelines {
		if p.Name == "web" {
			foundPipeline = true
		}
	}
	if !foundPipeline {
		t.Fatalf("existing pipeline web missing after upgrade: %+v", pipelines)
	}

	out, errOut, code = workflowRunCLI(t, root, env, "job", "inspect", "job-v0321", "--json", "--addr", addr)
	if code != 0 || errOut != "" {
		t.Fatalf("job inspect after upgrade exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	var job client.Job
	if err := json.Unmarshal([]byte(out), &job); err != nil {
		t.Fatalf("decode legacy job: %v\n%s", err, out)
	}
	if job.ID != "job-v0321" || job.Pipeline != "web" || job.State != "success" ||
		job.OutputCommit != "c0000000000000003" {
		t.Fatalf("legacy job after upgrade = %+v", job)
	}

	// The upgraded installation accepts new work on the existing state.
	if out, errOut, code := workflowRunCLI(t, root, env, "repo", "create", "post-upgrade", "--addr", addr); code != 0 || errOut != "" {
		t.Fatalf("repo create after upgrade exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	} else if !strings.Contains(out, "created repo post-upgrade") {
		t.Fatalf("repo create output unexpected:\n%s", out)
	}
	upload := filepath.Join(root, "post-upgrade.txt")
	if err := os.WriteFile(upload, []byte("after-upgrade\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := workflowRunCLI(t, root, env, "put", upload, "post-upgrade@master:post-upgrade.txt", "--no-progress", "--addr", addr); code != 0 || errOut != "" {
		t.Fatalf("put after upgrade exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	out, errOut, code = workflowRunCLI(t, root, env, "get", "post-upgrade@master:post-upgrade.txt", "--addr", addr)
	if code != 0 || errOut != "" {
		t.Fatalf("get after upgrade exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if out != "after-upgrade\n" {
		t.Fatalf("get after upgrade = %q, want uploaded content", out)
	}
}

func TestBackupRestoreStateProcedureAcceptance(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	originState := filepath.Join(t.TempDir(), "origin-state")
	env := cleanSandmanEnv("HOME="+home, "SANDMAN_STATE="+originState)
	originAddr, _ := startAcceptanceDaemon(t, "backup-origin", root, env, originState)

	// Build user-visible state through the CLI: an applied project definition
	// (repositories + pipeline) and a data commit in a separate repository.
	if out, errOut, code := workflowRunCLI(t, root, env, "init", "python-etl", "demo"); code != 0 || errOut != "" {
		t.Fatalf("init exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	projectDir := filepath.Join(root, "demo")
	out, errOut, code := workflowRunCLI(t, projectDir, env, "apply", "sandman.yaml", "--addr", originAddr)
	if code != 0 || errOut != "" {
		t.Fatalf("apply exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if !strings.Contains(out, "applied project") {
		t.Fatalf("apply output unexpected:\n%s", out)
	}
	if out, errOut, code := workflowRunCLI(t, root, env, "repo", "create", "orders", "--addr", originAddr); code != 0 || errOut != "" {
		t.Fatalf("repo create orders exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if err := os.WriteFile(filepath.Join(root, "orders.csv"), []byte("id,value\n1,alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := workflowRunCLI(t, root, env, "put", filepath.Join(root, "orders.csv"), "orders@master:orders.csv", "--no-progress", "--addr", originAddr); code != 0 || errOut != "" {
		t.Fatalf("put orders exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}

	// Documented backup procedure: capture, verify, restore-drill with target.
	archive := filepath.Join(t.TempDir(), "pre-restore.tar.gz")
	out, errOut, code = workflowRunCLI(t, root, env, "backup", archive, "--addr", originAddr)
	if code != 0 || errOut != "" {
		t.Fatalf("backup exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if !strings.Contains(out, "backed up control-plane state to "+archive) {
		t.Fatalf("backup output unexpected:\n%s", out)
	}
	out, errOut, code = workflowRunCLI(t, root, env, "backup", "verify", archive)
	if code != 0 || errOut != "" {
		t.Fatalf("backup verify exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if !strings.Contains(out, "verified "+archive) {
		t.Fatalf("backup verify output unexpected:\n%s", out)
	}

	restored := filepath.Join(t.TempDir(), "restored-state")
	out, errOut, code = workflowRunCLI(t, root, env, "backup", "restore-drill", archive, "--deep", "--json", "--target", restored)
	if code != 0 || errOut != "" {
		t.Fatalf("restore-drill exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	var drill backup.DrillResult
	if err := json.Unmarshal([]byte(out), &drill); err != nil {
		t.Fatalf("decode restore-drill JSON: %v\n%s", err, out)
	}
	if drill.SchemaVersion != backup.DrillSchemaVersion || drill.Status != "success" ||
		!drill.StateInventoryOK || len(drill.InvalidRecords) != 0 ||
		drill.RestoredFiles != drill.FileCount || drill.Target != restored {
		t.Fatalf("restore-drill result = %+v", drill)
	}
	if !drill.DeepRequested || drill.DeepCheck == nil || drill.DeepCheck.Status == "" {
		t.Fatalf("restore-drill --deep missing deep check report: %+v", drill)
	}

	// Restore procedure: start the daemon on the restored directory and read
	// the restored state back through the CLI.
	restoredAddr, _ := startAcceptanceDaemon(t, "backup-restored", root, env, restored)
	out, errOut, code = workflowRunCLI(t, root, env, "repo", "list", "--json", "--addr", restoredAddr)
	if code != 0 || errOut != "" {
		t.Fatalf("restored repo list exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	for _, want := range []string{`"raw"`, `"transform"`, `"orders"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("restored repo list missing %s:\n%s", want, out)
		}
	}
	out, errOut, code = workflowRunCLI(t, root, env, "pipeline", "list", "--json", "--addr", restoredAddr)
	if code != 0 || errOut != "" {
		t.Fatalf("restored pipeline list exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if !strings.Contains(out, `"transform"`) {
		t.Fatalf("restored pipeline list missing transform:\n%s", out)
	}
	out, errOut, code = workflowRunCLI(t, root, env, "get", "orders@master:orders.csv", "--addr", restoredAddr)
	if code != 0 || errOut != "" {
		t.Fatalf("restored get exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if out != "id,value\n1,alpha\n" {
		t.Fatalf("restored file content = %q", out)
	}
	// The restored installation can accept new work after recovery.
	if out, errOut, code := workflowRunCLI(t, root, env, "repo", "create", "post-restore", "--addr", restoredAddr); code != 0 || errOut != "" {
		t.Fatalf("restored repo create exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
}
