package cli

// Typed fixture helper for the completed local quickstart walkthrough. It
// drives the documented quickstart blocks while a dev session watches the
// project, returning the concrete project, daemon address, successful
// revisions, failed job, and recovered revision so local investigation and
// distributed onboarding acceptance tests reuse the setup while keeping their
// own assertions.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type localWalkthroughResult struct {
	ProjectDir        string
	DaemonAddr        string
	FirstRevision     string
	SecondRevision    string
	FailedJob         string
	FailedRevision    string
	RecoveredRevision string

	Env                []string
	InspectRerunOutput string
	PromoteOutput      string
	RecoveredOutput    string

	localDev *devHelperProc
}

func (r *localWalkthroughResult) StopLocalDev() {
	if r == nil || r.localDev == nil || r.localDev.cmd == nil || r.localDev.cmd.Process == nil {
		return
	}
	if err := r.localDev.cmd.Process.Signal(os.Interrupt); err != nil {
		r.localDev.t.Logf("signal local dev stop: %v", err)
	}
}

type localWalkthroughJob struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	OutputCommit string `json:"outputCommit"`
	Finished     string `json:"finished"`
}

func localWalkthroughJobs(t *testing.T, dir string, env []string, addr string) []localWalkthroughJob {
	t.Helper()
	out := workflowMustCLI(t, dir, env, "ps", "transform", "--addr", addr, "--json")
	var jobs []localWalkthroughJob
	if err := json.Unmarshal([]byte(out), &jobs); err != nil {
		t.Fatalf("decode ps json: %v\n%s", err, out)
	}
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].Finished < jobs[j].Finished })
	return jobs
}

func latestLocalWalkthroughJob(t *testing.T, jobs []localWalkthroughJob, state string) localWalkthroughJob {
	t.Helper()
	for i := len(jobs) - 1; i >= 0; i-- {
		if jobs[i].State == state {
			return jobs[i]
		}
	}
	t.Fatalf("no local walkthrough job in state %q: %+v", state, jobs)
	return localWalkthroughJob{}
}

