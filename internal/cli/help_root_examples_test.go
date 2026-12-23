package cli

// Execution of every documented root CLI help group example with the
// prerequisite state each sequence needs.
//
// The getting-started local and deployment blocks are executed by
// TestQuickstartHelpSequenceLocalWithPrerequisites and
// TestQuickstartHelpSequenceDeployWithPrerequisites. This test pins those
// same lines for drift detection and executes the remaining root help groups
// against a real daemon on the documented default address (127.0.0.1:4242),
// a registered worker, repositories, a pipeline, and a promotion. Docker is
// shimmed offline exactly like the local-first quickstart test.

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

var rootHelpExpectedLines = map[CommandGroup][]string{
	GroupGettingStarted: {
		"sandman init python-etl demo",
		"cd demo",
		"sandman validate sandman.yaml",
		"sandman dev --once",
		"sandman plan sandman.yaml --context prod",
		"sandman apply sandman.yaml --context prod",
	},
	GroupDevelopingPipelines: {
		"sandman pipeline run build --wait",
		"sandman job list --state running",
		"sandman logs --job <job-id> --follow",
	},
	GroupWorkingWithData: {
		"sandman put data.csv in@master:data.csv",
		"sandman get in@master:data.csv -o data.csv",
		"sandman lineage in@master",
	},
	GroupReleasingData: {
		"sandman promote plan data@staging --to data@prod",
		"sandman promote apply data@staging --to data@prod --expect-head <commit>",
		"sandman promote rollback data@prod --dry-run",
	},
	GroupOperatingSandman: {
		"sandman daemon",
		"sandman worker --control http://127.0.0.1:4242 --label gpu",
		"sandman backup sandman-backup.tar.gz",
	},
}

func rootHelpExecutableLines(t *testing.T, id CommandGroup) []string {
	t.Helper()
	g, ok := DefaultCommandRegistry.Group(id)
	if !ok {
		t.Fatalf("missing root help group %q", id)
	}
	var lines []string
	for _, line := range strings.Split(g.Example, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		lines = append(lines, trimmed)
	}
	return lines
}

