package cli

// End-to-end dataset investigation scenario and documented README/quickstart
// walkthrough checks. The scenario drives one customer-orders project through
// snapshot, explanation, comparison, failed quality, blocked promotion, and
// recovery evidence; the walkthrough test extracts the shell blocks from
// docs/getting-started/quickstart.md and executes them against the real CLI
// with only the loopback address substituted and watcher waits inserted.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func requireScenarioTools(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to execute the template transform")
	}
}

func readOrdersCSV(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func editOrdersForRerun(t *testing.T, path string) {
	t.Helper()
	original := readOrdersCSV(t, path)
	updated := strings.Replace(original, "1002,globex,89.00,pending", "1002,globex,89.00,paid", 1)
	if updated == original {
		t.Fatalf("sample orders file missing expected pending order:\n%s", original)
	}
	updated += "1006,initech,10.00,paid\n"
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func addFailingQualityGate(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	yaml := string(data)
	const gate = "    quality:\n      minFiles: 3\n"
	var updated string
	switch {
	case strings.Contains(yaml, "    placement: cpu\n"):
		updated = strings.Replace(yaml, "    placement: cpu\n", "    placement: cpu\n"+gate, 1)
	case strings.Contains(yaml, "    input: raw_files\n"):
		updated = strings.Replace(yaml, "    input: raw_files\n", gate+"    input: raw_files\n", 1)
	default:
		t.Fatalf("sandman.yaml has no insertion point for the quality gate:\n%s", yaml)
	}
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func requireContains(t *testing.T, label, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("%s missing %q:\n%s", label, want, text)
		}
	}
}

// TestInvestigationScenarioCustomerOrders executes one deterministic local
// customer-orders investigation and asserts the combined answer: the nine-stage
// snapshot, observed/inferred/unknown explanation, revision comparison, failed
// quality evidence, blocked promotion, recovery options, and honest limits.
func TestInvestigationScenarioCustomerOrders(t *testing.T) {
	requireScenarioTools(t)

	proj := initProcessProject(t, "python-etl")
	p := startDevHelper(t, proj, filepath.Join(proj, "sandman.yaml"), "--runner", "process", "--port", "0", "--json")
	ready := p.waitEvent(func(ev map[string]any) bool { return ev["event"] == "ready" }, 20*time.Second)
	addr := eventStr(ready, "address")
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("ready event missing loopback address: %v", ready)
	}
	p.waitEvent(func(ev map[string]any) bool { return ev["event"] == "bootstrap" }, 10*time.Second)
	p.waitEvent(func(ev map[string]any) bool { return ev["event"] == "applied" }, 10*time.Second)
	job1 := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" && eventStr(ev, "job", "state") == "success"
	}, 30*time.Second)
	job1ID := eventStr(job1, "job", "id")
	commit1 := eventStr(job1, "job", "outputCommit")
	if job1ID == "" || commit1 == "" {
		t.Fatalf("initial job event incomplete: %v", job1)
	}

	env := cleanSandmanEnv()
	out := workflowMustCLI(t, proj, env, "investigate", "transform@master", "--addr", addr)
	requireContains(t, "first investigate", out,
		"investigate: transform@master",
		"stages: 9",
		"complete: false",
		"stage quality",
		"status=unknown",
		"stage promotion",
		"status=ok",
		"quality_unavailable",
	)

	editOrdersForRerun(t, filepath.Join(proj, "data", "orders.csv"))
	job2 := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" &&
			eventStr(ev, "job", "state") == "success" &&
			eventStr(ev, "job", "id") != job1ID
	}, 30*time.Second)
	job2ID := eventStr(job2, "job", "id")
	commit2 := eventStr(job2, "job", "outputCommit")
	if job2ID == "" || commit2 == "" {
		t.Fatalf("rerun job event incomplete: %v", job2)
	}

	out = workflowMustCLI(t, proj, env, "get", "transform@master:summary.json", "--addr", addr)
	requireContains(t, "rerun summary", out, `"rowsRead": 6`, `"rowsWritten": 5`, `"totalAmount": 282.5`)

	out = workflowMustCLI(t, proj, env, "explain", "job", job2ID, "--addr", addr)
	requireContains(t, "explain job", out,
		"incremental:",
		"processed=1",
		"cache_miss_input_changed=1",
		"provenance=observed",
		"transfer cache: available=false",
	)

	out = workflowMustCLI(t, proj, env, "compare", "transform@"+commit1, "transform@"+commit2, "--addr", addr)
	requireContains(t, "compare revisions", out,
		"changes: status=changed",
		"modified=2",
		"inputs: status=changed",
		"quality: status=not_applicable",
		"cost: status=",
		"assumptions:",
		"costs are estimates derived from measured job usage",
	)

	addFailingQualityGate(t, filepath.Join(proj, "sandman.yaml"))
	failJob := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" && eventStr(ev, "job", "state") == "failure"
	}, 30*time.Second)
	failJobID := eventStr(failJob, "job", "id")
	failedCommit := eventStr(failJob, "job", "outputCommit")
	if failJobID == "" || failedCommit == "" {
		t.Fatalf("failed quality job event incomplete: %v", failJob)
	}
	requireContains(t, "failed quality reason", eventStr(failJob, "job", "reason"), "quality gate failed", "minFiles")

	out = workflowMustCLI(t, proj, env, "explain", "job", failJobID, "--addr", addr)
	requireContains(t, "explain failed job", out,
		"state: failure",
		"quality=failed",
		"publication=quarantined/abandoned",
		"promotion: blocked",
		"recovery:",
		"quarantine@master",
	)

	out = workflowMustCLI(t, proj, env, "investigate", "transform@"+failedCommit, "--addr", addr)
	requireContains(t, "failed investigation", out,
		"stage job",
		"status=blocked",
		"stage quality",
		"stage promotion",
		"stage comparison",
		"status=unknown",
		"stage recovery_rollback",
		"status=ok",
		"complete: false",
	)

	out, errOut, code := workflowRunCLI(t, proj, env, "promote", "plan", "transform@"+failedCommit, "--to", "transform@master", "--addr", addr)
	if code != 1 {
		t.Fatalf("promote plan of failed revision exit=%d, want 1\nstdout=%s\nstderr=%s", code, out, errOut)
	}
	requireContains(t, "blocked promotion plan", out+errOut,
		"applyable=false",
		"validation_failed",
		"minFiles",
	)
}

