package cli

// Prerequisite-aware execution of the getting-started help sequence.
//
// The help-surface baseline pins the bytes of `sandman --help`; these tests
// execute the local-first and deployment example lines from the authoritative
// command registry so documented sequences stay runnable, not merely identical.
// Local development needs Docker for the template's cpu placement; deployment
// needs a running control plane and a configured `prod` context in
// .sandman/contexts.yaml.

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	helpSequenceLocalExpected = "sandman init python-etl demo\ncd demo\nsandman validate sandman.yaml\nsandman dev --once"
	helpSequenceDeployExpect  = "sandman plan sandman.yaml --context prod\nsandman apply sandman.yaml --context prod"
)

func gettingStartedHelpBlocks(t *testing.T) (local, deploy []string) {
	t.Helper()
	g, ok := DefaultCommandRegistry.Group(GroupGettingStarted)
	if !ok {
		t.Fatal("missing getting-started group")
	}
	blocks := strings.Split(strings.TrimSpace(g.Example), "\n\n")
	if len(blocks) != 2 {
		t.Fatalf("getting-started example should have local and deployment blocks:\n%s", g.Example)
	}
	return strings.Split(blocks[0], "\n"), strings.Split(blocks[1], "\n")
}

// helpSequenceCommands extracts the executable lines from a help example block
// and returns their sandman arguments plus any cd targets.
func helpSequenceCommand(t *testing.T, line string) []string {
	t.Helper()
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "sandman ") {
		t.Fatalf("example line %q is not a sandman invocation", line)
	}
	return strings.Fields(strings.TrimPrefix(trimmed, "sandman "))
}

func TestQuickstartHelpSequenceLocalWithPrerequisites(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to execute the template transform through the local docker shim")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:14242")
	if err != nil {
		t.Skipf("documented dev default port 127.0.0.1:14242 is not free: %v", err)
	}
	_ = ln.Close()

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
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"))
	env := cleanSandmanEnv("SANDMAN_STATE=" + hostState)

	localLines, _ := gettingStartedHelpBlocks(t)
	if !strings.Contains(localLines[0], "Docker") {
		t.Fatalf("local help example does not name its Docker prerequisite:\n%s", strings.Join(localLines, "\n"))
	}

	dir := root
	var ran []string
	for _, line := range localLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "cd ") {
			fields := strings.Fields(trimmed)
			if len(fields) != 2 {
				t.Fatalf("help example cd line %q must be `cd <dir>`", trimmed)
			}
			dir = filepath.Join(dir, fields[1])
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("help example prerequisite directory %s missing after cd: %v", dir, err)
			}
			ran = append(ran, trimmed)
			continue
		}
		args := helpSequenceCommand(t, line)
		out, errOut, code := workflowRunCLI(t, dir, env, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("help example `sandman %s` exit=%d stderr=%q\nstdout=%s",
				strings.Join(args, " "), code, errOut, out)
		}
		switch args[0] {
		case "init":
			for _, want := range []string{
				"Initialized python-etl project demo",
				"created   sandman.yaml",
				"raw@master:orders.csv",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("help example init output missing %q:\n%s", want, out)
				}
			}
		case "validate":
			if !strings.Contains(out, "ok: sandman.yaml") {
				t.Fatalf("help example validate output missing ok line:\n%s", out)
			}
		case "dev":
			for _, want := range []string{
				"phase 1/6 preflight: checking project and prerequisites",
				"prerequisites: docker=ok",
				"phase 6/6 cleanup: stopping local environment",
				"cleanup: daemonStopped=true workerStopped=true",
				"output: transform@master commit ",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("help example dev output missing %q:\n%s", want, out)
				}
			}
		}
		ran = append(ran, trimmed)
	}
	if got := strings.Join(ran, "\n"); got != helpSequenceLocalExpected {
		t.Fatalf("getting-started local help sequence changed:\n%s", got)
	}
	projectDir := filepath.Join(root, "demo")
	for _, rel := range []string{
		"sandman.yaml", "data/orders.csv", ".sandman/contexts.yaml",
		".sandman/workspace.yaml", ".sandman/dev/state",
	} {
		if _, err := os.Stat(filepath.Join(projectDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("help example sequence did not produce %s: %v", rel, err)
		}
	}
	if _, err := os.Stat(hostState); !os.IsNotExist(err) {
		t.Fatalf("help example dev touched host state: %v", err)
	}
}

