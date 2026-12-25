package cli

// Continuous quickstart-to-distributed onboarding acceptance.
//
// The test starts from the documented quickstart walkthrough on disk
// (including the failed-quality gate, the recovery edit, the successful rerun,
// and its confirmed output), then creates a fresh second control plane with
// empty state and executes the documented distributed tutorial blocks from
// docs/getting-started/progression-guide.md: explicit input publication, two
// successful remote revisions with captured remote commit IDs, remote
// promotion, and remote rollback.
//
// Bounded offline lane: the local quickstart and second-plane worker use the
// deterministic docker CLI shim and host python3, and the second daemon binds
// loopback on an isolated temporary state directory. Real Docker image pulls,
// multi-host networking, worker loss, and authenticated/TLS deployments are
// intentional live limits outside this test and are documented in the
// progression guide.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func waitRemoteJobSuccessCount(t *testing.T, dir string, env []string, addr string, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		out, errOut, code := workflowRunCLI(t, dir, env, "ps", "transform", "--addr", addr, "--json")
		if code != 0 {
			t.Fatalf("remote ps exit=%d stderr=%q", code, errOut)
		}
		var jobs []map[string]any
		if err := json.Unmarshal([]byte(out), &jobs); err != nil {
			t.Fatalf("decode remote ps json: %v\n%s", err, out)
		}
		successes := 0
		for _, job := range jobs {
			state, _ := job["state"].(string)
			if state == "failure" {
				reason, _ := job["reason"].(string)
				t.Fatalf("remote job failed unexpectedly: %v", reason)
			}
			if state == "success" {
				successes++
			}
		}
		if successes >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("remote transform success jobs = %d, want at least %d within %s\nps=%s", successes, want, timeout, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func blockCommandOutput(t *testing.T, label, out, errOut string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("%s failed: %v\nstdout=%s\nstderr=%s", label, err, out, errOut)
	}
	return out
}

