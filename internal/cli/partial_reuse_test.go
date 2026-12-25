package cli

// Partial-reuse acceptance for the optional python-etl monthly orders
// fixtures: with the input glob switched to /orders/*.csv, four files are
// independent datums; editing only march.csv reruns one datum, reuses three,
// isolates March in revision comparison and lineage, and leaves the default
// single-file first run untouched.

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

// TestDocumentedPartialReuseFollowup executes the optional monthly exercise
// shell blocks in docs/reference/templates.md end to end and asserts the
// documented outputs: 4 inputs, 3 reused, 1 processed, 0 failed, and a
// comparison diff isolated to March.
func TestDocumentedPartialReuseFollowup(t *testing.T) {
	requireScenarioTools(t)
	for _, tool := range []string{"bash", "jq", "perl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required to execute the documented partial-reuse commands", tool)
		}
	}
	repoRoot := moduleRoot()
	docBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "reference", "templates.md"))
	if err != nil {
		t.Fatalf("read templates: %v", err)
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

// TestDocumentedPartialReuseSessionTransition verifies the documented session
// handoff from the quickstart project to the optional monthly project: the
// first dev session owns the default 14242 port, Ctrl-C releases it, the new
// project is created from the parent directory, and the new session uses the
// distinct documented 14244 port (new banner address) for the partial-reuse
// follow-up.
func TestDocumentedPartialReuseSessionTransition(t *testing.T) {
	requireScenarioTools(t)
	for _, tool := range []string{"bash", "jq", "perl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required to execute the documented partial-reuse commands", tool)
		}
	}
	for _, addr := range []string{"127.0.0.1:14242", "127.0.0.1:14244"} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Skipf("documented loopback address %s is not free: %v", addr, err)
		}
		_ = ln.Close()
	}

	repoRoot := moduleRoot()
	docBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "reference", "templates.md"))
	if err != nil {
		t.Fatalf("read templates: %v", err)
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

	// The walkthrough project starts first and owns the default port.
	out, errOut, code := workflowRunCLI(t, root, env, "init", "python-etl", "python-etl-demo")
	if code != 0 || errOut != "" {
		t.Fatalf("init walkthrough project exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	firstDir := filepath.Join(root, "python-etl-demo")
	firstDev := startWorkflowDev(t, firstDir, env)
	if _, ok := firstDev.waitFor(func(line string) bool {
		return strings.Contains(line, "context: dev (127.0.0.1:14242)")
	}, 30*time.Second); !ok {
		t.Fatalf("first dev session did not announce 127.0.0.1:14242\nstdout:\n%s\nstderr:\n%s", firstDev.output(), firstDev.stderr.String())
	}
	if _, ok := firstDev.waitFor(func(line string) bool {
		return strings.Contains(line, " transform success ")
	}, 30*time.Second); !ok {
		t.Fatalf("first dev session did not complete transform\nstdout:\n%s\nstderr:\n%s", firstDev.output(), firstDev.stderr.String())
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:14242", time.Second)
	if err != nil {
		t.Fatalf("first dev session does not own 127.0.0.1:14242: %v", err)
	}
	_ = conn.Close()

	// Stop the previous dev session and verify the port is released.
	if err := firstDev.stop(os.Interrupt, 20*time.Second); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 130 {
			t.Fatalf("stop first dev session: %v\nstdout:\n%s\nstderr:\n%s", err, firstDev.output(), firstDev.stderr.String())
		}
	}
	workflowAssertPortFree(t, "127.0.0.1:14242")

	// Documented transition: return to the parent directory and create the
	// monthly project as a sibling, not inside the walkthrough project.
	if out, errOut, err := runScenarioScript(t, firstDir, "set -e\ncd ..\n"+setup, env); err != nil {
		t.Fatalf("documented partial-reuse transition failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	partialDir := filepath.Join(root, "python-etl-partial")
	if _, err := os.Stat(filepath.Join(partialDir, "sandman.yaml")); err != nil {
		t.Fatalf("monthly project was not created as a sibling: %v", err)
	}
	if _, err := os.Stat(filepath.Join(firstDir, "python-etl-partial")); !os.IsNotExist(err) {
		t.Fatalf("monthly project was created inside the walkthrough project: %v", err)
	}

	// Start the new session on the documented distinct port and new address.
	newDev := startWorkflowDev(t, partialDir, env, "--port", "14244")
	if _, ok := newDev.waitFor(func(line string) bool {
		return strings.Contains(line, "context: dev (127.0.0.1:14244)")
	}, 30*time.Second); !ok {
		t.Fatalf("new dev session did not announce 127.0.0.1:14244\nstdout:\n%s\nstderr:\n%s", newDev.output(), newDev.stderr.String())
	}
	if strings.Contains(newDev.output(), "context: dev (127.0.0.1:14242)") {
		t.Fatalf("new dev session reused the old 14242 address:\n%s", newDev.output())
	}
	if _, ok := newDev.waitFor(func(line string) bool {
		return strings.Contains(line, " transform success ")
	}, 30*time.Second); !ok {
		t.Fatalf("monthly dev session did not complete first transform\nstdout:\n%s\nstderr:\n%s", newDev.output(), newDev.stderr.String())
	}

	// Execute the documented partial-reuse follow-up against the new address.
	script := "set -euo pipefail\n" + before + "\n" + edit + "\n" +
		`for i in $(seq 1 200); do
  n=$(sandman ps transform --addr "$ADDR" --json | jq '[.[] | select(.state=="success")] | length')
  [ "$n" -ge 2 ] && break
  sleep 0.2
done
[ "$n" -ge 2 ]
` + observe + "\n"
	out, errOut, err = runScenarioScript(t, partialDir, script, env)
	if err != nil {
		t.Fatalf("documented partial-reuse follow-up after transition failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	requireContains(t, "partial-reuse transition follow-up", out,
		`"totalAmount": 245`,
		"counts: total=4 processed=1 recovered=0 failed=0 skipped=3 remaining=0",
		"cache_miss_input_changed=1",
		"live_dedup_hit=3",
		"clean/orders/march.csv",
		"summary/orders/march.json",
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

	// Bounded keyed record comparison over the modified monthly CSV through
	// the existing comparison and diff surfaces: only order 4002 changed
	// amount 30.00 -> 35.00.
	out = workflowMustCLI(t, proj, env, "compare", "transform@"+commit1, "transform@"+commit2,
		"--record-path", "clean/orders/march.csv", "--record-key", "order_id", "--addr", addr)
	requireContains(t, "march record diff compare", out,
		"record diff: path=clean/orders/march.csv key=order_id complete=true truncated=false",
		"counts: baseRows=2 headRows=2 added=0 removed=0 modified=1 unchanged=1 duplicateKeys=0 missingKeyValues=0",
		"modified: key=4002 changed=1",
		`amount: "30.00" -> "35.00"`,
		"largest changes: 4002(1)",
	)
	out = workflowMustCLI(t, proj, env, "diff", "transform@"+commit1, "transform@"+commit2,
		"--record-path", "clean/orders/march.csv", "--record-key", "order_id", "--addr", addr)
	requireContains(t, "march record diff diff", out,
		"record diff: path=clean/orders/march.csv key=order_id complete=true truncated=false",
		"modified: key=4002 changed=1",
		`amount: "30.00" -> "35.00"`,
	)
	out = workflowMustCLI(t, proj, env, "compare", "transform@"+commit1, "transform@"+commit2,
		"--record-path", "clean/orders/march.csv", "--record-key", "order_id", "--addr", addr, "--json")
	var recordCompare struct {
		Answers struct {
			WhatChanged struct {
				RecordDiff *client.RecordDiff `json:"recordDiff"`
			} `json:"whatChanged"`
		} `json:"answers"`
	}
	if err := json.Unmarshal([]byte(out), &recordCompare); err != nil {
		t.Fatalf("decode compare record json: %v\n%s", err, out)
	}
	rd := recordCompare.Answers.WhatChanged.RecordDiff
	if rd == nil || rd.Path != "clean/orders/march.csv" || rd.KeyColumn != "order_id" ||
		!rd.Complete || rd.Truncated || rd.Counts.BaseRows != 2 || rd.Counts.HeadRows != 2 ||
		rd.Counts.Modified != 1 || rd.Counts.Added != 0 || rd.Counts.Removed != 0 ||
		rd.Counts.Unchanged != 1 || len(rd.Modified) != 1 || rd.Modified[0].Key != "4002" ||
		len(rd.Modified[0].ChangedFields) != 1 || rd.Modified[0].ChangedFields[0].Field != "amount" ||
		rd.Modified[0].ChangedFields[0].Base == nil || *rd.Modified[0].ChangedFields[0].Base != "30.00" ||
		rd.Modified[0].ChangedFields[0].Head == nil || *rd.Modified[0].ChangedFields[0].Head != "35.00" ||
		len(rd.LargestChanges) != 1 || rd.LargestChanges[0].Key != "4002" {
		t.Fatalf("monthly orders recordDiff = %+v", rd)
	}

	out = workflowMustCLI(t, proj, env, "diff", "transform@"+commit1, "transform@"+commit2,
		"--record-path", "clean/orders/march.csv", "--record-key", "order_id", "--addr", addr, "--json")
	var recordDiffJSON struct {
		RecordDiff *client.RecordDiff `json:"recordDiff"`
	}
	if err := json.Unmarshal([]byte(out), &recordDiffJSON); err != nil {
		t.Fatalf("decode diff record json: %v\n%s", err, out)
	}
	if recordDiffJSON.RecordDiff == nil || !recordDiffJSON.RecordDiff.Complete ||
		recordDiffJSON.RecordDiff.Counts.Modified != 1 || len(recordDiffJSON.RecordDiff.Modified) != 1 ||
		recordDiffJSON.RecordDiff.Modified[0].Key != "4002" {
		t.Fatalf("monthly orders diff recordDiff = %+v", recordDiffJSON.RecordDiff)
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