func TestQuickstartHelpSequenceDeployWithPrerequisites(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	hostState := filepath.Join(t.TempDir(), "host-state")
	t.Setenv("HOME", home)
	t.Setenv("SANDMAN_STATE", hostState)
	env := cleanSandmanEnv("SANDMAN_STATE=" + hostState)

	out, errOut, code := workflowRunCLI(t, root, env, "init", "python-etl", "demo")
	if code != 0 || errOut != "" {
		t.Fatalf("init prerequisite exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	projectDir := filepath.Join(root, "demo")

	_, deployLines := gettingStartedHelpBlocks(t)
	if !strings.Contains(deployLines[0], ".sandman/contexts.yaml") {
		t.Fatalf("deployment help example does not name the prod context prerequisite:\n%s", strings.Join(deployLines, "\n"))
	}
	var deployCmds [][]string
	for _, line := range deployLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		deployCmds = append(deployCmds, helpSequenceCommand(t, line))
	}
	gotCmds := make([]string, 0, len(deployCmds))
	for _, args := range deployCmds {
		gotCmds = append(gotCmds, "sandman "+strings.Join(args, " "))
	}
	if got := strings.Join(gotCmds, "\n"); got != helpSequenceDeployExpect {
		t.Fatalf("getting-started deploy help sequence changed:\n%s", got)
	}

	// Without the prod context, the documented sequence fails with an
	// actionable prerequisite error before contacting any control plane.
	out, errOut, code = workflowRunCLI(t, projectDir, env, deployCmds[0]...)
	if code != 1 || out != "" {
		t.Fatalf("plan without prod context exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	for _, want := range []string{
		`context "prod" not found`,
		".sandman/contexts.yaml",
		"available: dev",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("plan without prod context stderr missing %q:\n%s", want, errOut)
		}
	}

	// Configure the prod context to the prerequisite control plane.
	prodPort := workflowFreePort(t)
	prodAddr := fmt.Sprintf("127.0.0.1:%d", prodPort)
	contextsPath := filepath.Join(projectDir, ".sandman", "contexts.yaml")
	contextsYAML := fmt.Sprintf(`apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: demo
  prod:
    address: %s
    project: demo
`, prodAddr)
	if err := os.WriteFile(contextsPath, []byte(contextsYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	runDir := t.TempDir()
	daemonLog := filepath.Join(runDir, "daemon.log")
	daemon := startWorkflowProcess(t, "help-deploy-daemon", projectDir, env, daemonLog,
		"daemon", "-name", "help-deploy-daemon", "-port", strconv.Itoa(prodPort),
		"-state", filepath.Join(runDir, "state"), "-runner", "process",
		"-bind", "127.0.0.1", "-no-mdns")
	prodClient := workflowWaitDaemon(t, daemon, prodAddr, 20*time.Second)
	defer func() {
		if err := daemon.stop(os.Interrupt, 10*time.Second); err != nil {
			t.Logf("stop help deploy daemon: %v", err)
		}
	}()

	var outputs []string
	for _, args := range deployCmds {
		out, errOut, code := workflowRunCLI(t, projectDir, env, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("help example `sandman %s` exit=%d stderr=%q\nstdout=%s",
				strings.Join(args, " "), code, errOut, out)
		}
		outputs = append(outputs, out)
	}
	planOut, applyOut := outputs[0], outputs[1]
	for _, want := range []string{
		"plan: demo (sandman.yaml)",
		"context: prod (" + prodAddr + ")",
		"new repos: raw",
		"  create transform (v1)",
	} {
		if !strings.Contains(planOut, want) {
			t.Fatalf("help example plan output missing %q:\n%s", want, planOut)
		}
	}
	for _, want := range []string{
		"applied project demo",
		"context: prod (" + prodAddr + ")",
		"created repos: raw",
		"    transform (v1)",
	} {
		if !strings.Contains(applyOut, want) {
			t.Fatalf("help example apply output missing %q:\n%s", want, applyOut)
		}
	}
	repos, err := prodClient.ListRepos()
	if err != nil {
		t.Fatalf("list repos after help apply: %v", err)
	}
	repoNames := make([]string, 0, len(repos))
	for _, r := range repos {
		repoNames = append(repoNames, r.Name)
	}
	for _, want := range []string{"raw", "transform"} {
		if !workflowContainsString(repoNames, want) {
			t.Fatalf("prod repos after help apply = %v, missing %q", repoNames, want)
		}
	}
	pipelines, err := prodClient.ListPipelines()
	if err != nil || len(pipelines) != 1 || pipelines[0].Name != "transform" ||
		pipelines[0].Version != 1 || pipelines[0].Placement != "cpu" {
		t.Fatalf("prod pipelines after help apply = %+v err=%v", pipelines, err)
	}
	if _, err := os.Stat(hostState); !os.IsNotExist(err) {
		t.Fatalf("help example deployment touched host state: %v", err)
	}
}