// TestDocumentedInvestigationWalkthrough executes the quickstart shell blocks
// against a live dev session, asserting documented command outcomes without
// pinning exact prose. The test substitutes only the ephemeral loopback
// address and inserts watcher waits between edit and inspection steps.
func TestDocumentedInvestigationWalkthrough(t *testing.T) {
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
	blocks := markdownShellBlocks(string(docBytes))
	block1 := firstShellBlock(t, blocks, "1. Generate and run")
	block2 := firstShellBlock(t, blocks, "2. Inspect the first revision")
	modifyBlocks := blocks["3. Modify an order and rerun"]
	if len(modifyBlocks) != 2 {
		t.Fatalf("quickstart modify/rerun section has %d shell blocks, want 2", len(modifyBlocks))
	}
	block3Edit := modifyBlocks[0]
	block3Capture := modifyBlocks[1]
	block4 := firstShellBlock(t, blocks, "4. Explain repeated work and compare revisions")
	block5 := firstShellBlock(t, blocks, "5. Simulate failed quality and blocked promotion")
	for name, block := range map[string]string{
		"generate/run": block1, "inspect": block2, "modify": block3Edit, "capture rerun": block3Capture, "explain/compare": block4, "quality/promotion": block5,
	} {
		if strings.TrimSpace(block) == "" {
			t.Fatalf("quickstart section %s has no shell block", name)
		}
	}
	if !strings.Contains(string(docBytes), "quality:\n      minFiles: 3") {
		t.Fatal("quickstart quality/promotion step does not document the failing minFiles gate")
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
	binDir := filepath.Dir(binPath)
	env := cleanSandmanEnv(
		"HOME="+home,
		"PATH="+binDir+string(os.PathListSeparator)+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SANDMAN_STATE="+hostState,
		"DOCKER_HOST=unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"),
	)

	// Execute the documented generate/validate commands, skipping only the
	// long-running `sandman dev` line that the harness starts in-process.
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
	dev.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" && eventStr(ev, "job", "state") == "success"
	}, 30*time.Second)

	// Execute blocks 2 -> 3 -> wait for the watcher rerun -> 4 -> 5 in one
	// shell so the documented JOB/COMMIT variables carry across steps.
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
	out, errOut, err = runScenarioScript(t, projectDir, script, env)
	if err != nil {
		t.Fatalf("documented inspect/edit/rerun/explain/compare commands failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	requireContains(t, "documented inspect/rerun output", out,
		"investigate: transform@master",
		"complete: false",
		`"rowsWritten": 5`,
		`"totalAmount": 282.5`,
		"incremental:",
		"cache_miss_input_changed=1",
		"provenance=observed",
		"changes: status=changed",
		"modified=2",
		"cost: status=unknown",
	)

	// The quality step documents a YAML edit; apply the same edit and wait for
	// the watcher's failing job before executing the final shell block.
	addFailingQualityGate(t, filepath.Join(projectDir, "sandman.yaml"))
	waitForJobState(t, projectDir, env, addr, "failure", 30*time.Second)

	lines := strings.Split(substituteDocAddress(block5, addr), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(strings.TrimSpace(last), "sandman promote plan") {
		t.Fatalf("quality/promotion block no longer ends with promote plan:\n%s", block5)
	}
	script = "set -euo pipefail\nADDR=" + addr + "\n" + strings.Join(lines[:len(lines)-1], "\n") + "\nset +e\n" + last + "\ncode=$?\necho PROMOTE_EXIT=$code\nexit 0\n"
	out, errOut, err = runScenarioScript(t, projectDir, script, env)
	if err != nil {
		t.Fatalf("documented failed-quality/promotion commands failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	requireContains(t, "documented failed quality output", out,
		"state: failure",
		"promotion: blocked",
		"stage quality",
		"status=blocked",
		"stage promotion",
		"applyable=false",
		"validation_failed",
		"PROMOTE_EXIT=1",
	)
}

func runScenarioScript(t *testing.T, dir, script string, env []string) (string, string, error) {
	t.Helper()
	scriptPath := filepath.Join(t.TempDir(), "step.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scriptPath)
	cmd.Dir = dir
	cmd.Env = env
	var out, errB bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errB
	err := cmd.Run()
	return out.String(), errB.String(), err
}

func firstShellBlock(t *testing.T, blocks map[string][]string, heading string) string {
	t.Helper()
	list := blocks[heading]
	if len(list) == 0 {
		t.Fatalf("quickstart missing shell block under %q (have %v)", heading, shellBlockHeadings(blocks))
	}
	return list[0]
}

func shellBlockHeadings(blocks map[string][]string) []string {
	out := make([]string, 0, len(blocks))
	for k := range blocks {
		out = append(out, k)
	}
	return out
}

func markdownShellBlocks(markdown string) map[string][]string {
	blocks := map[string][]string{}
	lines := strings.Split(markdown, "\n")
	heading := ""
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, "## ") {
			heading = strings.TrimSpace(strings.TrimPrefix(line, "## "))
			continue
		}
		if strings.TrimSpace(line) != "```sh" {
			continue
		}
		var body []string
		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != "```"; i++ {
			body = append(body, lines[i])
		}
		if heading != "" {
			blocks[heading] = append(blocks[heading], strings.Join(body, "\n"))
		}
	}
	return blocks
}

func substituteDocAddress(block, addr string) string {
	return strings.Replace(block, "ADDR=127.0.0.1:14242", "ADDR="+addr, 1)
}

func waitForJobState(t *testing.T, dir string, env []string, addr, state string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		out, errOut, code := workflowRunCLI(t, dir, env, "ps", "transform", "--addr", addr, "--json")
		if code != 0 {
			t.Fatalf("ps during wait exit=%d stderr=%q", code, errOut)
		}
		var jobs []map[string]any
		if err := json.Unmarshal([]byte(out), &jobs); err != nil {
			t.Fatalf("decode ps json: %v\n%s", err, out)
		}
		for _, job := range jobs {
			if s, _ := job["state"].(string); s == state {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s job within %s\nps=%s", state, timeout, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestReadmePresentationPolicy pins the structural README/asset contracts:
// line budget, zero em dashes, no retired line, title/description/navigation
// before illustration, terminal demo before first commands, hero asset
// compact and present, DAG screenshot out of the intro, and an investigate
// showcase with representative output.
func TestReadmePresentationPolicy(t *testing.T) {
	repoRoot := moduleRoot()
	data, err := os.ReadFile(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(data)
	lines := strings.Split(readme, "\n")
	if len(lines) > 250 {
		t.Fatalf("README has %d lines, want <= 250", len(lines))
	}
	if strings.Contains(readme, "\u2014") {
		t.Fatal("README contains an em dash")
	}
	if strings.Contains(readme, "entersandman.jpg") {
		t.Fatal("README still contains the retired entersandman.jpg line")
	}
	title := strings.Index(readme, "# Sandman\n")
	terminal := strings.Index(readme, "docs/assets/readme-demo.svg")
	commands := strings.Index(readme, "```sh\nsandman init python-etl python-etl-demo")
	hero := strings.Index(readme, "docs/assets/sandman-hero.png")
	dag := strings.Index(readme, "docs/assets/screenshots/console-dag-topology.png")
	howItWorks := strings.Index(readme, "## How it works")
	investigate := strings.Index(readme, "## Inspect and investigate")
	if title < 0 || terminal < 0 || commands < 0 || hero < 0 || dag < 0 || howItWorks < 0 || investigate < 0 {
		t.Fatalf("README missing required structure: title=%d terminal=%d commands=%d hero=%d dag=%d how=%d investigate=%d",
			title, terminal, commands, hero, dag, howItWorks, investigate)
	}
	if !(title < terminal && terminal < commands) {
		t.Fatalf("README opening order wrong: title=%d terminal=%d commands=%d", title, terminal, commands)
	}
	if strings.Index(readme, "Next: [Install]") < title || strings.Index(readme, "Next: [Install]") > terminal {
		t.Fatal("README navigation is not between title/description and the terminal demo")
	}
	if hero < commands {
		t.Fatal("README hero illustration should follow the first commands")
	}
	if dag < howItWorks {
		t.Fatal("README DAG screenshot should be in the architecture/walkthrough section, not the intro")
	}
	if !strings.Contains(readme[investigate:], "sandman investigate") || !strings.Contains(readme[investigate:], "stage quality") {
		t.Fatal("README investigate section lacks the command or representative output")
	}
	heroInfo, err := os.Stat(filepath.Join(repoRoot, "docs", "assets", "sandman-hero.png"))
	if err != nil {
		t.Fatalf("hero asset missing: %v", err)
	}
	if heroInfo.Size() > 500*1024 {
		t.Fatalf("hero asset is %d bytes, want <= 500 KiB", heroInfo.Size())
	}
	if strings.Contains(readme, "toolbar") || strings.Contains(readme, "TODO") {
		t.Fatal("README contains placeholder text")
	}
	imageRefs := regexp.MustCompile(`(?:!\[([^\]]*)\]\(([^)]+)\)|alt="([^"]*)"[^>]*src="([^"]+)")`).FindAllStringSubmatch(readme, -1)
	if len(imageRefs) < 3 {
		t.Fatalf("README references %d images, want terminal demo, hero, and DAG screenshot", len(imageRefs))
	}
	for _, ref := range imageRefs {
		alt, src := ref[1], ref[2]
		if alt == "" {
			alt, src = ref[3], ref[4]
		}
		if strings.TrimSpace(alt) == "" {
			t.Fatalf("README image %s has no alt text", src)
		}
		if strings.Contains(src, "http://") || strings.Contains(src, "https://") {
			t.Fatalf("README image %s is not repo-local", src)
		}
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(src))); err != nil {
			t.Fatalf("README image %s missing: %v", src, err)
		}
	}
}
