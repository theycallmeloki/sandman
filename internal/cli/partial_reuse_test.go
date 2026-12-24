package cli

// Partial-reuse acceptance for the optional python-etl monthly orders
// fixtures: with the input glob switched to /orders/*.csv, four files are
// independent datums; editing only march.csv reruns one datum, reuses three,
// isolates March in revision comparison and lineage, and leaves the default
// single-file first run untouched.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDocumentedPartialReuseFollowup executes the optional quickstart shell
// blocks end to end and asserts the documented outputs: 4 inputs, 3 reused,
// 1 processed, 0 failed, and a comparison diff isolated to March.
func TestDocumentedPartialReuseFollowup(t *testing.T) {
	requireScenarioTools(t)
	for _, tool := range []string{"bash", "jq", "perl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required to execute the documented partial-reuse commands", tool)
		}
	}
	repoRoot := moduleRoot()
	docBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "getting-started", "quickstart.md"))
	if err != nil {
		t.Fatalf("read quickstart: %v", err)
	}
	examples := parseWalkthroughExamples(t, string(docBytes))
	setup := walkthroughBlock(t, examples, "partial-reuse-setup", "sh")
	before := walkthroughBlock(t, examples, "partial-reuse-before", "sh")
	edit := walkthroughBlock(t, examples, "partial-reuse-edit", "sh")
	observe := walkthroughBlock(t, examples, "partial-reuse-observe", "sh")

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
	if out, errOut, err := runScenarioScript(t, root, "set -e\n"+setup, env); err != nil {
		t.Fatalf("documented partial-reuse setup failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	projectDir := filepath.Join(root, "python-etl-partial")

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

	script := "set -euo pipefail\n"
	script += substituteDocAddress(before, addr) + "\n"
	script += substituteDocAddress(edit, addr) + "\n"
	script += `for i in $(seq 1 200); do
  n=$(sandman ps transform --addr "$ADDR" --json | jq '[.[] | select(.state=="success")] | length')
  [ "$n" -ge 2 ] && break
  sleep 0.2
done
[ "$n" -ge 2 ]
`
	script += substituteDocAddress(observe, addr) + "\n"
	out, errOut, err := runScenarioScript(t, projectDir, script, env)
	if err != nil {
		t.Fatalf("documented partial-reuse observe commands failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	requireContains(t, "documented partial-reuse output", out,
		`"totalAmount": 245`,
		`"rowsWritten": 2`,
		"counts: total=4 processed=1 recovered=0 failed=0 skipped=3 remaining=0",
		"by reason:",
		"cache_miss_input_changed=1",
		"live_dedup_hit=3",
		"provenance=observed",
		"changes: status=changed",
		"modified=2",
		"unchanged=6",
		"inputs: status=changed",
		"clean/orders/march.csv",
		"summary/orders/march.json",
		"datum: orders/march.csv outcome=success",
		"datum input orders/march.csv",
	)
}

func TestPartialReuseFourMonthlyOrders(t *testing.T) {
	requireScenarioTools(t)

	proj := initProcessProject(t, "python-etl")
	file := filepath.Join(proj, "sandman.yaml")
	yamlBytes, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(yamlBytes), `glob: "/*.csv"`, `glob: "/orders/*.csv"`, 1)
	if updated == string(yamlBytes) {
		t.Fatal("template sandman.yaml missing default glob")
	}
	if err := os.WriteFile(file, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}

	p := startDevHelper(t, proj, file, "--runner", "process", "--port", "0", "--json")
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
		t.Fatalf("initial monthly job event incomplete: %v", job1)
	}

	env := cleanSandmanEnv()
	out := workflowMustCLI(t, proj, env, "get", "transform@master:summary/orders/january.json", "--addr", addr)
	requireContains(t, "january summary", out,
		`"inputFiles": 1`, `"rowsRead": 2`, `"rowsWritten": 2`, `"totalAmount": 155.5`)
	out = workflowMustCLI(t, proj, env, "get", "transform@master:summary/orders/march.json", "--addr", addr)
	requireContains(t, "first march summary", out,
		`"inputFiles": 1`, `"rowsRead": 2`, `"rowsWritten": 2`, `"totalAmount": 240`)

	out = workflowMustCLI(t, proj, env, "explain", "job", job1ID, "--addr", addr)
	requireContains(t, "first monthly explain", out,
		"incremental:", "counts: total=4 processed=4 recovered=0 failed=0 skipped=0")

	// Modify only March: January, February, and April must be reused.
	marchPath := filepath.Join(proj, "data", "orders", "march.csv")
	marchBytes, err := os.ReadFile(marchPath)
	if err != nil {
		t.Fatal(err)
	}
	marchUpdated := strings.Replace(string(marchBytes), "4002,globex,30.00,pending", "4002,globex,35.00,pending", 1)
	if marchUpdated == string(marchBytes) {
		t.Fatal("march.csv missing expected row")
	}
	if err := os.WriteFile(marchPath, []byte(marchUpdated), 0o644); err != nil {
		t.Fatal(err)
	}
	job2 := p.waitEvent(func(ev map[string]any) bool {
		return ev["event"] == "job" &&
			eventStr(ev, "job", "state") == "success" &&
			eventStr(ev, "job", "id") != job1ID
	}, 30*time.Second)
	job2ID := eventStr(job2, "job", "id")
	commit2 := eventStr(job2, "job", "outputCommit")
	if job2ID == "" || commit2 == "" {
		t.Fatalf("march rerun job event incomplete: %v", job2)
	}

	out = workflowMustCLI(t, proj, env, "get", "transform@master:summary/orders/march.json", "--addr", addr)
	requireContains(t, "updated march summary", out, `"rowsWritten": 2`, `"totalAmount": 245`)
	out = workflowMustCLI(t, proj, env, "get", "transform@master:summary/orders/january.json", "--addr", addr)
	requireContains(t, "reused january summary", out, `"totalAmount": 155.5`)

	out = workflowMustCLI(t, proj, env, "explain", "job", job2ID, "--addr", addr)
	requireContains(t, "march rerun explain", out,
		"incremental:",
		"counts: total=4 processed=1 recovered=0 failed=0 skipped=3",
		"by reason:",
		"cache_miss_input_changed=1",
		"orders/january.csv",
		"orders/february.csv",
		"orders/april.csv",
		"orders/march.csv",
		"outcome=skipped",
		"reason=live_dedup_hit",
		"reason=cache_miss_input_changed",
		"provenance=observed",
	)

	out = workflowMustCLI(t, proj, env, "compare", "transform@"+commit1, "transform@"+commit2, "--addr", addr)
	requireContains(t, "march compare", out,
		"changes: status=changed",
		"modified=2",
		"unchanged=6",
		"inputs: status=changed",
	)

	out = workflowMustCLI(t, proj, env, "diff", "transform@"+commit1, "transform@"+commit2, "--addr", addr)
	requireContains(t, "march diff", out,
		"clean/orders/march.csv",
		"summary/orders/march.json",
	)
	for _, unchanged := range []string{"clean/orders/january.csv", "clean/orders/february.csv", "clean/orders/april.csv"} {
		if strings.Contains(out, unchanged) {
			t.Fatalf("diff unexpectedly lists unchanged %s:\n%s", unchanged, out)
		}
	}

	out = workflowMustCLI(t, proj, env, "trace", "transform@master:clean/orders/march.csv", "--addr", addr)
	requireContains(t, "march trace", out,
		"trace: transform@master",
		"path=clean/orders/march.csv",
		"datum: orders/march.csv outcome=success",
		"datum input orders/march.csv",
		"datum output clean/orders/march.csv",
		"datum output summary/orders/march.json",
		"job: id="+job2ID,
	)

	// The JSON surfaces carry the same conserved counts.
	out = workflowMustCLI(t, proj, env, "explain", "job", job2ID, "--addr", addr, "--json")
	var explained struct {
		Incremental struct {
			Counts struct {
				Total     int `json:"total"`
				Processed int `json:"processed"`
				Failed    int `json:"failed"`
				Skipped   int `json:"skipped"`
			} `json:"counts"`
			Datums []struct {
				DatumID    string `json:"datumId"`
				Outcome    string `json:"outcome"`
				ReasonCode string `json:"reasonCode"`
			} `json:"datums"`
		} `json:"incremental"`
	}
	if err := json.Unmarshal([]byte(out), &explained); err != nil {
		t.Fatalf("decode explain json: %v\n%s", err, out)
	}
	c := explained.Incremental.Counts
	if c.Total != 4 || c.Processed != 1 || c.Failed != 0 || c.Skipped != 3 {
		t.Fatalf("incremental counts = %+v, want total=4 processed=1 failed=0 skipped=3", c)
	}
	outcomes := map[string]string{}
	for _, d := range explained.Incremental.Datums {
		outcomes[d.DatumID] = d.Outcome + "/" + d.ReasonCode
	}
	for datum, want := range map[string]string{
		"orders/january.csv":  "skipped/live_dedup_hit",
		"orders/february.csv": "skipped/live_dedup_hit",
		"orders/april.csv":    "skipped/live_dedup_hit",
		"orders/march.csv":    "processed/cache_miss_input_changed",
	} {
		if outcomes[datum] != want {
			t.Fatalf("datum %s outcome = %q, want %q (all=%v)", datum, outcomes[datum], want, outcomes)
		}
	}
}
