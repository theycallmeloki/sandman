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
	"sort"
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

func addFailingQualityGate(t *testing.T, path, snippet string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	yaml := string(data)

	// Parse the documented YAML snippet for the failing gate, tolerating
	// arbitrary indentation and surrounding explanatory lines.
	minFilesRe := regexp.MustCompile(`^(\s*)minFiles\s*:\s*([0-9]+)\s*$`)
	qualityIndent := ""
	childIndent := ""
	minFilesLine := ""
	for _, line := range strings.Split(snippet, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "quality:" && qualityIndent == "" {
			qualityIndent = line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			continue
		}
		if m := minFilesRe.FindStringSubmatch(line); m != nil {
			childIndent = m[1]
			minFilesLine = "minFiles: " + m[2]
			break
		}
	}
	if minFilesLine == "" {
		t.Fatalf("documented quality-gate example does not set minFiles:\n%s", snippet)
	}
	relativeIndent := "  "
	if qualityIndent != "" && len(childIndent) > len(qualityIndent) && strings.HasPrefix(childIndent, qualityIndent) {
		relativeIndent = childIndent[len(qualityIndent):]
	}

	anchorRe := regexp.MustCompile(`^([ \t]+)(?:placement|input)\s*:`)
	yamlLines := strings.Split(yaml, "\n")
	for i, line := range yamlLines {
		m := anchorRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		gate := []string{
			m[1] + "quality:",
			m[1] + relativeIndent + minFilesLine,
		}
		updated := make([]string, 0, len(yamlLines)+len(gate))
		updated = append(updated, yamlLines[:i+1]...)
		updated = append(updated, gate...)
		updated = append(updated, yamlLines[i+1:]...)
		if err := os.WriteFile(path, []byte(strings.Join(updated, "\n")), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	t.Fatalf("sandman.yaml has no pipeline placement/input insertion point for the quality gate:\n%s", yaml)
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

	addFailingQualityGate(t, filepath.Join(proj, "sandman.yaml"), "quality:\n  minFiles: 3")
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
	addFailingQualityGate(t, filepath.Join(projectDir, "sandman.yaml"), qualityGate)
	waitForJobState(t, projectDir, env, addr, "failure", 30*time.Second)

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

	// Run the documented quality correction, wait for the successful rerun,
	// and verify the recovered output before deployment can continue.
	recoveryScript := "set -euo pipefail\n" + recovery + "\n" +
		`for i in $(seq 1 200); do
  n=$(sandman ps transform --addr "` + addr + `" --json | jq '[.[] | select(.state=="success")] | length')
  [ "$n" -ge 3 ] && break
  sleep 0.2
done
[ "$n" -ge 3 ]
`
	if out, errOut, err = runScenarioScript(t, projectDir, recoveryScript, env); err != nil {
		t.Fatalf("documented recovery edit/rerun failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	verifyScript := "set -euo pipefail\nADDR=" + addr + "\n" + recoveryVerify + "\n"
	out, errOut, err = runScenarioScript(t, projectDir, verifyScript, env)
	if err != nil {
		t.Fatalf("documented recovered-output verification failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	requireContains(t, "documented recovered output", out,
		`"rowsRead": 6`,
		`"rowsWritten": 5`,
		`"totalAmount": 282.5`,
		"stage job",
		"status=ok",
		"stage quality",
		"status=ok",
		"stage promotion",
		"status=attention",
		"applyable=true",
		"blocking=0",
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

type walkthroughExample struct {
	lang string
	body string
}

var walkthroughMarkerRe = regexp.MustCompile(`^<!--\s*walkthrough:\s*([a-z0-9-]+)\s*-->$`)

// parseWalkthroughExamples indexes fenced blocks by the stable
// `<!-- walkthrough: <purpose-id> -->` marker immediately preceding them.
// Prose headings, block counts, and unmarked explanatory blocks are ignored.
func parseWalkthroughExamples(t *testing.T, markdown string) map[string]walkthroughExample {
	t.Helper()
	examples := map[string]walkthroughExample{}
	lines := strings.Split(markdown, "\n")
	pending := ""
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if m := walkthroughMarkerRe.FindStringSubmatch(trimmed); m != nil {
			pending = m[1]
			continue
		}
		if !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
			continue
		}
		fenceChar := trimmed[0]
		fenceLen := 0
		for fenceLen < len(trimmed) && trimmed[fenceLen] == fenceChar {
			fenceLen++
		}
		lang := strings.TrimSpace(trimmed[fenceLen:])
		var body []string
		closed := false
		for i++; i < len(lines); i++ {
			lineTrim := strings.TrimSpace(lines[i])
			if len(lineTrim) >= fenceLen &&
				strings.HasPrefix(lineTrim, strings.Repeat(string(fenceChar), fenceLen)) &&
				strings.Trim(lineTrim, string(fenceChar)) == "" {
				closed = true
				break
			}
			body = append(body, lines[i])
		}
		if !closed {
			t.Fatalf("walkthrough example under marker %q has no closing fence", pending)
		}
		if pending == "" {
			continue
		}
		if _, exists := examples[pending]; exists {
			t.Fatalf("walkthrough marker %q is duplicated", pending)
		}
		examples[pending] = walkthroughExample{lang: lang, body: strings.Join(body, "\n")}
		pending = ""
	}
	if pending != "" {
		t.Fatalf("walkthrough marker %q is not followed by a fenced block", pending)
	}
	return examples
}

func walkthroughBlock(t *testing.T, examples map[string]walkthroughExample, id, lang string) string {
	t.Helper()
	example, ok := examples[id]
	if !ok {
		ids := make([]string, 0, len(examples))
		for k := range examples {
			ids = append(ids, k)
		}
		sort.Strings(ids)
		t.Fatalf("quickstart missing walkthrough example %q (have %v)", id, ids)
	}
	if example.lang != lang {
		t.Fatalf("quickstart walkthrough example %q language = %q, want %q", id, example.lang, lang)
	}
	if strings.TrimSpace(example.body) == "" {
		t.Fatalf("quickstart walkthrough example %q is empty", id)
	}
	return example.body
}

var docAddressRe = regexp.MustCompile(`ADDR=127\.0\.0\.1:[0-9]+`)

func substituteDocAddress(block, addr string) string {
	return docAddressRe.ReplaceAllString(block, "ADDR="+addr)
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
