package cli

// Bounded acceptance for the documented distributed tutorial cleanup and state
// ownership procedure: capture daemon/worker PIDs, stop the worker then the
// daemon, preserve state intentionally across a restart, and remove the state
// directory for a fresh rerun with no stale repositories.

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func TestDocumentedDistributedTutorialCleanup(t *testing.T) {
	requireScenarioTools(t)
	for _, tool := range []string{"bash", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required for the documented cleanup check: %v", tool, err)
		}
	}
	repoRoot := moduleRoot()
	docBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "getting-started", "progression-guide.md"))
	if err != nil {
		t.Fatalf("read progression guide: %v", err)
	}
	examples := parseWalkthroughExamples(t, string(docBytes))
	startBlock := walkthroughBlock(t, examples, "distributed-start", "sh")
	stopBlock := walkthroughBlock(t, examples, "distributed-stop", "sh")
	freshBlock := walkthroughBlock(t, examples, "distributed-fresh-rerun", "sh")
	if !strings.Contains(startBlock, "DAEMON_PID=$!") || !strings.Contains(startBlock, "WORKER_PID=$!") {
		t.Fatalf("documented distributed-start block no longer captures PIDs:\n%s", startBlock)
	}
	if !strings.Contains(stopBlock, `wait "$WORKER_PID"`) || !strings.Contains(stopBlock, `wait "$DAEMON_PID"`) {
		t.Fatalf("documented distributed-stop block no longer waits for captured PIDs:\n%s", stopBlock)
	}

	port := workflowFreePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	root := t.TempDir()
	stateDir := filepath.Join(root, "prod-state")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	hostState := filepath.Join(root, "host-state")
	fakeBin := filepath.Join(root, "fakebin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(workflowFakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(root, "tutorial.pids")
	binDir := filepath.Dir(binPath)
	env := cleanSandmanEnv(
		"HOME="+home,
		"PATH="+binDir+string(os.PathListSeparator)+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SANDMAN_STATE="+hostState,
		"DOCKER_HOST=unix://"+filepath.Join(root, "no-real-docker.sock"),
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"TUTORIAL_PIDFILE="+pidFile,
	)

	startScript := strings.ReplaceAll(startBlock, "PROD_ADDR=127.0.0.1:14243", "PROD_ADDR="+addr)
	startScript = strings.ReplaceAll(startScript, "-port 14243", "-port "+strconv.Itoa(port))
	startScript = strings.ReplaceAll(startScript, "PROD_STATE=/tmp/sandman-prod-state", "PROD_STATE="+stateDir)

	var started []int
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			for _, field := range strings.Fields(string(b)) {
				if pid, err := strconv.Atoi(field); err == nil && processAlive(pid) {
					_ = syscall.Kill(pid, syscall.SIGTERM)
					time.Sleep(100 * time.Millisecond)
					if processAlive(pid) {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				}
			}
		}
		for _, pid := range started {
			if processAlive(pid) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		_ = os.RemoveAll(stateDir)
	})

	// Execute the documented blocks in one Bash-compatible shell, as a reader
	// would: PID capture, clean stop/wait, intentional preserve restart, then
	// documented state removal and fresh rerun.
	script := `set -euo pipefail
wait_ready() {
  for i in $(seq 1 200); do
    if sandman nodes --addr "$PROD_ADDR" 2>/dev/null | grep -q prod-worker; then
      return 0
    fi
    sleep 0.2
  done
  echo "distributed daemon/worker not ready at $PROD_ADDR" >&2
  return 1
}
assert_port_free() {
  if (exec 3<>/dev/tcp/127.0.0.1/` + strconv.Itoa(port) + `) 2>/dev/null; then
    echo "documented stop left loopback port ` + strconv.Itoa(port) + ` open" >&2
    return 1
  fi
}
echo "--- first start ---"
` + startScript + `
printf '%s %s\n' "$DAEMON_PID" "$WORKER_PID" >> "$TUTORIAL_PIDFILE"
wait_ready
[ -d "$PROD_STATE" ]
sandman repo create tutorial-keep --addr "$PROD_ADDR"
sandman repo list --addr "$PROD_ADDR" | grep -q tutorial-keep
` + stopBlock + `
assert_port_free
echo "--- preserve restart ---"
` + startScript + `
printf '%s %s\n' "$DAEMON_PID" "$WORKER_PID" >> "$TUTORIAL_PIDFILE"
wait_ready
sandman repo list --addr "$PROD_ADDR" | grep -q tutorial-keep
` + stopBlock + `
assert_port_free
echo "--- fresh rerun ---"
` + freshBlock + `
[ ! -e "$PROD_STATE" ]
` + startScript + `
printf '%s %s\n' "$DAEMON_PID" "$WORKER_PID" >> "$TUTORIAL_PIDFILE"
wait_ready
if sandman repo list --addr "$PROD_ADDR" | grep -q tutorial-keep; then
  echo "fresh rerun retained stale tutorial-keep repo" >&2
  exit 1
fi
` + stopBlock + `
assert_port_free
echo CLEANUP_OK
`
	out, errOut, err := runScenarioScript(t, root, script, env)
	if err != nil {
		t.Fatalf("documented distributed cleanup procedure failed: %v\nstdout=%s\nstderr=%s", err, out, errOut)
	}
	if !strings.Contains(out, "CLEANUP_OK") {
		t.Fatalf("documented distributed cleanup procedure did not complete:\nstdout=%s\nstderr=%s", out, errOut)
	}
	if b, readErr := os.ReadFile(pidFile); readErr == nil {
		for _, field := range strings.Fields(string(b)) {
			pid, convErr := strconv.Atoi(field)
			if convErr != nil {
				t.Fatalf("invalid captured pid %q", field)
			}
			started = append(started, pid)
			if processAlive(pid) {
				t.Fatalf("documented stop left process pid %d alive", pid)
			}
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("documented cleanup did not leave %s free: %v", addr, err)
	}
	_ = ln.Close()
}