func TestQuickstartRecoveryToFreshDistributedPlane(t *testing.T) {
	requireScenarioTools(t)
	for _, tool := range []string{"bash", "jq", "perl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required to execute the documented onboarding commands", tool)
		}
	}
	repoRoot := moduleRoot()
	quickstartBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "getting-started", "quickstart.md"))
	if err != nil {
		t.Fatalf("read quickstart: %v", err)
	}
	progressionBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "getting-started", "progression-guide.md"))
	if err != nil {
		t.Fatalf("read progression guide: %v", err)
	}
	quickstartExamples := parseWalkthroughExamples(t, string(quickstartBytes))
	progressionExamples := parseWalkthroughExamples(t, string(progressionBytes))

	generateRun := walkthroughBlock(t, quickstartExamples, "generate-run", "sh")
	inspectFirst := walkthroughBlock(t, quickstartExamples, "inspect-first", "sh")
	modifyOrder := walkthroughBlock(t, quickstartExamples, "modify-order", "sh")
	captureRerun := walkthroughBlock(t, quickstartExamples, "capture-rerun", "sh")
	explainCompare := walkthroughBlock(t, quickstartExamples, "explain-compare", "sh")
	qualityGate := walkthroughBlock(t, quickstartExamples, "quality-gate", "yaml")
	qualityPromotion := walkthroughBlock(t, quickstartExamples, "quality-promotion", "sh")
	recovery := walkthroughBlock(t, quickstartExamples, "quality-recovery", "sh")
	recoveryVerify := walkthroughBlock(t, quickstartExamples, "quality-recovery-verify", "sh")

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
	binDir := filepath.Dir(binPath)
	env := cleanSandmanEnv(
		"HOME="+home,
		"PATH="+binDir+string(os.PathListSeparator)+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SANDMAN_STATE="+hostState,
		"DOCKER_HOST=unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"),
	)

	// ---- Quickstart: generate, run, inspect, edit, compare, fail, recover ----
	initScript := "set -e\n"
	var sawDev bool
	for _, line := range strings.Split(generateRun, "\n") {
		if strings.TrimSpace(line) == "sandman dev" {
			sawDev = true
			continue
		}
		initScript += line + "\n"
	}
	if !sawDev {
		t.Fatal("quickstart generate/run block no longer documents sandman dev")
	}
	out, errOut, err := runScenarioScript(t, root, initScript, env)
	if err != nil {
		t.Fatalf("quickstart generate/run commands failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	projectDir := filepath.Join(root, "python-etl-demo")

	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"))
	dev := startDevHelper(t, projectDir, filepath.Join(projectDir, "sandman.yaml"), "--port", "0", "--json")
	ready := dev.waitEvent(func(ev map[string]any) bool { return ev["event"] == "ready" }, 20*time.Second)
	localAddr := eventStr(ready, "address")
	if !strings.HasPrefix(localAddr, "127.0.0.1:") {
		t.Fatalf("local ready event missing loopback address: %v", ready)
	}
	dev.waitEvent(func(ev map[string]any) bool { return ev["event"] == "bootstrap" }, 10*time.Second)
	dev.waitEvent(func(ev map[string]any) bool { return ev["event"] == "applied" }, 10*time.Second)
	dev.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" && eventStr(ev, "job", "state") == "success"
	}, 30*time.Second)

	script := "set -euo pipefail\n" + substituteDocAddress(inspectFirst, localAddr) + "\n" +
		substituteDocAddress(modifyOrder, localAddr) + "\n" +
		`for i in $(seq 1 200); do
  n=$(sandman ps transform --addr "$ADDR" --json | jq '[.[] | select(.state=="success")] | length')
  [ "$n" -ge 2 ] && break
  sleep 0.2
done
[ "$n" -ge 2 ]
` + substituteDocAddress(captureRerun, localAddr) + "\n" + substituteDocAddress(explainCompare, localAddr) + "\n"
	out, errOut, err = runScenarioScript(t, projectDir, script, env)
	if err != nil {
		t.Fatalf("quickstart inspect/edit/compare failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}

	addFailingQualityGate(t, filepath.Join(projectDir, "sandman.yaml"), qualityGate)
	waitForJobState(t, projectDir, env, localAddr, "failure", 30*time.Second)

	lines := strings.Split(substituteDocAddress(qualityPromotion, localAddr), "\n")
	promoteIdx := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "sandman promote plan") {
			promoteIdx = i
			break
		}
	}
	if promoteIdx < 0 {
		t.Fatalf("quickstart quality/promotion block no longer contains promote plan:\n%s", qualityPromotion)
	}
	failedScript := "set -euo pipefail\nADDR=" + localAddr + "\n" + strings.Join(lines[:promoteIdx], "\n") + "\nset +e\n" +
		lines[promoteIdx] + "\ncode=$?\nset -e\n" + strings.Join(lines[promoteIdx+1:], "\n") + "\necho PROMOTE_EXIT=$code\nexit 0\n"
	out, errOut, err = runScenarioScript(t, projectDir, failedScript, env)
	if err != nil {
		t.Fatalf("quickstart failed-quality promotion commands failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	requireContains(t, "quickstart blocked promotion", out, "applyable=false", "validation_failed", "PROMOTE_EXIT=1")

	recoveryScript := "set -euo pipefail\n" + recovery + "\n" +
		`for i in $(seq 1 200); do
  n=$(sandman ps transform --addr "` + localAddr + `" --json | jq '[.[] | select(.state=="success")] | length')
  [ "$n" -ge 3 ] && break
  sleep 0.2
done
[ "$n" -ge 3 ]
`
	if out, errOut, err = runScenarioScript(t, projectDir, recoveryScript, env); err != nil {
		t.Fatalf("quickstart recovery edit/rerun failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	verifyScript := "set -euo pipefail\nADDR=" + localAddr + "\n" + recoveryVerify + "\n"
	out, errOut, err = runScenarioScript(t, projectDir, verifyScript, env)
	if err != nil {
		t.Fatalf("quickstart recovered-output verification failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	requireContains(t, "quickstart recovered output", out,
		`"rowsRead": 6`,
		`"rowsWritten": 5`,
		`"totalAmount": 282.5`,
		"stage quality",
		"status=ok",
		"stage promotion",
		"status=attention",
		"applyable=true",
		"blocking=0",
	)

	// Capture every local commit identity (successes and the quarantined
	// failure) so the remote checks can prove none is reused or visible there.
	out = workflowMustCLI(t, projectDir, env, "ps", "transform", "--addr", localAddr, "--json")
	var localJobs []struct {
		State        string `json:"state"`
		OutputCommit string `json:"outputCommit"`
	}
	if err := json.Unmarshal([]byte(out), &localJobs); err != nil {
		t.Fatalf("decode local ps json: %v\n%s", err, out)
	}
	localCommits := map[string]bool{}
	localSuccessCommits := []string{}
	for _, job := range localJobs {
		if job.OutputCommit != "" {
			localCommits[job.OutputCommit] = true
			if job.State == "success" {
				localSuccessCommits = append(localSuccessCommits, job.OutputCommit)
			}
		}
	}
	if len(localSuccessCommits) < 3 {
		t.Fatalf("quickstart local successful commits = %v, want at least 3", localSuccessCommits)
	}

	// ---- Fresh second control plane with isolated state ----
	prodRunDir := t.TempDir()
	prodState := filepath.Join(prodRunDir, "state")
	prodPort := workflowFreePort(t)
	prodAddr := fmt.Sprintf("127.0.0.1:%d", prodPort)
	prodDaemonLog := filepath.Join(prodRunDir, "daemon.log")
	prodWorkerLog := filepath.Join(prodRunDir, "worker.log")
	prodDaemon := startWorkflowProcess(t, "quickstart-prod-daemon", projectDir, env, prodDaemonLog,
		"daemon", "-name", "quickstart-prod-daemon", "-port", strconv.Itoa(prodPort),
		"-state", prodState, "-runner", "process", "-bind", "127.0.0.1", "-no-mdns")
	prodClient := workflowWaitDaemon(t, prodDaemon, prodAddr, 20*time.Second)
	startWorkflowProcess(t, "quickstart-prod-worker", projectDir, env, prodWorkerLog,
		"worker", "-control", "http://"+prodAddr, "-name", "quickstart-prod-worker",
		"-port", "0", "-label", "cpu")
	workflowWaitHost(t, prodClient, "quickstart-prod-worker", 20*time.Second)

	if repos, err := prodClient.ListRepos(); err != nil || len(repos) != 0 {
		t.Fatalf("fresh second plane repos = %+v err=%v", repos, err)
	}
	if pipes, err := prodClient.ListPipelines(); err != nil || len(pipes) != 0 {
		t.Fatalf("fresh second plane pipelines = %+v err=%v", pipes, err)
	}
	if jobs, err := prodClient.ListJobsFiltered(client.JobFilter{}); err != nil || len(jobs) != 0 {
		t.Fatalf("fresh second plane jobs = %+v err=%v", jobs, err)
	}

	contextsPath := filepath.Join(projectDir, ".sandman", "contexts.yaml")
	contextsYAML := fmt.Sprintf(`apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: python-etl-demo
  prod:
    address: %s
    project: python-etl-demo
`, prodAddr)
	if err := os.WriteFile(contextsPath, []byte(contextsYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	deployBlock := strings.Replace(walkthroughBlock(t, progressionExamples, "distributed-deploy", "sh"),
		"PROD_ADDR=127.0.0.1:14243", "PROD_ADDR="+prodAddr, 1)
	publishFirst := walkthroughBlock(t, progressionExamples, "distributed-publish-first", "sh")
	captureFirst := walkthroughBlock(t, progressionExamples, "distributed-capture-first", "sh")
	publishSecondEdit := walkthroughBlock(t, progressionExamples, "distributed-publish-second-edit", "sh")
	publishSecond := walkthroughBlock(t, progressionExamples, "distributed-publish-second", "sh")
	captureSecond := walkthroughBlock(t, progressionExamples, "distributed-capture-second", "sh")
	promotePlanBlock := walkthroughBlock(t, progressionExamples, "distributed-promote-plan", "sh")
	promoteApplyBlock := walkthroughBlock(t, progressionExamples, "distributed-promote-apply", "sh")
	rollbackPlanBlock := walkthroughBlock(t, progressionExamples, "distributed-rollback-plan", "sh")
	rollbackApplyBlock := walkthroughBlock(t, progressionExamples, "distributed-rollback-apply", "sh")

	prodPrefix := "PROD_ADDR=" + prodAddr + "\n"
	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+deployBlock+"\n", env)
	blockCommandOutput(t, "distributed deploy block", out, errOut, err)
	requireContains(t, "distributed deploy output", out,
		"new repos: raw",
		"created repos: raw",
		"transform",
		"in-sync",
	)
	repos, err := prodClient.ListRepos()
	if err != nil || len(repos) != 2 {
		t.Fatalf("second plane repos after apply = %+v err=%v", repos, err)
	}
	repoNames := map[string]bool{}
	for _, r := range repos {
		repoNames[r.Name] = true
	}
	if !repoNames["raw"] || !repoNames["transform"] {
		t.Fatalf("second plane repos after apply = %+v", repos)
	}
	// apply creates declared resources only: no sample data or jobs uploaded.
	if branches, err := prodClient.ListBranches("raw"); err != nil || len(branches) != 0 {
		t.Fatalf("second plane raw branches after apply = %+v err=%v", branches, err)
	}
	if jobs, err := prodClient.ListJobsFiltered(client.JobFilter{}); err != nil || len(jobs) != 0 {
		t.Fatalf("second plane jobs after apply = %+v err=%v", jobs, err)
	}
	// Local dev commits are not present on the fresh plane until explicit
	// publication creates remote commits.
	for _, localCommit := range localSuccessCommits {
		out, errOut, code := workflowRunCLI(t, projectDir, env, "get", "transform@"+localCommit+":summary.json", "--addr", prodAddr)
		if code == 0 {
			t.Fatalf("second plane unexpectedly resolved local commit %s:\nstdout=%s", localCommit, out)
		}
		if strings.TrimSpace(out+errOut) == "" {
			t.Fatalf("second plane lookup of local commit %s returned no diagnostic", localCommit)
		}
	}

	// ---- Explicit publish, two remote successful revisions, remote IDs ----
	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+publishFirst+"\n", env)
	blockCommandOutput(t, "distributed first publish", out, errOut, err)
	waitRemoteJobSuccessCount(t, projectDir, env, prodAddr, 1, 60*time.Second)

	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+captureFirst+"\n", env)
	blockCommandOutput(t, "distributed first capture", out, errOut, err)
	requireContains(t, "distributed first remote output", out,
		`"rowsRead": 6`,
		`"rowsWritten": 5`,
		`"totalAmount": 282.5`,
		"REMOTE1=",
	)
	remote1 := regexp.MustCompile(`REMOTE1=([0-9a-f]+)`).FindStringSubmatch(out)
	if remote1 == nil {
		t.Fatalf("distributed first capture did not record REMOTE1:\n%s", out)
	}
	remoteCommit1 := remote1[1]
	if localCommits[remoteCommit1] {
		t.Fatalf("remote commit %s unexpectedly reuses a local commit", remoteCommit1)
	}

	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+publishSecondEdit+"\n", env)
	blockCommandOutput(t, "distributed second edit", out, errOut, err)
	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+publishSecond+"\n", env)
	blockCommandOutput(t, "distributed second publish", out, errOut, err)
	waitRemoteJobSuccessCount(t, projectDir, env, prodAddr, 2, 60*time.Second)

	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+"REMOTE1="+remoteCommit1+"\n"+captureSecond+"\n", env)
	blockCommandOutput(t, "distributed second capture", out, errOut, err)
	requireContains(t, "distributed second remote output", out,
		`"rowsRead": 7`,
		`"rowsWritten": 6`,
		`"totalAmount": 307.5`,
		"REMOTE1="+remoteCommit1,
		"REMOTE2=",
	)
	remote2 := regexp.MustCompile(`REMOTE2=([0-9a-f]+)`).FindStringSubmatch(out)
	if remote2 == nil {
		t.Fatalf("distributed second capture did not record REMOTE2:\n%s", out)
	}
	remoteCommit2 := remote2[1]
	if remoteCommit2 == remoteCommit1 {
		t.Fatalf("second remote revision reused REMOTE1=%s", remoteCommit1)
	}
	if localCommits[remoteCommit2] {
		t.Fatalf("remote commit %s unexpectedly reuses a local commit", remoteCommit2)
	}
	t.Logf("recorded remote commit identities: REMOTE1=%s REMOTE2=%s", remoteCommit1, remoteCommit2)

	// ---- Promote and roll back the remote revisions ----
	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+"REMOTE1="+remoteCommit1+"\n"+promotePlanBlock+"\n", env)
	blockCommandOutput(t, "distributed promote plan", out, errOut, err)
	requireContains(t, "distributed promote plan output", out, remoteCommit1)
	planOut := workflowMustCLI(t, projectDir, env, "branch", "inspect", "transform", "prod", "--addr", prodAddr)
	requireContains(t, "remote prod branch before promotion", planOut, remoteCommit1)

	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+promoteApplyBlock+"\n", env)
	blockCommandOutput(t, "distributed promote apply", out, errOut, err)
	requireContains(t, "distributed promote apply output", out,
		"completed",
		"true",
		remoteCommit2,
	)
	promotedOut := workflowMustCLI(t, projectDir, env, "branch", "inspect", "transform", "prod", "--addr", prodAddr)
	requireContains(t, "remote prod branch after promotion", promotedOut, remoteCommit2)

	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+rollbackPlanBlock+"\n", env)
	blockCommandOutput(t, "distributed rollback plan", out, errOut, err)
	requireContains(t, "distributed rollback plan output", out, "rollback", remoteCommit2)

	out, errOut, err = runScenarioScript(t, projectDir, "set -euo pipefail\n"+prodPrefix+rollbackApplyBlock+"\n", env)
	blockCommandOutput(t, "distributed rollback apply", out, errOut, err)
	rolledBackOut := workflowMustCLI(t, projectDir, env, "branch", "inspect", "transform", "prod", "--addr", prodAddr)
	requireContains(t, "remote prod branch after rollback", rolledBackOut, remoteCommit1)
	if strings.Contains(rolledBackOut, remoteCommit2) {
		t.Fatalf("remote prod branch after rollback still names %s:\n%s", remoteCommit2, rolledBackOut)
	}

	// Both remote jobs succeeded; the local dev session is still independent.
	if err := dev.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Logf("signal local dev stop: %v", err)
	}
}