func assertRootHelpGroupCoverage(t *testing.T) {
	t.Helper()
	groups := CommandGroups()
	if len(groups) != len(rootHelpExpectedLines) {
		t.Fatalf("root help has %d groups, expected coverage for %d", len(groups), len(rootHelpExpectedLines))
	}
	for _, g := range groups {
		want, ok := rootHelpExpectedLines[g.ID]
		if !ok {
			t.Fatalf("root help group %q has no example execution scenario; add one before adding the group", g.ID)
		}
		got := rootHelpExecutableLines(t, g.ID)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("root help group %q example lines changed:\ngot:\n%s\nwant:\n%s",
				g.ID, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	for id := range rootHelpExpectedLines {
		if _, ok := DefaultCommandRegistry.Group(id); !ok {
			t.Fatalf("root help coverage names unknown group %q", id)
		}
	}
}

func helpArgsForLine(t *testing.T, line string, replacements map[string]string) []string {
	t.Helper()
	args := helpSequenceCommand(t, line)
	for i := range args {
		for old, new := range replacements {
			args[i] = strings.ReplaceAll(args[i], old, new)
		}
	}
	return args
}

func waitForWorkerLabel(t *testing.T, c *client.Client, label string, timeout time.Duration) client.HostInfo {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		hosts, err := c.Hosts()
		if err == nil {
			for _, h := range hosts {
				if workflowContainsString(h.Labels, label) {
					return h
				}
			}
			lastErr = fmt.Errorf("%d host(s) registered, none with label %q", len(hosts), label)
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker with label %q did not register within %s: %v", label, timeout, lastErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func waitForJobRunning(t *testing.T, c *client.Client, jobID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	lastState := ""
	for {
		j, err := c.InspectJob(jobID)
		if err == nil {
			lastState = j.State
			if j.State == "running" {
				return
			}
			if isTerminalJob(j.State) {
				t.Fatalf("job %s settled as %q before reaching running", jobID, j.State)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s did not reach running within %s (last state %q)", jobID, timeout, lastState)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func waitForJobSuccess(t *testing.T, c *client.Client, jobID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	lastState := ""
	for {
		j, err := c.InspectJob(jobID)
		if err == nil {
			lastState = j.State
			if j.State == "success" {
				return
			}
			if isTerminalJob(j.State) {
				t.Fatalf("job %s settled as %q, want success", jobID, j.State)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s did not reach success within %s (last state %q)", jobID, timeout, lastState)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// runFollowBounded runs the documented `logs --follow` example, waits until
// it streams a matching line, then stops the client (follow never terminates
// on its own).
func runFollowBounded(t *testing.T, dir string, env []string, args []string, wantLine string, timeout time.Duration) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Dir = dir
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("logs --follow stdout pipe: %v", err)
	}
	var errB bytes.Buffer
	cmd.Stderr = &errB
	if err := cmd.Start(); err != nil {
		t.Fatalf("start `sandman %s`: %v", strings.Join(args, " "), err)
	}
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	seen := false
	for !seen {
		select {
		case line, ok := <-lines:
			if !ok {
				_ = cmd.Wait()
				t.Fatalf("`sandman %s` ended before streaming %q; stderr=%q", strings.Join(args, " "), wantLine, errB.String())
			}
			if strings.Contains(line, wantLine) {
				seen = true
			}
		case <-timer.C:
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("`sandman %s` did not stream %q within %s; stderr=%q", strings.Join(args, " "), wantLine, timeout, errB.String())
		}
	}
	_ = cmd.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	if errB.Len() != 0 {
		t.Fatalf("`sandman %s` stderr=%q", strings.Join(args, " "), errB.String())
	}
}

func TestRootHelpGroupExamplesWithPrerequisites(t *testing.T) {
	assertRootHelpGroupCoverage(t)

	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to execute the template transform through the local docker shim")
	}
	ln, err := net.Listen("tcp", ":4242")
	if err != nil {
		t.Skipf("documented default daemon port 4242 is not free: %v", err)
	}
	_ = ln.Close()

	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	hostState := filepath.Join(t.TempDir(), "host-state")
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(workflowFakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmpDir)
	t.Setenv("SANDMAN_STATE", hostState)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"))
	env := cleanSandmanEnv("SANDMAN_STATE=" + hostState)

	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	executed := map[string]bool{}
	lineKey := func(id CommandGroup, line string) string { return string(id) + "\x00" + line }
	mark := func(id CommandGroup, line string) { executed[lineKey(id, line)] = true }
	runDoc := func(dir string, id CommandGroup, line string, replacements map[string]string) string {
		t.Helper()
		args := helpArgsForLine(t, line, replacements)
		out, errOut, code := workflowRunCLI(t, dir, env, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("root help example `sandman %s` exit=%d stderr=%q\nstdout=%s",
				strings.Join(args, " "), code, errOut, out)
		}
		mark(id, line)
		return out
	}
	mustCLI := func(dir string, args ...string) string {
		t.Helper()
		out, errOut, code := workflowRunCLI(t, dir, env, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("prerequisite `sandman %s` exit=%d stderr=%q\nstdout=%s",
				strings.Join(args, " "), code, errOut, out)
		}
		return out
	}

	operatingLines := rootHelpExecutableLines(t, GroupOperatingSandman)
	// `sandman daemon` is the first documented operating example; start it
	// on the documented default address with the sandbox state.
	daemonArgs := helpArgsForLine(t, operatingLines[0], nil)
	daemon := startWorkflowProcess(t, "root-help-daemon", workDir, env,
		filepath.Join(root, "daemon.log"), daemonArgs...)
	daemonClient := workflowWaitDaemon(t, daemon, "127.0.0.1:4242", 20*time.Second)
	mark(GroupOperatingSandman, operatingLines[0])

	workerArgs := helpArgsForLine(t, operatingLines[1], nil)
	startWorkflowProcess(t, "root-help-worker", workDir, env,
		filepath.Join(root, "worker.log"), workerArgs...)
	host := waitForWorkerLabel(t, daemonClient, "gpu", 20*time.Second)
	if host.Version == "" {
		t.Logf("worker registered: %+v", host)
	}
	mark(GroupOperatingSandman, operatingLines[1])

	// Developing pipelines: a repo with input data and a pipeline named build.
	mustCLI(workDir, "repo", "create", "in")
	if err := os.WriteFile(filepath.Join(workDir, "input.csv"), []byte("a,b\n1,2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCLI(workDir, "put", "input.csv", "in@master:input.csv")
	buildScript := "echo build-line-1; sleep 1; echo build-line-2; sleep 1; echo build-line-3; cp $in/* $OUT/"
	mustCLI(workDir, "pipeline", "create", "build", "--image", "alpine", "--sh", buildScript, "--input", "in@master", "--reprocess")
	devLines := rootHelpExecutableLines(t, GroupDevelopingPipelines)
	out := runDoc(workDir, GroupDevelopingPipelines, devLines[0], nil)
	if !strings.Contains(out, "success") {
		t.Fatalf("root help pipeline run example output missing success:\n%s", out)
	}
	// Start a second job so `job list --state running` sees a running job and
	// `logs --job <job-id> --follow` has a live log stream to follow.
	runOut, runErr, code := workflowRunCLI(t, workDir, env, "pipeline", "run", "build")
	if code != 0 || runErr != "" {
		t.Fatalf("start background pipeline job exit=%d stderr=%q\nstdout=%s", code, runErr, runOut)
	}
	jobID := strings.TrimSpace(runOut)
	if jobID == "" || strings.ContainsAny(jobID, " \n\t") {
		t.Fatalf("background pipeline run output = %q, want a job id", runOut)
	}
	waitForJobRunning(t, daemonClient, jobID, 10*time.Second)
	out = runDoc(workDir, GroupDevelopingPipelines, devLines[1], nil)
	if !strings.Contains(out, jobID) {
		t.Fatalf("root help job list example output missing running job %s:\n%s", jobID, out)
	}
	followArgs := helpArgsForLine(t, devLines[2], map[string]string{"<job-id>": jobID})
	runFollowBounded(t, workDir, env, followArgs, "build-line-", 15*time.Second)
	mark(GroupDevelopingPipelines, devLines[2])
	waitForJobSuccess(t, daemonClient, jobID, 20*time.Second)

	// Working with data: `in` exists; put/get/lineage run in a clean directory.
	dataDir := filepath.Join(root, "data-work")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "data.csv"), []byte("a,b\n1,2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dataLines := rootHelpExecutableLines(t, GroupWorkingWithData)
	out = runDoc(dataDir, GroupWorkingWithData, dataLines[0], nil)
	if !strings.Contains(out, "in@master:data.csv") {
		t.Fatalf("root help put example output missing destination:\n%s", out)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "data.csv"), []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = runDoc(dataDir, GroupWorkingWithData, dataLines[1], nil)
	gotData, err := os.ReadFile(filepath.Join(dataDir, "data.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotData) != "a,b\n1,2\n" {
		t.Fatalf("root help get example restored %q, want uploaded content", gotData)
	}
	out = runDoc(dataDir, GroupWorkingWithData, dataLines[2], nil)
	if !strings.Contains(out, "lineage: in@master") || !strings.Contains(out, "complete: true") {
		t.Fatalf("root help lineage example output missing lineage header:\n%s", out)
	}

	// Releasing data: repo data with distinct staging and prod commits.
	releaseDir := filepath.Join(root, "release-work")
	if err := os.MkdirAll(releaseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustCLI(releaseDir, "repo", "create", "data")
	if err := os.WriteFile(filepath.Join(releaseDir, "staging.csv"), []byte("staging\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCLI(releaseDir, "put", "staging.csv", "data@staging:data.csv")
	if err := os.WriteFile(filepath.Join(releaseDir, "prod.csv"), []byte("prod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCLI(releaseDir, "put", "prod.csv", "data@prod:data.csv")
	prodHead, err := daemonClient.HeadCommit("data", "prod")
	if err != nil {
		t.Fatalf("resolve prerelease data@prod head: %v", err)
	}
	releaseLines := rootHelpExecutableLines(t, GroupReleasingData)
	out = runDoc(releaseDir, GroupReleasingData, releaseLines[0], nil)
	if !strings.Contains(out, "promotion plan: promote") || !strings.Contains(out, "applyable=true") ||
		!strings.Contains(out, "expected head: "+prodHead.ID) {
		t.Fatalf("root help promote plan example output unexpected:\n%s", out)
	}
	out = runDoc(releaseDir, GroupReleasingData, releaseLines[1], map[string]string{"<commit>": prodHead.ID})
	if !strings.Contains(out, "promotion record") || !strings.Contains(out, "status=completed") ||
		!strings.Contains(out, "branchMoved=true") {
		t.Fatalf("root help promote apply example output unexpected:\n%s", out)
	}
	out = runDoc(releaseDir, GroupReleasingData, releaseLines[2], nil)
	if !strings.Contains(out, "promotion plan: rollback") || !strings.Contains(out, "applyable=true") {
		t.Fatalf("root help promote rollback example output unexpected:\n%s", out)
	}

	// Operating Sandman: backup the documented path in the working directory.
	_ = runDoc(workDir, GroupOperatingSandman, operatingLines[2], nil)
	backupPath := filepath.Join(workDir, "sandman-backup.tar.gz")
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("root help backup example did not create %s: %v", backupPath, err)
	}
	if info.Size() == 0 {
		t.Fatalf("root help backup example created an empty archive")
	}
	if magic, err := os.ReadFile(backupPath); err != nil || len(magic) < 2 || magic[0] != 0x1f || magic[1] != 0x8b {
		t.Fatalf("root help backup example did not create a gzip archive: %v", err)
	}

	for _, id := range []CommandGroup{
		GroupDevelopingPipelines,
		GroupWorkingWithData,
		GroupReleasingData,
		GroupOperatingSandman,
	} {
		for _, line := range rootHelpExecutableLines(t, id) {
			if !executed[lineKey(id, line)] {
				t.Errorf("root help group %q example line was not executed: %s", id, line)
			}
		}
	}
}