// runCompletedLocalWalkthrough executes the documented quickstart walkthrough
// through the recovered successful revision and returns its concrete
// identities and command outputs.
func runCompletedLocalWalkthrough(t *testing.T) *localWalkthroughResult {
	t.Helper()
	requireScenarioTools(t)
	for _, tool := range []string{"bash", "jq", "perl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required to execute the documented walkthrough commands", tool)
		}
	}
	repoRoot := moduleRoot()
	docBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "getting-started", "quickstart.md"))
	if err != nil {
		t.Fatalf("read quickstart: %v", err)
	}
	examples := parseWalkthroughExamples(t, string(docBytes))
	block1 := walkthroughBlock(t, examples, "generate-run", "sh")
	block2 := walkthroughBlock(t, examples, "inspect-first", "sh")
	block3Edit := walkthroughBlock(t, examples, "modify-order", "sh")
	block3Capture := walkthroughBlock(t, examples, "capture-rerun", "sh")
	block4 := walkthroughBlock(t, examples, "explain-compare", "sh")
	block5 := walkthroughBlock(t, examples, "quality-promotion", "sh")
	qualityGate := walkthroughBlock(t, examples, "quality-gate", "yaml")
	recovery := walkthroughBlock(t, examples, "quality-recovery", "sh")
	recoveryVerify := walkthroughBlock(t, examples, "quality-recovery-verify", "sh")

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

	// Execute the documented generate/validate commands, skipping only the
	// long-running `sandman dev` line that the harness starts separately.
	initScript := "set -e\n"
	var sawDev bool
	for _, line := range strings.Split(block1, "\n") {
		if strings.TrimSpace(line) == "sandman dev" {
			sawDev = true
			continue
		}
		initScript += line + "\n"
	}
	if !sawDev {
		t.Fatal("quickstart generate/run block no longer documents sandman dev")
	}
	out, errOut, err := runBashScript(t, root, initScript, env)
	if err != nil {
		t.Fatalf("documented generate/run commands failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	projectDir := filepath.Join(root, "python-etl-demo")

	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"))
	dev := startDevHelper(t, projectDir, filepath.Join(projectDir, "sandman.yaml"), "--port", "0", "--json")
	ready := dev.waitEvent(func(ev map[string]any) bool { return ev["event"] == "ready" }, 20*time.Second)
	addr := eventStr(ready, "address")
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("ready event missing loopback address: %v", ready)
	}
	dev.waitEvent(func(ev map[string]any) bool { return ev["event"] == "bootstrap" }, 10*time.Second)
	dev.waitEvent(func(ev map[string]any) bool { return ev["event"] == "applied" }, 10*time.Second)
	firstJob := dev.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" && eventStr(ev, "job", "state") == "success"
	}, 30*time.Second)
	firstRevision := eventStr(firstJob, "job", "outputCommit")
	if firstRevision == "" {
		t.Fatalf("documented first job event incomplete: %v", firstJob)
	}

	// Execute blocks 2 -> 3 -> wait for the watcher rerun -> 4 in one shell so
	// the documented JOB/COMMIT variables carry across steps.
	script := "set -euo pipefail\n"
	script += substituteDocAddress(block2, addr) + "\n"
	script += substituteDocAddress(block3Edit, addr) + "\n"
	script += `for i in $(seq 1 200); do
  n=$(sandman ps transform --addr "$ADDR" --json | jq '[.[] | select(.state=="success")] | length')
  [ "$n" -ge 2 ] && break
  sleep 0.2
done
[ "$n" -ge 2 ]
`
	script += substituteDocAddress(block3Capture, addr) + "\n"
	script += substituteDocAddress(block4, addr) + "\n"
	inspectOutput, errOut, err := runScenarioScript(t, projectDir, script, env)
	if err != nil {
		t.Fatalf("documented inspect/edit/rerun/explain/compare commands failed: %v\nstdout=%s\nstderr=%s", err, inspectOutput, errOut)
	}
	secondJob := latestLocalWalkthroughJob(t, localWalkthroughJobs(t, projectDir, env, addr), "success")

	// The quality step documents a YAML edit; apply the same edit and wait for
	// the watcher's failing job before executing the final shell block.
	addFailingQualityGate(t, filepath.Join(projectDir, "sandman.yaml"), qualityGate)
	waitForJobState(t, projectDir, env, addr, "failure", 30*time.Second)
	failedJob := latestLocalWalkthroughJob(t, localWalkthroughJobs(t, projectDir, env, addr), "failure")
	if failedJob.ID == "" || failedJob.OutputCommit == "" {
		t.Fatalf("documented failed quality job incomplete: %+v", failedJob)
	}

	lines := strings.Split(substituteDocAddress(block5, addr), "\n")
	promoteIdx := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "sandman promote plan") {
			promoteIdx = i
			break
		}
	}
	if promoteIdx < 0 {
		t.Fatalf("quality/promotion example no longer contains promote plan:\n%s", block5)
	}
	before := strings.Join(lines[:promoteIdx], "\n")
	after := strings.Join(lines[promoteIdx+1:], "\n")
	script = "set -euo pipefail\nADDR=" + addr + "\n" + before + "\nset +e\n" + lines[promoteIdx] + "\ncode=$?\nset -e\n"
	if strings.TrimSpace(after) != "" {
		script += after + "\n"
	}
	script += "echo PROMOTE_EXIT=$code\nexit 0\n"
	promoteOutput, errOut, err := runScenarioScript(t, projectDir, script, env)
	if err != nil {
		t.Fatalf("documented failed-quality/promotion commands failed: %v\nstdout=%s\nstderr=%s", err, promoteOutput, errOut)
	}

	// Run the documented quality correction, wait for the successful rerun,
	// and verify the recovered output.
	recoveryScript := "set -euo pipefail\n" + recovery + "\n" +
		`for i in $(seq 1 200); do
  n=$(sandman ps transform --addr "` + addr + `" --json | jq '[.[] | select(.state=="success")] | length')
  [ "$n" -ge 3 ] && break
  sleep 0.2
done
[ "$n" -ge 3 ]
`
	if out, errOut, err := runScenarioScript(t, projectDir, recoveryScript, env); err != nil {
		t.Fatalf("documented recovery edit/rerun failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	verifyScript := "set -euo pipefail\nADDR=" + addr + "\n" + recoveryVerify + "\n"
	recoveredOutput, errOut, err := runScenarioScript(t, projectDir, verifyScript, env)
	if err != nil {
		t.Fatalf("documented recovered-output verification failed: %v\nstdout=%s\nstderr=%s", err, recoveredOutput, errOut)
	}
	recoveredJob := latestLocalWalkthroughJob(t, localWalkthroughJobs(t, projectDir, env, addr), "success")

	return &localWalkthroughResult{
		ProjectDir:         projectDir,
		DaemonAddr:         addr,
		FirstRevision:      firstRevision,
		SecondRevision:     secondJob.OutputCommit,
		FailedJob:          failedJob.ID,
		FailedRevision:     failedJob.OutputCommit,
		RecoveredRevision:  recoveredJob.OutputCommit,
		Env:                env,
		InspectRerunOutput: inspectOutput,
		PromoteOutput:      promoteOutput,
		RecoveredOutput:    recoveredOutput,
		localDev:           dev,
	}
}
